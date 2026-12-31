package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

/*
Room for kernels

A kernel that does not fit into /boot stops in the middle of its installation,
and from then on apt refuses every other package. So nasd looks first: what an
update writes, to which file system, and whether that fits. Old kernels are
removed, but never the one that runs, the newest, or the last one that is known
to start. When it still does not fit, only the kernel waits and a person is
told; the other fixes are installed.
*/

// Changed only by tests.
var (
	bootDir     = "/boot"
	dpkgInfo    = "/var/lib/dpkg/info"
	unattended  = "/usr/bin/unattended-upgrade"
	unattendCfg = "/etc/apt/apt.conf.d/96nas-kernel"
	spaceOf     = readSpace
	runningName = runningKernel
)

// RoomState is what the page shows.
type RoomState struct {
	Error string   `json:"error"` // why the next kernel does not fit, and what helps
	Held  []string `json:"held"`  // updates that wait for room
	Boot  *Space   `json:"boot"`  // nil when /boot is on the system disk
	Root  *Space   `json:"root"`
}

type Space struct {
	Free int64 `json:"free"`
	Need int64 `json:"need"`
}

// ---- the kernels that are installed ----

type kernel struct {
	Rel    string
	Pkgs   []string // everything that belongs to this version only
	Boot   int64    // bytes in /boot, with the initrd
	Initrd int64
	Disk   int64 // bytes of its packages
	Files  int64
	Extra  bool // with the modules of kernelExtras
	Ready  bool // complete, so it can start
	Mine   bool // somebody installed this very version or holds it
}

var reKernelImage = regexp.MustCompile(`^linux-image-(?:unsigned-)?(\d+\.\d+\.\d+-\d+-[a-z0-9]+)$`)

// newerKernel compares 6.8.0-155-generic by its numbers.
func newerKernel(a, b string) bool {
	num := func(s string) (l []int) {
		for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == '.' || r == '-' }) {
			n, err := strconv.Atoi(f)
			if err != nil {
				break
			}
			l = append(l, n)
		}
		return
	}
	if c := slices.Compare(num(a), num(b)); c != 0 {
		return c > 0
	}
	return a > b
}

// parseKernels reads lines "package status KiB". The oldest kernel is first.
func parseKernels(dpkg string, manual []string) []kernel {
	type pkg struct {
		name, status string
		kib          int64
	}
	var ps []pkg
	ks := []kernel{}
	for _, l := range strings.Split(dpkg, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || f[1] == "not-installed" || f[1] == "config-files" {
			continue
		}
		p := pkg{name: f[0], status: f[1]}
		if len(f) > 2 {
			p.kib, _ = strconv.ParseInt(f[2], 10, 64)
		}
		ps = append(ps, p)
		if m := reKernelImage.FindStringSubmatch(p.name); m != nil && !slices.ContainsFunc(ks, func(k kernel) bool { return k.Rel == m[1] }) {
			ks = append(ks, kernel{Rel: m[1], Ready: p.status == "installed", Mine: slices.Contains(manual, p.name)})
		}
	}
	abi := func(rel string) string { return rel[:strings.LastIndexByte(rel, '-')] }
	for i := range ks {
		k := &ks[i]
		alone := !slices.ContainsFunc(ks, func(o kernel) bool { return o.Rel != k.Rel && abi(o.Rel) == abi(k.Rel) })
		for _, p := range ps {
			if strings.HasSuffix(p.name, "-"+k.Rel) || alone && strings.HasSuffix(p.name, "-"+abi(k.Rel)) {
				k.Pkgs = append(k.Pkgs, p.name)
				k.Extra = k.Extra || strings.HasPrefix(p.name, extraPkg)
				k.Disk += p.kib << 10
			}
		}
	}
	slices.SortFunc(ks, func(a, b kernel) int {
		if newerKernel(a.Rel, b.Rel) {
			return 1
		}
		return -1
	})
	return ks
}

