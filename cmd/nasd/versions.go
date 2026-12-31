package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

/*
Earlier versions

A snapshot follows shortly after files in a share were written, so what a file
was before its next change is already kept when that change comes. This works
for every protocol, because the kernel reports the writes (see content.go).
Everyone can look up the earlier versions of the files they may open, and put
them back without an administrator: that part runs in the file worker, under
the person's own account.

Limits: a file that is saved several times between two snapshots keeps only the
last of these, and a program that holds a file open for days is not reported.
*/

const (
	verQuiet = 5 * time.Second  // wait for a pause in the writing
	verLate  = 30 * time.Second // but no longer than this
)

// verEvery is the shortest time between two versions; 0 means off.
func verEvery(h Share, fsType string) time.Duration {
	switch {
	case h.Versions < 0 || fsType != "zfs" && fsType != "btrfs":
		return 0
	case h.Versions > 0:
		return time.Duration(h.Versions) * time.Minute
	case fsType == "btrfs":
		return 5 * time.Minute // slows down with many snapshots
	}
	return time.Minute
}

type verState struct{ first, last, taken time.Time }

func (s verState) due(now time.Time, every time.Duration) bool {
	if s.first.IsZero() || now.Sub(s.taken) < every {
		return false
	}
	return now.Sub(s.last) >= verQuiet || now.Sub(s.first) >= verLate
}

var versions = struct {
	sync.Mutex
	m map[string]*verState
}{m: map[string]*verState{}}

func versionTouch(share string) {
	versions.Lock()
	defer versions.Unlock()
	v := versions.m[share]
	if v == nil {
		v = &verState{}
		versions.m[share] = v
	}
	v.last = time.Now()
	if v.first.IsZero() {
		v.first = v.last
	}
}

func versionLoop() {
	known, cleaned := map[string]bool{}, map[string]bool{}
	thinned := map[string]time.Time{}
	for range time.Tick(time.Second) {
		s := view()
		for _, h := range s.Shares {
			v := s.volume(h.Volume)
			if v == nil || shareLocked(h) {
				delete(known, h.Name)
				continue
			}
			if !cleaned[h.Name] {
				cleaned[h.Name] = true
				cleanSnaps(*v, h)
			}
			every := verEvery(h, v.FS)
			if every == 0 {
				continue
			}
			if len(s.Guard.Blocked) > 0 {
				every = max(every, 15*time.Minute) // nothing is removed now
			}
			if !known[h.Name] { // something may have changed while nobody watched
				known[h.Name] = true
				n := ""
				if v.FS == "zfs" {
					n, _ = run("zfs", "get", "-Hpo", "value", "written", h.dataset())
				}
				if strings.TrimSpace(n) != "0" {
					versionTouch(h.Name)
				}
			}
			versions.Lock()
			x := versions.m[h.Name]
			due := x != nil && x.due(time.Now(), every)
			if due {
				x.first, x.taken = time.Time{}, time.Now()
			}
			versions.Unlock()
			if !due {
				continue
			}
			if err := takeVersion(h.Name); err != nil {
				alert("ver:"+h.Name, err.Error(), "warn", "「"+h.Name+"」無法保留檔案的先前版本："+err.Error())
				continue
			}
			alert("ver:"+h.Name, "", "", "")
			if time.Since(thinned[h.Name]) > 10*time.Minute {
				thinned[h.Name] = time.Now()
				thinVersions(h.Name)
			}
		}
	}
}

func takeVersion(share string) error {
	v, h, err := snapTarget(share)
	if err != nil {
		return err
	}
	_, err = snapshot(v, h, "2", 0)
	return err
}

// dropVersions tells which versions go. What stays: all of the last two hours, then one
// for every 15 minutes of a day, every 3 hours of a week, every day of a month.
func dropVersions(l []Snap, now time.Time) (drop []string) {
	seen := map[string]bool{}
	for _, x := range l { // newest first
		if !x.Ver || x.Left > 0 {
			continue
		}
		step := time.Duration(0)
		switch age := now.Sub(x.Time); {
		case age < 2*time.Hour:
			continue
		case age < 24*time.Hour:
			step = 15 * time.Minute
		case age < 7*24*time.Hour:
			step = 3 * time.Hour
		case age < 30*24*time.Hour:
			step = 24 * time.Hour
		default:
			drop = append(drop, x.Name)
			continue
		}
		k := fmt.Sprint(step, x.Time.Truncate(step).Unix())
		if seen[k] {
			drop = append(drop, x.Name)
		}
		seen[k] = true
	}
	return drop
}

func thinVersions(share string) {
	if len(view().Guard.Blocked) > 0 {
		return
	}
	l, err := listSnaps(share)
	if err != nil {
		return
	}
	for _, n := range dropVersions(l, time.Now()) {
		deleteSnap(share, n)
	}
}

func versionDue(share string) bool {
	versions.Lock()
	defer versions.Unlock()
	v := versions.m[share]
	return v != nil && !v.first.IsZero()
}

