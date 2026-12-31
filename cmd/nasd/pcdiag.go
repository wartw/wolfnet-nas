package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"nasos/internal/link"
)

/*
What computers in trouble tell about themselves

A computer whose key is refused is exactly the one that needs help, but then
the NAS doesn't know who is talking, and the port may be open to the internet.
So a diagnosis is only ever a text to read. It changes no setting, answers
nothing and opens nothing. By the key that came with it:

  - ok: the key is good.
  - old, gone: the key was good once, see pcrefuse.go. It is that computer.
  - wrong: it names a computer of this NAS, but nobody has seen its key. The
    name of a computer here is random and stands only in the programs made for
    it, so a stranger who scans the internet doesn't get this far.
  - Anything else is not even read.

All but "ok" are limited in size, number and rate, and are kept apart, so they
can't push out what a good computer sent. From "wrong" the page shows only what
has the form it should have; sentences stand in the file to download alone.
*/

const (
	diagKeep    = 30 * 24 * time.Hour
	diagGood    = 5  // of a computer with a good key
	diagBad     = 3  // of a computer, for each other proof
	diagGone    = 30 // of all deleted computers
	diagHour    = 20 // without a good key, from everybody together
	diagWaitOK  = time.Minute
	diagWaitBad = 10 * time.Minute
)

// pcDiag is a diagnosis with what the NAS itself saw.
type pcDiag struct {
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	From  string    `json:"from"`
	Proof string    `json:"proof"`
	PC    string    `json:"pc"`
	Name  string    `json:"name"` // as the NAS knows it
	Used  string    `json:"used"` // print of the key that came
	Want  string    `json:"want"` // print of the good one, "" if it is deleted
	Diag  link.Diag `json:"diag"`
}

var diags = struct {
	sync.Mutex
	loaded bool
	l      []pcDiag             // oldest first
	next   map[string]time.Time // when a computer may send again
	bad    []time.Time
	busy   int // bodies without a good key that are being read
}{next: map[string]time.Time{}}

func diagDir() string           { return filepath.Join(stateDir, "pcdiag") }
func (x *pcDiag) file() string  { return filepath.Join(diagDir(), x.ID+".json") }
func (x *pcDiag) group() string { return x.PC + " " + x.Proof }

// The caller holds the lock.
func diagLoad(now time.Time) {
	if !diags.loaded {
		diags.loaded = true
		es, _ := os.ReadDir(diagDir())
		for _, e := range es {
			var x pcDiag
			if b, err := os.ReadFile(filepath.Join(diagDir(), e.Name())); err == nil && json.Unmarshal(b, &x) == nil && x.ID+".json" == e.Name() {
				diags.l = append(diags.l, x)
			}
		}
		slices.SortFunc(diags.l, func(a, b pcDiag) int { return a.At.Compare(b.At) })
	}
	diagDrop(func(x *pcDiag) bool { return now.Sub(x.At) > diagKeep })
}

func diagDrop(is func(*pcDiag) bool) {
	diags.l = slices.DeleteFunc(diags.l, func(x pcDiag) bool {
		if is(&x) {
			os.Remove(x.file())
			return true
		}
		return false
	})
}

// diagRoom says whether a computer may send one now, and counts it.
func diagRoom(group, proof string, now time.Time) bool {
	diags.Lock()
	defer diags.Unlock()
	for k, t := range diags.next {
		if now.After(t) {
			delete(diags.next, k)
		}
	}
	if _, wait := diags.next[group]; wait {
		return false
	}
	if proof == "ok" {
		diags.next[group] = now.Add(diagWaitOK)
		return true
	}
	diags.bad = slices.DeleteFunc(diags.bad, func(t time.Time) bool { return now.Sub(t) > time.Hour })
	if len(diags.bad) >= diagHour || diags.busy >= 2 {
		return false
	}
	diags.bad = append(diags.bad, now)
	diags.next[group] = now.Add(diagWaitBad)
	diags.busy++
	return true
}

