package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

/*
What a snapshot changed, and how much space it takes

Both file systems can tell the difference between two snapshots from their own
records, without reading the files: "zfs diff", and "btrfs send" without data.
The work grows with the number of changes and not with the size of the folder.
It runs in the background. The page asks how far it is, and it stops when
nobody asks any more.

ZFS knows the space of every snapshot. Btrfs does not, unless its quotas are
on, which slow down every write. What only one snapshot still holds can only
be in files that the next one changed or no longer has, so only these are
looked at. The kernel tells for each piece whether somebody else uses it too.
*/

const (
	diffMax  = 300000           // changes that are kept in memory, of all results together
	diffPage = 200              // entries for one request
	diffIdle = 40 * time.Second // nobody asked for so long: stop
)

type SnapChange struct {
	Kind string `json:"kind"` // new, mod, del, move
	Path string `json:"path"`
	Old  string `json:"old,omitempty"` // former name; for del the place in the recycle bin is To
	To   string `json:"to,omitempty"`
	Dir  bool   `json:"dir"`
	Mod  bool   `json:"mod"`  // moved, and the content is another one as well
	Size int64  `json:"size"` // -1: not known
	Was  int64  `json:"was"`
}

type diffReply struct {
	ID     string         `json:"id"`
	From   string         `json:"from"` // names of snapshots; To is empty for the present
	To     string         `json:"to"`
	State  string         `json:"state"` // running, done, failed
	Error  string         `json:"error,omitempty"`
	Found  int            `json:"found"`
	Counts map[string]int `json:"counts"`
	Attr   int            `json:"attr"` // files with other permissions only
	More   bool           `json:"more"` // there were too many to list
	Total  int            `json:"total"`
	List   []SnapChange   `json:"list"`
}

// snapWork reads snapshots. Whoever wants to delete one, or to close the
// folder, stops the work first: the file systems refuse it otherwise.
type snapWork struct {
	share string
	names []string
	stop  context.CancelFunc
	done  chan struct{}
}

type snapDiff struct {
	diffReply
	share string
	asked time.Time
	list  []SnapChange
	stop  context.CancelFunc
	done  chan struct{}
}

type snapSize struct {
	next, prev string
	size       int64 // -1: unknown, -2: failed
	at         time.Time
	early      bool // deleted snapshots were still being cleaned up
}

var snapJobs = struct {
	sync.Mutex
	work  []*snapWork
	diffs []*snapDiff
	sizes map[string]map[string]snapSize // share, snapshot
	asked map[string]time.Time           // sizes are wanted
	busy  map[string]bool
	clean map[string]bool   // volumes without traces of deleted snapshots
	shut  map[[2]string]int // snapshots that are being deleted
}{sizes: map[string]map[string]snapSize{}, asked: map[string]time.Time{}, busy: map[string]bool{}, clean: map[string]bool{}, shut: map[[2]string]int{}}

// diffSlot keeps the disks free for others: one comparison for the page and
// one for the sizes at a time.
var diffSlot, sizeSlot = make(chan struct{}, 1), make(chan struct{}, 1)

// startSnapWork says which snapshots are in use until the returned function
// runs. The context has ended already when one of them is being deleted.
func startSnapWork(ctx context.Context, share string, names ...string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	w := &snapWork{share, names, cancel, make(chan struct{})}
	snapJobs.Lock()
	snapJobs.work = append(snapJobs.work, w)
	if slices.ContainsFunc(names, func(n string) bool { return snapJobs.shut[[2]string{share, n}] > 0 }) {
		cancel()
	}
	snapJobs.Unlock()
	return ctx, func() {
		cancel()
		snapJobs.Lock()
		snapJobs.work = slices.DeleteFunc(snapJobs.work, func(x *snapWork) bool { return x == w })
		snapJobs.Unlock()
		close(w.done)
	}
}

// stopSnapWork ends what reads this snapshot. Without a name it ends all work
// on the folder and forgets the file names that were found in it. No new work
// begins on the snapshot until the returned function runs.
func stopSnapWork(share, name string) func() {
	k := [2]string{share, name}
	snapJobs.Lock()
	snapJobs.shut[k]++
	var l []*snapWork
	for _, w := range snapJobs.work {
		if w.share == share && (name == "" || slices.Contains(w.names, name)) {
			w.stop()
			l = append(l, w)
		}
	}
	if name == "" {
		for _, d := range snapJobs.diffs {
			if d.share == share {
				d.stop()
			}
		}
		snapJobs.diffs = slices.DeleteFunc(snapJobs.diffs, func(d *snapDiff) bool { return d.share == share })
		delete(snapJobs.sizes, share)
	} else {
		delete(snapJobs.sizes[share], name)
	}
	snapJobs.Unlock()
	// A comparison of many thousand files can take a while to stop, and until
	// it has, the folder cannot be unmounted, locked or deleted.
	late := time.After(2 * time.Minute)
	for _, w := range l {
		select {
		case <-w.done:
		case <-late:
		}
	}
	return func() {
		snapJobs.Lock()
		if snapJobs.shut[k]--; snapJobs.shut[k] <= 0 {
			delete(snapJobs.shut, k)
		}
		snapJobs.Unlock()
	}
}

// ---- the page ----