// measure adds what the files tell.
func (k *kernel) measure() {
	image := false
	es, _ := os.ReadDir(bootDir)
	for _, e := range es {
		kind, tail, ok := strings.Cut(e.Name(), "-"+k.Rel)
		if !ok || tail != "" || !e.Type().IsRegular() {
			continue
		}
		i, err := e.Info()
		if err != nil {
			continue
		}
		k.Boot += i.Size()
		if kind == "vmlinuz" {
			image = true
		} else if kind == "initrd.img" {
			k.Initrd = i.Size()
		}
	}
	for _, p := range k.Pkgs {
		b, _ := os.ReadFile(filepath.Join(dpkgInfo, p+".list"))
		k.Files += int64(strings.Count(string(b), "\n"))
	}
	k.Ready = k.Ready && image && k.Initrd > 1<<20
}

func listKernels() ([]kernel, error) {
	out, err := run("dpkg-query", "-W", "-f", "${Package} ${db:Status-Status} ${Installed-Size}\n", "linux-*")
	if err != nil && out == "" {
		return nil, nil // the kernel is not from Ubuntu's packages
	}
	a, err := run("apt-mark", "showmanual")
	if err != nil {
		return nil, err
	}
	b, err := run("apt-mark", "showhold")
	if err != nil {
		return nil, err
	}
	ks := parseKernels(out, strings.Fields(a+b))
	for i := range ks {
		ks[i].measure()
	}
	return ks, nil
}

func runningKernel() string {
	var u syscall.Utsname
	if syscall.Uname(&u) != nil {
		return ""
	}
	b := []byte{}
	for _, c := range u.Release {
		if c == 0 {
			break
		}
		b = append(b, byte(c))
	}
	return string(b)
}

// ---- which of them can go ----

func startedFile() string { return filepath.Join(stateDir, "kernels.json") }

func startedKernels() (l []string) {
	b, _ := os.ReadFile(startedFile())
	json.Unmarshal(b, &l)
	return
}

// noteKernel remembers that this kernel starts. The last one in the list is
// the one that ran last.
func noteKernel(rel string) {
	l := startedKernels()
	if rel == "" || len(l) > 0 && l[len(l)-1] == rel {
		return
	}
	l = append(slices.DeleteFunc(l, func(s string) bool { return s == rel }), rel)
	b, _ := json.Marshal(l[max(0, len(l)-20):])
	writeFile(startedFile(), string(b), 0o600)
}

// oldKernels returns what nobody needs any more, the oldest first, and the
// spare one: it is only given up when the next kernel does not fit otherwise.
func oldKernels(ks []kernel, running string, started []string) (old []kernel, spare *kernel) {
	at := slices.IndexFunc(ks, func(k kernel) bool { return k.Rel == running })
	if at < 0 {
		return nil, nil // not a kernel of a package: better keep all
	}
	rest := []kernel{}
	for i, k := range ks {
		// The newest may still wait for the restart, or for its installation.
		if i != at && i != len(ks)-1 && !k.Mine {
			rest = append(rest, k)
		}
	}
	pick := -1
	for i, k := range rest {
		if !k.Ready {
			continue
		}
		n := slices.Index(started, k.Rel)
		switch {
		case pick < 0:
			if n >= 0 || newerKernel(running, k.Rel) {
				pick = i
			}
		case n > slices.Index(started, rest[pick].Rel):
			pick = i
		case n < 0 && !slices.Contains(started, rest[pick].Rel) && newerKernel(running, k.Rel):
			pick = i // no record from before this version: the one before the running
		}
	}
	for i, k := range rest {
		if i == pick {
			spare = &k
		} else {
			old = append(old, k)
		}
	}
	return
}

// dropKernel removes one version and nothing else. dpkg refuses when another
// package still needs it, and it does nothing while another apt is at work.
func dropKernel(k kernel, log func(string)) error {
	log("移除舊核心 " + k.Rel + "\n")
	if err := pkgRun(log, append([]string{"dpkg", "--purge"}, k.Pkgs...)...); err != nil {
		return err
	}
	event("info", fmt.Sprintf("已移除舊核心 %s，空出 %s", k.Rel, gb(k.Boot+k.Disk)))
	return nil
}