var errDiagLater = errors.New("try later")

// takeDiag reads and keeps one. proof is "ok" or badKey.Why.
func takeDiag(w http.ResponseWriter, r *http.Request, id, key, proof string, now time.Time) error {
	x := pcDiag{ID: randID(10), At: now, From: clientIP(r), Proof: proof, PC: id, Used: link.KeyPrint(key)}
	h, gone := knownPC(id)
	switch {
	case h != nil && slices.Contains([]string{"ok", "old", "wrong"}, proof):
		x.Name, x.Want = h.Name, h.Token[:min(8, len(h.Token))]
	case gone != nil && proof == "gone":
		x.Name = gone.Name
	default:
		return errDiagLater
	}
	if !diagRoom(x.group(), proof, now) {
		return errDiagLater
	}
	if proof != "ok" {
		defer func() { diags.Lock(); diags.busy--; diags.Unlock() }()
	}
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(15 * time.Second))
	b, err := io.ReadAll(io.LimitReader(r.Body, link.DiagMax+1))
	if err != nil || len(b) > link.DiagMax || json.Unmarshal(b, &x.Diag) != nil {
		return errors.New("bad request")
	}
	x.Diag.Clean()
	diags.Lock()
	defer diags.Unlock()
	diagLoad(now)
	most := diagBad
	if proof == "ok" {
		most = diagGood
	}
	n, g := 1, 1
	for i := len(diags.l) - 1; i >= 0; i-- { // the oldest make room
		o := diags.l[i]
		if o.group() == x.group() {
			n++
		}
		if o.Proof == "gone" && proof == "gone" {
			g++
		}
		if o.group() == x.group() && n > most || o.Proof == "gone" && proof == "gone" && g > diagGone {
			diagDrop(func(y *pcDiag) bool { return y.ID == o.ID })
		}
	}
	if err := os.MkdirAll(diagDir(), 0o700); err != nil {
		return err
	}
	b, _ = json.Marshal(x)
	if err := writeFile(x.file(), string(b), 0o600); err != nil {
		return err
	}
	diags.l = append(diags.l, x)
	return nil
}

// diagForget is for a computer that is deleted here.
func diagForget(id string) {
	diags.Lock()
	defer diags.Unlock()
	diagLoad(time.Now())
	diagDrop(func(x *pcDiag) bool { return x.PC == id })
}

func diagDelete(id string) error {
	diags.Lock()
	defer diags.Unlock()
	diagLoad(time.Now())
	n := len(diags.l)
	diagDrop(func(x *pcDiag) bool { return x.ID == id })
	if len(diags.l) == n {
		return errors.New("找不到這份診斷資料")
	}
	return nil
}

func diagGet(id string) (x pcDiag, err error) {
	diags.Lock()
	defer diags.Unlock()
	diagLoad(time.Now())
	i := slices.IndexFunc(diags.l, func(x pcDiag) bool { return x.ID == id })
	if i < 0 {
		return x, errors.New("找不到這份診斷資料")
	}
	return diags.l[i], nil
}

// diagView is what the page shows.
type diagView struct {
	ID     string          `json:"id"`
	At     time.Time       `json:"at"`
	From   string          `json:"from"`
	Proof  string          `json:"proof"`
	PC     string          `json:"pc"`
	Name   string          `json:"name"`
	Why    string          `json:"why"`
	Said   said            `json:"said"`
	Same   bool            `json:"same"`   // it uses the key that the NAS expects
	Skew   int             `json:"skew"`   // seconds its clock is ahead
	Since  time.Time       `json:"since"`  // when it got its key
	Checks []link.DiagLine `json:"checks"` // not from "wrong"
	Errors []string        `json:"errors"` // same
}

