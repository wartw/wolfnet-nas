package main

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func show(l []SnapChange) string {
	out := []string{}
	for _, c := range l {
		s := c.Kind + " " + c.Path
		if c.Kind == "move" {
			s = "move " + c.Old + " -> " + c.Path
			if c.Mod {
				s += " +mod"
			}
		}
		if c.To != "" {
			s += " => " + c.To
		}
		if c.Dir {
			s += "/"
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

func TestZfsDiffLines(t *testing.T) {
	kinds := map[string]string{"改過.txt": "mod", "權限": "attr", "只有指紋": "", "d2/in": "mod", "d2/same": "attr", "b2": "mod"}
	f, l := &found{}, []zfsLine{}
	for _, s := range strings.Split(`M	/	/volume1/照片/
M	F	/volume1/\0347\0205\0247\0347\0211\0207/\0346\0224\0271\0351\0201\0216.txt
M	F	/volume1/照片/權限
M	F	/volume1/照片/只有指紋
+	F	/volume1/照片/a\0040b\0011c\0012d\0134e
-	F	/volume1/照片/gone
-	/	/volume1/照片/gonedir
R	/	/volume1/照片/d1	/volume1/照片/d2
R	F	/volume1/照片/d1/in	/volume1/照片/d2/in
R	F	/volume1/照片/d1/same	/volume1/照片/d2/same
R	F	/volume1/照片/d1/out	/volume1/照片/out
R	F	/volume1/照片/b1	/volume1/照片/b2
-	F	/volume1/照片/saved.docx
R	F	/volume1/照片/.~upload-x	/volume1/照片/saved.docx
R	F	/volume1/照片/trash	/volume1/照片/#recycle/trash
+	F	/volume1/照片/.functions/f/x
+	F	/volume1/照片/.~upload-y
M	F	/volume1/照片/x/<xattrdir>/y
nonsense`, "\n") {
		if z, ok := parseZfsLine(s, "/volume1/照片"); ok && !(z.op == 'M' && z.kind == '/') {
			l = append(l, z)
		}
	}
	if err := f.zfs(context.Background(), l, func(_, now string) string { return kinds[now] }); err != nil {
		t.Fatal(err)
	}
	want := strings.Split(`mod 改過.txt
new a b	c<nl>d\e
del gone
del gonedir/
move d1 -> d2/
mod d2/in
move d1/out -> out
move b1 -> b2 +mod
mod saved.docx
del trash => #recycle/trash`, "\n")
	for i := range want {
		want[i] = strings.ReplaceAll(want[i], "<nl>", "\x01")
	}
	slices.Sort(want)
	if got := strings.ReplaceAll(show(f.list), "c\nd", "c\x01d"); got != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", got, strings.Join(want, "\n"))
	}
	if f.attr != 2 {
		t.Errorf("attr %d", f.attr)
	}
}

func TestSendTree(t *testing.T) {
	r := newSendTree(true)
	f, data := &found{}, []string{}
	r.attr = func() { f.attr++ }
	r.data = func(old string, at, n uint64) { data = append(data, fmt.Sprint(old, " ", at, " ", n)) }
	for _, c := range []sendCmd{ // as the kernel writes them
		{op: sRename, path: "a b/c", to: "top"}, {op: sRename, path: "del", to: "o259-8-0"}, {op: sRename, path: "ren", to: "ren2"},
		{op: sSetXattr, path: "top/f", name: "trusted.nas.fp"}, {op: sLink, path: "big.old", to: "big"}, {op: sUnlink, path: "big"},
		{op: sUpdateExtent, path: "big.old", offset: 5, size: 7}, {op: sUnlink, path: "o259-8-0/1"}, {op: sRmdir, path: "o259-8-0"},
		{op: sUpdateExtent, path: "ren2/k", size: 8}, {op: sChmod, path: "ren2/k"}, {op: sChmod, path: "p"}, {op: sSetXattr, path: "p", name: "user.x"}, {op: sChown, path: "q"},
		{op: sMkdir, path: "o268-9-0"}, {op: sRename, path: "o268-9-0", to: "n"}, {op: sMkfile, path: "o269-9-0"}, {op: sRename, path: "o269-9-0", to: "n/1"}, {op: sUpdateExtent, path: "n/1", size: 3}, {op: sChown, path: "n/1"},
		{op: sMkfile, path: "o270-9-0"}, {op: sRename, path: "o270-9-0", to: "big"}, {op: sTruncate, path: "s", size: 9}, {op: sEnd},
	} {
		if err := r.step(c); err != nil {
			t.Fatal(err)
		}
	}
	r.changes(f)
	want := "del del/\ndel del/1\nmod ren2/k\nmod s\nmove a b/c -> top\nmove big -> big.old +mod\nmove ren -> ren2/\nnew big\nnew n/\nnew n/1"
	if got := show(f.list); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if f.attr != 2 {
		t.Errorf("attr %d, want 2", f.attr)
	}
	if got := strings.Join(data, ","); got != "big 5 7,del/1 0 0,ren/k 0 8,s 9 0" {
		t.Error(got)
	}
	if r.root.kids["p"] != nil || r.root.kids["q"] != nil {
		t.Error("files with other permissions stay in memory")
	}
}

// The rest needs a real Btrfs: NAS_BTRFS=/mount go test -run Btrfs (as root).

type fakeShare struct {
	t    *testing.T
	v    Volume
	h    Share
	rnd  *rand.Rand
	next int
}

func newFakeShare(t *testing.T) *fakeShare {
	m := os.Getenv("NAS_BTRFS")
	if m == "" {
		t.Skip("NAS_BTRFS is not set")
	}
	s := &fakeShare{t: t, v: Volume{Name: strings.TrimPrefix(m, "/"), FS: "btrfs"}, rnd: rand.New(rand.NewSource(time.Now().UnixNano()))}
	s.h = Share{Name: "t" + randID(6), Volume: s.v.Name}
	s.sh("btrfs", "subvolume", "create", s.h.path())
	os.MkdirAll(snapDir(s.v, s.h), 0o755)
	t.Cleanup(func() {
		l, _ := filepath.Glob(snapDir(s.v, s.h) + "/*")
		for _, p := range append(l, s.h.path()) {
			s.sh("btrfs", "subvolume", "delete", p)
		}
		os.Remove(snapDir(s.v, s.h))
	})
	return s
}

func (s *fakeShare) sh(a ...string) string {
	b, err := exec.Command(a[0], a[1:]...).CombinedOutput()
	if err != nil {
		s.t.Fatal(a, err, string(b))
	}
	return string(b)
}

func (s *fakeShare) snap(n string) {
	s.sh("btrfs", "subvolume", "snapshot", "-r", s.h.path(), snapDir(s.v, s.h)+"/"+n)
}

func (s *fakeShare) write(p string, n int) {
	b := make([]byte, n)
	s.rnd.Read(b)
	if err := os.WriteFile(s.h.path()+"/"+p, b, 0o644); err != nil {
		s.t.Fatal(err)
	}
}

type looked struct {
	ino  uint64
	dir  bool
	body string
}

func tree(t *testing.T, root string) map[string]looked {
	m := map[string]looked{}
	filepath.Walk(root, func(p string, i os.FileInfo, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if p == root {
			return nil
		}
		b := []byte{}
		if !i.IsDir() {
			b, _ = os.ReadFile(p)
		}
		rel, _ := filepath.Rel(root, p)
		m[rel] = looked{inodeOf(i), i.IsDir(), string(b)}
		return nil
	})
	return m
}

func inodeOf(i os.FileInfo) uint64 { return i.Sys().(*syscall.Stat_t).Ino }

// Random work in a folder, and what the comparison says against what a look at every file says.
func TestBtrfsDiffRandom(t *testing.T) {
	for range 8 {
		s := newFakeShare(t)
		names := []string{"a", "b", "c d", "e\nf", "中文", "x"}
		var dirs, files []string
		scan := func() {
			dirs, files = []string{"."}, nil
			for p, x := range tree(t, s.h.path()) {
				if x.dir {
					dirs = append(dirs, p)
				} else {
					files = append(files, p)
				}
			}
			slices.Sort(dirs)
			slices.Sort(files)
		}
		pick := func(l []string) string { return l[s.rnd.Intn(len(l))] }
		work := func(n int) {
			for range n {
				scan()
				at := s.h.path() + "/"
				p := filepath.Join(pick(dirs), pick(names))
				switch k := s.rnd.Intn(10); {
				case k < 3:
					if i, err := os.Lstat(at + p); err != nil || !i.IsDir() {
						s.write(p, 1+s.rnd.Intn(20000))
					}
				case k < 5:
					os.Mkdir(at+p, 0o755)
				case k < 8: // rename a file or a folder
					if l := append(slices.Clone(dirs[1:]), files...); len(l) > 0 {
						os.Rename(at+pick(l), at+p)
					}
				case k == 8 && len(files) > 0:
					os.Remove(at + pick(files))
				case k == 9 && len(dirs) > 1 && s.rnd.Intn(3) == 0:
					os.RemoveAll(at + pick(dirs[1:]))
				}
			}
		}
		work(40)
		s.snap("A")
		work(25)
		s.snap("B")
		f, err := btrfsDiff(t.Context(), s.v, s.h, "A", "B", func(int) {})
		if err != nil {
			t.Fatal(err)
		}
		// The look at every file, which stands in for a slow "zfs diff", must find the same.
		ra, _ := os.OpenRoot(snapDir(s.v, s.h) + "/A")
		rb, _ := os.OpenRoot(snapDir(s.v, s.h) + "/B")
		l, err := lookLines(t.Context(), ra, rb, func(int) {})
		g := &found{}
		if err == nil {
			err = g.zfs(t.Context(), l, func(old, now string) string { return compareFile(ra, rb, old, now) })
		}
		ra.Close()
		rb.Close()
		if err != nil || show(g.list) != show(f.list) {
			t.Fatalf("the look at all files found (%v)\n%s\n\nbtrfs send found\n%s", err, show(g.list), show(f.list))
		}
		a, b := tree(t, snapDir(s.v, s.h)+"/A"), tree(t, snapDir(s.v, s.h)+"/B")
		// Taking the changes to the names of A must give those of B.
		at := map[uint64]string{}
		for p, x := range b {
			at[x.ino] = p
		}
		got := map[string]SnapChange{}
		for _, c := range f.list {
			if _, twice := got[c.Path+"\x00"+c.Kind]; twice {
				t.Error("twice:", c)
			}
			got[c.Path+"\x00"+c.Kind] = c
			if x := map[bool]looked{true: a[firstOf(c.Old, c.Path)], false: b[c.Path]}[c.Kind == "del" || c.Kind == "move"]; x.dir != c.Dir {
				t.Errorf("folder or not: %+v", c)
			}
		}
		has := func(k, p string) bool { _, ok := got[p+"\x00"+k]; delete(got, p+"\x00"+k); return ok }
		for p, x := range b {
			y, same := a[p]
			was := ""
			for q, z := range a {
				if z.ino == x.ino && z.dir == x.dir {
					was = q
				}
			}
			switch {
			case was == p:
				if has("mod", p) != (y.body != x.body) {
					t.Errorf("%q: changed %v", p, y.body != x.body)
				}
			case was != "":
				// Carried along by a folder?
				par, wasPar := filepath.Dir(p), filepath.Dir(was)
				if filepath.Base(p) == filepath.Base(was) && par != "." && wasPar != "." && a[wasPar].ino == b[par].ino {
					if has("mod", p) != (a[was].body != x.body) {
						t.Errorf("%q in a renamed folder", p)
					}
				} else if c := got[p+"\x00move"]; !has("move", p) || c.Old != was || c.Mod != (a[was].body != x.body) {
					t.Errorf("%q moved from %q: %+v", p, was, c)
				}
			case same && !x.dir && !y.dir && at[y.ino] == "":
				if !has("mod", p) {
					t.Errorf("%q replaced", p)
				}
			default:
				if !has("new", p) {
					t.Errorf("%q is new", p)
				}
			}
		}
		for p, x := range a {
			if n, ok := at[x.ino]; ok && b[n].dir == x.dir {
				continue
			}
			if y, ok := b[p]; ok && !y.dir && !x.dir && !slices.ContainsFunc(f.list, func(c SnapChange) bool { return c.Kind == "move" && c.Path == p }) {
				continue // replaced, seen above
			}
			if !has("del", p) {
				t.Errorf("%q is gone", p)
			}
		}
		for _, c := range got {
			t.Errorf("wrong: %+v", c)
		}
		if t.Failed() {
			t.Fatal(show(f.list))
		}
	}
}

// What a snapshot is said to hold must be what its deletion frees.
func TestBtrfsOwnBytes(t *testing.T) {
	s := newFakeShare(t)
	free := func() int64 {
		s.sh("btrfs", "filesystem", "sync", "/"+s.v.Name)
		s.sh("btrfs", "subvolume", "sync", "/"+s.v.Name)
		s.sh("sync")
		var x syscall.Statfs_t
		syscall.Statfs("/"+s.v.Name, &x)
		return int64(x.Bfree) * x.Bsize
	}
	const mb = 1 << 20
	s.write("big", 30*mb)
	s.write("gone", 5*mb)
	s.write("stay", 5*mb)
	s.snap("s1")
	os.Remove(s.h.path() + "/gone")
	s.write("only2", 7*mb)
	s.snap("s2")
	os.Remove(s.h.path() + "/only2")
	s.write("big", 30*mb)
	s.snap("s3")
	s.write("stay", 4*mb)
	want := map[string]int64{"s1": 5 * mb, "s2": 7 * mb, "s3": 0}
	for n, next := range map[string]string{"s1": "s2", "s2": "s3", "s3": ""} {
		if got, err := ownBytes(t.Context(), s.v, s.h, n, next); err != nil || got != want[n] {
			t.Errorf("%s: %d MB, want %d (%v)", n, got/mb, want[n]/mb, err)
		}
	}
	before := free()
	s.sh("btrfs", "subvolume", "delete", snapDir(s.v, s.h)+"/s2")
	delete(snapJobs.clean, s.v.Name) // as deleteSnap does
	if !dropped(t.Context(), s.v) {
		t.Error("the deletion was not waited for")
	}
	if got, _ := ownBytes(t.Context(), s.v, s.h, "s1", "s3"); got != 35*mb { // big was shared with s2 only
		t.Errorf("s1 after s2 is gone: %d MB", got/mb)
	}
	if d := free() - before; d < 7*mb-mb/2 || d > 7*mb+mb {
		t.Errorf("deleting s2 freed %d MB", d/mb)
	}
	if l, _ := filepath.Glob(snapDir(s.v, s.h) + "/" + nowPrefix + "*"); len(l) > 0 {
		t.Error("left behind:", l)
	}
}
