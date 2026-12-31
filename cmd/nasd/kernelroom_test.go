package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	k155 = "6.8.0-155-generic"
	k160 = "6.8.0-160-generic"
	k163 = "6.8.0-163-generic"
	k170 = "6.8.0-170-generic"
)

func TestKernelOrder(t *testing.T) {
	for _, c := range [][2]string{{k163, k155}, {"6.8.0-1000-generic", k163}, {"7.0.0-14-generic", k163}, {"6.17.0-42-generic", k163}} {
		if !newerKernel(c[0], c[1]) || newerKernel(c[1], c[0]) || newerKernel(c[0], c[0]) {
			t.Error(c)
		}
	}
	ks := parseKernels(`linux-base installed 100
linux-image-6.8.0-163-generic half-configured 10
linux-image-6.8.0-155-generic installed 10
linux-image-6.8.0-155-lowlatency config-files 10
linux-image-6.8.0-31-generic not-installed 10
linux-image-virtual installed 1
linux-headers-6.8.0-155 installed 5
linux-headers-6.8.0-155-generic installed 5
linux-headers-6.8.0-163 installed 5
linux-image-6.8.0-163-lowlatency installed 10
linux-modules-6.8.0-163-lowlatency installed 10
`, []string{"linux-image-virtual", "linux-image-6.8.0-163-lowlatency"})
	if len(ks) != 3 || ks[0].Rel != k155 || strings.Join(ks[0].Pkgs, " ") != "linux-image-6.8.0-155-generic linux-headers-6.8.0-155 linux-headers-6.8.0-155-generic" || ks[0].Disk != 20<<10 || !ks[0].Ready || ks[0].Mine {
		t.Fatalf("%+v", ks)
	}
	// Two kernels share linux-headers-6.8.0-163, so it belongs to neither.
	if ks[1].Rel != k163 || ks[1].Ready || len(ks[1].Pkgs) != 1 || !ks[2].Mine || len(ks[2].Pkgs) != 2 {
		t.Fatalf("%+v", ks)
	}
}

func TestOldKernels(t *testing.T) {
	mk := func(rels ...string) (l []kernel) {
		for _, r := range rels {
			l = append(l, kernel{Rel: strings.TrimRight(r, "!*"), Ready: !strings.HasSuffix(r, "!"), Mine: strings.HasSuffix(r, "*")})
		}
		return
	}
	for _, c := range []struct {
		ks                 []kernel
		run, started, want string
	}{
		{mk(k155), k155, "", " |"},
		{mk(k155, k160), k160, "", " |" + k155},                                   // the one before stays in reserve
		{mk(k155, k160), k155, "", " |"},                                          // a new one waits for the restart
		{mk(k155, k160, k163), k163, "", k155 + " |" + k160},                      //
		{mk(k155, k160, k163), k163, k155 + " " + k163, k160 + " |" + k155},       // 160 never ran
		{mk(k155, k160, k163, k170), k160, k155 + " " + k160, k163 + " |" + k155}, // 163 is replaced before it ran
		{mk(k155, k160+"!", k163), k163, "", k160 + " |" + k155},                  // 160 is not complete
		{mk(k155, k160, k163, k170+"!"), k163, "", k155 + " |" + k160},            // 170 is just being installed
		{mk(k155+"*", k160, k163), k163, "", " |" + k160},                         // installed by hand
		{mk(k155, k160, k163), "6.8.0-1-own", "", " |"},                           // nobody knows what runs
		{mk(k155+"!", k160+"!", k163), k163, "", k155 + " " + k160 + " |"},
		{nil, k163, "", " |"},
	} {
		old, spare := oldKernels(c.ks, c.run, strings.Fields(c.started))
		got := ""
		for _, k := range old {
			got += k.Rel + " "
		}
		got = strings.TrimSpace(got) + " |"
		if spare != nil {
			got += spare.Rel
		}
		if got != c.want {
			t.Errorf("%v running %s: %q, want %q", c.ks, c.run, got, c.want)
		}
	}
}

