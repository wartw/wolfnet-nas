package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// What nasd does for functions while they run: it starts again what hangs,
// stops what holds too much data, and tells them about new files.

const fnRetry = 5 * time.Minute

func fnLoop() {
	startFns("")
	for range time.Tick(10 * time.Second) {
		for _, f := range view().Fns {
			if f.On {
				go f.look()
			}
		}
	}
}

// look checks on one function. When a change or an earlier look still goes on,
// it is skipped.
func (f Fn) look() {
	l := f.live()
	if !l.mu.TryLock() {
		return
	}
	defer l.mu.Unlock()
	s := view()
	if x := s.fn(f.ID); x == nil || !x.On {
		return
	} else {
		f = *x
	}
	key := "fn-" + f.ID
	for _, h := range s.Shares {
		if f.uses(h.Name) && shareLocked(h) {
			return // unlocking it starts the function
		}
	}
	if full := f.full(s, l); full != "" {
		if unitActive(f.unit()) {
			haltFn(f)
		}
		l.set(full)
		alert(key, "full", "error", "函式「"+f.Name+"」已停止："+full)
		return
	}
	if !unitActive(f.unit()) {
		l.st.Lock()
		wait := l.why != "" && time.Since(l.tried) < fnRetry
		l.st.Unlock()
		if wait {
			return
		}
		if err := startFn(f); err != nil {
			alert(key, "start", "warn", "函式「"+f.Name+"」沒有執行，會繼續嘗試："+err.Error())
			return
		}
		event("info", "函式「"+f.Name+"」已重新啟動")
	} else if err := f.ask("ping", nil, nil, 4*time.Second); err != nil {
		// Everything in it runs on one thread, so a loop without an end also
		// stops this answer.
		l.st.Lock()
		if l.silent.IsZero() {
			l.silent = time.Now().Add(-4 * time.Second)
		}
		hangs := time.Since(l.silent) > time.Duration(f.Secs)*time.Second
		l.st.Unlock()
		if !hangs {
			return
		}
		run("systemctl", "kill", "-s", "KILL", f.unit())
		haltFn(f)
		msg := fmt.Sprintf("函式「%s」超過 %d 秒沒有回應，已重新啟動", f.Name, f.Secs)
		if err := startFn(f); err != nil {
			msg += "，但沒有成功：" + err.Error()
		}
		eventIn(catApp, "warn", msg)
		return
	} else {
		l.st.Lock()
		l.silent, l.why = time.Time{}, ""
		l.st.Unlock()
	}
	alert(key, "", "", "")
	if len(f.watched()) > 0 && l.busy.TryLock() {
		go func() {
			defer l.busy.Unlock()
			f.scan(s)
		}()
	}
}

// full tells when a function has filled up what it may.
func (f Fn) full(s State, l *fnLive) string {
	l.st.Lock()
	size, at := l.size, l.sized
	l.st.Unlock()
	if time.Since(at) > time.Minute {
		size = treeSize(f.dir(s) + "/data")
		l.st.Lock()
		l.size, l.sized = size, time.Now()
		l.st.Unlock()
	}
	if size <= int64(f.Disk)<<30 {
		return ""
	}
	return fmt.Sprintf("資料用了 %s，超過上限 %d GB。請在設定提高上限", gb(size), f.Disk)
}

func treeSize(dir string) (n int64) {
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if i, err := d.Info(); err == nil {
				n += i.Size()
			}
		}
		return nil
	})
	return n
}

// ---- new files ----

const (
	watchMax   = 50000
	watchBatch = 10
	watchTries = 3
)

func (f Fn) watched() (l []FnDir) {
	for _, d := range f.Dirs {
		if d.Watch {
			l = append(l, d)
		}
	}
	return l
}

func fnSeenFile(id string) string { return filepath.Join(stateDir, "fnseen-"+id+".json") }

// fnSeen is what a function was told about, by binding and folder: name ->
// size and time. "" as a folder's entry says that the folder was looked at.
type fnSeen map[string]map[string]string

func (d FnDir) key() string { return d.Bind + ":" + d.Share + "/" + d.Path }

