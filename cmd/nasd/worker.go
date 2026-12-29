package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/webdav"
	"golang.org/x/sys/unix"
)

/*
The file worker

nasd runs as root, but it never touches user files for a request itself. For
each signed-in person it starts "nasd worker" under that person's own Linux
account and forwards file requests to it. The kernel therefore checks every
access, and os.Root keeps every path inside its share, including paths through
symbolic links. A mistake in this file cannot expose more than the person could
already open.
*/

type wshare struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	RW      bool   `json:"rw"`
	Recycle bool   `json:"recycle"`
	Snaps   string `json:"snaps"` // folder with the snapshots, if this person may use them
	root    *os.Root
}

type worker struct {
	order  []string
	shares map[string]*wshare
}

const (
	recycleDir = "#recycle"
	uploadTmp  = ".~upload-"
)

func workerMain() error {
	syscall.Umask(0o007)
	var list []*wshare
	if err := json.NewDecoder(os.Stdin).Decode(&list); err != nil {
		return err
	}
	if os.Getuid() == 0 {
		return errors.New("worker must not run as root")
	}
	w := &worker{shares: map[string]*wshare{}}
	for _, s := range list {
		r, err := os.OpenRoot(s.Path)
		if err != nil {
			fmt.Fprintln(os.Stderr, "worker:", err)
			continue
		}
		s.root = r
		w.shares[s.Name] = s
		w.order = append(w.order, s.Name)
	}
	l, err := net.FileListener(os.NewFile(3, "listener"))
	if err != nil {
		return err
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /list", w.list)
	m.HandleFunc("GET /get", w.get)
	m.HandleFunc("GET /zip", w.zip)
	m.HandleFunc("GET /search", w.search)
	m.HandleFunc("GET /stat", w.stat)
	m.HandleFunc("GET /versions", w.versions)
	m.HandleFunc("PUT /put", w.put)
	m.HandleFunc("POST /have", w.have)
	m.HandleFunc("GET /part", w.partInfo)
	m.HandleFunc("PUT /part", w.partPut)
	m.HandleFunc("DELETE /part", w.partDrop)
	m.HandleFunc("GET /arc", w.arcs)
	m.HandleFunc("GET /watch", w.watch)
	m.HandleFunc("POST /arc", w.arc)
	m.HandleFunc("POST /op", w.op)
	m.Handle("/dav/", &webdav.Handler{Prefix: "/dav", FileSystem: davFS{w}, LockSystem: webdav.NewMemLS()})
	return http.Serve(l, m)
}

// resolve splits "/share/a/b" into the share and a path relative to it.
func (w *worker) resolve(p string, write bool) (*wshare, string, error) {
	if strings.ContainsRune(p, 0) {
		return nil, "", errors.New("路徑不正確")
	}
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	n, rel, _ := strings.Cut(p, "/")
	s := w.shares[n]
	if s == nil {
		return nil, "", fs.ErrNotExist
	}
	if write && !s.RW {
		return nil, "", fs.ErrPermission
	}
	if rel == "" {
		rel = "."
	}
	if slices.Contains(strings.Split(rel, "/"), ".zfs") {
		return nil, "", fs.ErrNotExist // versions.go is the way in
	}
	return s, rel, nil
}

func hidden(n string) bool { return n == ".zfs" || n == fnDir || strings.HasPrefix(n, uploadTmp) }

func wfail(w http.ResponseWriter, err error) {
	code, msg := 500, err.Error()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		code, msg = 404, "找不到檔案或資料夾"
	case errors.Is(err, fs.ErrPermission):
		code, msg = 403, "沒有權限，或檔案已上鎖"
	case errors.Is(err, fs.ErrExist):
		code, msg = 409, "已有同名的檔案或資料夾"
	case errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.EISDIR):
		code, msg = 400, "已有同名的檔案或資料夾，但種類不同，不能取代"
	case errors.Is(err, syscall.ENAMETOOLONG):
		code, msg = 400, "檔名太長，NAS 存不下（中文大約 85 個字）"
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		code, msg = 507, "儲存空間不足，或已達容量上限"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func wjson(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

type entry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Dir  bool   `json:"dir"`
	Size int64  `json:"size"`
	Time int64  `json:"time"`
	RW   bool   `json:"rw"`
	Lock bool   `json:"lock"`
}

// immutable asks the kernel for the flag that file locks use.
func immutable(dir *os.File, name string) bool {
	var x unix.Statx_t
	err := unix.Statx(int(dir.Fd()), name, unix.AT_SYMLINK_NOFOLLOW|unix.AT_STATX_DONT_SYNC, 0, &x)
	return err == nil && x.Attributes&unix.STATX_ATTR_IMMUTABLE != 0
}

func (w *worker) list(rw http.ResponseWriter, r *http.Request) {
	p := path.Clean("/" + r.FormValue("path"))
	out := []entry{}
	if p == "/" {
		for _, n := range w.order {
			s := w.shares[n]
			out = append(out, entry{Name: n, Path: "/" + n, Dir: true, RW: s.RW})
		}
		wjson(rw, map[string]any{"path": p, "rw": false, "entries": out})
		return
	}
	s, rel, err := w.resolve(p, false)
	if err != nil {
		wfail(rw, err)
		return
	}
	f, err := s.root.Open(rel)
	if err != nil {
		wfail(rw, err)
		return
	}
	defer f.Close()
	es, err := f.ReadDir(-1)
	if err != nil {
		wfail(rw, err)
		return
	}
	for _, e := range es {
		if hidden(e.Name()) {
			oldPart(s, rel, e)
			continue
		}
		i, err := s.root.Stat(path.Join(rel, e.Name()))
		if err != nil {
			continue // broken link, or a link that leaves the share
		}
		out = append(out, entry{e.Name(), path.Join(p, e.Name()), i.IsDir(), i.Size(), i.ModTime().Unix(), s.RW, immutable(f, e.Name())})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	wjson(rw, map[string]any{"path": p, "rw": s.RW, "versions": s.Snaps != "", "entries": out})
}

func (w *worker) stat(rw http.ResponseWriter, r *http.Request) {
	s, rel, err := w.resolve(r.FormValue("path"), false)
	if err != nil {
		wfail(rw, err)
		return
	}
	i, err := s.root.Stat(rel)
	if err != nil {
		wfail(rw, err)
		return
	}
	n := i.Name()
	if rel == "." {
		n = s.Name
	}
	wjson(rw, entry{Name: n, Dir: i.IsDir(), Size: i.Size(), Time: i.ModTime().Unix()})
}

// inlineType lists what a browser may show directly. Everything else is
// downloaded, so an uploaded web page never runs with the NAS's own origin.
func inlineType(name string) (string, bool) {
	t := mime.TypeByExtension(strings.ToLower(path.Ext(name)))
	switch strings.ToLower(path.Ext(name)) {
	case ".txt", ".md", ".log", ".json", ".yml", ".yaml", ".csv", ".ini", ".conf", ".sh", ".py", ".go", ".js", ".css", ".srt":
		return "text/plain; charset=utf-8", true
	case ".mkv":
		return "video/x-matroska", true
	case ".flac":
		return "audio/flac", true
	case ".m4a":
		return "audio/mp4", true
	case ".mp4", ".m4v":
		return "video/mp4", true
	case ".mov":
		return "video/quicktime", true
	case ".webm":
		return "video/webm", true
	case ".mp3":
		return "audio/mpeg", true
	case ".ogg":
		return "audio/ogg", true
	case ".wav":
		return "audio/wav", true
	}
	if t == "application/pdf" || strings.HasPrefix(t, "image/") && !strings.Contains(t, "svg") {
		return t, true
	}
	return "application/octet-stream", false
}

func disposition(kind, name string) string {
	return kind + "; filename*=UTF-8''" + strings.ReplaceAll(url.QueryEscape(name), "+", "%20")
}

func (w *worker) get(rw http.ResponseWriter, r *http.Request) {
	s, rel, err := w.resolve(r.FormValue("path"), false)
	if err != nil {
		wfail(rw, err)
		return
	}
	root := s.root
	if n := r.FormValue("snap"); n != "" {
		if root, err = s.snap(n); err != nil {
			wfail(rw, err)
			return
		}
		defer root.Close()
	}
	f, err := root.Open(rel)
	if err != nil {
		wfail(rw, err)
		return
	}
	defer f.Close()
	i, err := f.Stat()
	if err != nil || !i.Mode().IsRegular() {
		wfail(rw, fs.ErrNotExist)
		return
	}
	t, show := inlineType(i.Name())
	h := rw.Header()
	h.Set("Content-Type", t)
	h.Set("X-Content-Type-Options", "nosniff")
	if t != "application/pdf" {
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; media-src 'self'")
	}
	if show && r.FormValue("dl") == "" {
		h.Set("Content-Disposition", disposition("inline", i.Name()))
	} else {
		h.Set("Content-Disposition", disposition("attachment", i.Name()))
	}
	http.ServeContent(rw, r, i.Name(), i.ModTime(), f)
}

func (w *worker) zip(rw http.ResponseWriter, r *http.Request) {
	ps := r.URL.Query()["path"]
	if len(ps) == 0 {
		wfail(rw, fs.ErrNotExist)
		return
	}
	type src struct {
		s   *wshare
		rel string
	}
	var list []src
	for _, p := range ps {
		s, rel, err := w.resolve(p, false)
		if err == nil {
			_, err = s.root.Stat(rel)
		}
		if err != nil {
			wfail(rw, err)
			return
		}
		list = append(list, src{s, rel})
	}
	name := "download"
	if len(ps) == 1 {
		name = path.Base(path.Clean("/" + ps[0]))
	}
	rw.Header().Set("Content-Type", "application/zip")
	rw.Header().Set("Content-Disposition", disposition("attachment", name+".zip"))
	z := zip.NewWriter(rw)
	for _, x := range list {
		base := path.Dir(x.rel)
		err := walk(r.Context(), x.s.root, x.rel, func(p string, i fs.FileInfo) error {
			out := strings.TrimPrefix(strings.TrimPrefix(p, base), "/")
			if x.rel == "." {
				out = path.Join(x.s.Name, p)
			}
			h, err := zip.FileInfoHeader(i)
			if err != nil {
				return err
			}
			h.Name, h.Method = out, zip.Store
			if i.IsDir() {
				h.Name += "/"
				_, err = z.CreateHeader(h)
				return err
			}
			f, err := x.s.root.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			o, err := z.CreateHeader(h)
			if err == nil {
				_, err = io.Copy(o, f)
			}
			return err
		})
		if err != nil {
			// The headers are gone already; cutting the connection is the
			// only way to tell the browser the file is incomplete.
			panic(http.ErrAbortHandler)
		}
	}
	z.Close()
}

// walk visits regular files and folders. Symbolic links are skipped.
func walk(ctx context.Context, r *os.Root, p string, fn func(string, fs.FileInfo) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	i, err := r.Lstat(p)
	if err != nil {
		return err
	}
	if !i.IsDir() && !i.Mode().IsRegular() {
		return nil
	}
	if err := fn(p, i); err != nil {
		if err == fs.SkipDir {
			return nil
		}
		return err
	}
	if !i.IsDir() {
		return nil
	}
	f, err := r.Open(p)
	if err != nil {
		return err
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, n := range names {
		if hidden(n) {
			continue
		}
		if err := walk(ctx, r, path.Join(p, n), fn); err != nil {
			return err
		}
	}
	return nil
}

func (w *worker) search(rw http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.FormValue("q")))
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out := []entry{}
	starts := []string{r.FormValue("path")}
	if path.Clean("/"+starts[0]) == "/" {
		starts = w.order
	}
	full := errors.New("full")
	for _, st := range starts {
		s, rel, err := w.resolve(st, false)
		if err != nil || q == "" {
			continue
		}
		walk(ctx, s.root, rel, func(p string, i fs.FileInfo) error {
			if i.Name() == recycleDir {
				return fs.SkipDir
			}
			if p != rel && strings.Contains(strings.ToLower(i.Name()), q) {
				out = append(out, entry{i.Name(), path.Join("/", s.Name, p), i.IsDir(), i.Size(), i.ModTime().Unix(), s.RW, false})
				if len(out) >= 300 {
					return full
				}
			}
			return nil
		})
	}
	wjson(rw, map[string]any{"entries": out, "partial": len(out) >= 300 || ctx.Err() != nil})
}

func (w *worker) put(rw http.ResponseWriter, r *http.Request) {
	// Not FormValue: that would swallow the upload when a client labels it
	// as a form.
	q := r.URL.Query()
	defer drain(r)
	s, rel, err := w.resolve(q.Get("path"), true)
	if err == nil && (rel == "." || hidden(path.Base(rel))) {
		err = fs.ErrPermission
	}
	if err != nil {
		wfail(rw, err)
		return
	}
	if q.Get("mkdir") != "" {
		if err := mkdirs(s.root, path.Dir(rel)); err != nil {
			wfail(rw, err)
			return
		}
	}
	if q.Get("overwrite") == "" {
		if _, err := s.root.Lstat(rel); err == nil {
			wfail(rw, fs.ErrExist)
			return
		}
	}
	// Write to a temporary name, so a broken upload never replaces a file.
	tmp := path.Join(path.Dir(rel), uploadTmp+randID(8))
	f, err := s.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o660)
	if err != nil {
		wfail(rw, err)
		return
	}
	n, err := io.Copy(f, r.Body)
	if err == nil && r.ContentLength >= 0 && n != r.ContentLength {
		err = io.ErrUnexpectedEOF
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if ms, e := strconv.ParseInt(q.Get("mtime"), 10, 64); e == nil && err == nil {
		s.root.Chtimes(tmp, time.Now(), time.UnixMilli(ms))
	}
	if err == nil {
		err = s.root.Rename(tmp, rel)
	}
	if err != nil {
		s.root.Remove(tmp)
		wfail(rw, err)
		return
	}
	wjson(rw, map[string]any{"ok": true, "size": n})
}

type opReq struct {
	Op    string   `json:"op"`
	Paths []string `json:"paths"`
	Dest  string   `json:"dest"`
	Name  string   `json:"name"`
	Snap  string   `json:"snap"`
}

func validName(n string) error {
	if n == "" || n == "." || n == ".." || strings.ContainsAny(n, "/\x00") || len(n) > 255 || hidden(n) {
		return errors.New("名稱不正確")
	}
	return nil
}

func (w *worker) op(rw http.ResponseWriter, r *http.Request) {
	var q opReq
	if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
		wfail(rw, err)
		return
	}
	err := func() error {
		if q.Op == "mkdir" {
			if err := validName(q.Name); err != nil {
				return err
			}
			s, rel, err := w.resolve(q.Dest, true)
			if err != nil {
				return err
			}
			return s.root.Mkdir(path.Join(rel, q.Name), 0o770)
		}
		if len(q.Paths) == 0 {
			return errors.New("沒有選擇檔案")
		}
		for _, p := range q.Paths {
			s, rel, err := w.resolve(p, q.Op != "copy")
			if err != nil {
				return err
			}
			if rel == "." {
				return errors.New("不能更改共享資料夾本身，請到「共享資料夾」設定")
			}
			switch q.Op {
			case "mkdirs":
				if hidden(path.Base(rel)) {
					return fs.ErrPermission
				}
				if err := mkdirs(s.root, rel); err != nil {
					return err
				}
			case "rename":
				if err := validName(q.Name); err != nil {
					return err
				}
				to := path.Join(path.Dir(rel), q.Name)
				if _, err := s.root.Lstat(to); err == nil && !strings.EqualFold(to, rel) {
					return fs.ErrExist
				}
				if err := s.root.Rename(rel, to); err != nil {
					return err
				}
			case "restore", "restore-copy":
				if err := w.restore(r, s, rel, q.Snap, q.Op == "restore-copy"); err != nil {
					return err
				}
			case "delete":
				if err := w.remove(s, rel); err != nil {
					return err
				}
			case "move", "copy":
				d, drel, err := w.resolve(q.Dest, true)
				if err != nil {
					return err
				}
				if i, err := d.root.Stat(drel); err != nil {
					return err
				} else if !i.IsDir() {
					return errors.New("目的地不是資料夾")
				}
				if d == s && (drel == rel || strings.HasPrefix(drel+"/", rel+"/")) {
					return errors.New("不能放進自己裡面")
				}
				to := freeName(d.root, path.Join(drel, path.Base(rel)))
				if q.Op == "move" {
					if d == s {
						if drel == path.Dir(rel) {
							continue
						}
						if err := s.root.Rename(rel, to); err != nil {
							return err
						}
						continue
					}
				}
				if err := copyTree(r.Context(), s.root, rel, d.root, to); err != nil {
					d.root.RemoveAll(to)
					return err
				}
				if q.Op == "move" {
					if err := s.root.RemoveAll(rel); err != nil {
						return err
					}
				}
			default:
				return errors.New("不支援的操作")
			}
		}
		return nil
	}()
	if err != nil {
		wfail(rw, err)
		return
	}
	wjson(rw, map[string]bool{"ok": true})
}

