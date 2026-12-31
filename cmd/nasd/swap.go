package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

/*
Swap, so that a moment without memory does not end a service.

Neither the ISO nor the package sets it up, so nasd does it when it starts:
that way a new NAS and one that was updated get it alike, and nothing that
goes wrong here can stop an installation. It begins with 10 GB and gets another
file when it stays well filled. A file, because a partition cannot grow; each
has a line in fstab, which every version of nasd leaves alone. It never gets
smaller by itself: that would need free memory just when there is little.

Files do not work on ZFS; a new system on ZFS has room for them in /boot. On
Btrfs they get in the way of snapshots, and they must not fill a small disk.
An older system like that gets compressed memory (zram) instead, made anew
after every start of the machine.

What was there before stays as it is and counts, and what somebody took away
stays away.
*/

type SwapConf struct {
	Off  bool   `json:"off"`            // turned off on the page
	Kind string `json:"kind,omitempty"` // empty until nasd looked for the first time
}

const (
	swapFile  = "file"
	swapZram  = "zram"
	swapOther = "other" // nothing here is from nasd

	swapMin   = 10 << 30
	swapStep  = 5 << 30
	swapMax   = 30 << 30
	swapSpare = 10e9 // stays free on the disk; an upgrade of Ubuntu needs 8 GB

	swapMark = "x-nas.swap" // in the lines of nasd in fstab

	// needrestart runs after every apt and reads all of /boot/*.img into its
	// memory, looking for kernels. So a folder of its own, and no such name.
	swapInBoot = "/boot/nas-swap"
)

// Both are gone after a restart of the machine.
const (
	swapSeen = "/run/nas-swap-seen" // nasd looked since then
	zramFile = "/run/nas-zram"      // the device that it made
)

// swapMu is held while the files change. It is not opMu, because a long job
// holds that one and memory can run out meanwhile.
var swapMu sync.Mutex

type swapDev struct {
	Name       string
	Size, Used int64
}

// parseSwaps reads /proc/swaps.
func parseSwaps(b string) []swapDev {
	l := []swapDev{}
	for _, x := range strings.Split(b, "\n") {
		f := strings.Fields(x)
		if len(f) < 5 || !strings.HasPrefix(f[0], "/") {
			continue
		}
		s, _ := strconv.ParseInt(f[2], 10, 64)
		u, _ := strconv.ParseInt(f[3], 10, 64)
		l = append(l, swapDev{unescapeMount(f[0]), s * 1024, u * 1024})
	}
	return l
}

func swaps() []swapDev {
	b, _ := os.ReadFile("/proc/swaps")
	return parseSwaps(string(b))
}

func swapTotal() (size, used int64) {
	for _, s := range swaps() {
		size, used = size+s.Size, used+s.Used
	}
	return
}

// swapLines tells what fstab says about swap: the files of nasd, and whether
// somebody else wrote a line, also one that was switched off with a #.
func swapLines(tab string) (mine []string, others bool) {
	for _, l := range strings.Split(tab, "\n") {
		l = strings.TrimSpace(l)
		f := strings.Fields(strings.TrimLeft(l, "# "))
		if len(f) < 3 || f[2] != "swap" || f[1] != "none" && f[1] != "swap" {
			continue
		}
		if len(f) > 3 && slices.Contains(strings.Split(f[3], ","), swapMark) && !strings.HasPrefix(l, "#") {
			mine = append(mine, f[0])
		} else {
			others = true
		}
	}
	return
}

// swapEdit makes these the lines of nasd in fstab.
func swapEdit(tab string, paths []string) string {
	keep := []string{}
	for _, l := range strings.Split(strings.TrimRight(tab, "\n"), "\n") {
		if m, _ := swapLines(l); len(m) == 0 {
			keep = append(keep, l)
		}
	}
	for _, p := range paths {
		// nofail: the NAS also starts when the file is gone.
		keep = append(keep, p+" none swap sw,nofail,"+swapMark+" 0 0")
	}
	return strings.Join(keep, "\n") + "\n"
}

func swapTab() (mine []string, others bool) {
	b, _ := os.ReadFile("/etc/fstab")
	return swapLines(string(b))
}

func setSwapLines(paths []string) error {
	changed := false
	err := changeFstab(func(tab string) string {
		n := swapEdit(tab, paths)
		changed = n != tab
		return n
	})
	if err == nil && changed {
		run("systemctl", "daemon-reload")
	}
	return err
}

// ---- where, and how much ----