type newFile struct {
	d    FnDir
	name string
	mark string
	size int64
	at   time.Time
}

// newFiles compares a folder with what is known. A file counts once its size
// and time stayed the same between two looks, so nothing is told while it is
// still being copied. The first look only takes note.
func newFiles(d FnDir, r *os.Root, id string, known, before, now map[string]string) (l []newFile, err error) {
	err = walkFiles(r.FS(), ".", false, watchMax, func(k string, e fs.DirEntry) {
		i, err := e.Info()
		if err != nil {
			return
		}
		m := strconv.FormatInt(i.Size(), 10) + " " + strconv.FormatInt(i.ModTime().UnixNano(), 10)
		now[k] = m
		if known == nil || known[k] == m || before[k] != m {
			return
		}
		if f, err := r.Open(k); err == nil {
			b := make([]byte, 128)
			n, err := unix.Fgetxattr(int(f.Fd()), fnWroteAttr, b)
			f.Close()
			if err == nil && string(b[:n]) == wroteMark(id, i) {
				known[k] = m // the function wrote it itself
				return
			}
		}
		l = append(l, newFile{d, k, m, i.Size(), i.ModTime()})
	})
	return l, err
}

// lastLook remembers the look before, for files that still change.
var lastLook = map[string]map[string]string{}
var lastLookMu = make(chan struct{}, 1)

func (f Fn) scan(s State) {
	seen := fnSeen{}
	if b, err := os.ReadFile(fnSeenFile(f.ID)); err == nil {
		json.Unmarshal(b, &seen)
	}
	was, _ := json.Marshal(seen)
	save := func() {
		if b, _ := json.Marshal(seen); string(b) != string(was) {
			was = b
			writeFile(fnSeenFile(f.ID), string(b), 0o600)
		}
	}
	keep := map[string]bool{}
	for _, d := range f.watched() {
		k := d.key()
		keep[k] = true
		h := s.share(d.Share)
		if h == nil {
			continue
		}
		r, err := os.OpenRoot(path.Join(h.path(), d.Path))
		if err != nil {
			continue // it may come back
		}
		lastLookMu <- struct{}{}
		before := lastLook[f.ID+k]
		<-lastLookMu
		now := map[string]string{}
		l, err := newFiles(d, r, f.ID, seen[k], before, now)
		r.Close()
		if err != nil {
			alert("fnwatch-"+f.ID+k, err.Error(), "warn", fmt.Sprintf("函式「%s」沒有檢查資料夾「%s」的新檔案，裡面的檔案不能超過 %d 個", f.Name, path.Join(d.Share, d.Path), watchMax))
			continue
		}
		lastLookMu <- struct{}{}
		lastLook[f.ID+k] = now
		<-lastLookMu
		if seen[k] == nil {
			seen[k] = now
			save()
			continue
		}
		for n := range seen[k] {
			if _, ok := now[n]; !ok {
				delete(seen[k], n)
			}
		}
		slices.SortFunc(l, func(a, b newFile) int { return a.at.Compare(b.at) })
		for c := range slices.Chunk(l, watchBatch) {
			if err := f.tell(c); err != nil {
				event("warn", fmt.Sprintf("函式「%s」沒有處理 %d 個新檔案：%v", f.Name, len(c), err))
			}
			for _, x := range c { // also when it failed, or it would hold up all others
				seen[k][x.name] = x.mark
			}
			save()
		}
	}
	for k := range seen {
		if !keep[k] {
			delete(seen, k)
		}
	}
	save()
}