// tidyKernels does what Ubuntu's own automatic updates do, which not every NAS
// has: only the running, the newest and the last good kernel stay.
func tidyKernels(log func(string)) {
	noteKernel(runningName())
	// kernelExtras asked for these, not a person. Marked like that, Ubuntu's own
	// clean-up would keep them and the modules of their kernel for ever.
	if out, err := run("apt-mark", "showmanual"); err == nil {
		l := slices.DeleteFunc(strings.Fields(out), func(p string) bool { return !strings.HasPrefix(p, extraPkg) })
		if len(l) > 0 {
			run("apt-mark", append([]string{"auto"}, l...)...)
		}
	}
	ks, err := listKernels()
	if err != nil || aptBroken() {
		return
	}
	old, _ := oldKernels(ks, runningName(), startedKernels())
	for _, k := range old {
		if err := dropKernel(k, log); err != nil {
			log(err.Error() + "\n")
			return
		}
	}
}

// ---- what an update needs ----

// need is what will be written below Dir.
type need struct {
	Dir   string
	Bytes int64
	Files int64
}

type space struct {
	Dev         uint64
	Free, Files int64 // Files is -1 when the file system has no limit
	All         int64 // free, with the part that is kept for root
	Used        int64
}

func readSpace(dir string) (space, error) {
	for !exists(dir) && dir != "/" {
		dir = filepath.Dir(dir)
	}
	var f syscall.Statfs_t
	var i syscall.Stat_t
	if err := syscall.Statfs(dir, &f); err != nil {
		return space{}, err
	}
	if err := syscall.Stat(dir, &i); err != nil {
		return space{}, err
	}
	s := space{i.Dev, int64(f.Bavail) * f.Bsize, int64(f.Ffree), int64(f.Bfree) * f.Bsize, int64(f.Blocks-f.Bfree) * f.Bsize}
	// ext4 counts a part as free that not even root gets.
	s.All = max(s.Free, s.All-int64(min(f.Blocks/50, 4096))*f.Bsize)
	if f.Files == 0 {
		s.Files = -1
	}
	return s, nil
}

// lack is a file system where something does not fit.
type lack struct {
	Boot        bool // /boot has its own partition, and it is this one
	Free, Need  int64
	Left, Files int64 // the number of files is the problem when Files is set
}

const (
	bootSpare = 20 << 20  // stays free in a separate /boot, for the start menu
	diskSpare = 500 << 20 // and on the system disk
)

func ownBoot() bool {
	a, e1 := spaceOf(bootDir)
	b, e2 := spaceOf("/")
	return e1 == nil && e2 == nil && a.Dev != b.Dev
}

// lacks adds up what goes to the same file system and compares.
func lacks(ns []need) []lack {
	type sum struct {
		space
		bytes, files int64
		boot         bool
	}
	var l []*sum
	for _, n := range ns {
		if n.Bytes <= 0 && n.Files <= 0 {
			continue
		}
		s, err := spaceOf(n.Dir)
		if err != nil {
			continue
		}
		i := slices.IndexFunc(l, func(x *sum) bool { return x.Dev == s.Dev })
		if i < 0 {
			boot := n.Dir == bootDir && ownBoot()
			x := &sum{space: s, bytes: diskSpare, boot: boot}
			if boot {
				x.bytes, x.Free = bootSpare, s.All // only root writes there
			}
			l, i = append(l, x), len(l)
		}
		l[i].bytes += max(0, n.Bytes)
		l[i].files += max(0, n.Files)
	}
	out := []lack{}
	for _, s := range l {
		if s.Free < s.bytes {
			out = append(out, lack{Boot: s.boot, Free: s.Free, Need: s.bytes})
		} else if s.Files >= 0 && s.Files < s.files {
			out = append(out, lack{Boot: s.boot, Free: s.Free, Need: s.bytes, Left: s.Files, Files: s.files})
		}
	}
	return out
}

const extraPkg = "linux-modules-extra-"