func TestStartedKernels(t *testing.T) {
	stateDir = t.TempDir()
	for _, r := range []string{k155, k155, k160, k155, "", k163} {
		noteKernel(r)
	}
	if l := startedKernels(); !slices.Equal(l, []string{k160, k155, k163}) {
		t.Fatal(l)
	}
}

func TestParseSim(t *testing.T) {
	l := parseSim(`NOTE: This is only a simulation!
Inst libc6 [2.39-0ubuntu8.13] (2.39-0ubuntu8.14 Ubuntu:24.04/noble-updates, Ubuntu:24.04/noble-security [amd64])
Inst linux-image-6.8.0-163-generic (6.8.0-163.163 Ubuntu:24.04/noble-updates [amd64])
Inst linux-virtual [6.8.0-155.155] (6.8.0-163.163 Ubuntu:24.04/noble-updates [amd64]) []
Conf libc6 (2.39-0ubuntu8.14 Ubuntu:24.04/noble-updates, Ubuntu:24.04/noble-security [amd64])
`)
	if len(l) != 3 || l[0] != (simPkg{"libc6", "2.39-0ubuntu8.13", "2.39-0ubuntu8.14"}) || l[1] != (simPkg{"linux-image-6.8.0-163-generic", "", "6.8.0-163.163"}) || newKernelIn(l) != k163 {
		t.Fatalf("%q", l)
	}
	for n, w := range map[string]bool{"linux-virtual": true, "linux-headers-generic-hwe-24.04": true, "linux-tools-common": true, "linux-libc-dev": false, "linux-firmware": false, "linux-base": false, "libc6": false} {
		if kernelPkg(n) != w {
			t.Error(n)
		}
	}
}

// fakeBox is a NAS on Ubuntu 24.04 with the given kernels, where apt and dpkg
// only move files and lines. An update of linux-virtual brings 6.8.0-163.
type fakeBox struct {
	t    *testing.T
	dir  string
	boot int64 // MB of /boot; 0: no partition of its own
	root int64
	node int64
}

func newBox(t *testing.T, boot, root int64, kernels ...string) *fakeBox {
	d := t.TempDir()
	x := &fakeBox{t, d, boot, root, 1e6}
	stateDir = filepath.Join(d, "state")
	was := []string{bootDir, dpkgInfo, os.Getenv("PATH")}
	bootDir, dpkgInfo = d+"/boot", d+"/info"
	spaceOf = func(p string) (space, error) {
		if p == bootDir && x.boot > 0 {
			f := x.boot<<20 - x.used()
			return space{2, f - f/20, 1e4, f, x.used()}, nil
		}
		f := x.root << 20
		if x.boot == 0 {
			f -= x.used()
		}
		return space{1, f, x.node, f, 0}, nil
	}
	t.Cleanup(func() {
		bootDir, dpkgInfo, spaceOf = was[0], was[1], readSpace
		alertMu.Lock()
		delete(alerted, "room")
		alertMu.Unlock()
	})
	for _, s := range []string{"boot", "info", "state", "bin"} {
		os.MkdirAll(d+"/"+s, 0o755)
	}
	x.put("calls", "")
	x.put("dpkg", "linux-virtual installed 18\nlinux-libc-dev installed 1\n")
	x.put("info/mdadm.postinst", "#!/bin/sh\nupdate-initramfs -u\n")
	x.put("info/bash.postinst", "#!/bin/sh\n# no update-initramfs here\n")
	for _, k := range kernels {
		x.kernel(k)
	}
	x.bin("dpkg-query", `case "$*" in *linux-*Status*|*Status*linux-*) cat $D/dpkg;; *) echo "Installed-Size: 1000";; esac`)
	x.bin("apt-mark", `case $1 in showmanual) echo linux-virtual; cat $D/manual 2>/dev/null;; showhold) ;; *) echo "apt-mark $*" >> $D/calls;; esac; true`)
	x.bin("dpkg", `[ "$1" = --audit ] && cat $D/audit 2>/dev/null; true`)
	x.bin("apt-cache", `case $1 in policy) echo "  Candidate: (none)";; *) shift 2; for p; do echo "Package: $p"; case $p in linux-image-*) echo "Size: 200000000"; echo "Installed-Size: 300000";; *) echo "Size: 1000000"; echo "Installed-Size: 1200";; esac; echo; done;; esac`)
	x.bin("apt-get", `[ "$1" = clean ] && { echo "apt-get clean" >> $D/calls; exit; }
for p; do case $p in -*|install|clean) ;; linux-virtual) echo "Inst linux-image-6.8.0-163-generic (6.8.0-163.163 Ubuntu [amd64])"; echo "Inst linux-virtual [1] (2 Ubuntu [amd64])";; *) echo "Inst $p [1] (2 Ubuntu [amd64])";; esac; done`)
	x.bin("systemd-run", `while [ "${1#--}" != "$1" ]; do shift; done; echo "$*" >> $D/calls
[ "$1 $2" = "dpkg --purge" ] || exit 0; [ ! -e $D/locked ] || exit 2; shift 2
for p; do grep -v "^$p " $D/dpkg > $D/dpkg2; mv $D/dpkg2 $D/dpkg; case $p in linux-image-*) rm $D/boot/*-${p#linux-image-};; esac; done`)
	t.Setenv("PATH", d+"/bin:"+was[2])
	return x
}