func freeName(r *os.Root, p string) string {
	ext := path.Ext(p)
	base := strings.TrimSuffix(p, ext)
	for i := 1; ; i++ {
		if _, err := r.Lstat(p); err != nil {
			return p
		}
		p = fmt.Sprintf("%s (%d)%s", base, i, ext)
	}
}

func (w *worker) remove(s *wshare, rel string) error {
	if !s.Recycle || rel == recycleDir || strings.HasPrefix(rel, recycleDir+"/") {
		if _, err := s.root.Lstat(rel); err != nil {
			return err
		}
		return s.root.RemoveAll(rel)
	}
	to := path.Join(recycleDir, rel)
	if err := s.root.MkdirAll(path.Dir(to), 0o770); err != nil {
		return err
	}
	return s.root.Rename(rel, freeName(s.root, to))
}

func copyTree(ctx context.Context, a *os.Root, from string, b *os.Root, to string) error {
	return walk(ctx, a, from, func(p string, i fs.FileInfo) error {
		dst := path.Join(to, strings.TrimPrefix(p, from))
		if i.IsDir() {
			return b.Mkdir(dst, 0o770)
		}
		in, err := a.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := b.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o660)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		if e := out.Close(); err == nil {
			err = e
		}
		if err == nil {
			b.Chtimes(dst, time.Now(), i.ModTime())
		}
		return err
	})
}