// initrdNeed is for writing n initrds: the finished files, and once the folder
// that one is packed from. extra: with the modules of kernelExtras.
func initrdNeed(ks []kernel, n int64, extra bool) []need {
	size := int64(0)
	for _, k := range ks {
		size = max(size, k.Initrd)
	}
	switch {
	case size == 0:
		size = 200 << 20
	case extra && !slices.ContainsFunc(ks, func(k kernel) bool { return k.Extra }):
		size *= 2 // the first with these: it went from 31 to 48 MB
	default:
		size += size / 4 // the next one may be larger
	}
	return []need{{bootDir, n * size, 2}, {"/var/tmp", 5 * size, 0}}
}

// kernelNeed is for one more kernel. An initrd is written next to the old one
// before it replaces it, and a kernel gets its own more than once in a row.
func kernelNeed(ks []kernel, extra bool) []need {
	files := int64(0)
	for _, k := range ks {
		files = max(files, k.Boot-k.Initrd)
	}
	if files == 0 {
		files = 40 << 20
	}
	return append(initrdNeed(ks, 2, extra), need{bootDir, files + files/4, 10})
}

// nextNeed guesses what the next kernel takes, before there is one: as much as
// the largest that is installed.
func nextNeed(ks []kernel) []need {
	var disk, files int64
	for _, k := range ks {
		disk, files = max(disk, k.Disk), max(files, k.Files)
	}
	return append(kernelNeed(ks, false), need{"/usr", disk, files}, need{debCache, disk, 0})
}

type simPkg struct{ Name, From, To string }

var reSim = regexp.MustCompile(`(?m)^Inst (\S+) (?:\[([^\]]+)\] )?\((\S+) `)

func parseSim(out string) (l []simPkg) {
	for _, m := range reSim.FindAllStringSubmatch(out, -1) {
		l = append(l, simPkg{m[1], m[2], m[3]})
	}
	return
}

// simUpdate asks apt what an update of these packages brings along.
func simUpdate(names []string) ([]simPkg, error) {
	out, err := run("apt-get", append([]string{"-s", "install", "--only-upgrade"}, names...)...)
	return parseSim(out), err
}

// parseSizes adds up the fields of apt-cache show, in bytes.
func parseSizes(show string) (deb, disk int64) {
	for _, l := range strings.Split(show, "\n") {
		if v, ok := strings.CutPrefix(l, "Size: "); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			deb += n
		} else if v, ok := strings.CutPrefix(l, "Installed-Size: "); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			disk += n << 10
		}
	}
	return
}

// pkgNeed is what apt itself writes. An old file is only deleted after the new
// one is there, so the largest package counts twice.
func pkgNeed(l []simPkg, files int64) ([]need, error) {
	news, olds := []string{}, []string{}
	for _, p := range l {
		if p.To == "" { // whatever apt would take
			news = append(news, p.Name)
		} else {
			news = append(news, p.Name+"="+p.To)
		}
		if p.From != "" {
			olds = append(olds, p.Name)
		}
	}
	if len(news) == 0 {
		return nil, nil
	}
	out, err := run("apt-cache", append([]string{"show", "--no-all-versions"}, news...)...)
	if err != nil {
		return nil, err
	}
	deb, disk := parseSizes(out)
	largest := int64(0)
	for _, p := range strings.Split(out, "\n\n") {
		_, n := parseSizes(p)
		largest = max(largest, n)
	}
	if len(olds) > 0 {
		out, err := run("dpkg-query", append([]string{"-W", "-f", "Installed-Size: ${Installed-Size}\n"}, olds...)...)
		if err != nil {
			return nil, err
		}
		_, was := parseSizes(out)
		disk -= was
	}
	return []need{{debCache, deb, 0}, {"/usr", max(0, disk) + largest, files}}, nil
}

// ---- making room ----

