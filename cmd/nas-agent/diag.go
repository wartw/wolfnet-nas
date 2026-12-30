package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nasos/internal/link"
)

// activeCode is the code this computer uses: the installed one, its copy, or
// the one in the program that was opened.
func activeCode(extra string) (c link.Code, err error) {
	if c, err = readCode(); err == nil {
		return c, nil
	}
	if c, err = readSpare(); err == nil {
		return c, nil
	}
	return link.Parse(extra)
}

// diagnose collects what somebody needs to find out why it does not work. r is
// a test that was made already, cause the error that led here.
func diagnose(why string, cause error, extra string, r *report) link.Diag {
	if r == nil {
		r = examine(extra)
	}
	c, err := activeCode(extra)
	d := link.Diag{Why: why, At: time.Now(), Mode: "program", Version: version, OS: goos, Arch: goarch, Name: hostname(), Facts: facts()}
	if stamped {
		d.Mode = "service"
	}
	x := describe()
	d.System, d.Boot, d.Drives, d.Disks = x.System, x.Boot, x.Drives, x.Disks
	for i := range d.Drives {
		d.Drives[i].Label = "" // a person wrote it
	}
	if err == nil {
		d.ID, d.Key, d.IP = c.ID, link.KeyPrint(c.Token), (&nas{code: c}).myIP()
		if fi, err := os.Stat(codeFile()); err == nil {
			d.Installed = fi.ModTime()
		}
		d.Paths = paths(c)
	}
	hide := scrubber(c)
	for _, f := range r.list {
		d.Checks = append(d.Checks, link.DiagLine{State: f.State.String(), Name: f.Name, Text: hide(f.Text)})
	}
	for ; cause != nil && len(d.Errors) < 20; cause = errors.Unwrap(cause) {
		d.Errors = append(d.Errors, hide(fmt.Sprintf("%T: %v", cause, cause)))
	}
	if l := readMemory().Last; l != nil {
		k := *l
		if k.State == "warning" {
			k.Message = "有些檔案沒有備份到" // the message is their names
		}
		k.Message = hide(k.Message)
		d.Last = &k
	}
	for _, l := range lastOf(serviceLog(), 200) {
		d.Log = append(d.Log, hide(l))
	}
	d.Clean()
	for { // the newest lines matter most
		if b, _ := json.Marshal(d); len(b) <= link.DiagMax-1024 || len(d.Log) == 0 {
			return d
		}
		d.Log = d.Log[(len(d.Log)+9)/10:]
	}
}

func lastOf[T any](l []T, n int) []T { return l[max(0, len(l)-n):] }

// paths tries every address of the NAS, and not only until one works.
func paths(c link.Code) []link.DiagPath {
	r := make([]link.DiagPath, min(len(c.Addrs), 16))
	var all sync.WaitGroup
	for i := range r {
		all.Go(func() {
			r[i].Addr = c.Addrs[i]
			t := time.Now()
			if k, err := net.DialTimeout("tcp", c.Addrs[i], 5*time.Second); err != nil {
				r[i].Result = "連不上：" + err.Error()
			} else {
				k.Close()
				one := c
				one.Addrs = c.Addrs[i : i+1]
				if _, _, err := (&nas{code: one}).hello(); err != nil {
					r[i].Result = "連得到，但沒有成功：" + err.Error()
				} else {
					r[i].Result = "正常"
				}
			}
			r[i].MS = time.Since(t).Milliseconds()
		})
	}
	all.Wait()
	return r
}

var (
	reLong = regexp.MustCompile(`[A-Za-z0-9_+/=-]{28,}`)
	// A path ends where the message goes on. A name may hold blanks, so more
	// is taken away rather than less.
	reWinPath  = regexp.MustCompile(`(?i)\b[a-z]:[\\/][^\r\n"'<>|;:*?]*`)
	reNetPath  = regexp.MustCompile(`\\\\[^\r\n"'<>|;:]*`)
	reUnixPath = regexp.MustCompile(`(^|[\s"'(=:：，、（])(/[^\s/"':;][^\r\n"':;]*)`)
	reDevice   = regexp.MustCompile(`(?i)^\\\\(\.\\PhysicalDrive\d+|\?\\Volume\{[0-9a-f-]+\}\\?|\?\\GLOBALROOT\\Device\\HarddiskVolumeShadowCopy\d+)`)
	reHook     = regexp.MustCompile(`(the command (?:before|after) the backup failed: ).*`)
	reWarned   = regexp.MustCompile(`(backup: warning ).*`)
)