// ---- WebDAV ----

type davFS struct{ w *worker }

func (d davFS) Mkdir(_ context.Context, n string, _ os.FileMode) error {
	s, rel, err := d.w.resolve(n, true)
	if err != nil {
		return err
	}
	return s.root.Mkdir(rel, 0o770)
}

func (d davFS) OpenFile(_ context.Context, n string, flag int, _ os.FileMode) (webdav.File, error) {
	if path.Clean("/"+n) == "/" {
		return &davRoot{w: d.w}, nil
	}
	s, rel, err := d.w.resolve(n, flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0)
	if err != nil {
		return nil, err
	}
	return s.root.OpenFile(rel, flag, 0o660)
}

func (d davFS) RemoveAll(_ context.Context, n string) error {
	s, rel, err := d.w.resolve(n, true)
	if err != nil {
		return err
	}
	if rel == "." {
		return fs.ErrPermission
	}
	return d.w.remove(s, rel)
}

func (d davFS) Rename(ctx context.Context, a, b string) error {
	s, ra, err := d.w.resolve(a, true)
	if err != nil {
		return err
	}
	t, rb, err := d.w.resolve(b, true)
	if err != nil {
		return err
	}
	if ra == "." || rb == "." {
		return fs.ErrPermission
	}
	if s == t {
		return s.root.Rename(ra, rb)
	}
	if err := copyTree(ctx, s.root, ra, t.root, rb); err != nil {
		return err
	}
	return s.root.RemoveAll(ra)
}

