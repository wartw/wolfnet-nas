package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nasos/internal/link"
)

// The live test installs, breaks, mends and removes the program on this very
// computer, against a NAS that only exists here. It needs the rights of an
// administrator and a computer to throw away: NAS_LIVE=1 on a runner of GitHub.
// NAS_OLD_AGENT is a released program, for the update.

type fakeNAS struct {
	*httptest.Server
	mu     sync.Mutex
	token  string
	why    string
	plan   link.Plan
	files  map[string]string // name in /bin/ to a path
	run    string
	seen   time.Time
	report link.Report
	last   *link.Run
	want   bool // a diagnosis
	diags  []link.Diag
}

func newFakeNAS() *fakeNAS {
	n := &fakeNAS{token: "t1", why: link.Replaced, plan: link.Plan{What: "all"}, files: map[string]string{}}
	m := http.NewServeMux()
	auth := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			n.mu.Lock()
			defer n.mu.Unlock()
			if id, tok, _ := r.BasicAuth(); id != "h1" || tok != n.token {
				http.Error(w, "the code is no longer valid, "+n.why, 401)
				return
			}
			fn(w, r)
		}
	}
	sum := func(name string) string { return fileSum(n.files[name+"-"+goos+"-"+goarch+exe()]) }
	m.HandleFunc("GET /hello", auth(func(w http.ResponseWriter, r *http.Request) {
		h := link.Hello{Name: "test", Plan: n.plan, Enabled: true, Agent: sum("nas-agent"), Restic: sum("restic"), Free: 1 << 40, Seen: -1}
		if !n.seen.IsZero() {
			h.Seen = int(time.Since(n.seen).Seconds())
		}
		json.NewEncoder(w).Encode(h)
	}))
	m.HandleFunc("POST /call", auth(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&n.report)
		n.seen = time.Now()
		if x := n.report.Run; x != nil && x.State != "running" {
			n.last = x
		}
		json.NewEncoder(w).Encode(link.Orders{Agent: sum("nas-agent"), Restic: sum("restic"), Password: "x", Plan: n.plan, Run: n.run, Wait: 2, Diag: n.want})
	}))
	m.HandleFunc("POST /diag", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var d link.Diag
		n.mu.Lock()
		defer n.mu.Unlock()
		if len(b) > link.DiagMax || json.Unmarshal(b, &d) != nil {
			http.Error(w, "bad request", 400)
			return
		}
		if strings.Contains(string(b), "t1") && strings.Contains(string(b), n.code("t1")) {
			d.Name = "THE CODE IS IN IT"
		}
		n.diags, n.want = append(n.diags, d), false
		if _, tok, _ := r.BasicAuth(); tok != n.token {
			http.Error(w, "the code is no longer valid", 401)
		}
	})
	m.HandleFunc("GET /bin/{name}", func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		f := n.files[r.PathValue("name")]
		n.mu.Unlock()
		http.ServeFile(w, r, f)
	})
	n.Server = httptest.NewUnstartedServer(m)
	n.StartTLS()
	return n
}

func (n *fakeNAS) code(tok string) string {
	return link.Code{Addrs: []string{n.Listener.Addr().String()}, Pin: link.Pin(n.Certificate()), ID: "h1", Token: tok}.String()
}

func (n *fakeNAS) set(fn func()) { n.mu.Lock(); fn(); n.mu.Unlock() }

func (n *fakeNAS) called(since time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.seen.After(since)
}

func wait(t *testing.T, what string, limit time.Duration, fn func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); !fn(); time.Sleep(300 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not in time: " + what)
		}
	}
}

func build(t *testing.T, to string, a ...string) string {
	t.Helper()
	if out, err := exec.Command("go", append([]string{"build", "-o", to}, a...)...).CombinedOutput(); err != nil {
		t.Fatalf("%s: %s", err, out)
	}
	return to
}

