package main

import (
	"bufio"
	"bytes"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

// Searching the events that are kept (two files of eventMax) and the journal.

const (
	eventMax = 4 << 20 // bytes in one file of events
	logPage  = 100
	logIdle  = 10 * time.Minute // the events leave the memory after this
	sysPage  = 200
)

var sysTimeout = 10 * time.Second

// ---- what to look for ----

type logQuery struct {
	words    []string // all have to be there, in any order
	from, to time.Time
	level    string // "", error, warn, bad (both) or info
	cat      string
	user     string
	ops      bool // only what somebody did
	before   string
	limit    int
}

func readLogQuery(v url.Values) (q logQuery, err error) {
	if len(v.Get("q")) > 500 {
		return q, errors.New("搜尋的字太長")
	}
	q.words = strings.Fields(strings.ToLower(v.Get("q")))
	if len(q.words) > 20 {
		return q, errors.New("搜尋的字太多")
	}
	for _, x := range []struct {
		name string
		to   *time.Time
	}{{"from", &q.from}, {"to", &q.to}} {
		if s := v.Get(x.name); s != "" {
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil || n < 0 || n > 1<<36 {
				return q, errors.New("日期不正確")
			}
			*x.to = time.Unix(n, 0)
		}
	}
	if !q.from.IsZero() && !q.to.IsZero() && !q.from.Before(q.to) {
		return q, errors.New("開始日期不能晚於結束日期")
	}
	if q.level = v.Get("level"); !slices.Contains([]string{"", "error", "warn", "bad", "info"}, q.level) {
		return q, errors.New("沒有這個等級")
	}
	if q.cat = v.Get("cat"); q.cat != "" && !slices.Contains(logCats, q.cat) {
		return q, errors.New("沒有這個分類")
	}
	q.user, q.ops, q.before = v.Get("user"), v.Get("ops") != "", v.Get("before")
	q.limit = logPage
	if n, err := strconv.Atoi(v.Get("limit")); err == nil && n > 0 {
		q.limit = min(n, 500)
	}
	return q, nil
}

func (q *logQuery) hasWords(low string) bool {
	for _, w := range q.words {
		if !strings.Contains(low, w) {
			return false
		}
	}
	return true
}

func (q *logQuery) hasLevel(l string) bool {
	return q.level == "" || q.level == l || q.level == "bad" && (l == "error" || l == "warn")
}

// ---- events ----

type logItem struct {
	ID string `json:"id"`
	Event
	low string
}

type logFound struct {
	Items []logItem      `json:"items"`
	More  bool           `json:"more"`
	Total int            `json:"total"` // that match
	All   int            `json:"all"`   // that are kept
	Cats  map[string]int `json:"cats"`  // matches in each category, whatever category was chosen
	Users []string       `json:"users,omitempty"`
}

// The events stay in memory while somebody looks at them. The rescue mode and
// the updater are other processes that write to the same file, so what counts
// is the file and not what this process wrote.
var evCache evCacheT

type evCacheT struct {
	sync.Mutex
	items []logItem // oldest first
	parts [2]evPart // the file before, the file now
	idle  *time.Timer
}

type evPart struct {
	ino  uint64
	size int64 // read so far; a line that is not complete yet is read again
}

// eventItems returns all events that are kept, the oldest first. Nobody may
// change what it returns.
func eventItems() []logItem {
	c := &evCache
	c.Lock()
	defer c.Unlock()
	evMu.Lock() // no change of files in between
	old, err0 := os.Open(eventFile() + ".1")
	now, err1 := os.Open(eventFile())
	evMu.Unlock()
	if err0 == nil {
		defer old.Close()
	}
	if err1 == nil {
		defer now.Close()
	}
	stat := func(f *os.File, err error) (p evPart) {
		if err == nil {
			if i, e := f.Stat(); e == nil {
				p.size = i.Size()
				if s, ok := i.Sys().(*syscall.Stat_t); ok {
					p.ino = s.Ino
				}
			}
		}
		return p
	}
	po, pn := stat(old, err0), stat(now, err1)
	if po != c.parts[0] || pn.ino != c.parts[1].ino || pn.size < c.parts[1].size {
		c.items, c.parts = nil, [2]evPart{}
		if err0 == nil {
			c.add(old, 0)
			c.parts[0] = po
		}
		c.parts[1].ino = pn.ino
	}
	if err1 == nil && pn.size > c.parts[1].size {
		c.parts[1].size = c.add(now, c.parts[1].size)
	}
	if c.idle == nil {
		c.idle = time.AfterFunc(logIdle, func() {
			c.Lock()
			c.items, c.parts = nil, [2]evPart{}
			c.Unlock()
		})
	} else {
		c.idle.Reset(logIdle)
	}
	return c.items
}

// add reads the lines from a place in a file on, and returns where it stopped.
func (c *evCacheT) add(f *os.File, at int64) int64 {
	b, _ := io.ReadAll(io.NewSectionReader(f, at, 64<<20))
	for {
		l, rest, ok := bytes.Cut(b, []byte("\n"))
		if !ok {
			return at
		}
		var e Event
		if json.Unmarshal(l, &e) == nil && !e.T.IsZero() {
			e.fill()
			// The place alone is not enough, because the files change.
			id := strconv.FormatInt(e.T.UnixNano(), 36) + "-" + strconv.FormatInt(at, 36)
			c.items = append(c.items, logItem{id, e, strings.ToLower(e.Msg + "\n" + e.User + "\n" + e.IP)})
		}
		at += int64(len(l)) + 1
		b = rest
	}
}

func searchEvents(q logQuery) logFound {
	all := eventItems()
	out := logFound{Items: []logItem{}, All: len(all), Cats: map[string]int{}}
	if q.ops {
		out.All = 0
	}
	users := map[string]bool{}
	past := q.before == ""
	var last int64
	if !past { // the page goes on where the one before ended
		t, _, _ := strings.Cut(q.before, "-")
		last, _ = strconv.ParseInt(t, 36, 64)
		if !slices.ContainsFunc(all, func(e logItem) bool { return e.ID == q.before }) {
			q.before = "" // no longer kept: go on by the time
		}
	}
	for i := len(all) - 1; i >= 0; i-- {
		e := &all[i]
		if q.ops {
			if e.User == "" {
				continue
			}
			out.All++
			users[e.User] = true
		}
		here := past
		if !past {
			if q.before == "" {
				here = e.T.UnixNano() < last
				past = here
			} else {
				past = e.ID == q.before
			}
		}
		if q.user != "" && e.User != q.user || !q.hasLevel(e.Level) || !q.from.IsZero() && e.T.Before(q.from) || !q.to.IsZero() && !e.T.Before(q.to) || !q.hasWords(e.low) {
			continue
		}
		out.Cats[e.Cat]++
		if q.cat != "" && e.Cat != q.cat {
			continue
		}
		out.Total++
		if !here {
			continue
		}
		if len(out.Items) < q.limit {
			out.Items = append(out.Items, *e)
		} else {
			out.More = true
		}
	}
	for u := range users {
		out.Users = append(out.Users, u)
	}
	slices.Sort(out.Users)
	return out
}

// ---- the journal ----

// What the page offers; "" is everything.
var sysUnits = []string{"", "nasd", "smbd", "nfs-server", "vsftpd", "ssh", "nas-s3", "nas-tailscale", "docker", "kernel"}

type sysLine struct {
	T     int64  `json:"t"` // microseconds
	Level string `json:"level"`
	Who   string `json:"who"`
	Msg   string `json:"msg"`
}

type sysFound struct {
	Items []sysLine `json:"items"`
	More  bool      `json:"more"`
	Next  string    `json:"next,omitempty"` // where the next page starts
	Slow  bool      `json:"slow,omitempty"` // the time was over before the end
}

var reSysNext = regexp.MustCompile(`^([0-9]{1,17})\.([0-9]{1,6})$`)

// journalArgs builds the arguments. What people typed is only ever part of
// --grep=, and there every sign stands for itself.
func journalArgs(unit string, q logQuery, until int64) []string {
	a := []string{"--no-pager", "-q", "-r", "-o", "json", "--output-fields=MESSAGE,PRIORITY,SYSLOG_IDENTIFIER"}
	switch unit {
	case "":
	case "kernel":
		a = append(a, "_TRANSPORT=kernel")
	default:
		a = append(a, "-u", unit)
	}
	if p := map[string]string{"error": "0..3", "warn": "4..4", "bad": "0..4", "info": "5..7"}[q.level]; p != "" && unit != "nasd" {
		a = append(a, "-p", p) // nasd says it in the text, at least before 0.7.10
	}
	if !q.from.IsZero() {
		a = append(a, "--since=@"+strconv.FormatInt(q.from.Unix(), 10))
	}
	if until > 0 {
		a = append(a, fmt.Sprintf("--until=@%d.%06d", until/1e6, until%1e6))
	} else if !q.to.IsZero() {
		a = append(a, "--until=@"+strconv.FormatInt(q.to.Unix(), 10))
	}
	if w := grepWord(q.words); w != "" {
		a = append(a, "--case-sensitive=no", "--grep="+w)
	}
	return a
}

// grepWord picks the longest word for journalctl, which only leaves out what
// cannot match. All words are compared again afterwards.
func grepWord(words []string) string {
	best := ""
	for _, w := range words {
		// It knows upper and lower case only of plain letters.
		if len(w) > len(best) && !strings.ContainsFunc(w, func(r rune) bool {
			return r > 127 && unicode.ToUpper(r) != r || r == unicode.ReplacementChar
		}) {
			best = w
		}
	}
	var b strings.Builder
	for _, r := range best {
		if r < 128 && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Two searches at a time are enough for the disk.
var sysTurn = make(chan struct{}, 2)

func searchJournal(ctx context.Context, unit, next string, q logQuery) (out sysFound, err error) {
	out.Items = []sysLine{}
	if !slices.Contains(sysUnits, unit) {
		return out, errors.New("沒有這個記錄")
	}
	var until int64
	skip := 0
	if next != "" {
		m := reSysNext.FindStringSubmatch(next)
		if m == nil {
			return out, errors.New("要求不正確")
		}
		until, _ = strconv.ParseInt(m[1], 10, 64)
		skip, _ = strconv.Atoi(m[2])
	}
	ctx, cancel := context.WithTimeout(ctx, sysTimeout)
	defer cancel()
	select {
	case sysTurn <- struct{}{}:
		defer func() { <-sysTurn }()
	case <-ctx.Done():
		return out, errors.New("另一個搜尋還在進行，請稍後再試")
	}
	c := exec.CommandContext(ctx, "journalctl", journalArgs(unit, q, until)...)
	c.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
	c.WaitDelay = 2 * time.Second
	var say bytes.Buffer
	c.Stderr = &say
	p, err := c.StdoutPipe()
	if err != nil {
		return out, err
	}
	if err := c.Start(); err != nil {
		return out, errors.New("無法讀取系統記錄：" + err.Error())
	}
	r := bufio.NewReaderSize(p, 64<<10)
	same := 0 // entries at the time of the last one, which the next page leaves out
	for {
		b, e := r.ReadBytes('\n')
		if e != nil {
			break
		}
		l, ok := readSysLine(b, unit)
		if !ok || !q.hasLevel(l.Level) || !q.hasWords(strings.ToLower(l.Who+"\n"+l.Msg)) {
			continue
		}
		if l.T == until && skip > 0 {
			skip--
			same++
			continue
		}
		if len(out.Items) == q.limit {
			out.More = true
			break
		}
		if n := len(out.Items); n > 0 && out.Items[n-1].T != l.T || n == 0 && l.T != until {
			same = 0
		}
		same++
		out.Items = append(out.Items, l)
	}
	late := ctx.Err() == context.DeadlineExceeded
	cancel()
	err = c.Wait()
	if n := len(out.Items); n > 0 && (out.More || late) {
		out.More = true
		out.Next = fmt.Sprintf("%d.%d", out.Items[n-1].T, same)
	}
	out.Slow = late
	// It also ends with an error when nothing matches, but then says nothing.
	if s := journalTrouble(say.String()); err != nil && s != "" && len(out.Items) == 0 && !late {
		return out, errors.New("無法讀取系統記錄：" + s)
	}
	return out, nil
}

// journalTrouble leaves out what does not keep it from reading the rest, like
// one file that is broken since a power failure.
func journalTrouble(s string) string {
	l := slices.DeleteFunc(strings.Split(s, "\n"), func(x string) bool {
		return strings.TrimSpace(x) == "" || strings.Contains(x, "ignoring file") || strings.Contains(x, "No journal files")
	})
	return strings.Join(l, " ")
}

var reANSI = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

func readSysLine(b []byte, unit string) (l sysLine, ok bool) {
	var m struct {
		T    string          `json:"__REALTIME_TIMESTAMP"`
		Pri  json.RawMessage `json:"PRIORITY"`
		Who  json.RawMessage `json:"SYSLOG_IDENTIFIER"`
		Text json.RawMessage `json:"MESSAGE"`
	}
	if json.Unmarshal(b, &m) != nil {
		return l, false
	}
	l.T, _ = strconv.ParseInt(m.T, 10, 64)
	l.Who, l.Msg = journalText(m.Who), strings.TrimRight(reANSI.ReplaceAllString(journalText(m.Text), ""), "\n")
	if l.Msg == "" {
		if string(m.Text) != "null" {
			return l, false
		}
		l.Msg = "（這一筆太長，沒有顯示）"
	}
	l.Level = "info"
	if n, err := strconv.Atoi(journalText(m.Pri)); err == nil && n < 4 {
		l.Level = "error"
	} else if err == nil && n == 4 {
		l.Level = "warn"
	}
	if l.Who == "nasd" {
		for _, v := range []string{"error", "warn", "info"} {
			if t, ok := strings.CutPrefix(l.Msg, v+": "); ok {
				l.Level, l.Msg = v, t
				break
			}
		}
	}
	return l, true
}

// journalText reads a field: text, a list of bytes when it is not plain text,
// or null when it is too long.
func journalText(b json.RawMessage) string {
	var s string
	if json.Unmarshal(b, &s) == nil {
		return s
	}
	var n []int
	if json.Unmarshal(b, &n) != nil { // the field is there twice
		var l []json.RawMessage
		if json.Unmarshal(b, &l) != nil || len(l) == 0 {
			return ""
		}
		return journalText(l[0])
	}
	o := make([]byte, len(n))
	for i, x := range n {
		o[i] = byte(x)
	}
	return strings.ToValidUTF8(string(o), "�")
}

// ---- addresses ----

func logRoutes(get func(string, bool, handler)) {
	get("logs", true, func(c *call) (any, error) {
		q, err := readLogQuery(c.URL.Query())
		if err != nil {
			return nil, err
		}
		return searchEvents(q), nil
	})
	get("journal", true, func(c *call) (any, error) {
		v := c.URL.Query()
		q, err := readLogQuery(v)
		if err != nil {
			return nil, err
		}
		if v.Get("limit") == "" {
			q.limit = sysPage
		}
		return searchJournal(c.Context(), v.Get("unit"), v.Get("next"), q)
	})
}