func (x *fakeBox) put(name, s string) {
	if err := os.WriteFile(filepath.Join(x.dir, name), []byte(s), 0o644); err != nil {
		x.t.Fatal(err)
	}
}
func (x *fakeBox) bin(name, s string) {
	x.put("bin/"+name, "#!/bin/bash\nD="+x.dir+"\n"+s+"\n")
	os.Chmod(x.dir+"/bin/"+name, 0o755)
}
func (x *fakeBox) file(name string, mb int64) {
	x.put("boot/"+name, "")
	if err := os.Truncate(x.dir+"/boot/"+name, mb<<20); err != nil {
		x.t.Fatal(err)
	}
}

// kernel takes 140 MB of /boot, and the next one needs 270.
func (x *fakeBox) kernel(rel string) {
	x.file("vmlinuz-"+rel, 40)
	x.file("initrd.img-"+rel, 100)
	b, _ := os.ReadFile(x.dir + "/dpkg")
	x.put("dpkg", string(b)+fmt.Sprintf("linux-image-%s installed 300000\nlinux-modules-%s installed 100\n", rel, rel))
}
func (x *fakeBox) used() (n int64) {
	es, _ := os.ReadDir(x.dir + "/boot")
	for _, e := range es {
		i, _ := e.Info()
		n += i.Size()
	}
	return
}
func (x *fakeBox) calls() string {
	b, _ := os.ReadFile(x.dir + "/calls")
	x.put("calls", "")
	return string(b)
}
func (x *fakeBox) has(rel string) bool { return exists(x.dir + "/boot/vmlinuz-" + rel) }

