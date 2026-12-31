package main

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

/*
What the monitor counts as one disk: every volume as a whole, the system disk,
and each disk that belongs to neither. All of it comes from small files of the
kernel, because the page asks four times a second.

md volumes  the logical volume on top of the arrays. Mirrors and parity are
            below it, so what is written once counts once.
zfs volumes the pool's own counters (ZFS 2.3 and later): what programs write,
            before compression, and what is read from the disks. Reads that the
            memory (ARC) answers do not count, just as with md. Older versions
            lack these; there the writes come from the file systems and the
            reads from the disks, which includes the reads of a scrub.
*/

type ioUnit struct {
	ID     string
	Name   string
	Kind   string   // volume, system, disk
	Pool   string   // of ZFS
	Devs   []string // else the lines of /proc/diskstats that make up the unit
	Disks  []string // the disks below it
	Data   []string // those that hold data, not cache, log or spare
	Size   int64
	Used   int64  // -1: not known
	Health string // as in VolumeInfo; empty for a disk
}

const (
	unitAge = 2 * time.Second  // how long the list of units is good for
	infoAge = 15 * time.Second // and health and space while somebody looks
)

var (
	unitMu   sync.Mutex
	unitList []ioUnit
	unitAt   time.Time
	physical []string // the disks of this machine

	infoMu   sync.Mutex
	infoLast = map[string]VolumeInfo{}
	infoTime time.Time
	infoBusy atomic.Bool
)

// rememberInfo keeps the newest answer of volumeInfo, which has to run
// programs and may wait for a disk. The monitor only looks at the copy.
func rememberInfo(i VolumeInfo) {
	infoMu.Lock()
	defer infoMu.Unlock()
	// A pool that is away cannot name its disks. They are still its own.
	if old, ok := infoLast[i.Name]; ok && len(i.Members) == 0 && old.Kind == i.Kind && old.Tag == i.Tag {
		i.Members = old.Members
	}
	infoLast[i.Name] = i
}

func lastInfo(v Volume) (VolumeInfo, bool) {
	infoMu.Lock()
	defer infoMu.Unlock()
	i, ok := infoLast[v.Name]
	return i, ok && i.Kind == v.Kind && i.Tag == v.Tag // not an earlier volume with this name
}

func volumesNow() []Volume {
	stMu.RLock()
	defer stMu.RUnlock()
	return slices.Clone(st.Volumes)
}

// freshInfo asks the volumes again in the background, one round at a time. A
// pool that hangs holds up the next round, but never the monitor.
func freshInfo() {
	infoMu.Lock()
	due := time.Since(infoTime) > infoAge
	infoMu.Unlock()
	if !due || !infoBusy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer infoBusy.Store(false)
		for _, v := range volumesNow() {
			volumeInfo(v)
		}
		infoMu.Lock()
		infoTime = time.Now()
		infoMu.Unlock()
	}()
}

// sysTree reads what the kernel knows about block devices, below root.
type sysTree struct{ root string }

func (t sysTree) str(p string) string { return sysStr(t.root + p) }

// under lists the disks that a device is made of, and the arrays in between.
func (t sysTree) under(dev string) (disks, arrays []string) {
	seen := map[string]bool{}
	var down func(string)
	down = func(n string) {
		if n == "" || seen[n] {
			return
		}
		seen[n] = true
		d := t.root + "/sys/class/block/" + n
		if exists(d + "/partition") {
			// The link leads to .../block/sda/sda1.
			if p, err := filepath.EvalSymlinks(d); err == nil {
				down(filepath.Base(filepath.Dir(p)))
			}
			return
		}
		if exists(d + "/md") {
			arrays = append(arrays, n)
		}
		s, _ := os.ReadDir(d + "/slaves")
		for _, e := range s {
			down(e.Name())
		}
		if len(s) == 0 && exists(d+"/device") {
			disks = append(disks, n)
		}
	}
	down(dev)
	slices.Sort(disks)
	slices.Sort(arrays)
	return
}