func diagViews() []diagView {
	diags.Lock()
	defer diags.Unlock()
	diagLoad(time.Now())
	r := []diagView{}
	for _, x := range slices.Backward(diags.l) {
		d := x.Diag
		v := diagView{ID: x.ID, At: x.At, From: x.From, Proof: x.Proof, PC: x.PC, Name: x.Name, Why: cmp.Or(link.Reasons[d.Why], "不明"), Same: x.Want != "" && x.Used == x.Want, Since: d.Installed}
		v.Said = saidOf(link.Report{Version: d.Version, OS: d.OS, System: d.System, Name: d.Name, IP: d.IP, Drives: d.Drives, Run: d.Last, Diag: true})
		if !d.At.IsZero() {
			v.Skew = int(max(-1e9, min(1e9, d.At.Sub(x.At).Seconds())))
		}
		if x.Proof != "wrong" {
			v.Checks, v.Errors = d.Checks, d.Errors
		}
		r = append(r, v)
	}
	return r
}

// text is the file to download.
func (x *pcDiag) text() string {
	proof := map[string]string{
		"ok":    "金鑰有效，確定是這台電腦傳來的。",
		"old":   "金鑰已經失效，但以前屬於這台電腦。原因是重新產生過安裝程式。",
		"gone":  "這台電腦已經從 NAS 刪除，金鑰以前屬於它。",
		"wrong": "沒有證實：對方用了這台電腦的代號，但 NAS 沒有見過它的金鑰。以下內容可能是假的，請不要照裡面的指示操作。",
	}[x.Proof]
	want := x.Want
	if want == "" {
		want = "沒有（已刪除）"
	}
	return fmt.Sprintf("NAS 備份的診斷資料\n\n== NAS 看到的\n電腦：%s（%s）\n收到的時間：%s\n來自：%s\n身分：%s\n對方的金鑰指紋：%s\nNAS 上有效的金鑰指紋：%s\nNAS 版本：%s\n\n== 電腦回報的\n%s",
		x.Name, x.PC, x.At.Format("2006-01-02 15:04:05 -07:00"), x.From, proof, x.Used, want, version, x.Diag.Text())
}

// ---- what a call says beside its key, unproved ----

// said is the part of a report that has the form it should have. It is safe to
// show from anybody, and tells most of what a refused computer is about. Also
// programs from before 0.7.12 say it with every call.
type said struct {
	Version string       `json:"version"`
	System  string       `json:"system"`
	Name    string       `json:"name"`
	IP      string       `json:"ip"`
	Drives  []link.Drive `json:"drives"`
	Last    string       `json:"last"` // how its last backup ended
	Diag    bool         `json:"diag"` // it can send a diagnosis
}

var (
	reSaidVersion = regexp.MustCompile(`^\d{1,3}(\.\d{1,3}){1,3}$`)
	reSaidSystem  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ./()_-]{0,59}$`)
	reSaidDrive   = regexp.MustCompile(`^[A-Z]:$`)
	reSaidFS      = regexp.MustCompile(`^[A-Za-z0-9]{0,10}$`)
)

func saidOf(r link.Report) (s said) {
	s.Name, s.IP, s.Diag = claimName(r.Name), claimIP(r.IP), r.Diag
	if reSaidVersion.MatchString(r.Version) {
		s.Version = r.Version
	}
	if t := strings.ReplaceAll(r.System, "Microsoft ", ""); reSaidSystem.MatchString(t) && !strings.Contains(t, "//") && !strings.Contains(strings.ToLower(t), "www.") {
		s.System = t
	}
	for _, d := range r.Drives[:min(len(r.Drives), 26)] {
		if reSaidDrive.MatchString(d.Name) && reSaidFS.MatchString(d.FS) && d.Size > 0 && d.Free >= 0 && d.Free <= d.Size {
			s.Drives = append(s.Drives, link.Drive{Name: d.Name, FS: d.FS, Size: d.Size, Free: d.Free, System: d.System})
		}
	}
	if r.Run != nil && slices.Contains([]string{"running", "done", "warning", "failed", "stopped"}, r.Run.State) {
		s.Last = r.Run.State
	}
	return s
}
