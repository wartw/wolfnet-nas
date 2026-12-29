package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Uploads that go on after a break. The page sends a big file in pieces. They
// go to the end of a hidden file next to the real place, whose name comes from
// the path, size and time of the file. So the same file, chosen again after the
// computer was off, finds what has already arrived.

const (
	partKeep  = 7 * 24 * time.Hour
	partPiece = 64 << 20 // the most that one request may bring
)

type part struct {
	s     *wshare
	rel   string
	tmp   string
	size  int64
	mtime int64
	over  bool
}

func (w *worker) part(q url.Values) (p part, err error) {
	if p.s, p.rel, err = w.resolve(q.Get("path"), true); err != nil {
		return
	}
	if p.rel == "." || hidden(path.Base(p.rel)) {
		return p, fs.ErrPermission
	}
	p.size, err = strconv.ParseInt(q.Get("size"), 10, 64)
	if err != nil || p.size < 1 {
		return p, errors.New("檔案大小不正確")
	}
	p.mtime, _ = strconv.ParseInt(q.Get("mtime"), 10, 64)
	p.over = q.Get("overwrite") != ""
	sum := sha256.Sum256(fmt.Appendf(nil, "%d\x00%s\x00%d\x00%d", os.Getuid(), p.rel, p.size, p.mtime))
	p.tmp = path.Join(path.Dir(p.rel), fmt.Sprintf("%sr-%x", uploadTmp, sum[:10]))
	return
}

// partInfo tells how much of a file is here already.
func (w *worker) partInfo(rw http.ResponseWriter, r *http.Request) {
	p, err := w.part(r.URL.Query())
	if err != nil {
		wfail(rw, err)
		return
	}
	have := int64(0)
	if i, err := p.s.root.Lstat(p.tmp); err == nil && i.Mode().IsRegular() && i.Size() <= p.size {
		have = i.Size()
	}
	_, err = p.s.root.Lstat(p.rel)
	wjson(rw, map[string]any{"have": have, "exists": err == nil})
}

// partDrop forgets an upload that nobody wants to finish.
func (w *worker) partDrop(rw http.ResponseWriter, r *http.Request) {
	p, err := w.part(r.URL.Query())
	if err == nil {
		if err = p.s.root.Remove(p.tmp); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	if err != nil {
		wfail(rw, err)
		return
	}
	wjson(rw, map[string]bool{"ok": true})
}

// partPut adds a piece at the place "at". What arrived before a break stays.
func (w *worker) partPut(rw http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	have, done, err := w.addPart(q, r)
	if err != nil {
		wfail(rw, err)
		return
	}
	wjson(rw, map[string]any{"have": have, "done": done})
}

func (w *worker) addPart(q url.Values, r *http.Request) (have int64, done bool, err error) {
	p, err := w.part(q)
	if err != nil {
		return 0, false, err
	}
	at, err := strconv.ParseInt(q.Get("at"), 10, 64)
	if err != nil || at < 0 || at > p.size {
		return 0, false, errors.New("位置不正確")
	}
	if q.Get("mkdir") != "" {
		if err := p.s.root.MkdirAll(path.Dir(p.rel), 0o770); err != nil {
			return 0, false, err
		}
	}
	if !p.over {
		if _, err := p.s.root.Lstat(p.rel); err == nil {
			return 0, false, fs.ErrExist
		}
	}
	f, err := p.s.root.OpenFile(p.tmp, os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW, 0o660)
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	// The request from before a break may still be writing: its end is not
	// noticed at once. Whoever comes second waits.
	for i := 0; syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil; i++ {
		if i > 50 || r.Context().Err() != nil {
			return 0, false, errors.New("這個檔案正在另一個視窗上傳")
		}
		time.Sleep(200 * time.Millisecond)
	}
	i, err := f.Stat()
	if err != nil {
		return 0, false, err
	}
	have = i.Size()
	if have > p.size {
		return 0, false, errors.Join(errors.New("暫存檔不正確，請重新上傳"), f.Truncate(0))
	}
	if at != have {
		return have, false, nil // the page goes on from there
	}
	n, err := io.Copy(io.NewOffsetWriter(f, have), io.LimitReader(r.Body, min(partPiece, p.size-have)))
	have += n
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return have, false, err
	}
	if have < p.size {
		return have, false, nil
	}
	if err := f.Sync(); err != nil {
		return have, false, err
	}
	if i, err := f.Stat(); err != nil || i.Size() != p.size {
		return have, false, errors.Join(errors.New("檔案大小不符，請重新上傳"), err)
	}
	if p.mtime > 0 {
		p.s.root.Chtimes(p.tmp, time.Now(), time.UnixMilli(p.mtime))
	}
	if !p.over {
		if _, err := p.s.root.Lstat(p.rel); err == nil {
			return have, false, fs.ErrExist
		}
	}
	return have, true, p.s.root.Rename(p.tmp, p.rel)
}

// oldPart clears what was left behind in a folder long ago.
func oldPart(s *wshare, dir string, e fs.DirEntry) {
	if !s.RW || !strings.HasPrefix(e.Name(), uploadTmp) {
		return
	}
	if i, err := e.Info(); err == nil && time.Since(i.ModTime()) > partKeep {
		s.root.RemoveAll(path.Join(dir, e.Name()))
	}
}