// disks lists the disks of this machine: no drives for discs, no empty card
// readers, nothing that only exists in software.
func (t sysTree) disks() (out []string) {
	es, _ := os.ReadDir(t.root + "/sys/block")
	for _, e := range es {
		n := e.Name()
		if strings.HasPrefix(n, "sr") || strings.HasPrefix(n, "fd") || strings.HasPrefix(n, "zd") || strings.HasPrefix(n, "nbd") {
			continue
		}
		if t.size(n) >= 64<<20 && exists(t.root+"/sys/block/"+n+"/device") {
			out = append(out, n)
		}
	}
	slices.SortFunc(out, func(a, b string) int { // sdz before sdaa
		if len(a) != len(b) && strings.HasPrefix(a, "sd") && strings.HasPrefix(b, "sd") {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
	return
}

func (t sysTree) size(disk string) int64 {
	n, _ := strconv.ParseInt(t.str("/sys/block/"+disk+"/size"), 10, 64)
	return n * 512
}

// dm finds the device of a logical volume. In its name a hyphen is doubled.
func (t sysTree) dm(vg, lv string) string {
	want := strings.ReplaceAll(vg, "-", "--") + "-" + strings.ReplaceAll(lv, "-", "--")
	ds, _ := filepath.Glob(t.root + "/sys/block/dm-*/dm/name")
	for _, d := range ds {
		if sysStr(d) == want {
			return filepath.Base(filepath.Dir(filepath.Dir(d)))
		}
	}
	return ""
}

// mount tells the file system and the device of a place that is mounted. For
// ZFS the device is the dataset.
func (t sysTree) mount(p string) (fs, dev string) {
	b, _ := os.ReadFile(t.root + "/proc/self/mountinfo")
	for _, l := range strings.Split(string(b), "\n") {
		a, z, _ := strings.Cut(l, " - ")
		f, g := strings.Fields(a), strings.Fields(z)
		if len(f) < 5 || len(g) < 2 || unescapeMount(f[4]) != p {
			continue
		}
		fs, dev = g[0], unescapeMount(g[1]) // the last one lies on top
		if fs == "zfs" {
			continue
		}
		if r, err := filepath.EvalSymlinks(t.root + "/sys/dev/block/" + f[2]); err == nil {
			dev = filepath.Base(r)
		} else if r, err := filepath.EvalSymlinks(t.root + dev); err == nil { // btrfs
			dev = filepath.Base(r)
		} else {
			dev = filepath.Base(dev)
		}
	}
	return
}

func (t sysTree) kstat(pool, name string) string {
	return t.root + "/proc/spl/kstat/zfs/" + pool + "/" + name
}

// units works out what to show. info tells what volumeInfo last said.
func (t sysTree) units(vols []Volume, info func(Volume) (VolumeInfo, bool)) (out []ioUnit, disks []string) {
	disks = t.disks()
	taken, sure := map[string]bool{}, true
	add := func(u ioUnit) {
		for _, d := range u.Disks {
			taken[d] = true
		}
		out = append(out, u)
	}
	ours := map[string]bool{} // arrays of volumes
	for _, v := range vols {
		u := ioUnit{ID: v.Name, Name: v.Name, Kind: "volume", Used: -1}
		i, known := info(v)
		if known {
			u.Health = i.Health
			if i.Size > 0 {
				u.Size, u.Used = i.Size, i.Used
			}
			for _, m := range i.Members {
				u.Disks = append(u.Disks, m.Disk)
				if v.Kind == "zfs" && m.Role == "資料" {
					u.Data = append(u.Data, m.Disk)
				}
			}
		}
		now := ""
		if v.Kind == "zfs" {
			u.Pool = v.Name
			switch t.str("/proc/spl/kstat/zfs/" + v.Name + "/state") {
			case "ONLINE":
			case "DEGRADED":
				now = "degraded"
			default:
				now = "failed"
			}
			sure = sure && known
		} else if dm := t.dm(v.vg(), "data"); dm != "" {
			u.Devs = []string{dm}
			ds, as := t.under(dm)
			u.Disks = append(u.Disks, ds...)
			for _, a := range as {
				ours[a] = true
				if n, _ := strconv.Atoi(t.str("/sys/block/" + a + "/md/degraded")); n > 0 {
					now = "degraded"
				}
			}
		} else {
			now = "failed"
		}
		// What the kernel says is newer, but it does not know why.
		if now == "failed" || now == "degraded" && (u.Health == "" || u.Health == "healthy") {
			u.Health = now
		}
		slices.Sort(u.Disks)
		u.Disks = slices.Compact(u.Disks)
		add(u)
	}

	sys := ioUnit{ID: "system", Name: "系統碟", Kind: "system", Used: -1}
	var arrays []string
	for _, p := range []string{"/", "/boot", "/boot/efi"} {
		fs, dev := t.mount(p)
		if fs == "zfs" {
			if p == "/" {
				sys.Pool, _, _ = strings.Cut(dev, "/")
			}
			continue
		}
		ds, as := t.under(dev)
		sys.Disks, arrays = append(sys.Disks, ds...), append(arrays, as...)
	}
	slices.Sort(sys.Disks)
	sys.Disks = slices.Compact(sys.Disks)
	sys.Data = sys.Disks
	if len(arrays) > 0 {
		// A mirror: all its arrays (start, system, swap) together, not the halves.
		ms, _ := filepath.Glob(t.root + "/sys/block/md*/md")
		for _, m := range ms {
			n := filepath.Base(filepath.Dir(m))
			ds, _ := t.under(n)
			if !ours[n] && len(ds) > 0 && !slices.ContainsFunc(ds, func(d string) bool { return !slices.Contains(sys.Disks, d) }) {
				sys.Devs = append(sys.Devs, n)
			}
		}
	} else {
		for _, d := range sys.Disks {
			sys.Devs = append(sys.Devs, t.systemDevs(d)...)
		}
	}
	if len(sys.Devs) > 0 || sys.Pool != "" {
		if size, used, _ := statfs(t.root + "/"); size > 0 {
			sys.Size, sys.Used = size, used
		}
		add(sys)
	}
	if sure { // else a disk of a pool could show up on its own for a moment
		for _, d := range disks {
			if !taken[d] {
				add(ioUnit{ID: "disk:" + d, Name: "硬碟 " + d, Kind: "disk", Devs: []string{d}, Disks: []string{d}, Size: t.size(d), Used: -1})
			}
		}
	}
	return
}

// systemDevs is the disk, or its parts without the one for data.
func (t sysTree) systemDevs(d string) []string {
	parts, data := []string{}, false
	ps, _ := filepath.Glob(t.root + "/sys/block/" + d + "/" + d + "*/partition")
	for _, p := range ps {
		n := filepath.Base(filepath.Dir(p))
		if strings.Contains("\n"+t.str("/sys/block/"+d+"/"+n+"/uevent")+"\n", "\nPARTNAME="+dataName+"\n") {
			data = true
		} else {
			parts = append(parts, n)
		}
	}
	if data {
		return parts
	}
	return []string{d}
}

func currentUnits() ([]ioUnit, []string) {
	unitMu.Lock()
	defer unitMu.Unlock()
	if unitAt.IsZero() || time.Since(unitAt) > unitAge {
		unitList, physical = sysTree{}.units(volumesNow(), lastInfo)
		unitAt = time.Now()
	}
	return unitList, physical
}

// ---- counting ----

type ioCount struct {
	src  string // where the numbers come from; a change starts anew
	r, w float64
	sets map[string]float64 // bytes written to each file system of a pool
}

type ioRate struct{ R, W int64 }

func (t sysTree) diskstats() map[string][2]float64 {
	b, _ := os.ReadFile(t.root + "/proc/diskstats")
	out := map[string][2]float64{}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 10 || strings.HasPrefix(f[2], "loop") {
			continue
		}
		r, _ := strconv.ParseFloat(f[5], 64)
		w, _ := strconv.ParseFloat(f[9], 64)
		out[f[2]] = [2]float64{r * 512, w * 512}
	}
	return out
}

func kstatValues(path string) map[string]float64 {
	b, _ := os.ReadFile(path)
	out := map[string]float64{}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) == 3 && f[1] == "4" { // unsigned number
			out[f[0]], _ = strconv.ParseFloat(f[2], 64)
		}
	}
	return out
}