// makeRoom frees as little as possible, and returns what is still missing.
// stuck: apt is blocked until this works, so also what may not be enough counts.
func makeRoom(ks []kernel, ns []need, stuck bool, log func(string)) []lack {
	short := lacks(ns)
	if len(short) == 0 {
		return nil
	}
	if len(short) > 1 || !short[0].Boot {
		run("apt-get", "clean")
		if short = lacks(ns); len(short) == 0 {
			return nil
		}
	}
	old, spare := oldKernels(ks, runningName(), startedKernels())
	for _, k := range old {
		if err := dropKernel(k, log); err != nil {
			log(err.Error() + "\n")
			return short
		}
		if short = lacks(ns); len(short) == 0 {
			return nil
		}
	}
	// The last reserve only goes when that is enough.
	if spare != nil && (stuck || spareHelps(short, *spare)) {
		if err := dropKernel(*spare, log); err != nil {
			log(err.Error() + "\n")
		}
		short = lacks(ns)
	}
	return short
}

func spareHelps(short []lack, k kernel) bool {
	for _, s := range short {
		gain := k.Disk
		if s.Boot {
			gain = k.Boot
		} else if !ownBoot() {
			gain += k.Initrd
		}
		if s.Files > 0 && s.Left+k.Files < s.Files || s.Free+gain < s.Need {
			return false
		}
	}
	return true
}

// lackText says what is missing and what a person can do.
func lackText(short []lack, ks []kernel) string {
	t, disk, other := []string{}, false, int64(0)
	for _, s := range short {
		where := "系統碟"
		if s.Boot {
			where = "開機分割區"
			if x, err := spaceOf(bootDir); err == nil && s.Files == 0 {
				other = x.Used - 20<<20 // the start menu is there too
				for _, k := range ks {
					other -= k.Boot
				}
				if other < s.Need-s.Free {
					other = 0
				}
			}
		} else {
			disk = true
		}
		if s.Files > 0 {
			t = append(t, fmt.Sprintf("%s的檔案數量快到上限，還能放 %d 個，更新核心需要 %d 個", where, s.Left, s.Files))
		} else {
			t = append(t, fmt.Sprintf("%s剩下 %s，更新核心需要 %s", where, mb(s.Free), mb(s.Need)))
		}
	}
	mine := []string{}
	for _, k := range ks {
		if k.Mine && k.Rel != runningName() {
			mine = append(mine, k.Rel)
		}
	}
	help := "這個分割區太小，要重新安裝系統才能變大：先到「更換硬體」建立復原金鑰，用最新的安裝 ISO 安裝，再選「整台接回」。儲存空間的資料不受影響"
	switch {
	case afterRestart(short, ks) && !view().Updates.NoReboot:
		help = "NAS 在設定的時間自動重新開機後，會換成已經裝好的新核心，再移除舊核心。想提早的話，現在就可以重新開機"
	case afterRestart(short, ks):
		help = "請先重新開機，換成已經裝好的新核心，NAS 就能移除舊核心"
	case len(mine) > 0:
		help = "這些核心是手動安裝或鎖定的，NAS 不會移除，不需要的話請自行移除：" + strings.Join(mine, "、")
	case other > 0:
		help = fmt.Sprintf("開機分割區裡另外有 %s 不屬於核心的檔案，移走後就夠用", mb(other))
	case disk:
		help = "請清出系統碟的空間，例如移除用不到的 Docker 映像檔和應用程式"
	}
	return strings.Join(t, "；") + "。" + help + "。"
}

// afterRestart tells whether a restart into the newest kernel solves it.
func afterRestart(short []lack, ks []kernel) bool {
	n := len(ks) - 1
	return n > 0 && ks[n].Ready && ks[n].Rel != runningName() && couldFit(short, ks, ks[n].Rel)
}

// mb is for sizes around that of /boot, where 0.1 GB would be too coarse.
func mb(n int64) string {
	if n >= 10e9 {
		return gb(n)
	}
	return fmt.Sprintf("%d MB", n/1e6)
}

// ---- updates in parts ----