// sealTo makes the program that a person downloads from the page.
func sealTo(t *testing.T, from, to, code string) string {
	t.Helper()
	b, err := os.ReadFile(from)
	if err == nil {
		err = os.WriteFile(to, append(b, seal+code+"\n"...), 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
	return to
}

// do runs a command of the program. good: it has to end with 0.
func (l *live) do(good bool, f string, a ...string) string {
	l.t.Helper()
	start := time.Now()
	out, err := exec.Command(f, a...).CombinedOutput()
	l.t.Logf("$ %s %s (%.1f s)\n%s", filepath.Base(f), strings.Join(a, " "), time.Since(start).Seconds(), out)
	var x *exec.ExitError
	if err != nil && !errors.As(err, &x) || (err == nil) != good {
		l.t.Errorf("%s %v: %v", filepath.Base(f), a, err)
	}
	return string(out)
}

func (l *live) has(s string, words ...string) {
	l.t.Helper()
	for _, w := range words {
		if !strings.Contains(s, w) {
			l.t.Errorf("does not say %q", w)
		}
	}
}

type live struct {
	t          *testing.T
	n          *fakeNAS
	dir        string
	app, setup string // the plain program, and the one with the code in it
}

func TestLive(t *testing.T) {
	if os.Getenv("NAS_LIVE") == "" {
		t.Skip("changes this computer")
	}
	l := &live{t: t, n: newFakeNAS(), dir: t.TempDir()}
	defer l.n.Close()
	l.app = build(t, filepath.Join(l.dir, "app"+exe()), "-trimpath", "-ldflags=-s -w -X main.version=9.9.9", ".")
	l.n.files["nas-agent-"+goos+"-"+goarch+exe()] = l.app
	l.n.files["restic-"+goos+"-"+goarch+exe()] = build(t, filepath.Join(l.dir, "restic"+exe()), "./testdata/restic")
	l.setup = sealTo(t, l.app, filepath.Join(l.dir, "NAS-Backup-Setup"+exe()), l.n.code("t1"))
	defer func() {
		if t.Failed() {
			b, _ := os.ReadFile(filepath.Join(stateDir, "agent.log"))
			t.Logf("log of the service:\n%s", b)
		}
		exec.Command(l.app, "uninstall").Run()
	}()
	part := func(name string, fn func(*live)) {
		t.Run(name, func(t *testing.T) { l.t = t; fn(l) })
	}
	if f := os.Getenv("NAS_OLD_AGENT"); f != "" {
		part("update from the released version", func(l *live) { l.update(f) })
	}
	part("install", (*live).install)
	part("mend", (*live).mend)
	part("key", (*live).key)
	part("system", (*live).system)
	part("remove while a backup runs", (*live).remove)
}

func (l *live) connected() {
	l.t.Helper()
	t0 := time.Now()
	wait(l.t, "the service calls the NAS", 60*time.Second, func() bool { return l.n.called(t0) })
}

func (l *live) install() {
	l.has(l.do(true, l.setup, "test"), "還沒安裝", "連得到 NAS")
	l.has(l.do(false, l.app, "test"), "還沒安裝")
	l.do(true, l.setup, "install")
	l.connected()
	if b, err := os.ReadFile(program); err != nil || strings.Contains(string(b[len(b)-4096:]), l.n.code("t1")) {
		l.t.Error("the installed program holds the code, or is not there", err)
	}
	l.has(l.do(true, program, "test"), "[正常] 連線", "[正常] 備份金鑰", "[正常] 備份服務", "[正常] 背景連線", "[正常] NAS 的空間")
	l.has(l.do(true, program, "repair"), "沒有發現")
}

// mend breaks one thing after the other.
func (l *live) mend() {
	for _, x := range append([]breakage{
		{"the settings are lost", func() error { return os.Remove(codeFile()) }, false, "[已修好] 設定", false},
		{"the settings are damaged", func() error { return os.WriteFile(codeFile(), []byte("xx"), 0o600) }, false, "[已修好] 設定", false},
		{"the settings and their copy are lost", func() error { return errors.Join(os.Remove(codeFile()), os.Remove(spareFile())) }, true, "[已修好] 設定", false},
		{"both folders are lost", func() error {
			return errors.Join(stopForTest(), os.RemoveAll(confDir), os.RemoveAll(stateDir))
		}, true, "[已修好] 設定", false},
		{"the program is lost", func() error { return errors.Join(stopForTest(), os.Remove(program)) }, true, "[已修好] 程式檔", false},
		{"the program is damaged", func() error {
			return errors.Join(stopForTest(), os.WriteFile(program, []byte("MZ nothing"), 0o755))
		}, true, "[已修好] 程式檔", false},
		{"the service is stopped", stopForTest, false, "[已修好] 備份服務", false},
	}, breakages...) {
		l.t.Log("---- " + x.name)
		if err := x.fn(); err != nil {
			l.t.Error(err)
			continue
		}
		f := program
		if x.setup {
			f = l.setup
		}
		if !x.quiet {
			l.do(false, f, "test")
		}
		l.has(l.do(true, f, "repair"), x.says, "背景服務已經連上")
		l.connected()
		l.do(true, program, "test")
		l.has(l.do(true, program, "repair"), "沒有發現")
	}
	l.t.Log("---- nothing left to mend from")
	os.Remove(codeFile())
	os.Remove(spareFile())
	l.has(l.do(false, program, "repair"), "重新安裝備份程式")
	l.do(true, l.setup, "repair")
}

type breakage struct {
	name  string
	fn    func() error
	setup bool // mended with the downloaded program, because the installed one can't
	says  string
	quiet bool // a backup works all the same, so the test passes
}

// told waits for a diagnosis.
func (l *live) told(why string) {
	l.t.Helper()
	var d link.Diag
	wait(l.t, "a diagnosis: "+why, 2*time.Minute, func() bool {
		l.n.mu.Lock()
		defer l.n.mu.Unlock()
		for _, x := range l.n.diags {
			if x.Why == why {
				d, l.n.diags = x, nil
				return true
			}
		}
		return false
	})
	l.t.Logf("---- diagnosis\n%s", d.Text())
	if d.Name != link.Plain(hostname(), 64) || d.ID != "h1" || d.System == "" || len(d.Paths) != 1 || len(d.Facts) < 5 || len(d.Checks) < 3 || d.Installed.IsZero() {
		l.t.Error("something is missing")
	}
}

func (l *live) key() {
	l.n.set(func() { l.n.want = true })
	l.told("asked")
	l.has(l.do(true, program, "report"), "== 檢查結果", "== 備份程式的記錄")
	l.has(l.do(true, program, "report", "send"), "已經傳給 NAS")
	l.told("asked")
	l.n.set(func() { l.n.token = "t2" })
	l.told("refused")
	l.has(l.do(false, program, "test"), "已經失效")
	l.has(l.do(false, program, "repair"), "重新安裝備份程式")
	l.has(l.do(false, l.setup, "repair"), "重新安裝備份程式")
	next := sealTo(l.t, l.app, filepath.Join(l.dir, "next"+exe()), l.n.code("t2"))
	l.has(l.do(true, next, "repair"), "換成這個檔案裡的新金鑰")
	l.connected()
	l.setup = next
	l.t.Log("---- the NAS is off")
	addr := l.n.Listener.Addr().String()
	l.n.Listener.Close()
	l.n.CloseClientConnections()
	l.has(l.do(false, program, "test"), "連接埠沒有開")
	nl, err := listen(addr)
	if err != nil {
		l.t.Fatal(err)
	}
	s := &http.Server{Handler: l.n.Config.Handler, TLSConfig: l.n.TLS}
	go s.ServeTLS(nl, "", "")
	l.do(true, program, "test")
}

func (l *live) update(old string) {
	l.do(true, old, "install", l.n.code("t1"))
	l.n.set(func() { l.n.files["nas-agent-"+goos+"-"+goarch+exe()] = l.app })
	wait(l.t, "the old program takes the new one", 3*time.Minute, func() bool { return fileSum(program) == fileSum(l.app) })
	wait(l.t, "the new one runs", time.Minute, func() bool {
		l.n.mu.Lock()
		defer l.n.mu.Unlock()
		return l.n.report.Version == "9.9.9"
	})
	l.do(true, program, "test")
	l.has(l.do(true, program, "repair"), "沒有發現")
	l.updated()
	l.do(true, program, "uninstall")
	l.clean()
}

// backup starts one, and comes back when the data flows.
func (l *live) backup(id string) {
	l.t.Helper()
	l.n.set(func() { l.n.run = id })
	wait(l.t, "a backup runs", 3*time.Minute, func() bool {
		l.n.mu.Lock()
		defer l.n.mu.Unlock()
		return l.n.report.Run != nil && l.n.report.Run.ID == id && l.n.report.Run.State == "running" && resticRuns()
	})
}

func (l *live) remove() {
	l.do(true, program, "repair")
	own := filepath.Join(confDir, "after"+hookExt)
	if err := os.WriteFile(own, []byte("exit 0\n"), 0o755); err != nil {
		l.t.Fatal(err)
	}
	l.backup("r1")
	l.has(l.do(true, program, "uninstall"), "still there", own)
	if resticRuns() {
		l.t.Error("restic still runs")
	}
	if !exists(own) || installed() {
		l.t.Error("the command of the owner is gone, or counts as an installation")
	}
	os.Remove(own)
	os.Remove(confDir)
	os.Remove(filepath.Dir(confDir))
	l.clean()
	l.t.Log("---- once more, with nothing there")
	l.do(true, l.setup, "uninstall")
	l.t.Log("---- half of it")
	l.do(true, l.setup, "install")
	stopForTest()
	os.Remove(program)
	os.RemoveAll(confDir)
	l.do(true, l.setup, "uninstall")
	l.clean()
	l.has(fmt.Sprint(l.do(false, l.app, "test")), "還沒安裝")
}

func (l *live) clean() {
	l.t.Helper()
	for _, f := range traces() {
		if exists(f) {
			l.t.Error("left behind: " + f)
		}
	}
	if installed() {
		l.t.Error("still installed")
	}
}