type swapDir struct {
	path, fs string // fs is empty when nothing is mounted there
	free     int64
}

func swapDirs() []swapDir {
	l := []swapDir{}
	for _, p := range []string{"/", "/boot"} {
		fs, _ := sysTree{}.mount(p)
		_, _, free := statfs(p)
		l = append(l, swapDir{p, fs, free})
	}
	return l
}

// swapPlace finds a name for a file of n bytes, or tells why there can be none.
func swapPlace(ds []swapDir, n int64, taken func(string) bool) (path, why string) {
	for _, d := range ds {
		if d.fs != "ext4" && d.fs != "xfs" || d.free < n+swapSpare {
			continue
		}
		for i := 1; i < 20; i++ {
			p := fmt.Sprintf("/swap-%d.img", i)
			if i == 1 {
				p = "/swap.img" // the name that Ubuntu uses
			}
			if d.path == "/boot" {
				p = fmt.Sprintf("%s/swap-%d", swapInBoot, i)
			}
			if !taken(p) {
				return p, ""
			}
		}
	}
	switch fs := ds[0].fs; fs {
	case "ext4", "xfs":
		return "", "系統碟的可用空間不夠再放 " + gb(n)
	case "zfs", "btrfs":
		return "", "系統碟是 " + map[string]string{"zfs": "ZFS", "btrfs": "Btrfs"}[fs] + "，不能放 SWAP 檔案"
	default:
		return "", "系統碟的檔案系統不能放 SWAP 檔案"
	}
}

// swapMissing is what has to be added to reach the least size, in whole GB.
func swapMissing(have int64) int64 {
	// mkswap and partitions leave a little less than the round number.
	if have += 64 << 20; have >= swapMin {
		return 0
	}
	return (swapMin - have + 1<<30 - 1) >> 30 << 30
}

// swapWatch decides when it has to grow. A program that runs away fills the
// rest within seconds and is ended as before; only what stays counts.
type swapWatch struct{ since, grown time.Time }

func (w *swapWatch) due(now time.Time, size, used int64) bool {
	if size == 0 || used < size/10*7 {
		w.since = time.Time{}
		return false
	}
	if w.since.IsZero() {
		w.since = now
	}
	return now.Sub(w.since) >= 30*time.Second && now.Sub(w.grown) >= 10*time.Minute
}

// zramSize is what fits in there before it is compressed.
func zramSize(mem int64) int64 { return min(mem/2, 4<<30) &^ (1<<20 - 1) }

// ---- making and removing ----

