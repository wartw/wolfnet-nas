package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// Archives in the file manager. bsdtar does the work, as the person and not as
// root. It keeps out of other folders by itself (no "..", no absolute names,
// no way through links). Everything goes to a hidden name first.

type arcReq struct {
	Op       string   `json:"op"` // extract, compress, cancel
	Paths    []string `json:"paths"`
	Dest     string   `json:"dest"`
	Name     string   `json:"name"`
	Format   string   `json:"format"` // zip, 7z, tar.gz
	Password string   `json:"password"`
	Charset  string   `json:"charset"`
	ID       string   `json:"id"`
}

type arcJob struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	State string `json:"state"` // running, done, failed
	Pct   int    `json:"pct"`
	Line  string `json:"line"`
	Error string `json:"error,omitempty"`
	Path  string `json:"path"` // what was made
	stop  context.CancelFunc
	end   time.Time
}

var arcs struct {
	sync.Mutex
	m map[string]*arcJob
}

var arcExts = []string{".zip", ".7z", ".rar", ".tar", ".tar.gz", ".tgz", ".tar.bz2", ".tbz2", ".tar.xz", ".txz", ".tar.zst", ".tzst", ".cab", ".lzh", ".lha", ".iso", ".jar"}

func arcExt(n string) string {
	n, best := strings.ToLower(n), ""
	for _, e := range arcExts {
		if strings.HasSuffix(n, e) && len(e) > len(best) {
			best = e
		}
	}
	return best
}

func (w *worker) arcs(rw http.ResponseWriter, r *http.Request) {
	arcs.Lock()
	defer arcs.Unlock()
	out := []arcJob{}
	for _, j := range arcs.m {
		if id := r.FormValue("id"); id == "" && j.State == "running" || id == j.ID {
			out = append(out, *j)
		}
	}
	wjson(rw, out)
}

func (w *worker) arc(rw http.ResponseWriter, r *http.Request) {
	var q arcReq
	err := json.NewDecoder(r.Body).Decode(&q)
	var j *arcJob
	if err == nil {
		j, err = w.startArc(q)
	}
	if err != nil {
		wfail(rw, err)
		return
	}
	arcs.Lock()
	defer arcs.Unlock()
	wjson(rw, *j)
}

func (w *worker) startArc(q arcReq) (*arcJob, error) {
	if q.Op == "cancel" {
		arcs.Lock()
		defer arcs.Unlock()
		j := arcs.m[q.ID]
		if j == nil {
			return nil, errors.New("這項工作已經結束")
		}
		j.stop()
		return j, nil
	}
	if len(q.Paths) == 0 {
		return nil, errors.New("沒有選擇檔案")
	}
	if strings.ContainsAny(q.Password, "\x00\n") || len(q.Password) > 200 {
		return nil, errors.New("密碼不能用這些字元")
	}
	d, drel, err := w.resolve(q.Dest, true)
	if err != nil {
		return nil, err
	}
	var title string
	var run func(context.Context, *arcJob) (string, error)
	switch q.Op {
	case "extract":
		if len(q.Paths) != 1 || arcExt(q.Paths[0]) == "" {
			return nil, errors.New("不支援這種壓縮檔")
		}
		s, rel, err := w.resolve(q.Paths[0], false)
		if err != nil {
			return nil, err
		}
		title = "解壓縮 " + path.Base(rel)
		run = func(ctx context.Context, j *arcJob) (string, error) { return extract(ctx, j, s, rel, d, drel, q) }
	case "compress":
		if !slices.Contains([]string{"zip", "7z", "tar.gz"}, q.Format) {
			return nil, errors.New("不支援這種格式")
		}
		if q.Password != "" && q.Format != "zip" {
			return nil, errors.New("只有 zip 可以設密碼")
		}
		q.Name = strings.TrimSpace(q.Name)
		if err := validName(q.Name + "." + q.Format); err != nil {
			return nil, err
		}
		title = "壓縮 " + q.Name + "." + q.Format
		run = func(ctx context.Context, j *arcJob) (string, error) { return w.compress(ctx, j, d, drel, q) }
	default:
		return nil, errors.New("不支援的操作")
	}
	arcs.Lock()
	defer arcs.Unlock()
	if arcs.m == nil {
		arcs.m = map[string]*arcJob{}
	}
	n := 0
	for id, j := range arcs.m {
		if j.State == "running" {
			n++
			if j.Title == title && j.Path == path.Join("/", d.Name, drel) {
				return j, nil // a second click
			}
		} else if time.Since(j.end) > time.Hour {
			delete(arcs.m, id)
		}
	}
	if n >= 4 {
		return nil, errors.New("同時進行的工作太多，請等前面的完成")
	}
	ctx, stop := context.WithCancel(context.Background())
	j := &arcJob{ID: randID(8), Title: title, State: "running", Path: path.Join("/", d.Name, drel), stop: stop}
	arcs.m[j.ID] = j
	go func() {
		defer stop()
		to, err := run(ctx, j)
		arcs.Lock()
		defer arcs.Unlock()
		j.end = time.Now()
		switch {
		case ctx.Err() != nil:
			j.State, j.Error = "failed", "已取消"
		case err != nil:
			j.State, j.Error = "failed", err.Error()
		default:
			j.State, j.Pct, j.Path = "done", 100, path.Join("/", d.Name, to)
		}
	}()
	return j, nil
}