func TestInstallParts(t *testing.T) {
	old := runningName
	runningName = func() string { return k160 }
	defer func() { runningName = old }()
	log := func(string) {}
	all := []string{"bash", "mdadm", "linux-virtual"}
	inst := func(l ...string) string { return "install --only-upgrade " + strings.Join(l, " ") + "\n" }

	x := newBox(t, 2000, 9000, k155, k160)
	held, why, err := installParts(all, log)
	if c := x.calls(); err != nil || held != nil || why != "" || !strings.Contains(c, inst("bash", "mdadm")) || !strings.Contains(c, inst("linux-virtual")) || strings.Contains(c, "purge") {
		t.Fatal("enough room:", held, why, err, c)
	}

	// 500 - 280 is too little for the next one, but not without 155.
	x = newBox(t, 500, 9000, k155, k160)
	held, why, err = installParts(all, log)
	if c := x.calls(); err != nil || held != nil || why != "" || !strings.Contains(c, "dpkg --purge linux-image-6.8.0-155-generic linux-modules-6.8.0-155-generic\n") || !strings.Contains(c, inst("linux-virtual")) || x.has(k155) || !x.has(k160) {
		t.Fatal("room after removing:", held, why, err, c)
	}

	// Not even then: the last reserve stays, and the others are installed.
	x = newBox(t, 430, 9000, k155, k160)
	held, why, err = installParts(all, log)
	if c := x.calls(); err != nil || !slices.Equal(held, []string{"linux-virtual"}) || !strings.Contains(why, "開機分割區剩下") || !strings.Contains(c, inst("bash", "mdadm")) || strings.Contains(c, "purge") || strings.Contains(c, "linux-virtual") {
		t.Fatal("too small:", held, why, err, c)
	}
	checkRoom(held, why)
	if r := updateStatus().Room; r.Error != why || r.Boot == nil || r.Boot.Free >= r.Boot.Need || r.Root.Free < r.Root.Need || !strings.Contains(strings.Join(eventTexts(), "\n"), "核心更新暫停，因為空間不足。"+why+"其他更新照常安裝。") {
		t.Fatalf("%+v %q", r, eventTexts())
	}

	// No room for a new initrd either: what makes one has to wait too.
	x = newBox(t, 330, 9000, k160)
	x.file("other", 100)
	held, _, err = installParts(all, log)
	if c := x.calls(); err != nil || !slices.Equal(held, []string{"mdadm", "linux-virtual"}) || !strings.Contains(c, inst("bash")) || strings.Contains(c, "mdadm") {
		t.Fatal("no room for an initrd:", held, err, c)
	}

	// Another apt is at work: nothing is removed, and the kernel waits.
	x = newBox(t, 500, 9000, k155, k160)
	x.put("locked", "")
	held, why, err = installParts([]string{"linux-virtual"}, log)
	if c := x.calls(); err != nil || len(held) != 1 || why == "" || !x.has(k155) || strings.Contains(c, "install") {
		t.Fatal("locked:", held, why, err, c)
	}

	// /boot on the system disk.
	x = newBox(t, 0, 9000, k155, k160)
	if held, why, err = installParts(all, log); err != nil || held != nil || strings.Contains(x.calls(), "purge") {
		t.Fatal("one disk:", held, why, err)
	}
	x = newBox(t, 0, 1200, k160)
	held, why, err = installParts(all, log)
	if c := x.calls(); err != nil || !slices.Contains(held, "linux-virtual") || !strings.Contains(why, "系統碟剩下") || !strings.Contains(c, "apt-get clean") || strings.Contains(why, "開機分割區") {
		t.Fatal("full disk:", held, why, err, c)
	}

	// Too many files.
	x = newBox(t, 2000, 9000, k160)
	x.put("info/linux-image-"+k160+".list", strings.Repeat("/x\n", 5000))
	x.node = 4000
	held, why, err = installParts(all, log)
	if err != nil || !slices.Equal(held, []string{"linux-virtual"}) || !strings.Contains(why, "還能放 4000 個，更新核心需要 5000 個") {
		t.Fatal("inodes:", held, why, err)
	}
}

func TestTidyKernels(t *testing.T) {
	old := runningName
	runningName = func() string { return k163 }
	defer func() { runningName = old }()
	x := newBox(t, 2000, 9000, k155, k160, k163)
	x.put("manual", "linux-modules-extra-"+k155+"\n")
	tidyKernels(func(string) {})
	if c := x.calls(); !strings.Contains(c, "apt-mark auto linux-modules-extra-"+k155) || x.has(k155) || !x.has(k160) || !x.has(k163) {
		t.Fatal(c)
	}
	x = newBox(t, 2000, 9000, k155, k160, k163)
	x.put("audit", "half installed\n")
	if tidyKernels(func(string) {}); !x.has(k155) {
		t.Fatal("removed while a package was broken")
	}
	// The repair makes room itself.
	x = newBox(t, 440, 9000, k155, k160, k163)
	x.file("initrd.img-"+k163+".new", 5)
	x.file("initrd.img-"+k155+".new", 1)
	x.file("initrd.img-"+k155+".dpkg-bak", 0)
	x.file("initrd.img-gone.dpkg-bak", 0)
	was := time.Now().Add(-3 * time.Hour)
	for _, f := range []string{k155 + ".new", k155 + ".dpkg-bak", "gone.dpkg-bak"} {
		os.Chtimes(x.dir+"/boot/initrd.img-"+f, was, was)
	}
	defer func() {
		if exists(x.dir+"/boot/initrd.img-"+k155+".new") || exists(x.dir+"/boot/initrd.img-"+k155+".dpkg-bak") || !exists(x.dir+"/boot/initrd.img-gone.dpkg-bak") {
			t.Error("leftovers")
		}
	}()
	if healRoom(func(string) {}); x.has(k155) || x.has(k160) || !x.has(k163) || !exists(x.dir+"/boot/initrd.img-"+k163+".new") {
		t.Fatal(x.calls())
	}
}