func addSwapFile(to string, n int64) error {
	tmp := to + ".new" // a start that finds one removes it
	os.Remove(tmp)
	if d := filepath.Dir(to); d == swapInBoot {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	// One page more: mkswap keeps it for itself.
	err = syscall.Fallocate(int(f.Fd()), 0, 0, n+4096)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if _, err := run("mkswap", tmp); err != nil {
		return err
	}
	mine, _ := swapTab()
	if err := setSwapLines(append(slices.Clone(mine), to)); err != nil {
		return err
	}
	if err = os.Rename(tmp, to); err == nil {
		_, err = run("swapon", to)
	}
	if err != nil {
		os.Remove(to)
		return errors.Join(err, setSwapLines(mine))
	}
	return nil
}

func zramDev() string { return sysStr(zramFile) }

func makeZram() error {
	mem, _ := memInfo()
	run("modprobe", "zram")
	if !exists("/sys/class/zram-control") {
		return errors.New("這個核心沒有 zram 模組，不能把 SWAP 放在記憶體")
	}
	// Just after the module comes, udev still looks at the new device, and
	// zramctl cannot reset it while it does.
	run("udevadm", "settle", "--timeout=10")
	a := []string{"--find", "--size", strconv.FormatInt(zramSize(mem), 10)}
	var out string
	var err error
	for i := 0; i < 3; i++ {
		if i > 0 {
			time.Sleep(2 * time.Second)
		}
		if out, err = run("zramctl", append(a, "--algorithm", "zstd")...); err != nil {
			out, err = run("zramctl", a...)
		}
		if err == nil || !strings.Contains(err.Error(), "busy") {
			break
		}
	}
	if err != nil {
		return err
	}
	dev := strings.TrimSpace(out)
	if err := os.WriteFile(zramFile, []byte(dev), 0o600); err != nil {
		return err
	}
	if _, err = run("mkswap", dev); err == nil {
		_, err = run("swapon", "--priority", "100", dev)
	}
	if err != nil {
		run("zramctl", "--reset", dev)
		os.Remove(zramFile)
	}
	return err
}

// makeSwap brings the swap to its least size.
func makeSwap() (kind string, err error) {
	have, _ := swapTotal()
	n := swapMissing(have)
	if n == 0 {
		return swapOther, nil
	}
	if p, _ := swapPlace(swapDirs(), n, exists); p != "" {
		if err = addSwapFile(p, n); err == nil {
			return swapFile, nil
		}
	}
	if have > 0 {
		return swapOther, err // better than nothing
	}
	if e := makeZram(); e != nil {
		return "", errors.Join(err, e)
	}
	return swapZram, nil
}

// dropSwap takes away what nasd made.
func dropSwap() error {
	mine, _ := swapTab()
	zram := zramDev()
	l := slices.DeleteFunc(swaps(), func(s swapDev) bool { return s.Name != zram && !slices.Contains(mine, s.Name) })
	used := int64(0)
	for _, s := range l {
		used += s.Used
	}
	// What lies there has to fit into the memory again.
	if _, avail := memInfo(); used > avail-avail/10 {
		return errors.New("記憶體不夠放回 SWAP 裡的內容，現在不能關閉。請先停止一些容器或虛擬機")
	}
	for _, s := range l {
		if _, err := runOpt(cmdOpt{Timeout: time.Hour}, "swapoff", s.Name); err != nil {
			return err
		}
	}
	if zram != "" {
		run("zramctl", "--reset", zram)
		os.Remove(zramFile)
	}
	if err := setSwapLines(nil); err != nil {
		return err
	}
	for _, p := range mine {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	os.Remove(swapInBoot) // only when it is empty
	return nil
}

// ---- the start ----

type swapFacts struct {
	size   int64 // of all that is in use
	files  bool  // a file of nasd is there and in fstab
	zram   bool  // nasd made one since the machine started
	others bool  // somebody else set one up, or switched one off
	booted bool  // the machine started since nasd last looked
	idle   bool  // some file of nasd is not in use
}

// swapPlan decides what to do at a start:
//
//	"leave": as it is now    "on": use the files again    "make": set it up
func swapPlan(c SwapConf, f swapFacts) (kind, do string) {
	if c.Off {
		return c.Kind, "leave"
	}
	if c.Kind == "" {
		// The settings from before can come back when an update fails, but what
		// that version set up stays.
		switch {
		case f.files:
			c.Kind = swapFile
		case f.zram:
			c.Kind = swapZram
		case f.size == 0 && f.others:
			return swapOther, "leave"
		default:
			return "", "make"
		}
	}
	switch c.Kind {
	case swapFile:
		if !f.files {
			return swapOther, "leave" // taken away by hand
		}
		if f.booted && f.idle {
			return swapFile, "on"
		}
	case swapZram:
		if f.booted && f.size == 0 {
			return "", "make" // by now there may be room for a file
		}
	}
	return c.Kind, "leave"
}

// swapByHand finds a swap that was switched off, other than in fstab.
func swapByHand() bool {
	if exists("/swap.img") || exists("/swapfile") {
		return true
	}
	out, _ := run("systemctl", "list-unit-files", "--no-legend", "--state=masked", "swap.target", "*.swap")
	return strings.TrimSpace(out) != ""
}

func keepSwap() error {
	swapMu.Lock()
	defer swapMu.Unlock()
	for _, p := range []string{"/swap*.img.new", swapInBoot + "/*.new"} {
		l, _ := filepath.Glob(p)
		for _, x := range l {
			os.Remove(x)
		}
	}
	c := view().Swap
	mine, others := swapTab()
	there := slices.DeleteFunc(slices.Clone(mine), func(p string) bool { return !exists(p) })
	idle := slices.DeleteFunc(slices.Clone(there), func(p string) bool {
		return slices.ContainsFunc(swaps(), func(s swapDev) bool { return s.Name == p })
	})
	size, _ := swapTotal()
	kind, do := swapPlan(c, swapFacts{size: size, files: len(there) > 0, zram: zramDev() != "", booted: !exists(swapSeen), idle: len(idle) > 0,
		others: others || c.Kind == "" && size == 0 && len(mine) == 0 && swapByHand()})
	if len(there) < len(mine) {
		setSwapLines(there)
	}
	var err error
	switch do {
	case "on":
		for _, p := range idle {
			_, e := run("swapon", p)
			err = errors.Join(err, e)
		}
	case "make":
		if kind, err = makeSwap(); kind == swapFile || kind == swapZram {
			event("info", "SWAP 已自動啟用："+swapNow(kind).text())
		}
	}
	if kind == swapOther && c.Kind != swapOther && size == 0 {
		event("info", "SWAP 維持關閉：這台原本的設定是不使用。要使用可以到「設定」的「系統」開啟")
	}
	if err == nil { // or it tries again
		os.WriteFile(swapSeen, nil, 0o600)
	}
	return errors.Join(err, saveSwap(SwapConf{Off: c.Off, Kind: kind}))
}

func saveSwap(c SwapConf) error {
	if view().Swap == c {
		return nil
	}
	return update(func(s *State) error { s.Swap = c; return nil })
}

// ---- growing ----

func swapLoop() {
	err, tried := keepSwap(), time.Now()
	w := swapWatch{}
	for ; ; time.Sleep(5 * time.Second) {
		// On Ubuntu 24.04 the module for zram comes a little after nasd.
		if err != nil && time.Since(tried) > 10*time.Minute {
			if err, tried = keepSwap(), time.Now(); err != nil {
				alert("swap", err.Error(), "warn", "SWAP 沒有啟用："+err.Error())
			} else {
				alert("swap", "", "", "")
			}
		}
		m := memNow()
		used := m.swapTotal - m.swapFree
		if used < m.swapTotal/2 {
			alert("swapfull", "", "", "")
		}
		if now := time.Now(); w.due(now, m.swapTotal, used) && !view().Swap.Off && updateStatus().Release.From == "" { // an upgrade needs the disk itself
			w.grown = now
			growSwap()
		}
	}
}

func growSwap() {
	swapMu.Lock()
	defer swapMu.Unlock()
	have, _ := swapTotal()
	// From memory to the disk it is the whole least size at once.
	n := max(swapStep, swapMissing(have-zramNow()))
	p, why := "", "已經到上限 "+gb(swapMax)
	if have+n <= swapMax+1<<30 {
		p, why = swapPlace(swapDirs(), n, exists)
	}
	if p != "" {
		err := addSwapFile(p, n)
		if err == nil {
			saveSwap(SwapConf{Kind: swapFile})
			event("info", fmt.Sprintf("SWAP 用量持續偏高，已從 %s 增加到 %s", gb(have), swapNow(swapFile).text()))
			return
		}
		why = err.Error()
	}
	alert("swapfull", why, "warn", "SWAP 快用完了，不能再增加："+why+"。記憶體可能不夠，請減少容器或虛擬機，或加裝記憶體")
}

// zramNow is the size of the part in memory.
func zramNow() int64 {
	for _, s := range swaps() {
		if s.Name == zramDev() {
			return s.Size
		}
	}
	return 0
}

// ---- page ----

type swapView struct {
	Off  bool   `json:"off"` // on purpose
	Kind string `json:"kind"`
	Size int64  `json:"size"`
	Used int64  `json:"used"`
	Max  int64  `json:"max"`
	Why  string `json:"why"` // why it is not a file
}

func swapNow(kind string) swapView {
	v := swapView{Kind: kind, Max: swapMax}
	v.Size, v.Used = swapTotal()
	if kind == swapZram {
		_, v.Why = swapPlace(swapDirs(), swapMin, exists)
	}
	return v
}

func (v swapView) text() string {
	if v.Kind == swapZram {
		return gb(v.Size) + "，壓縮後放在記憶體，因為" + firstOf(v.Why, "還沒有改放系統碟")
	}
	return gb(v.Size) + "，放在系統碟"
}

func swapStatus() swapView {
	c := view().Swap
	v := swapNow(c.Kind)
	v.Off = c.Off
	return v
}

func setSwap(on bool) *Job {
	return startJob(map[bool]string{true: "開啟 SWAP", false: "關閉 SWAP"}[on], func(log func(string)) error {
		swapMu.Lock()
		defer swapMu.Unlock()
		if !on {
			if err := dropSwap(); err != nil {
				return err
			}
			return saveSwap(SwapConf{Off: true})
		}
		kind, err := makeSwap()
		if err != nil {
			return err
		}
		alert("swap", "", "", "")
		log(swapNow(kind).text() + "\n")
		return saveSwap(SwapConf{Kind: kind})
	})
}

// swapOnDisk is what turning it off would free on the system disk.
func swapOnDisk() (n int64) {
	mine, _ := swapTab()
	for _, p := range mine {
		if i, err := os.Stat(p); err == nil && filepath.Dir(p) == "/" {
			n += i.Size()
		}
	}
	return
}