const hidden = "（路徑）"

// scrubber takes out of a line what is nobody's business: keys, and the names
// of files of the person. Our own places stay, they are the same everywhere.
func scrubber(c link.Code) func(string) string {
	ours := func(p string) bool {
		for _, d := range ourPlaces {
			if len(p) >= len(d) && strings.EqualFold(p[:len(d)], d) {
				return true
			}
		}
		return false
	}
	return func(s string) string {
		if c.Token != "" {
			s = strings.ReplaceAll(strings.ReplaceAll(s, c.String(), "（金鑰）"), c.Token, "（金鑰）")
		}
		s = reWarned.ReplaceAllString(s, "${1}（檔案清單）")
		s = reHook.ReplaceAllString(s, "${1}（輸出）")
		s = reNetPath.ReplaceAllStringFunc(s, func(p string) string {
			d := reDevice.FindString(p)
			if rest := strings.Trim(p[len(d):], `\ `); rest == "" {
				return p
			}
			return d + hidden
		})
		s = reWinPath.ReplaceAllStringFunc(s, func(p string) string {
			if ours(p) || len(strings.TrimSpace(p)) <= 3 {
				return p
			}
			return hidden
		})
		s = reUnixPath.ReplaceAllStringFunc(s, func(m string) string {
			i := strings.Index(m, "/")
			if ours(m[i:]) {
				return m
			}
			return m[:i] + hidden
		})
		return reLong.ReplaceAllStringFunc(s, func(x string) string {
			if ours(x) {
				return x
			}
			return "（長字串）"
		})
	}
}

// sendDiag gives it to the NAS. With a refused key the NAS keeps it for a
// computer it knows, and never says whether it did.
func (n *nas) sendDiag(d link.Diag) error {
	b, _ := json.Marshal(d)
	err := n.do(time.Minute, "POST", "/diag", b, func(*http.Response) error { return nil })
	if badKey(err) {
		return nil
	}
	return err
}

// handOver sends it and says for the person what became of it.
func handOver(d link.Diag, extra string) (string, bool) {
	c, err := activeCode(extra)
	if err != nil {
		return "這台電腦沒有連接 NAS 的設定，沒辦法傳送。請把結果存成檔案。", false
	}
	err = (&nas{code: c}).sendDiag(d)
	var a *answer
	switch {
	case err == nil:
		return "已經傳給 NAS，請到 NAS 的「其他電腦」查看。如果沒看到，表示 NAS 不認得這台電腦，請改用檔案。", true
	case errors.As(err, &a) && a.code == http.StatusNotFound:
		return "NAS 要更新到 0.7.12 以後的版本才能接收。請把結果存成檔案。", false
	case errors.As(err, &a) && a.code == http.StatusServiceUnavailable:
		return "剛剛才傳過，請過一分鐘再試。", false
	case trouble(err) != "":
		return trouble(err), false
	}
	return "沒有傳成功。" + unreached(err), false
}

// teller sends a diagnosis by itself, seldom, and never two at once.
type teller struct {
	busy atomic.Bool
	mu   sync.Mutex
	last map[string]time.Time
}

func (t *teller) tell(n *nas, why string, cause error, every time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if time.Since(t.last[why]) < every || !t.busy.CompareAndSwap(false, true) {
		return
	}
	if t.last == nil {
		t.last = map[string]time.Time{}
	}
	t.last[why] = time.Now()
	go func() {
		defer t.busy.Store(false)
		if err := n.sendDiag(diagnose(why, cause, "", nil)); err != nil {
			logln("diagnosis:", err)
		}
	}()
}

// stamped: this is the service. Where its log is a plain file, the lines get
// the time.
var stamped bool

// logln writes to the log of the service.
func logln(a ...any) {
	if stampLog && stamped {
		fmt.Print(time.Now().Format("2006-01-02 15:04:05 "))
	}
	fmt.Println(a...)
}