// kernelPkg tells the packages that come with each kernel from those that only
// have a similar name.
func kernelPkg(name string) bool {
	if !strings.HasPrefix(name, "linux-") {
		return false
	}
	for _, p := range []string{"linux-libc-dev", "linux-base", "linux-firmware", "linux-sysctl-defaults"} {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	return true
}

func newKernelIn(l []simPkg) string {
	for _, p := range l {
		if m := reKernelImage.FindStringSubmatch(p.Name); m != nil && p.From == "" {
			return m[1]
		}
	}
	return ""
}

var reTouch = regexp.MustCompile(`(?m)^[^#\n]*update-initramfs`)

// touchesBoot tells whether an update of the package makes a new initrd.
func touchesBoot(name string) bool {
	name, _, _ = strings.Cut(name, ":")
	for _, f := range []string{name, name + ":amd64"} {
		for _, e := range []string{".postinst", ".triggers"} {
			if b, err := os.ReadFile(filepath.Join(dpkgInfo, f+e)); err == nil && reTouch.Match(b) {
				return true
			}
		}
	}
	return false
}

// without returns the packages whose update does not bring one of bad along.
func without(names []string, bad func(simPkg) bool) (ok, left []string) {
	if l, err := simUpdate(names); err == nil && !slices.ContainsFunc(l, bad) {
		return names, nil
	}
	for _, n := range names {
		if l, err := simUpdate([]string{n}); err == nil && !slices.ContainsFunc(l, bad) {
			ok = append(ok, n)
		} else {
			left = append(left, n)
		}
	}
	if l, err := simUpdate(ok); err != nil || slices.ContainsFunc(l, bad) {
		return nil, names
	}
	return
}

// installParts updates the packages: first all but the kernel, then the kernel.
// It returns what had to wait, and why.
func installParts(names []string, log func(string)) (held []string, why string, err error) {
	var kern, rest []string
	for _, n := range names {
		if kernelPkg(n) {
			kern = append(kern, n)
		} else {
			rest = append(rest, n)
		}
	}
	if len(rest) > 0 {
		var more []string
		rest, more = without(rest, func(p simPkg) bool { return reKernelImage.MatchString(p.Name) })
		kern = append(kern, more...)
	}
	put := func(l []string, extra ...need) (string, error) {
		if len(l) == 0 {
			return "", nil
		}
		ks, err := listKernels()
		if err != nil {
			return "", err
		}
		sim, err := simUpdate(l)
		if err != nil {
			return "", err
		}
		rel, files := newKernelIn(sim), int64(0)
		touch := slices.ContainsFunc(sim, func(p simPkg) bool { return touchesBoot(p.Name) })
		if (rel != "" || touch) && bootLost() {
			return "開機分割區沒有掛載，核心會裝到錯的地方。NAS 會每分鐘再試著掛載，掛載後就會安裝。", nil
		}
		if rel != "" {
			for _, k := range ks {
				files = max(files, k.Files)
			}
			more := hasCandidate(extraPkg + rel) // see kernelExtras
			if more {
				sim = append(sim, simPkg{Name: extraPkg + rel})
			}
			extra = append(extra, kernelNeed(ks, more)...)
		} else if touch {
			extra = append(extra, initrdNeed(ks, 1, false)...)
		}
		ns, err := pkgNeed(sim, files)
		if err != nil {
			return "", err
		}
		if short := makeRoom(ks, append(ns, extra...), false, log); len(short) > 0 {
			return lackText(short, ks), nil
		}
		return "", aptRun(log, append([]string{"install", "--only-upgrade"}, l...)...)
	}
	why, err = put(rest)
	if why != "" { // perhaps only the initrd does not fit
		var touch []string
		rest, touch = without(rest, func(p simPkg) bool { return touchesBoot(p.Name) })
		held = append(held, touch...)
		w := ""
		if len(touch) > 0 {
			w, err = put(rest)
		}
		if w != "" || len(touch) == 0 {
			held = append(held, rest...)
		}
	}
	if err != nil {
		return held, why, err
	}
	w, err := put(kern)
	if w != "" {
		held, why = append(held, kern...), w
	}
	return held, why, err
}

// bootLost: see mountBoot.
func bootLost() bool {
	b, _ := os.ReadFile("/etc/fstab")
	return reBootTab.Match(b) && !isMounted("/boot")
}

func hasCandidate(pkg string) bool {
	s, err := run("apt-cache", "policy", pkg)
	return err == nil && strings.Contains(s, "Candidate:") && !strings.Contains(s, "Candidate: (none)")
}

// ---- after a failure ----

// listRoom is for a system disk so full that apt cannot even read its lists.
func listRoom() {
	if len(lacks([]need{{"/var/lib/apt/lists", 300 << 20, 0}})) > 0 {
		run("apt-get", "clean")
	}
}

// healRoom comes before an installation that was cut off is finished. When
// /boot was full, it would only fail again.
func healRoom(log func(string)) []lack {
	// Left behind by a power cut: the unfinished one, and the copy of the old one
	// when the new is in place. A younger one can belong to an apt at work.
	fs, _ := filepath.Glob(bootDir + "/initrd.img-*.new")
	bs, _ := filepath.Glob(bootDir + "/initrd.img-*.dpkg-bak")
	for _, f := range append(fs, bs...) {
		if f, ok := strings.CutSuffix(f, ".dpkg-bak"); ok && !exists(f) {
			continue
		}
		if i, err := os.Stat(f); err == nil && time.Since(i.ModTime()) > 2*time.Hour {
			os.Remove(f)
		}
	}
	ks, err := listKernels()
	if err != nil || len(ks) == 0 {
		return nil
	}
	ns := append(initrdNeed(ks, 2, hasCandidate(extraPkg+ks[len(ks)-1].Rel)), need{"/usr", 200 << 20, 0})
	return makeRoom(ks, ns, true, log)
}

// cutKernel is the kernel whose installation was cut off, if there is one.
func cutKernel() *kernel {
	ks, err := listKernels()
	if err != nil {
		return nil
	}
	for i := len(ks) - 1; i >= 0; i-- {
		if !ks[i].Ready && ks[i].Rel != runningName() {
			return &ks[i]
		}
	}
	return nil
}

// initrdIntact reads an initrd to its end: the plain cpio archives in front,
// then the compressed rest, which its own program tests. When /boot runs full,
// update-initramfs can leave a file that was cut off without saying so, and
// the kernel cannot start with it. Without a program for the test, it counts
// as intact.
func initrdIntact(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false
	}
	end, off := st.Size(), int64(0)
	hex := func(b []byte) int64 {
		n, err := strconv.ParseInt(string(b), 16, 64)
		if err != nil {
			return -1
		}
		return n
	}
	head := make([]byte, 110)
	for off < end {
		if _, err := f.ReadAt(head[:6], off); err != nil {
			return false
		}
		if string(head[:5]) != "07070" {
			break
		}
		for { // the entries of one archive, up to its trailer
			if _, err := f.ReadAt(head, off); err != nil {
				return false
			}
			name, size := hex(head[94:102]), hex(head[54:62])
			if name <= 0 || size < 0 {
				return false
			}
			b := make([]byte, name-1)
			if _, err := f.ReadAt(b, off+110); err != nil {
				return false
			}
			off = (off+110+name+3)&^3 + size
			off = (off + 3) &^ 3
			if off > end {
				return false
			}
			if string(b) == "TRAILER!!!" {
				break
			}
		}
		z := make([]byte, 1)
		for off < end { // padding between the archives
			if _, err := f.ReadAt(z, off); err != nil || z[0] != 0 {
				break
			}
			off++
		}
	}
	if off >= end {
		return true
	}
	magic := make([]byte, 4)
	f.ReadAt(magic, off)
	var tool []string
	switch {
	case bytes.HasPrefix(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		tool = []string{"zstd", "-t", "-q"}
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		tool = []string{"gzip", "-t"}
	case bytes.HasPrefix(magic, []byte{0xfd, '7', 'z', 'X'}):
		tool = []string{"xz", "-t"}
	case bytes.HasPrefix(magic, []byte{0x02, 0x21, 0x4c, 0x18}), bytes.HasPrefix(magic, []byte{0x04, 0x22, 0x4d, 0x18}):
		tool = []string{"lz4", "-t"}
	default:
		return true // something this check does not know
	}
	if _, err := exec.LookPath(tool[0]); err != nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, tool[0], tool[1:]...)
	c.Stdin = io.NewSectionReader(f, off, end-off)
	return c.Run() == nil
}