// beforeRestore names the share when a request replaces or deletes files, so that the present content is kept first. The body stays readable.
func beforeRestore(r *http.Request, u *User) (string, bool) {
	if r.Method != "POST" || r.PathValue("op") != "op" {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	r.Body.Close()
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
	var q opReq
	if err != nil || json.Unmarshal(b, &q) != nil || len(q.Paths) == 0 {
		return "", false
	}
	n, _, _ := strings.Cut(strings.TrimPrefix(path.Clean("/"+q.Paths[0]), "/"), "/")
	// What was just written may not be in a version yet.
	if q.Op != "restore" && !(q.Op == "delete" && versionDue(n)) {
		return "", false
	}
	s := view()
	h := s.share(n)
	return n, h != nil && access(u, h) == "rw"
}

// snapBase is where the worker of a person finds the snapshots of a share.
// Where only chosen people may read locked files, others get none: a snapshot
// may hold such a file from before it was locked.
func snapBase(s *State, u *User, h *Share) string {
	v := s.volume(h.Volume)
	if v == nil || !mayOpenSnaps(u, h) {
		return ""
	}
	switch v.FS {
	case "zfs":
		return h.path() + "/.zfs/snapshot"
	case "btrfs":
		return snapDir(*v, *h)
	}
	return ""
}

func mayOpenSnaps(u *User, h *Share) bool {
	if !h.Lock.On || len(h.Lock.Readers) == 0 || u.Admin {
		return true
	}
	return slices.ContainsFunc(h.Lock.Readers, func(k string) bool {
		return k == "u:"+u.Name || strings.HasPrefix(k, "g:") && slices.Contains(u.Groups, k[2:])
	})
}

// ---- in the worker ----

type fileVersion struct {
	Snap string `json:"snap"`
	Name string `json:"name"`
	Dir  bool   `json:"dir"`
	Size int64  `json:"size"`
	Time int64  `json:"time"` // last change of the file
	Seen int64  `json:"seen"` // when the snapshot was taken
}

func (s *wshare) snaps() []string {
	if s.Snaps == "" {
		return nil
	}
	es, _ := os.ReadDir(s.Snaps)
	l := []string{}
	for _, e := range es {
		if reSnap.MatchString(e.Name()) {
			l = append(l, e.Name())
		}
	}
	slices.Sort(l)
	slices.Reverse(l)
	return l
}

func (s *wshare) snap(n string) (*os.Root, error) {
	if s.Snaps == "" || !reSnap.MatchString(n) {
		return nil, fs.ErrNotExist
	}
	return os.OpenRoot(s.Snaps + "/" + n)
}

// versions lists what a file was, or for a folder what was deleted from it.
func (w *worker) versions(rw http.ResponseWriter, r *http.Request) {
	s, rel, err := w.resolve(r.FormValue("path"), false)
	if err != nil {
		wfail(rw, err)
		return
	}
	if s.Snaps == "" {
		wfail(rw, errors.New("這個資料夾沒有先前版本可以查看"))
		return
	}
	now, _ := s.root.Stat(rel)
	gone := r.FormValue("deleted") != ""
	out, seen := []fileVersion{}, map[string]bool{}
	for _, n := range s.snaps() {
		if r.Context().Err() != nil || len(out) >= 500 {
			break
		}
		t, _ := time.Parse(snapFormat, n)
		root, err := s.snap(n)
		if err != nil {
			continue
		}
		if !gone {
			if i, err := root.Stat(rel); err == nil && i.Mode().IsRegular() {
				k := fmt.Sprint(i.ModTime().UnixNano(), i.Size())
				same := now != nil && now.ModTime() == i.ModTime() && now.Size() == i.Size()
				if !same && !seen[k] {
					out = append(out, fileVersion{n, i.Name(), false, i.Size(), i.ModTime().Unix(), t.Unix()})
				}
				seen[k] = true
			}
		} else if d, err := root.Open(rel); err == nil {
			es, _ := d.ReadDir(-1)
			d.Close()
			for _, e := range es {
				if hidden(e.Name()) || e.Name() == recycleDir || seen[e.Name()] || !e.IsDir() && !e.Type().IsRegular() {
					continue
				}
				seen[e.Name()] = true
				if _, err := s.root.Lstat(path.Join(rel, e.Name())); err == nil {
					continue
				}
				if i, err := e.Info(); err == nil {
					out = append(out, fileVersion{n, e.Name(), e.IsDir(), i.Size(), i.ModTime().Unix(), t.Unix()})
				}
			}
		}
		root.Close()
	}
	wjson(rw, out)
}

// restore puts an earlier version back, or next to the present file.
func (w *worker) restore(r *http.Request, s *wshare, rel, snap string, beside bool) error {
	from, err := s.snap(snap)
	if err != nil {
		return err
	}
	defer from.Close()
	i, err := from.Stat(rel)
	if err != nil {
		return err
	}
	if err := s.root.MkdirAll(path.Dir(rel), 0o770); err != nil {
		return err
	}
	to := rel
	if beside {
		t, _ := time.Parse(snapFormat, snap)
		ext := path.Ext(rel)
		to = freeName(s.root, strings.TrimSuffix(rel, ext)+" ("+t.Local().Format("2006-01-02 1504")+")"+ext)
	}
	if i.IsDir() {
		if _, err := s.root.Lstat(to); err == nil {
			return fs.ErrExist
		}
		return copyTree(r.Context(), from, rel, s.root, to)
	}
	tmp := path.Join(path.Dir(to), uploadTmp+randID(8))
	if err := copyTree(r.Context(), from, rel, s.root, tmp); err != nil {
		s.root.Remove(tmp)
		return err
	}
	if err := s.root.Rename(tmp, to); err != nil {
		s.root.Remove(tmp)
		return err
	}
	return nil
}

// ---- names of written files ----

// pathInShare finds the present name of a file below a share.
func pathInShare(h unix.FileHandle, shareFd int) (string, error) {
	n, err := unix.OpenByHandleAt(shareFd, h, unix.O_PATH|unix.O_CLOEXEC)
	if err != nil {
		return "", err
	}
	defer unix.Close(n)
	return os.Readlink(fmt.Sprintf("/proc/self/fd/%d", n))
}

func deviceOf(p string) uint64 {
	var y syscall.Stat_t
	if syscall.Stat(p, &y) != nil {
		return 0
	}
	return y.Dev
}