func (d davFS) Stat(_ context.Context, n string) (os.FileInfo, error) {
	if path.Clean("/"+n) == "/" {
		return vdir("/"), nil
	}
	s, rel, err := d.w.resolve(n, false)
	if err != nil {
		return nil, err
	}
	i, err := s.root.Stat(rel)
	if err == nil && rel == "." {
		return named{i, s.Name}, nil
	}
	return i, err
}

type named struct {
	os.FileInfo
	n string
}

func (n named) Name() string { return n.n }

type vdir string

func (v vdir) Name() string       { return string(v) }
func (v vdir) Size() int64        { return 0 }
func (v vdir) Mode() os.FileMode  { return os.ModeDir | 0o555 }
func (v vdir) ModTime() time.Time { return time.Unix(0, 0) }
func (v vdir) IsDir() bool        { return true }
func (v vdir) Sys() any           { return nil }

type davRoot struct{ w *worker }

func (d *davRoot) Close() error                   { return nil }
func (d *davRoot) Read([]byte) (int, error)       { return 0, fs.ErrInvalid }
func (d *davRoot) Write([]byte) (int, error)      { return 0, fs.ErrPermission }
func (d *davRoot) Seek(int64, int) (int64, error) { return 0, fs.ErrInvalid }
func (d *davRoot) Stat() (os.FileInfo, error)     { return vdir("/"), nil }
func (d *davRoot) Readdir(int) ([]os.FileInfo, error) {
	var out []os.FileInfo
	for _, n := range d.w.order {
		if i, err := d.w.shares[n].root.Stat("."); err == nil {
			out = append(out, named{i, n})
		}
	}
	return out, nil
}