// tell calls queue() of the function with the same message that Cloudflare
// sends for a new object in an R2 bucket.
func (f Fn) tell(l []newFile) (err error) {
	for n := range watchTries {
		if n > 0 {
			time.Sleep(time.Duration(5*n*n) * time.Second)
		}
		ms := []map[string]any{}
		for _, x := range l {
			ms = append(ms, map[string]any{"id": randHex(16), "timestamp": time.Now().UnixMilli(), "attempts": n + 1, "body": map[string]any{
				"account": "nas", "action": "PutObject", "bucket": x.d.Bind, "eventTime": x.at.UTC().Format("2006-01-02T15:04:05.000Z"),
				"object": map[string]any{"key": x.name, "size": x.size, "eTag": strings.ReplaceAll(x.mark, " ", "-")}}})
		}
		var a struct {
			Outcome    string
			RetryBatch struct{ Retry bool }
			Retry      []any `json:"retryMessages"`
		}
		if err = f.ask("queue", map[string]any{"queue": "files", "messages": ms}, &a, 15*time.Minute); err != nil {
			continue
		}
		if a.Outcome == "ok" && !a.RetryBatch.Retry && len(a.Retry) == 0 {
			return nil
		}
		err = errors.New("queue() 沒有成功，請看函式的記錄")
	}
	return err
}

// ---- for the web page ----

type FnState struct {
	Fn
	State string `json:"state"` // off, up, wait
	Why   string `json:"why"`
	Mem   int64  `json:"memNow"`
	Size  int64  `json:"size"`
	Next  int64  `json:"next"`
	Code  string `json:"code,omitempty"`
}

func (f Fn) shown() FnState {
	x := FnState{Fn: f, State: "off"}
	x.Secret, x.Access = "", ""
	x.Vars = slices.Clone(f.Vars)
	for i, v := range x.Vars {
		if v.Secret {
			x.Vars[i].Value = ""
		}
	}
	l := f.live()
	l.st.Lock()
	x.Why, x.Size = l.why, l.size
	hangs := !l.silent.IsZero()
	l.st.Unlock()
	if !f.On {
		x.Why = ""
		return x
	}
	if x.State = "wait"; unitActive(f.unit()) {
		x.State = "up"
		if hangs {
			x.State, x.Why = "wait", "暫時沒有回應"
		}
		out, _ := run("systemctl", "show", "-P", "MemoryCurrent", f.unit())
		x.Mem, _ = strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	}
	return x
}