func (j *arcJob) set(pct int, line string) {
	arcs.Lock()
	defer arcs.Unlock()
	j.Pct = max(j.Pct, min(99, pct))
	if line != "" {
		j.Line = line
	}
}

// tarError turns the last words of bsdtar into something to act on.
func tarError(out string, full bool) error {
	l := strings.ToLower(out)
	switch {
	case full, strings.Contains(l, "no space left"), strings.Contains(l, "quota exceeded"):
		return errors.New("儲存空間不足，或已達容量上限")
	case strings.Contains(l, "passphrase"), strings.Contains(l, "encrypted"), strings.Contains(l, "encryption"):
		return errors.New("這個壓縮檔有密碼，請輸入正確的密碼。目前只支援有密碼的 zip")
	case strings.Contains(l, "unrecognized archive"), strings.Contains(l, "truncated"), strings.Contains(l, "damaged"), strings.Contains(l, "crc"):
		return errors.New("壓縮檔損壞、不完整，或不是支援的格式")
	case strings.Contains(l, "no such file or directory"), strings.Contains(l, "executable file not found"):
		return errors.New("缺少解壓縮元件 libarchive-tools，請到「更新」檢查更新")
	case strings.Contains(l, "permission denied"):
		return errors.New("沒有權限，或檔案已上鎖")
	}
	s := strings.Split(strings.TrimSpace(out), "\n")
	return errors.New("沒有完成：" + strings.TrimPrefix(strings.TrimPrefix(s[len(s)-1], "bsdtar: "), "x "))
}

// bsdtar runs in the folder dir. progress is asked twice a second.
func bsdtar(ctx context.Context, dir *os.File, in []byte, extra []*os.File, line func(string), progress func(pid int), args ...string) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	here := fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), dir.Fd())
	c := exec.CommandContext(ctx, "/usr/bin/bsdtar", args...)
	c.Dir, c.Env, c.ExtraFiles = here, append(os.Environ(), "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C.UTF-8", "TMPDIR=."), extra
	c.Stdin = bytes.NewReader(in)
	c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	c.WaitDelay = 5 * time.Second
	p, err := c.StderrPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return tarError(err.Error(), false)
	}
	full := false
	tick := make(chan struct{})
	go func() {
		defer close(tick)
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				progress(c.Process.Pid)
				var f syscall.Statfs_t
				if syscall.Fstatfs(int(dir.Fd()), &f) == nil && int64(f.Bavail)*f.Bsize < 256<<20 {
					full = true
					stop()
				}
			}
		}
	}()
	var last []string
	s := bufio.NewScanner(p)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		t := s.Text()
		if n, ok := strings.CutPrefix(t, "x "); ok {
			line(n)
		} else if n, ok := strings.CutPrefix(t, "a "); ok {
			line(n)
		}
		// An error stands behind the name on the same line.
		if !strings.Contains(t, "Error exit delayed") {
			last = append(last, t)
		}
		if len(last) > 20 {
			last = last[1:]
		}
	}
	err = c.Wait()
	stop()
	<-tick
	if err != nil {
		return tarError(strings.Join(last, "\n"), full)
	}
	return nil
}