func (t sysTree) count(u ioUnit, ds map[string][2]float64) ioCount {
	if u.Pool == "" {
		c := ioCount{src: strings.Join(u.Devs, " ")}
		for _, d := range u.Devs {
			c.r += ds[d][0]
			c.w += ds[d][1]
		}
		return c
	}
	k := kstatValues(t.kstat(u.Pool, "iostats"))
	if r, ok := k["arc_read_bytes"]; ok {
		return ioCount{src: "zfs", r: r + k["direct_read_bytes"], w: k["arc_write_bytes"] + k["direct_write_bytes"]}
	}
	c := ioCount{src: "zfs " + strings.Join(u.Data, " "), sets: map[string]float64{}}
	for _, d := range u.Data {
		c.r += ds[d][0]
	}
	es, _ := os.ReadDir(filepath.Dir(t.kstat(u.Pool, "x")))
	for _, e := range es {
		if strings.HasPrefix(e.Name(), "objset-") {
			c.sets[e.Name()] = kstatValues(t.kstat(u.Pool, e.Name()))["nwritten"]
		}
	}
	return c
}

func (c ioCount) since(p ioCount, sec float64) ioRate {
	if sec <= 0 || c.src != p.src {
		return ioRate{}
	}
	w := c.w - p.w
	for n, v := range c.sets { // a file system may come or go in between
		if old, ok := p.sets[n]; ok {
			w += max(0, v-old)
		}
	}
	return ioRate{int64(math.Round(max(0, c.r-p.r) / sec)), int64(math.Round(max(0, w) / sec))}
}

