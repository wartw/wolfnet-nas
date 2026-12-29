package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path"
	"strconv"
	"sync"
	"syscall"
	"time"
)

type proc struct {
	cfg    string
	sock   string
	cmd    *exec.Cmd
	proxy  *httputil.ReverseProxy
	active int
	last   time.Time
}

var workers = struct {
	sync.Mutex
	m map[string]*proc
}{m: map[string]*proc{}}

const runDir = "/run/nasd"

// workerConfig decides which shares a person may open. Its text is compared
// to find out whether a running worker is still up to date.
func workerConfig(s State, u *User) string {
	list := []wshare{}
	for i := range s.Shares {
		h := &s.Shares[i]
		if a := access(u, h); a != "" && !shareLocked(*h) {
			list = append(list, wshare{Name: h.Name, Path: h.path(), RW: a == "rw", Recycle: h.Recycle, Snaps: snapBase(&s, u, h)})
		}
	}
	b, _ := json.Marshal(list)
	return string(b)
}

func groupIDs(u *User) ([]uint32, error) {
	names := append([]string{grpUsers}, u.Groups...)
	if u.Admin {
		names = append(names, grpAdmin)
	}
	var out []uint32
	for _, n := range names {
		g, err := findGroup(n)
		if err != nil {
			return nil, err
		}
		id, _ := strconv.Atoi(g.Gid)
		out = append(out, uint32(id))
	}
	return out, nil
}

func (p *proc) stop() {
	p.cmd.Process.Kill()
	os.Remove(p.sock)
}

// resetWorkers stops workers whose permissions are out of date.
func resetWorkers() {
	s := view()
	for _, c := range s.Clouds { // the account tools drop groups they do not know
		if err := setCloudMembers(s, c); err != nil {
			event("warn", "外部資料夾「"+c.Name+"」的寫入權限沒有更新："+err.Error())
		}
	}
	workers.Lock()
	defer workers.Unlock()
	for n, p := range workers.m {
		u := s.user(n)
		if u == nil || u.off() || p.cfg != workerKey(s, u) {
			p.stop()
			delete(workers.m, n)
		}
	}
}

func workerKey(s State, u *User) string {
	g, _ := groupIDs(u)
	return fmt.Sprint(g) + workerConfig(s, u)
}

func getWorker(name string) (*proc, error) {
	s := view()
	u := s.user(name)
	if u == nil || u.off() {
		return nil, errors.New("帳號無法使用")
	}
	key := workerKey(s, u)
	workers.Lock()
	defer workers.Unlock()
	if p := workers.m[name]; p != nil {
		if p.cfg == key && p.cmd.ProcessState == nil {
			p.active++
			p.last = time.Now()
			return p, nil
		}
		p.stop()
		delete(workers.m, name)
	}
	acc, err := findUser(name)
	if err != nil {
		return nil, err
	}
	uid, _ := strconv.Atoi(acc.Uid)
	gid, _ := strconv.Atoi(acc.Gid)
	if uid == 0 {
		return nil, errors.New("帳號設定錯誤")
	}
	gs, err := groupIDs(u)
	if err != nil {
		return nil, err
	}
	sock := path.Join(runDir, "w-"+randID(10))
	l, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	f, err := l.(*net.UnixListener).File()
	l.Close()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	c := exec.Command("/proc/self/exe", "worker")
	c.Env = []string{"LC_ALL=C.UTF-8"}
	c.Dir = "/"
	c.ExtraFiles = []*os.File{f}
	in, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	c.Stderr = os.Stderr
	c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: gs}, Pdeathsig: 0, Setsid: true}
	if err := c.Start(); err != nil {
		return nil, err
	}
	in.Write([]byte(workerConfig(s, u)))
	in.Close()
	go c.Wait()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}, MaxIdleConnsPerHost: 8, IdleConnTimeout: time.Minute, DisableCompression: true}
	p := &proc{cfg: key, sock: sock, cmd: c, active: 1, last: time.Now()}
	p.proxy = &httputil.ReverseProxy{Transport: tr, FlushInterval: -1,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host = "http", "worker"
			r.Out.Host = r.In.Host // WebDAV compares it with the Destination header
			r.Out.Header.Del("Cookie")
			r.Out.Header.Del("Authorization")
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				fail(w, 502, errors.New("檔案服務沒有回應，請再試一次"))
			}
		}}
	workers.m[name] = p
	return p, nil
}

// asUser forwards a request to the worker of a person.
func asUser(w http.ResponseWriter, r *http.Request, name, to string, q url.Values) {
	p, err := getWorker(name)
	if err != nil {
		fail(w, 500, err)
		return
	}
	defer func() {
		workers.Lock()
		p.active--
		p.last = time.Now()
		workers.Unlock()
	}()
	r2 := r.Clone(r.Context())
	r2.URL.Path, r2.URL.RawPath = to, ""
	if q != nil {
		r2.URL.RawQuery = q.Encode()
	}
	p.proxy.ServeHTTP(w, r2)
}

// workerGet asks a worker for a small JSON answer.
func workerGet(name, to string, q url.Values, out any) error {
	p, err := getWorker(name)
	if err != nil {
		return err
	}
	defer func() { workers.Lock(); p.active--; workers.Unlock() }()
	r, err := http.NewRequest("GET", "http://worker"+to+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	res, err := p.proxy.Transport.RoundTrip(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		var e struct{ Error string }
		json.NewDecoder(res.Body).Decode(&e)
		return errors.New(e.Error)
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// keepWorker holds the worker of a person while it packs or unpacks, also when
// nobody looks at the page any more.
func keepWorker(name string) {
	p, err := getWorker(name)
	if err != nil {
		return
	}
	defer func() { workers.Lock(); p.active--; p.last = time.Now(); workers.Unlock() }()
	for l := []arcJob{{}}; len(l) > 0; {
		time.Sleep(20 * time.Second)
		if workerGet(name, "/arc", nil, &l) != nil {
			return
		}
	}
}

func reapWorkers() {
	for range time.Tick(time.Minute) {
		workers.Lock()
		for n, p := range workers.m {
			if p.active == 0 && time.Since(p.last) > 20*time.Minute {
				p.stop()
				delete(workers.m, n)
			}
		}
		workers.Unlock()
	}
}