// readPos finds how far a process has read in the files that want accepts.
func readPos(pid int, want func(string) bool) (pos int64) {
	d := fmt.Sprintf("/proc/%d/", pid)
	es, _ := os.ReadDir(d + "fd")
	for _, e := range es {
		if n, _ := strconv.Atoi(e.Name()); n < 3 {
			continue
		}
		l, err := os.Readlink(d + "fd/" + e.Name())
		if err != nil || !want(l) {
			continue
		}
		b, _ := os.ReadFile(d + "fdinfo/" + e.Name())
		var n int64
		fmt.Sscanf(string(b), "pos: %d", &n)
		pos = max(pos, n)
	}
	return
}

func extract(ctx context.Context, j *arcJob, s *wshare, rel string, d *wshare, drel string, q arcReq) (string, error) {
	f, err := s.root.Open(rel)
	if err != nil {
		return "", err
	}
	defer f.Close()
	i, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !i.Mode().IsRegular() {
		return "", errors.New("這不是檔案")
	}
	tmp := path.Join(drel, uploadTmp+"x-"+randID(8))
	if err := d.root.Mkdir(tmp, 0o770); err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			loosen(d.root, tmp)
			d.root.RemoveAll(tmp)
		}
	}()
	dir, err := d.root.Open(tmp)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	args := []string{"-x", "-v", "--no-same-owner", "--no-xattrs", "--no-acls", "--no-fflags", "-f", "/dev/fd/3"}
	if cs := zipCharset(f, i.Size(), q.Charset); cs != "" {
		args = append(args, "--options", "zip:hdrcharset="+cs)
	}
	// Without a password it would ask on a terminal that is not there.
	args = append(args, "--passphrase="+q.Password)
	if q.Password == "" {
		args[len(args)-1] = "--passphrase=-"
	}
	me, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	n := 0
	err = bsdtar(ctx, dir, nil, []*os.File{f}, func(l string) { n++; j.set(0, l) }, func(pid int) {
		j.set(int(readPos(pid, func(l string) bool { return l == me })*98/max(1, i.Size())), "")
	}, args...)
	if err != nil {
		return "", err
	}
	loosen(d.root, tmp)
	base := path.Base(rel)
	base = base[:len(base)-len(arcExt(base))]
	names, err := readNames(d.root, tmp)
	if err != nil {
		return "", err
	}
	if len(names) == 0 {
		return "", errors.New("壓縮檔裡沒有檔案")
	}
	from := tmp
	if len(names) == 1 && !hidden(names[0]) { // it brings its own folder
		if i, err := d.root.Lstat(path.Join(tmp, names[0])); err == nil && i.IsDir() {
			from, base = path.Join(tmp, names[0]), names[0]
		}
	}
	if validName(base) != nil {
		base = "解壓縮"
	}
	to := freeDir(d.root, path.Join(drel, base))
	if err := d.root.Rename(from, to); err != nil {
		return "", err
	}
	ok = true
	d.root.RemoveAll(tmp)
	return to, nil
}

func readNames(r *os.Root, p string) ([]string, error) {
	f, err := r.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Readdirnames(-1)
}

func freeDir(r *os.Root, p string) string {
	for i, n := 1, p; ; i++ {
		if _, err := r.Lstat(n); err != nil {
			return n
		}
		n = fmt.Sprintf("%s (%d)", p, i)
	}
}

// loosen gives what came out of an archive the usual rights of the share, and
// takes out what is neither file nor folder, and links that lead away.
func loosen(r *os.Root, p string) {
	i, err := r.Lstat(p)
	if err != nil {
		return
	}
	switch {
	case i.IsDir():
		r.Chmod(p, 0o770)
		l, _ := readNames(r, p)
		for _, n := range l {
			loosen(r, path.Join(p, n))
		}
	case i.Mode().IsRegular():
		r.Chmod(p, 0o660|i.Mode()&0o110)
	case i.Mode()&fs.ModeSymlink != 0:
		if _, err := r.Stat(p); err != nil {
			r.Remove(p)
		}
	default:
		r.Remove(p)
	}
}