// checkInitrds makes an initrd that was cut off again, and tells when it
// cannot, because the machine would not start with that kernel.
func checkInitrds(log func(string)) {
	ks, err := listKernels()
	if err != nil {
		return
	}
	for _, k := range ks {
		p := filepath.Join(bootDir, "initrd.img-"+k.Rel)
		if k.Initrd == 0 || initrdIntact(p) {
			alert("initrd:"+k.Rel, "", "", "")
			continue
		}
		log("核心 " + k.Rel + " 的開機檔不完整，重新產生\n")
		os.Remove(p)
		short := makeRoom(ks, initrdNeed(ks, 1, false), true, log)
		if len(short) == 0 && pkgRun(log, "update-initramfs", "-c", "-k", k.Rel) == nil && initrdIntact(p) {
			event("info", "核心 "+k.Rel+" 的開機檔原本不完整，已重新產生")
			continue
		}
		why := "沒辦法重新產生"
		if len(short) > 0 {
			why = "空間不足，沒辦法重新產生：" + lackText(short, ks)
		}
		alert("initrd:"+k.Rel, "broken", "error", "核心 "+k.Rel+" 的開機檔不完整，用它開機會失敗，請先不要重新開機。"+why)
	}
}

// ---- for the page and the messages ----

// checkRoom looks ahead, so that a person hears of it before a kernel comes.
func checkRoom(held []string, why string) {
	r := RoomState{Error: why, Held: held}
	ks, err := listKernels()
	if err != nil || len(ks) == 0 {
		return
	}
	ns := nextNeed(ks)
	if r.Error == "" {
		// A restart that comes by itself is nothing to write about.
		if l := lacks(ns); len(l) > 0 && !couldFit(l, ks, runningName()) && (view().Updates.NoReboot || !afterRestart(l, ks)) {
			r.Error = lackText(l, ks)
		}
	}
	at := func(dir string, spare int64, all bool) *Space {
		s, err := spaceOf(dir)
		if err != nil {
			return nil
		}
		x := &Space{Free: s.Free, Need: spare}
		if all {
			x.Free = s.All
		}
		for _, n := range ns {
			if o, err := spaceOf(n.Dir); err == nil && o.Dev == s.Dev {
				x.Need += n.Bytes
			}
		}
		return x
	}
	r.Root = at("/usr", diskSpare, false)
	if ownBoot() {
		r.Boot = at(bootDir, bootSpare, true)
	}
	setUpdates(func(s *UpdateStatus) { s.Room = r })
	val, msg := "", ""
	if r.Error != "" {
		val, msg = "short", "核心更新的空間不足："+r.Error
		if len(held) > 0 {
			val, msg = "held", "核心更新暫停，因為空間不足。"+r.Error
			if !slices.ContainsFunc(held, func(n string) bool { return !kernelPkg(n) }) {
				msg += "其他更新照常安裝。"
			}
		}
	}
	alert("room", val, "warn", msg)
}

// couldFit tells whether makeRoom would find enough while this kernel runs.
func couldFit(short []lack, ks []kernel, running string) bool {
	old, spare := oldKernels(ks, running, startedKernels())
	if spare != nil {
		old = append(old, *spare)
	}
	all := kernel{}
	for _, k := range old {
		all.Boot, all.Initrd, all.Disk, all.Files = all.Boot+k.Boot, all.Initrd+k.Initrd, all.Disk+k.Disk, all.Files+k.Files
	}
	return spareHelps(short, all)
}

const unattendText = `// Written by nasd. The NAS installs new kernels itself, every hour, because it
// first checks that they fit into /boot. Everything else stays as it was.
Unattended-Upgrade::Package-Blacklist:: "linux-(?!libc-dev|base|firmware|sysctl-defaults)";
`

// ownKernels keeps Ubuntu's automatic updates from installing a kernel without
// that check. They are on by default in Ubuntu Server.
func ownKernels() {
	if !exists(unattended) {
		return
	}
	if b, _ := os.ReadFile(unattendCfg); string(b) != unattendText {
		if err := writeFile(unattendCfg, unattendText, 0o644); err != nil {
			fmt.Println("unattended-upgrades:", err)
		}
	}
}
