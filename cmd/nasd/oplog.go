package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// The operation log of a folder with file locks: who read, wrote, renamed or
// deleted what, and what was refused. It lives on the volume itself, in files
// that the kernel only lets anybody append to.

type OpEntry struct {
	T    time.Time `json:"t"`
	User string    `json:"user"`
	IP   string    `json:"ip"`
	Via  string    `json:"via"` // SMB, 網頁, WebDAV, 分享連結, 系統
	Op   string    `json:"op"`  // read, write, delete, rename, mkdir, lock, unlock
	Path string    `json:"path"`
	To   string    `json:"to,omitempty"`
	OK   bool      `json:"ok"`
}

var opLogs = struct {
	sync.Mutex
	seen map[string]time.Time
}{seen: map[string]time.Time{}}

func opLogDir(h Share) string { return "/" + h.Volume + "/" + metaDir + "/log" }

func opLog(h Share, e OpEntry) {
	if !h.Lock.On || !isMounted("/"+h.Volume) {
		return
	}
	e.T = time.Now()
	opLogs.Lock()
	defer opLogs.Unlock()
	// Playing a video or browsing a folder opens the same file many times.
	if e.Op == "read" || e.Op == "write" {
		k := strings.Join([]string{e.User, e.IP, e.Via, e.Op, h.Name, e.Path}, "\x00")
		if t, ok := opLogs.seen[k]; ok && e.OK && time.Since(t) < time.Minute {
			return
		}
		if len(opLogs.seen) > 20000 {
			clear(opLogs.seen)
		}
		if e.OK {
			opLogs.seen[k] = time.Now()
		}
	}
	os.MkdirAll(opLogDir(h), 0o700)
	p := filepath.Join(opLogDir(h), h.Name+"-"+e.T.Format("2006-01")+".jsonl")
	_, miss := os.Lstat(p)
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		alert("oplog:"+h.Name, err.Error(), "error", "「"+h.Name+"」的操作記錄寫不進去："+err.Error())
		return
	}
	defer f.Close()
	if miss != nil {
		if n, err := flags(f); err == nil {
			unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, n|flAppend)
		}
	}
	b, _ := json.Marshal(e)
	f.Write(append(b, '\n'))
}

// readOps returns the newest entries that contain the text q.
func readOps(h Share, q string, limit int) []OpEntry {
	fs, _ := filepath.Glob(globEscape(filepath.Join(opLogDir(h), h.Name)) + "-[0-9][0-9][0-9][0-9]-[0-9][0-9].jsonl")
	slices.Sort(fs)
	out := []OpEntry{}
	q = strings.ToLower(q)
	for i := len(fs) - 1; i >= 0 && len(out) < limit; i-- {
		f, err := os.Open(fs[i])
		if err != nil {
			continue
		}
		var l []OpEntry
		sc := bufio.NewScanner(f)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			if q != "" && !strings.Contains(strings.ToLower(sc.Text()), q) {
				continue
			}
			var e OpEntry
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				l = append(l, e)
			}
			if len(l) > 2*limit {
				l = slices.Clone(l[limit:])
			}
		}
		f.Close()
		for j := len(l) - 1; j >= 0 && len(out) < limit; j-- {
			out = append(out, l[j])
		}
	}
	return out
}