// zipCharset guesses in which code page a zip file has its names. New ones say
// that it is UTF-8; those of Windows are in the code page of the computer.
func zipCharset(f *os.File, size int64, want string) string {
	if slices.Contains([]string{"CP950", "CP936", "CP932", "UTF-8"}, want) {
		return want
	}
	z, err := zip.NewReader(f, size)
	if err != nil {
		return ""
	}
	best := ""
	for _, x := range z.File {
		n := x.Name
		if !x.NonUTF8 || utf8.ValidString(n) {
			continue
		}
		best = "CP950"
		for i := 0; i < len(n); i++ {
			if n[i] < 0x80 {
				continue
			}
			if i+1 == len(n) || n[i] == 0xff || n[i] == 0x80 {
				return "CP936"
			}
			if c := n[i+1]; !(c >= 0x40 && c <= 0x7e || c >= 0xa1 && c <= 0xfe) || n[i] >= 0xaa && n[i] < 0xb0 && c < 0xa1 {
				return "CP936" // not a place that Big5 uses
			}
			i++
		}
	}
	return best
}

func (w *worker) compress(ctx context.Context, j *arcJob, d *wshare, drel string, q arcReq) (string, error) {
	var s *wshare
	var parent string
	var list bytes.Buffer
	sizes, total := map[string]int64{}, int64(0)
	for n, p := range q.Paths {
		a, rel, err := w.resolve(p, false)
		if err != nil {
			return "", err
		}
		if rel == "." {
			return "", errors.New("不能壓縮整個共享資料夾，請選裡面的檔案或資料夾")
		}
		if n == 0 {
			s, parent = a, path.Dir(rel)
		} else if a != s || path.Dir(rel) != parent {
			return "", errors.New("請選同一個資料夾裡的項目")
		}
		if err := walk(ctx, a.root, rel, func(p string, i fs.FileInfo) error {
			if hidden(path.Base(p)) {
				return fs.SkipDir
			}
			if !i.IsDir() {
				sizes[strings.TrimPrefix(strings.TrimPrefix(p, parent), "/")] = i.Size()
				total += i.Size()
			}
			return nil
		}); err != nil {
			return "", err
		}
		list.WriteString(path.Base(rel) + "\x00")
	}
	src, err := s.root.Open(parent)
	if err != nil {
		return "", err
	}
	defer src.Close()
	tmp := path.Join(drel, uploadTmp+"c-"+randID(8))
	out, err := d.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o660)
	if err != nil {
		return "", err
	}
	defer out.Close()
	defer d.root.Remove(tmp) // no longer there when all went well
	args := []string{"-c", "-v", "--no-xattrs", "--no-acls", "--no-fflags", "--exclude", uploadTmp + "*", "-f", "/dev/fd/3"}
	switch q.Format {
	case "zip":
		args = append(args, "--format=zip")
		o := "zip:hdrcharset=UTF-8"
		if q.Password != "" {
			o += ",zip:encryption=aes256"
			args = append(args, "--passphrase="+q.Password)
		}
		args = append(args, "--options", o)
	case "7z":
		args = append(args, "--format=7zip")
	case "tar.gz":
		args = append(args, "--format=pax", "-z")
	}
	args = append(args, "--null", "-T", "-")
	me, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", out.Fd()))
	base, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", src.Fd()))
	var mu sync.Mutex
	done := int64(0)
	err = bsdtar(ctx, src, list.Bytes(), []*os.File{out}, func(l string) {
		mu.Lock()
		done += sizes[l]
		mu.Unlock()
		j.set(0, l)
	}, func(pid int) {
		mu.Lock()
		n := done
		mu.Unlock()
		n += readPos(pid, func(l string) bool { return l != me && strings.HasPrefix(l, base+"/") })
		j.set(int(n*98/max(1, total)), "")
	}, args...)
	if err != nil {
		return "", err
	}
	if err := out.Sync(); err != nil {
		return "", err
	}
	to := freeArc(d.root, path.Join(drel, q.Name), "."+q.Format)
	return to, d.root.Rename(tmp, to)
}

func freeArc(r *os.Root, p, ext string) string {
	for i, n := 1, p+ext; ; i++ {
		if _, err := r.Lstat(n); err != nil {
			return n
		}
		n = fmt.Sprintf("%s (%d)%s", p, i, ext)
	}
}