func fnRoutes(get, post func(string, bool, handler), del func(string, handler)) {
	one := func(fn func(c *call, f Fn) (any, error)) handler {
		return func(c *call) (any, error) {
			s := view()
			f := s.fn(c.PathValue("id"))
			if f == nil {
				return nil, errors.New("找不到這個函式")
			}
			return fn(c, *f)
		}
	}
	up := func(f Fn) error {
		if !f.On || !unitActive(f.unit()) {
			return errors.New("函式沒有在執行，請先啟動")
		}
		return nil
	}
	get("fns", true, func(*call) (any, error) {
		l := []FnState{}
		s := view()
		for _, f := range s.Fns {
			l = append(l, f.shown())
		}
		port := fnPorts
		for slices.ContainsFunc(s.Fns, func(f Fn) bool { return f.Port == port }) || freePort(fmt.Sprint("tcp:", port)) != nil {
			port++
		}
		out := map[string]any{"list": l, "port": port, "date": fnDate, "s3": s.S3.Enabled, "s3share": s.S3.Share, "buckets": []Bucket{}, "ready": exists(fnBin)}
		if s.S3.Enabled {
			if b, err := listBuckets(); err == nil {
				out["buckets"] = b
			}
		}
		return out, nil
	})
	get("fns/{id}", true, one(func(_ *call, f Fn) (any, error) {
		x := f.shown()
		if x.State == "up" && len(f.Crons) > 0 {
			if t, err := f.next(); err == nil {
				x.Next = t.Unix()
			}
		}
		var err error
		x.Code, err = f.code(view())
		return x, err
	}))
	post("fns", true, func(c *call) (any, error) {
		var q FnReq
		if json.NewDecoder(http.MaxBytesReader(c.w, c.Body, 3*fnMaxCode)).Decode(&q) != nil {
			return nil, errors.New("送出的資料格式不正確，或程式太大")
		}
		audit(c, "儲存函式「"+q.Name+"」")
		id, err := saveFn(q, c.u.Name)
		return map[string]string{"id": id}, err
	})
	post("fns/{id}/power", true, one(func(c *call, f Fn) (any, error) {
		var q struct{ On bool }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, map[bool]string{true: "啟動", false: "停止"}[q.On]+"函式「"+f.Name+"」")
		return done(powerFn(f.ID, q.On))
	}))
	post("fns/{id}/key", true, one(func(c *call, f Fn) (any, error) {
		audit(c, "更換函式「"+f.Name+"」的金鑰")
		return done(newFnKey(f.ID))
	}))
	del("fns/{id}", one(func(c *call, f Fn) (any, error) {
		audit(c, "刪除函式「"+f.Name+"」")
		return done(deleteFn(f.ID))
	}))
	get("fns/{id}/log", true, one(func(_ *call, f Fn) (any, error) {
		out, err := run("journalctl", "-u", f.unit(), "-u", f.store(), "-n", "400", "--no-pager", "-o", "short-iso", "--no-hostname")
		if strings.HasPrefix(out, "-- No entries") {
			out = ""
		}
		return map[string]string{"text": cleanFnLog(out)}, err
	}))
	post("fns/{id}/test", true, one(func(c *call, f Fn) (any, error) {
		var q struct{ Method, Path, Body, Type string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if err := up(f); err != nil {
			return nil, err
		}
		return f.try(q.Method, q.Path, q.Type, q.Body)
	}))
	post("fns/{id}/run", true, one(func(c *call, f Fn) (any, error) {
		var q struct{ Cron string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if err := up(f); err != nil {
			return nil, err
		}
		var a struct{ Outcome string }
		if err := f.ask("cron", q, &a, 5*time.Minute); err != nil {
			return nil, err
		}
		if a.Outcome != "ok" {
			return nil, errors.New("scheduled() 沒有成功，請看記錄")
		}
		return nil, nil
	}))
	for _, k := range []string{"d1", "kv"} {
		post("fns/{id}/"+k, true, one(func(c *call, f Fn) (any, error) {
			var q map[string]any
			if json.NewDecoder(http.MaxBytesReader(c.w, c.Body, 64<<20)).Decode(&q) != nil {
				return nil, errors.New("送出的資料格式不正確，或太大")
			}
			if err := up(f); err != nil {
				return nil, err
			}
			var a map[string]any
			err := f.ask(k, q, &a, 2*time.Minute)
			return a, err
		}))
	}
	get("fns/{id}/copies", true, one(func(_ *call, f Fn) (any, error) { return fnCopies(f), nil }))
	post("fns/{id}/restore", true, one(func(c *call, f Fn) (any, error) {
		var q FnCopy
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "還原函式「"+f.Name+"」到 "+q.From)
		return restoreFn(f.ID, q.From, q.Snap)
	}))
}

// try sends one request, as the test page wants it.
func (f Fn) try(method, p, kind, body string) (any, error) {
	if !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"}, method) {
		return nil, errors.New("不支援的方法")
	}
	r, err := http.NewRequest(method, "http://nas/"+strings.TrimPrefix(p, "/"), strings.NewReader(body))
	if err != nil {
		return nil, errors.New("路徑不正確")
	}
	host, _ := os.Hostname()
	r.Host = fmt.Sprint(host, ":", f.Port)
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("Cf-Connecting-Ip", "127.0.0.1")
	r.Header.Set(fnCfHeader, fnCf)
	r.Header.Set("User-Agent", "NAS test")
	if body != "" {
		r.Header.Set("Content-Type", firstOf(kind, "text/plain"))
	}
	from := time.Now()
	a, err := fnClient(f, "http.sock", 100*time.Second).Do(r)
	if err != nil {
		return nil, errors.New("函式沒有回應：" + bareErr(err).Error())
	}
	defer a.Body.Close()
	b, err := io.ReadAll(io.LimitReader(a.Body, 256<<10))
	if err != nil {
		return nil, errors.New("回應中斷：" + err.Error())
	}
	hs := []string{}
	for k, v := range a.Header {
		hs = append(hs, k+": "+strings.Join(v, ", "))
	}
	slices.Sort(hs)
	return map[string]any{"status": a.StatusCode, "headers": hs, "body": strings.ToValidUTF8(string(b), "\uFFFD"), "ms": time.Since(from).Milliseconds()}, nil
}