func shareOf(s State, p string) (*Share, string) {
	n, rel, _ := strings.Cut(strings.TrimPrefix(path.Clean("/"+p), "/"), "/")
	return s.share(n), rel
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(c int) {
	if w.code == 0 {
		w.code = c
	}
	w.ResponseWriter.WriteHeader(c)
}
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// loggedAsUser forwards to the worker and records what happened in folders
// with file locks.
func loggedAsUser(w http.ResponseWriter, r *http.Request, user, via, to string, q url.Values) {
	s := view()
	var es []OpEntry
	add := func(op, p, dst string) { es = append(es, OpEntry{Op: op, Path: p, To: dst}) }
	query := q
	if query == nil {
		query = r.URL.Query()
	}
	switch {
	case to == "/get" || to == "/zip":
		for _, p := range query["path"] {
			add("read", p, "")
		}
	case to == "/put":
		add("write", query.Get("path"), "")
	case to == "/part":
		if n, _ := strconv.Atoi(query.Get("at")); r.Method == "PUT" && n == 0 { // the first piece stands for all
			add("write", query.Get("path"), "")
		}
	case to == "/arc" && r.Method == "POST":
		b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			fail(w, 400, err)
			return
		}
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
		var o arcReq
		json.Unmarshal(b, &o)
		for _, p := range o.Paths {
			add("read", p, "")
		}
		if o.Dest != "" {
			add("write", o.Dest, "")
		}
	case to == "/op":
		b, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			fail(w, 400, err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		r.ContentLength = int64(len(b))
		var o struct {
			Op, Dest, Name string
			Paths          []string
		}
		json.Unmarshal(b, &o)
		if o.Op == "mkdir" {
			add("mkdir", path.Join(o.Dest, o.Name), "")
		}
		for _, p := range o.Paths {
			dst := path.Join(o.Dest, path.Base(p))
			switch o.Op {
			case "copy":
				add("read", p, "")
				add("write", dst, "")
			case "move":
				add("rename", p, dst)
			case "rename":
				add("rename", p, path.Join(path.Dir(p), o.Name))
			case "mkdirs":
				add("mkdir", p, "")
			default:
				add(o.Op, p, "")
			}
		}
	case strings.HasPrefix(to, "/dav/"):
		p := strings.TrimPrefix(to, "/dav")
		dst := ""
		if u, err := url.Parse(r.Header.Get("Destination")); err == nil {
			dst = strings.TrimPrefix(u.Path, "/dav")
		}
		switch r.Method {
		case "GET":
			add("read", p, "")
		case "PUT":
			add("write", p, "")
		case "DELETE":
			add("delete", p, "")
		case "MKCOL":
			add("mkdir", p, "")
		case "MOVE":
			add("rename", p, dst)
		case "COPY":
			add("read", p, "")
			add("write", dst, "")
		}
	}
	sw := &statusWriter{ResponseWriter: w}
	asUser(sw, r, user, to, q)
	for _, e := range es {
		h, rel := shareOf(s, e.Path)
		if h == nil || !h.Lock.On {
			if h, _ = shareOf(s, e.To); h == nil || e.To == "" || !h.Lock.On {
				continue
			}
			rel = e.Path // moved in from another folder
		}
		if sw.code == 404 {
			continue
		}
		e.Path, e.User, e.Via, e.IP, e.OK = rel, user, via, clientIP(r), sw.code < 400
		opLog(*h, e)
	}
}

// smbOp records an entry that Samba wrote to the journal.
func smbOp(h Share, e auditEv) {
	if o, ok := smbEntry(h, e); ok {
		opLog(h, o)
	}
}

func smbEntry(h Share, e auditEv) (OpEntry, bool) {
	o := OpEntry{User: e.User, IP: e.IP, Via: "SMB", OK: e.OK}
	rel := func(p string) string {
		p = strings.TrimPrefix(strings.TrimPrefix(p, h.path()+"/"), "./")
		return p
	}
	p := e.A
	switch e.Op {
	case "create_file":
		// A is the access that the program asked for. Asking only for the
		// attributes, as every folder listing does, is not reading.
		mask, _ := strconv.ParseUint(strings.TrimPrefix(e.A, "0x"), 16, 64)
		p = e.B
		if _, err := os.Lstat(p); err != nil && !e.OK && !e.New {
			return o, false // looking for a file that is not there
		}
		switch {
		case mask&(0x2|0x4|0x40000000|0x10000000) != 0:
			o.Op = "write"
		case mask&(0x1|0x80000000|0x2000000) != 0:
			o.Op = "read"
		case mask&0x10000 != 0 && !e.OK:
			o.Op = "delete"
		default:
			return o, false
		}
		if i, err := os.Lstat(filepath.Join(h.path(), rel(p))); err == nil && i.IsDir() {
			return o, false
		}
	case "unlinkat":
		o.Op = "delete"
	case "renameat":
		o.Op, o.To = "rename", rel(e.B)
	case "mkdirat":
		o.Op = "mkdir"
	default:
		return o, false
	}
	o.Path = rel(p)
	if o.Path == "" || o.Path == "." || o.Path == h.path() || strings.Contains(path.Base(o.Path), ":") {
		return o, false
	}
	return o, true
}