// startDiff compares a snapshot with the one before it, or with the present.
func startDiff(share, name string, now bool) (*diffReply, error) {
	v, h, err := snapTarget(share)
	if err != nil {
		return nil, err
	}
	l, err := listSnaps(share)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(l, func(s Snap) bool { return s.Name == name })
	if i < 0 {
		return nil, errors.New("找不到快照，可能已經刪除")
	}
	from, to := name, ""
	if !now {
		if i+1 == len(l) {
			return &diffReply{To: name, State: "first", List: []SnapChange{}}, nil
		}
		from, to = l[i+1].Name, name
	}
	snapJobs.Lock()
	if !now { // snapshots stay as they are, so an earlier answer is still right
		for _, d := range snapJobs.diffs {
			if d.share == share && d.From == from && d.To == to && d.State != "failed" {
				d.asked = time.Now()
				snapJobs.Unlock()
				return readDiff(share, d.ID, "", "", 0)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := &snapDiff{diffReply: diffReply{ID: randID(12), From: from, To: to, State: "running"}, share: share, asked: time.Now(), stop: cancel, done: make(chan struct{})}
	snapJobs.diffs = append(snapJobs.diffs, d)
	snapJobs.Unlock()
	go d.watch()
	go func() {
		defer close(d.done)
		defer cancel()
		out, err := d.find(ctx, v, h)
		if err == nil {
			slices.SortFunc(out.list, func(a, b SnapChange) int { return strings.Compare(a.Path, b.Path) })
		}
		snapJobs.Lock()
		defer snapJobs.Unlock()
		if err != nil {
			d.State, d.Error = "failed", err.Error()
			if errors.Is(err, context.Canceled) {
				d.Error = "比較已停止。快照剛被刪除，或資料夾已上鎖"
			}
			return
		}
		d.State, d.list, d.Attr, d.More = "done", out.list, out.attr, out.more
		d.Counts = map[string]int{}
		for _, c := range d.list {
			d.Counts[c.Kind]++
		}
		d.Found = len(d.list)
		forgetDiffs()
	}()
	select { // most are ready at once
	case <-d.done:
	case <-time.After(700 * time.Millisecond):
	}
	return readDiff(share, d.ID, "", "", 0)
}

// endDiff stops a comparison whose window was closed.
func endDiff(share, id string) {
	snapJobs.Lock()
	defer snapJobs.Unlock()
	for _, d := range snapJobs.diffs {
		if d.ID == id && d.share == share && d.State == "running" {
			d.stop()
		}
	}
}

// watch stops a comparison nobody waits for, and forgets its answer later.
func (d *snapDiff) watch() {
	for range time.Tick(5 * time.Second) {
		snapJobs.Lock()
		idle, running := time.Since(d.asked), d.State == "running"
		if idle > 10*time.Minute {
			snapJobs.diffs = slices.DeleteFunc(snapJobs.diffs, func(x *snapDiff) bool { return x == d })
		}
		known := slices.Contains(snapJobs.diffs, d)
		snapJobs.Unlock()
		if running && idle > diffIdle {
			d.stop()
		}
		if !known {
			return
		}
	}
}

// forgetDiffs drops the oldest answers when they take too much memory.
func forgetDiffs() {
	n := 0
	for i := len(snapJobs.diffs) - 1; i >= 0; i-- {
		d := snapJobs.diffs[i]
		if n += len(d.list); n > diffMax && len(d.list) > 0 && i < len(snapJobs.diffs)-1 {
			snapJobs.diffs = slices.Delete(snapJobs.diffs, i, i+1)
		}
	}
}

func readDiff(share, id, kind, q string, skip int) (*diffReply, error) {
	v, h, err := snapTarget(share) // not from a folder that was locked meanwhile
	if err != nil {
		return nil, err
	}
	snapJobs.Lock()
	i := slices.IndexFunc(snapJobs.diffs, func(d *snapDiff) bool { return d.ID == id && d.share == share })
	if i < 0 {
		snapJobs.Unlock()
		return nil, errors.New("這次比較的結果已經清除，請關閉後再打開一次")
	}
	d := snapJobs.diffs[i]
	d.asked = time.Now()
	r, all := d.diffReply, d.list // the list is never changed again
	snapJobs.Unlock()
	r.List = []SnapChange{}
	q = strings.ToLower(q)
	for _, c := range all {
		if kind != "" && c.Kind != kind || q != "" && !strings.Contains(strings.ToLower(c.Path+"\n"+c.Old+"\n"+c.To), q) {
			continue
		}
		if r.Total >= skip && len(r.List) < diffPage {
			r.List = append(r.List, c)
		}
		r.Total++
	}
	if len(r.List) == 0 {
		return &r, nil
	}
	// The sizes are read only for what is shown.
	a, _ := os.OpenRoot(snapPath(v, h, r.From))
	b, _ := os.OpenRoot(snapPath(v, h, r.To))
	size := func(root *os.Root, p string) int64 {
		if root != nil {
			if i, err := root.Lstat(p); err == nil && i.Mode().IsRegular() {
				return i.Size()
			}
		}
		return -1
	}
	for i := range r.List {
		c := &r.List[i]
		c.Size, c.Was = -1, -1
		if c.Dir {
			continue
		}
		if c.Kind != "new" {
			c.Was = size(a, firstOf(c.Old, c.Path))
		}
		if c.Kind != "del" {
			c.Size = size(b, c.Path)
		}
	}
	for _, x := range []*os.Root{a, b} {
		if x != nil {
			x.Close()
		}
	}
	return &r, nil
}

// snapPath is where the files of a snapshot are; no name means the present.
func snapPath(v Volume, h Share, name string) string {
	switch {
	case name == "":
		return h.path()
	case v.FS == "zfs":
		return h.path() + "/.zfs/snapshot/" + name
	}
	return snapDir(v, h) + "/" + name
}

// found collects changes. path and old have no leading slash.
type found struct {
	list []SnapChange
	attr int
	more bool
}

func (d *snapDiff) find(ctx context.Context, v Volume, h Share) (*found, error) {
	select {
	case diffSlot <- struct{}{}:
		defer func() { <-diffSlot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	ctx, end := startSnapWork(ctx, h.Name, d.From, d.To)
	defer end()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if _, _, err := snapTarget(h.Name); err != nil { // locked while this was waiting
		return nil, err
	}
	count := func(n int) {
		snapJobs.Lock()
		d.Found = max(d.Found, n)
		snapJobs.Unlock()
	}
	if v.FS == "zfs" {
		return zfsDiff(ctx, h, d.From, d.To, count)
	}
	return btrfsDiff(ctx, v, h, d.From, d.To, count)
}

// add takes one change. Names that people never see are left out, and what
// went into the recycle bin counts as deleted.
func (f *found) add(c SnapChange) {
	unseen := func(p string) bool { return p != "" && slices.ContainsFunc(strings.Split(p, "/"), hidden) }
	bin := func(p string) bool { return strings.HasPrefix(p, recycleDir+"/") }
	if c.Kind == "move" {
		switch a, b := unseen(c.Old), unseen(c.Path); {
		case a && b:
			return
		case a: // an upload that got its name
			c.Kind, c.Old = "new", ""
		case b:
			c = SnapChange{Kind: "del", Path: c.Old, Dir: c.Dir}
		case bin(c.Path) && !bin(c.Old):
			c = SnapChange{Kind: "del", Path: c.Old, To: c.Path, Dir: c.Dir}
		}
	}
	if c.Path == "" || unseen(c.Path) || c.Path == recycleDir {
		return
	}
	f.list = append(f.list, c)
}

// merge joins "deleted" and "new" of one name: programs save a file by writing
// another one that takes its place.
func (f *found) merge() {
	gone := map[string]int{}
	for i, c := range f.list {
		if c.Kind == "del" && !c.Dir {
			gone[c.Path] = i
		}
	}
	drop := map[int]bool{}
	for i := range f.list {
		c := &f.list[i]
		if j, ok := gone[c.Path]; ok && c.Kind == "new" && !c.Dir {
			c.Kind, drop[j] = "mod", true
			c.To = "" // the former content may be in the recycle bin; the file is still there
		}
	}
	out := f.list[:0]
	for i, c := range f.list {
		if !drop[i] {
			out = append(out, c)
		}
	}
	f.list = out
}

// ---- ZFS ----

// zfsName undoes the way zfs diff writes unusual characters: \0 and three octal digits.
func zfsName(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 < len(s) {
			n, ok := 0, true
			for _, c := range []byte(s[i+1 : i+5]) {
				ok = ok && c >= '0' && c <= '7'
				n = n<<3 | int(c-'0')
			}
			if ok && n < 256 {
				b = append(b, byte(n))
				i += 4
				continue
			}
		}
		b = append(b, s[i])
	}
	return string(b)
}

type zfsLine struct {
	op, kind  byte // + - M R, and F for a file, / for a folder
	path, old string
}

func parseZfsLine(l, base string) (z zfsLine, ok bool) {
	p := strings.Split(l, "\t")
	if len(p) < 3 || len(p[0]) != 1 || len(p[1]) != 1 {
		return z, false
	}
	rel := func(s string) string { return strings.TrimPrefix(strings.TrimPrefix(zfsName(s), base), "/") }
	z.op, z.kind, z.path = p[0][0], p[1][0], rel(p[2])
	if z.op == 'R' {
		if len(p) < 4 {
			return z, false
		}
		z.old, z.path = z.path, rel(p[3])
	}
	return z, z.path != "" && !strings.Contains(z.path, "<xattrdir>")
}

const zfsPatience = 8 * time.Second

// zfsDiff asks "zfs diff". For every file it searches the whole folder that
// the file is in, so thousands of new files in one folder take it very long.
// When it is not done soon, a look at all files runs as well, and whichever is
// first counts. The look also helps where zfs diff cannot name a file.
func zfsDiff(ctx context.Context, h Share, from, to string, count func(int)) (*found, error) {
	v := Volume{FS: "zfs"}
	a, err := os.OpenRoot(snapPath(v, h, from))
	if err != nil {
		return nil, err
	}
	defer a.Close()
	b, err := os.OpenRoot(snapPath(v, h, to))
	if err != nil {
		return nil, err
	}
	defer b.Close()
	type answer struct {
		l   []zfsLine
		err error
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ask := func(fn func() ([]zfsLine, error)) chan answer {
		c := make(chan answer, 1)
		wg.Go(func() { l, err := fn(); c <- answer{l, err} })
		return c
	}
	diff := ask(func() ([]zfsLine, error) { return zfsLines(ctx, h, from, to, count) })
	var look chan answer
	start := func() {
		if look == nil {
			look = ask(func() ([]zfsLine, error) { return lookLines(ctx, a, b, count) })
		}
	}
	late := time.After(zfsPatience)
	var r answer
	for failed := 0; ; {
		select {
		case <-late:
			start()
			continue
		case r = <-diff:
			diff = nil
		case r = <-look:
			look = make(chan answer)
		}
		if r.err == nil {
			break
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if failed++; failed == 2 {
			return nil, fmt.Errorf("無法比較快照：%w", r.err)
		}
		start()
	}
	f := &found{more: len(r.l) >= diffMax}
	return f, f.zfs(ctx, r.l, func(old, now string) string { return compareFile(a, b, old, now) })
}

func zfsLines(ctx context.Context, h Share, from, to string, count func(int)) (l []zfsLine, err error) {
	ds := h.dataset()
	args := []string{"-n", "10", "zfs", "diff", "-FH", ds + "@" + from, ds}
	if to != "" {
		args[len(args)-1] += "@" + to
	}
	msg, err := lines(ctx, "nice", args, func(s string) error {
		z, ok := parseZfsLine(s, h.path())
		if !ok || z.op == 'M' && z.kind == '/' {
			return nil
		}
		if l = append(l, z); len(l) >= diffMax {
			return errEnough
		}
		if len(l)%100 == 0 {
			count(len(l))
		}
		return nil
	})
	if err != nil && msg != "" {
		err = errors.New(msg)
	}
	return l, err
}

// lookLines finds the same by looking at every file. Files are told apart by
// their number and the time when that number was given out.
func lookLines(ctx context.Context, a, b *os.Root, count func(int)) ([]zfsLine, error) {
	k := &looker{ctx: ctx, a: a, b: b, count: count, lost: map[fileID]*sight{}, got: map[fileID]*sight{}}
	err := k.pair(".", ".")
	for err == nil {
		var x, y *sight
		for id, s := range k.lost {
			if t := k.got[id]; t != nil {
				x, y = s, t
				delete(k.lost, id)
				delete(k.got, id)
				break
			}
		}
		switch {
		case x != nil:
			err = k.add(zfsLine{op: 'R', kind: x.kind(), old: x.path, path: y.path})
			if err == nil && x.dir {
				if x.open || y.open {
					if err = k.open(k.a, x, k.lost); err == nil {
						err = k.open(k.b, y, k.got)
					}
				} else {
					err = k.pair(x.path, y.path)
				}
			}
			continue
		case err == nil:
			// A new folder may hold what was moved, and so may one that is gone.
			more := false
			if more, err = k.openAll(k.b, k.got); err == nil && !more {
				more, err = k.openAll(k.a, k.lost)
			}
			if err == nil && !more {
				for _, s := range k.lost {
					err = errors.Join(err, k.add(zfsLine{op: '-', kind: s.kind(), path: s.path}))
				}
				for _, s := range k.got {
					err = errors.Join(err, k.add(zfsLine{op: '+', kind: s.kind(), path: s.path}))
				}
				return k.l, soft(err)
			}
		}
	}
	return k.l, soft(err)
}

func soft(err error) error {
	if errors.Is(err, errEnough) {
		return nil
	}
	return err
}

type fileID struct{ ino, born uint64 }

type sight struct {
	path    string
	id      fileID
	dir     bool
	open    bool // what is inside was listed
	changed unix.StatxTimestamp
}

func (s *sight) kind() byte {
	if s.dir {
		return '/'
	}
	return 'F'
}

type looker struct {
	ctx       context.Context
	a, b      *os.Root
	count     func(int)
	l         []zfsLine
	lost, got map[fileID]*sight
}

func (k *looker) add(z zfsLine) error {
	if k.l = append(k.l, z); len(k.l) >= diffMax {
		return errEnough
	}
	if len(k.l)%500 == 0 {
		k.count(len(k.l))
	}
	return nil
}

// list reads a folder. Other file systems that are mounted in it are left out.
func (k *looker) list(r *os.Root, dir string) (map[string]*sight, error) {
	if k.ctx.Err() != nil {
		return nil, k.ctx.Err()
	}
	f, err := r.Open(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // deleted at this moment
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var here, x unix.Statx_t
	const want = unix.STATX_BASIC_STATS | unix.STATX_BTIME
	if err := unix.Statx(int(f.Fd()), "", unix.AT_EMPTY_PATH, want, &here); err != nil {
		return nil, err
	}
	names, err := f.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*sight, len(names))
	for i, n := range names {
		if i%1000 == 0 && k.ctx.Err() != nil {
			return nil, k.ctx.Err()
		}
		if hidden(n) || unix.Statx(int(f.Fd()), n, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT|unix.AT_STATX_DONT_SYNC, want, &x) != nil {
			continue
		}
		s := &sight{path: path.Join(dir, n), id: fileID{x.Ino, uint64(x.Btime.Sec)<<30 | uint64(x.Btime.Nsec)}, dir: x.Mode&unix.S_IFMT == unix.S_IFDIR, changed: x.Ctime}
		if x.Dev_major != here.Dev_major || x.Dev_minor != here.Dev_minor {
			s.id = fileID{} // something is mounted here
		}
		out[n] = s
	}
	return out, nil
}

// pair compares a folder with what it is now.
func (k *looker) pair(x, y string) error {
	p, err := k.list(k.a, x)
	if err != nil {
		return err
	}
	q, err := k.list(k.b, y)
	if err != nil {
		return err
	}
	var dirs [][2]string
	for n, s := range p {
		t := q[n]
		if t != nil && (t.id == s.id && t.dir == s.dir || t.id == fileID{}) {
			delete(q, n)
			if t.id == (fileID{}) {
				continue
			}
			if s.dir {
				dirs = append(dirs, [2]string{s.path, t.path})
			} else if s.changed != t.changed {
				z := zfsLine{op: 'M', kind: 'F', path: t.path}
				if x != y { // carried along by a folder
					z.op, z.old = 'R', s.path
				}
				if err := k.add(z); err != nil {
					return err
				}
			}
			continue
		}
		k.lost[s.id] = s
	}
	for _, t := range q {
		if t.id != (fileID{}) {
			k.got[t.id] = t
		}
	}
	for _, d := range dirs {
		if err := k.pair(d[0], d[1]); err != nil {
			return err
		}
	}
	return nil
}

func (k *looker) open(r *os.Root, s *sight, to map[fileID]*sight) error {
	if s.open {
		return nil
	}
	s.open = true
	l, err := k.list(r, s.path)
	for _, x := range l {
		if x.id != (fileID{}) {
			to[x.id] = x
		}
	}
	return err
}

func (k *looker) openAll(r *os.Root, m map[fileID]*sight) (more bool, err error) {
	if len(m) >= diffMax { // too many to list anyway
		return false, nil
	}
	var l []*sight
	for _, s := range m {
		if s.dir && !s.open {
			l = append(l, s)
		}
	}
	for _, s := range l {
		if err := k.open(r, s, m); err != nil {
			return false, err
		}
	}
	return len(l) > 0, nil
}

// zfs sorts out the lines. kind tells what changed in a file: "mod", "attr" or "".
func (f *found) zfs(ctx context.Context, l []zfsLine, kind func(old, now string) string) error {
	dirs := map[string]string{}
	for _, z := range l {
		if z.op == 'R' && z.kind == '/' {
			dirs[z.old] = z.path
		}
	}
	// A file in a renamed folder is also called renamed as soon as it changed.
	carried := func(z zfsLine) bool {
		for p := path.Dir(z.old); p != "."; p = path.Dir(p) {
			if n, ok := dirs[p]; ok {
				return n+strings.TrimPrefix(z.old, p) == z.path
			}
		}
		return false
	}
	for _, z := range l {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c := SnapChange{Path: z.path, Dir: z.kind == '/'}
		switch z.op {
		case '+':
			c.Kind = "new"
		case '-':
			c.Kind = "del"
		case 'R':
			c.Kind, c.Old = "move", z.old
			k := ""
			if !c.Dir {
				k = kind(z.old, z.path)
			}
			c.Mod = k == "mod"
			if carried(z) {
				if k == "attr" {
					f.attr++
				}
				if k != "mod" {
					continue
				}
				c.Kind, c.Mod = "mod", false
			}
		case 'M':
			if k := kind(z.path, z.path); k == "attr" {
				f.attr++
				continue
			} else if k == "" {
				continue
			}
			c.Kind = "mod"
		default:
			continue
		}
		f.add(c)
	}
	f.merge()
	return nil
}

// compareFile tells changed content from changed permissions. The NAS notes a
// fingerprint at every file, and that alone is no change.
func compareFile(a, b *os.Root, old, now string) string {
	x, e1 := a.Lstat(old)
	y, e2 := b.Lstat(now)
	if e1 != nil || e2 != nil {
		return "mod"
	}
	if x.Size() != y.Size() || !x.ModTime().Equal(y.ModTime()) || x.Mode().Type() != y.Mode().Type() {
		return "mod"
	}
	acl := [2]string{}
	if x.Mode().IsRegular() {
		var sum [2]fprint
		var ok [2]bool
		for i, r := range []*os.Root{a, b} {
			f, err := r.OpenFile([]string{old, now}[i], os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
			if err != nil {
				return "mod"
			}
			buf := make([]byte, 4096)
			if n, err := unix.Fgetxattr(int(f.Fd()), fpAttr, buf); err == nil {
				sum[i], ok[i] = parsePrint(string(buf[:n]))
			}
			if n, err := unix.Fgetxattr(int(f.Fd()), "system.posix_acl_access", buf); err == nil {
				acl[i] = string(buf[:n])
			}
			f.Close()
		}
		if ok[0] && ok[1] && sum[0].Sum != sum[1].Sum {
			return "mod" // and the time was set back
		}
	}
	p, q := x.Sys().(*syscall.Stat_t), y.Sys().(*syscall.Stat_t)
	if p.Mode != q.Mode || p.Uid != q.Uid || p.Gid != q.Gid || acl[0] != acl[1] {
		return "attr"
	}
	return ""
}

var errEnough = errors.New("enough")

// lines runs a program and hands over its output line by line. It returns what the program said about errors.
func lines(ctx context.Context, name string, args []string, fn func(string) error) (string, error) {
	return stream(ctx, name, args, func(r io.Reader) error {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			if err := fn(sc.Text()); err != nil {
				return err
			}
		}
		return sc.Err()
	})
}

func stream(ctx context.Context, name string, args []string, fn func(io.Reader) error) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
	c.WaitDelay = 5 * time.Second
	var msg bytes.Buffer
	c.Stderr = &teeWriter{w: []*bytes.Buffer{&msg}}
	r, err := c.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := c.Start(); err != nil {
		return "", err
	}
	err = fn(r)
	if err != nil {
		cancel()
	}
	e := c.Wait()
	if errors.Is(err, errEnough) {
		err, e = nil, nil
	}
	if err == nil {
		err = e
	}
	s := strings.TrimSpace(msg.String())
	if len(s) > 600 {
		s = "…" + strings.ToValidUTF8(s[len(s)-600:], "")
	}
	return s, err
}

// ---- Btrfs ----

// Commands and fields of the stream that btrfs send writes, version 1.
const (
	sMkfile, sMkdir, sMknod, sMkfifo, sMksock, sSymlink = 3, 4, 5, 6, 7, 8
	sRename, sLink, sUnlink, sRmdir                     = 9, 10, 11, 12
	sSetXattr, sRemoveXattr, sWrite, sClone, sTruncate  = 13, 14, 15, 16, 17
	sChmod, sChown, sEnd, sUpdateExtent                 = 18, 19, 21, 22

	aSize, aXattr, aPath, aPathTo, aPathLink, aOffset, aCloneLen = 4, 13, 15, 16, 17, 18, 24
)

type sendCmd struct {
	op                 uint16
	path, to, name     string
	size, offset, clen uint64
}

func readSend(r io.Reader, fn func(sendCmd) error) error {
	br := bufio.NewReaderSize(r, 256<<10)
	head := make([]byte, 17)
	if _, err := io.ReadFull(br, head); err != nil {
		return err
	}
	if string(head[:13]) != "btrfs-stream\x00" || binary.LittleEndian.Uint32(head[13:]) != 1 {
		return errors.New("看不懂 Btrfs 的回答")
	}
	for {
		h := make([]byte, 10)
		if _, err := io.ReadFull(br, h); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF // the end is a command of its own
			}
			return err
		}
		n := binary.LittleEndian.Uint32(h)
		if n > 1<<20 {
			return errors.New("看不懂 Btrfs 的回答")
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(br, b); err != nil {
			return io.ErrUnexpectedEOF
		}
		c := sendCmd{op: binary.LittleEndian.Uint16(h[4:])}
		for len(b) >= 4 {
			t, n := binary.LittleEndian.Uint16(b), int(binary.LittleEndian.Uint16(b[2:]))
			if b = b[4:]; n > len(b) {
				return errors.New("看不懂 Btrfs 的回答")
			}
			d := b[:n]
			b = b[n:]
			num := uint64(0)
			if n == 8 {
				num = binary.LittleEndian.Uint64(d)
			}
			switch t {
			case aPath:
				c.path = string(d)
			case aPathTo, aPathLink:
				c.to = string(d)
			case aXattr:
				c.name = string(d)
			case aSize:
				c.size = num
			case aOffset:
				c.offset = num
			case aCloneLen:
				c.clen = num
			}
		}
		if err := fn(c); err != nil {
			return err
		}
		if c.op == sEnd {
			return nil
		}
	}
}

// The stream is a list of steps that turn the old state into the new one, with
// names as they are at each step. sendTree follows the names, for those files
// and folders that the steps touch.
type sendTree struct {
	root *sendEnt
	inos []*sendIno
	n    int
	last *sendEnt // where only permissions were changed so far

	attr func()                         // a file got other permissions, and nothing else
	data func(old string, at, n uint64) // this part of the old file is replaced; n 0 means up to the end
	keep bool                           // remember the files, for changes
}

type sendIno struct {
	old            string // where it was, "" for new ones
	dir, mod, perm bool
	ents           []*sendEnt
	listed         bool
}

type sendEnt struct {
	up   *sendEnt
	name string
	ino  *sendIno
	kids map[string]*sendEnt // nil: this name is gone
}

func newSendTree(keep bool) *sendTree {
	t := &sendTree{keep: keep, attr: func() {}, data: func(string, uint64, uint64) {}}
	t.root = &sendEnt{ino: &sendIno{dir: true}}
	return t
}

func (e *sendEnt) path() string {
	if e.up == nil {
		return ""
	}
	return path.Join(e.up.path(), e.name)
}

func (e *sendEnt) put(k *sendEnt) {
	if e.kids == nil {
		e.kids = map[string]*sendEnt{}
	}
	e.kids[k.name], k.up = k, e
}

func (e *sendEnt) cut() { // the name is gone
	e.up.kids[e.name] = nil
	e.ino.ents = slices.DeleteFunc(e.ino.ents, func(x *sendEnt) bool { return x == e })
}

func (t *sendTree) note(i *sendIno) {
	if t.keep && !i.listed {
		i.listed = true
		t.inos = append(t.inos, i)
	}
}

func (t *sendTree) find(p string) (*sendEnt, error) {
	e := t.root
	if p == "" {
		return e, nil
	}
	for _, n := range strings.Split(p, "/") {
		k, ok := e.kids[n]
		if !ok && (e == t.root || e.ino.old != "") {
			k = &sendEnt{name: n, ino: &sendIno{old: path.Join(e.ino.old, n)}}
			k.ino.ents = []*sendEnt{k}
			e.put(k)
			t.n++
		}
		if k == nil {
			return nil, fmt.Errorf("找不到 %q", p)
		}
		if e = k; e.kids != nil {
			e.ino.dir = true
		}
	}
	return e, nil
}

// settle forgets a file whose permissions alone are different.
func (t *sendTree) settle(now *sendEnt) {
	e := t.last
	if e == nil || e == now {
		return
	}
	t.last = nil
	if i := e.ino; !i.listed && e.kids == nil && len(i.ents) == 1 && i.ents[0] == e && e.up != nil {
		if i.perm && !i.dir {
			t.attr()
		}
		delete(e.up.kids, e.name)
		t.n--
	}
}

func (t *sendTree) step(c sendCmd) error {
	switch c.op {
	case sMkfile, sMkdir, sMknod, sMkfifo, sMksock, sSymlink, sLink:
		up, err := t.find(strings.TrimPrefix(path.Dir("/"+c.path), "/"))
		if err != nil {
			return err
		}
		t.settle(up)
		k := &sendEnt{name: path.Base(c.path), ino: &sendIno{dir: c.op == sMkdir}}
		if c.op == sLink {
			o, err := t.find(c.to)
			if err != nil {
				return err
			}
			k.ino = o.ino
		}
		k.ino.ents = append(k.ino.ents, k)
		up.put(k)
		t.n++
		t.note(k.ino)
	case sRename:
		e, err := t.find(c.path)
		if err != nil {
			return err
		}
		up, err := t.find(strings.TrimPrefix(path.Dir("/"+c.to), "/"))
		if err != nil {
			return err
		}
		t.settle(e)
		e.up.kids[e.name] = nil
		e.name = path.Base(c.to)
		up.put(e)
		t.note(e.ino)
	case sUnlink, sRmdir:
		e, err := t.find(c.path)
		if err != nil {
			return err
		}
		t.settle(e)
		if e.up == nil {
			return errors.New("看不懂 Btrfs 的回答")
		}
		e.cut()
		e.ino.dir = c.op == sRmdir
		t.note(e.ino)
		if e.ino.old != "" && len(e.ino.ents) == 0 && !e.ino.dir {
			t.data(e.ino.old, 0, 0)
		}
	case sWrite, sClone, sTruncate, sUpdateExtent, sChmod, sChown, sSetXattr, sRemoveXattr:
		if strings.HasPrefix(c.name, "trusted.nas.") {
			return nil // the notes of the NAS itself
		}
		e, err := t.find(c.path)
		if err != nil {
			return err
		}
		t.settle(e)
		switch c.op {
		case sChmod, sChown, sSetXattr, sRemoveXattr:
			e.ino.perm = true
			t.last = e
			return nil
		}
		e.ino.mod = true
		t.note(e.ino)
		if e.ino.old != "" {
			switch c.op {
			case sUpdateExtent:
				t.data(e.ino.old, c.offset, max(1, c.size))
			case sClone:
				t.data(e.ino.old, c.offset, max(1, c.clen))
			case sTruncate:
				t.data(e.ino.old, c.size, 0)
			}
		}
		if !t.keep {
			t.last = e
		}
	}
	return nil
}

// changes tells what is different now. All steps must have been taken.
func (t *sendTree) changes(f *found) {
	t.settle(nil)
	for _, i := range t.inos {
		if i.old == "" {
			for _, e := range i.ents {
				f.add(SnapChange{Kind: "new", Path: e.path(), Dir: i.dir})
			}
			continue
		}
		if len(i.ents) == 0 {
			f.add(SnapChange{Kind: "del", Path: i.old, Dir: i.dir})
			continue
		}
		// The name counts as the same when only a folder above it was renamed.
		same := slices.IndexFunc(i.ents, func(e *sendEnt) bool {
			return path.Join(e.up.ino.old, e.name) == i.old && (e.up.up == nil || e.up.ino.old != "")
		})
		for n, e := range i.ents {
			switch p := e.path(); {
			case n == same || same < 0 && n == 0:
				if same >= 0 && !i.mod {
					if i.perm && !i.dir {
						t.attr()
					}
					continue
				}
				c := SnapChange{Kind: "mod", Path: p, Dir: i.dir}
				if p != i.old {
					c.Old = i.old
				}
				if same < 0 {
					c.Kind, c.Mod = "move", i.mod
				}
				f.add(c)
			default:
				f.add(SnapChange{Kind: "new", Path: p, Dir: i.dir})
			}
		}
	}
	f.merge()
}

const nowPrefix = ".now-" // a snapshot of the present, while it is compared

// btrfsSteps feeds the difference of two snapshots to the tree. An empty "to"
// means the present, which gets a snapshot for this moment.
func btrfsSteps(ctx context.Context, v Volume, h Share, from, to string, step func(sendCmd) error) error {
	b := snapPath(v, h, to)
	if to == "" {
		b = snapDir(v, h) + "/" + nowPrefix + randID(8)
		if _, err := run("btrfs", "subvolume", "snapshot", "-r", h.path(), b); err != nil {
			return err
		}
		defer run("btrfs", "subvolume", "delete", b)
	}
	msg, err := stream(ctx, "nice", []string{"-n", "10", "btrfs", "-q", "send", "--no-data", "-p", snapPath(v, h, from), b}, func(r io.Reader) error { return readSend(r, step) })
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("無法比較快照：%s", firstOf(msg, err.Error()))
	}
	return nil
}

func btrfsDiff(ctx context.Context, v Volume, h Share, from, to string, count func(int)) (*found, error) {
	f := &found{}
	t := newSendTree(true)
	t.attr = func() { f.attr++ }
	n := 0
	err := btrfsSteps(ctx, v, h, from, to, func(c sendCmd) error {
		if err := t.step(c); err != nil {
			return err
		}
		if len(t.inos) >= diffMax {
			f.more = true
			return errEnough
		}
		if n++; n%2000 == 0 {
			count(len(t.inos))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	t.changes(f)
	if root, err := os.OpenRoot(snapPath(v, h, from)); err == nil {
		defer root.Close()
		for i := range f.list { // the step says only that something was renamed
			if c := &f.list[i]; !c.Dir && (c.Kind == "move" || c.To != "") {
				x, err := root.Lstat(firstOf(c.Old, c.Path))
				c.Dir = err == nil && x.IsDir()
			}
		}
	}
	return f, nil
}

// cleanSnaps removes what a comparison left behind when the NAS was switched
// off meanwhile.
func cleanSnaps(v Volume, h Share) {
	if v.FS == "btrfs" {
		l, _ := filepath.Glob(globEscape(snapDir(v, h)) + "/" + nowPrefix + "*")
		for _, p := range l {
			run("btrfs", "subvolume", "delete", p)
		}
	}
}

// ---- the space of a snapshot on Btrfs ----

// ownBytes measures how much this snapshot alone holds.
func ownBytes(ctx context.Context, v Volume, h Share, name, next string) (int64, error) {
	ctx, end := startSnapWork(ctx, h.Name, name, next)
	defer end()
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	root, err := os.OpenRoot(snapPath(v, h, name))
	if err != nil {
		return 0, err
	}
	defer root.Close()
	sum := int64(0)
	t := newSendTree(false)
	var f *os.File // the steps of one file follow each other
	open := ""
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	t.data = func(old string, at, n uint64) {
		if f == nil || open != old {
			if f != nil {
				f.Close()
			}
			f, open = nil, old
			if i, err := root.Lstat(old); err != nil || !i.Mode().IsRegular() {
				return
			}
			if f, err = root.OpenFile(old, os.O_RDONLY|unix.O_NOFOLLOW, 0); err != nil {
				f = nil
				return
			}
		}
		if n == 0 {
			n = 1<<63 - 1 - at
		}
		sum += unshared(ctx, f, at, n)
	}
	err = btrfsSteps(ctx, v, h, name, next, t.step)
	return sum, err
}

type fiemapExtent struct {
	Logical, Physical, Length uint64
	_                         [2]uint64
	Flags                     uint32
	_                         [3]uint32
}

type fiemap struct {
	Start, Length           uint64
	Flags, Mapped, Count, _ uint32
	Extents                 [128]fiemapExtent
}

const (
	fsIocFiemap  = 0xc020660b
	extentLast   = 0x1
	extentInline = 0x200 // lives in the records of the file system
	extentShared = 0x2000
)

// unshared adds up the pieces of a part of a file that nothing else uses.
func unshared(ctx context.Context, f *os.File, at, n uint64) (sum int64) {
	end := at + n
	for at < end && ctx.Err() == nil {
		m := fiemap{Start: at, Length: end - at, Count: uint32(len(fiemap{}.Extents))}
		if _, _, e := unix.Syscall(unix.SYS_IOCTL, f.Fd(), fsIocFiemap, uintptr(unsafe.Pointer(&m))); e != 0 || m.Mapped == 0 {
			return sum
		}
		for _, x := range m.Extents[:m.Mapped] {
			a, b := max(x.Logical, at), min(x.Logical+x.Length, end)
			if b > a && x.Flags&(extentShared|extentInline) == 0 {
				sum += int64(b - a)
			}
			if x.Flags&extentLast != 0 {
				return sum
			}
		}
		l := m.Extents[m.Mapped-1]
		if l.Logical+l.Length <= at {
			return sum
		}
		at = l.Logical + l.Length
	}
	return sum
}

// snapsWithSizes is the list for the page. On Btrfs the sizes come one after
// the other, the newest first; until then the page shows that it waits.
func snapsWithSizes(share string) ([]Snap, error) {
	l, err := listSnaps(share)
	if err != nil {
		return nil, err
	}
	v, h, err := snapTarget(share)
	if err != nil || v.FS != "btrfs" {
		return l, err
	}
	snapJobs.Lock()
	defer snapJobs.Unlock()
	for i := range l {
		s, ok := snapJobs.sizes[share][l[i].Name]
		if ok {
			l[i].Size = s.size
		}
		l[i].Wait = !ok || s.old(l, i)
	}
	snapJobs.asked[share] = time.Now()
	if !snapJobs.busy[share] && slices.ContainsFunc(l, func(s Snap) bool { return s.Wait }) {
		snapJobs.busy[share] = true
		go measureSnaps(v, h)
	}
	return l, nil
}

func neighbours(l []Snap, i int) (next, prev string) {
	if i > 0 {
		next = l[i-1].Name
	}
	if i+1 < len(l) {
		prev = l[i+1].Name
	}
	return next, prev
}

// old tells whether a size has to be measured again: a snapshot next to it is
// gone, or it is the newest one and the files go on changing.
func (s snapSize) old(l []Snap, i int) bool {
	next, prev := neighbours(l, i)
	return s.next != next || s.prev != prev || (next == "" || s.early) && time.Since(s.at) > 2*time.Minute
}

// dropped waits until Btrfs has really removed what was deleted. Until then
// the kernel counts the data as used by others.
func dropped(ctx context.Context, v Volume) bool {
	snapJobs.Lock()
	ok := snapJobs.clean[v.Name]
	snapJobs.clean[v.Name] = true
	snapJobs.Unlock()
	if ok {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for _, a := range [][]string{{"filesystem", "sync"}, {"subvolume", "sync"}} {
		if _, err := stream(ctx, "btrfs", append(a, "/"+v.Name), func(r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }); err != nil {
			snapJobs.Lock()
			delete(snapJobs.clean, v.Name)
			snapJobs.Unlock()
			return false
		}
	}
	return true
}

func measureSnaps(v Volume, h Share) {
	defer func() { snapJobs.Lock(); delete(snapJobs.busy, h.Name); snapJobs.Unlock() }()
	sizeSlot <- struct{}{}
	defer func() { <-sizeSlot }()
	for {
		l, err := listSnaps(h.Name) // also stops when the folder is locked or gone
		if err != nil {
			return
		}
		snapJobs.Lock()
		wanted := time.Since(snapJobs.asked[h.Name]) < diffIdle
		at := -1
		for i := range l {
			if s, ok := snapJobs.sizes[h.Name][l[i].Name]; !ok || s.old(l, i) {
				at = i
				break
			}
		}
		snapJobs.Unlock()
		if !wanted || at < 0 {
			return
		}
		next, prev := neighbours(l, at)
		ctx, cancel := context.WithCancel(context.Background())
		go func() { // nobody looks any more
			for range time.Tick(5 * time.Second) {
				snapJobs.Lock()
				late := time.Since(snapJobs.asked[h.Name]) > diffIdle
				snapJobs.Unlock()
				if late || ctx.Err() != nil {
					cancel()
					return
				}
			}
		}()
		early := !dropped(ctx, v)
		n, err := ownBytes(ctx, v, h, l[at].Name, next)
		stopped := errors.Is(err, context.Canceled)
		cancel()
		if stopped { // a snapshot is being deleted: see what is left
			time.Sleep(time.Second)
			continue
		}
		if err != nil {
			fmt.Println("snapshot size:", h.Name, l[at].Name, err)
			n = -2
		}
		snapJobs.Lock()
		if snapJobs.sizes[h.Name] == nil {
			snapJobs.sizes[h.Name] = map[string]snapSize{}
		}
		snapJobs.sizes[h.Name][l[at].Name] = snapSize{next, prev, n, time.Now(), early}
		for k := range snapJobs.sizes[h.Name] {
			if !slices.ContainsFunc(l, func(s Snap) bool { return s.Name == k }) {
				delete(snapJobs.sizes[h.Name], k)
			}
		}
		snapJobs.Unlock()
	}
}