func TestLackText(t *testing.T) {
	old := runningName
	runningName = func() string { return k160 }
	defer func() { runningName = old }()
	ks := func(l ...kernel) []kernel { return l }
	a, b := kernel{Rel: k160, Ready: true, Boot: 140 << 20, Initrd: 100 << 20}, kernel{Rel: k163, Ready: true, Boot: 140 << 20, Initrd: 100 << 20}
	newBox(t, 500, 9000)
	short := []lack{{Boot: true, Free: 200e6, Need: 300e6}}
	if s := lackText(short, ks(a, b)); !strings.Contains(s, "自動重新開機後") {
		t.Error(s)
	}
	st.Updates.NoReboot = true
	defer func() { st.Updates.NoReboot = false }()
	if s := lackText(short, ks(a, b)); s != "開機分割區剩下 200 MB，更新核心需要 300 MB。請先重新開機，換成已經裝好的新核心，NAS 就能移除舊核心。" {
		t.Error(s)
	}
	if s := lackText(short, ks(a)); !strings.Contains(s, "要重新安裝系統才能變大") {
		t.Error(s)
	}
	x := newBox(t, 500, 9000)
	x.file("movie", 200)
	if s := lackText(short, ks(a)); !strings.Contains(s, "重新安裝") {
		t.Error(s) // the kernel is not in the box, but counts
	}
	x.file("movie", 400)
	if s := lackText(short, ks(a)); !strings.Contains(s, "另外有 251 MB 不屬於核心的檔案") {
		t.Error(s)
	}
	newBox(t, 500, 9000)
	m := kernel{Rel: k155, Mine: true}
	if s := lackText(short, ks(m, a)); !strings.Contains(s, "請自行移除："+k155) {
		t.Error(s)
	}
	if s := lackText([]lack{{Free: 1e9, Need: 2e9}}, ks(a)); !strings.Contains(s, "清出系統碟的空間") {
		t.Error(s)
	}
}

func TestInitrdIntact(t *testing.T) {
	if _, err := exec.LookPath("zstd"); err != nil {
		t.Skip("no zstd")
	}
	cpio := func(files ...string) []byte {
		var b bytes.Buffer
		for _, name := range append(files, "TRAILER!!!") {
			data := ""
			if name != "TRAILER!!!" {
				data = "content of " + name
			}
			fmt.Fprintf(&b, "070701%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X", 1, 0100644, 0, 0, 1, 0, len(data), 0, 0, 0, 0, len(name)+1, 0)
			b.WriteString(name + "\x00")
			for b.Len()%4 != 0 {
				b.WriteByte(0)
			}
			b.WriteString(data)
			for b.Len()%4 != 0 {
				b.WriteByte(0)
			}
		}
		return b.Bytes()
	}
	main := cpio("init", "bin/sh", "etc/fstab")
	main = append(main, bytes.Repeat([]byte("x"), 300000)...) // something to cut
	c := exec.Command("zstd", "-q", "-c")
	c.Stdin = bytes.NewReader(main)
	z, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	early := append(cpio("kernel/x86/microcode/GenuineIntel.bin"), make([]byte, 512)...)
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, b, 0o644)
		return p
	}
	for _, x := range []struct {
		name string
		b    []byte
		ok   bool
	}{
		{"whole", append(slices.Clone(early), z...), true},
		{"cut", append(slices.Clone(early), z[:len(z)-40]...), false},
		{"only cpio", main[:len(cpio("init", "bin/sh", "etc/fstab"))], true},
		{"cpio cut", early[:200], false},
		{"empty", nil, true},
	} {
		if got := initrdIntact(write(x.name, x.b)); got != x.ok {
			t.Errorf("%s: %v", x.name, got)
		}
	}
	if initrdIntact(filepath.Join(dir, "missing")) {
		t.Error("missing file")
	}
}