// liveUnit is one unit in what the page gets.
type liveUnit struct {
	ID     string `json:"id"`
	Name   string `json:"n"`
	Kind   string `json:"k"`
	R      int64  `json:"r"`
	W      int64  `json:"w"`
	Used   int64  `json:"u"`
	Size   int64  `json:"s"`
	Health string `json:"h,omitempty"`
}

func liveUnits(us []ioUnit, rate map[string]ioRate) []liveUnit {
	out := []liveUnit{}
	for _, u := range us {
		out = append(out, liveUnit{u.ID, u.Name, u.Kind, rate[u.ID].R, rate[u.ID].W, u.Used, u.Size, u.Health})
	}
	return out
}

// unitHistory is a unit with its speeds at the times of the other curves.
type unitHistory struct {
	liveUnit
	Read  []int64 `json:"read"`
	Write []int64 `json:"write"`
}

func unitHistories(us []ioUnit, l []Sample) []unitHistory {
	out := []unitHistory{}
	for _, u := range liveUnits(us, nil) {
		h := unitHistory{u, make([]int64, len(l)), make([]int64, len(l))}
		for i, s := range l {
			h.Read[i], h.Write[i] = s.io[u.ID].R, s.io[u.ID].W
		}
		if n := len(l); n > 0 {
			h.R, h.W = h.Read[n-1], h.Write[n-1]
		}
		out = append(out, h)
	}
	return out
}

// diskSpeed is a line in the table of single disks.
type diskSpeed struct {
	Name  string `json:"name"`
	Model string `json:"model"`
	Size  int64  `json:"size"`
	Of    string `json:"of"` // the unit it belongs to
	R     int64  `json:"r"`
	W     int64  `json:"w"`
}

func (t sysTree) speeds(us []ioUnit, disks []string, rate map[string]ioRate) []diskSpeed {
	out := []diskSpeed{}
	for _, d := range disks {
		x := diskSpeed{Name: d, Model: t.str("/sys/block/" + d + "/device/model"), Size: t.size(d), R: rate[d].R, W: rate[d].W}
		for _, u := range us {
			if u.Kind != "disk" && slices.Contains(u.Disks, d) {
				if x.Of != "" { // the system and the volume next to it
					x.Of += "、"
				}
				x.Of += u.Name
			}
		}
		out = append(out, x)
	}
	return out
}
