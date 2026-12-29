package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeSys builds the parts of /sys and /proc that the monitor reads.
type fakeSys struct {
	t *testing.T
	sysTree
}

func newFakeSys(t *testing.T) fakeSys { return fakeSys{t, sysTree{t.TempDir()}} }

func (f fakeSys) file(p, s string) {
	f.t.Helper()
	os.MkdirAll(filepath.Dir(f.root+p), 0o755)
	if err := os.WriteFile(f.root+p, []byte(s+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f fakeSys) link(p, to string) {
	f.t.Helper()
	os.MkdirAll(filepath.Dir(f.root+p), 0o755)
	if err := os.Symlink(f.root+to, f.root+p); err != nil {
		f.t.Fatal(err)
	}
}

func (f fakeSys) disk(n string, mb int, parts ...string) {
	d := "/sys/devices/" + n
	f.file(d+"/size", fmt.Sprint(mb*2048))
	f.file(d+"/device/model", "Disk "+n)
	f.link("/sys/block/"+n, d)
	f.link("/sys/class/block/"+n, d)
	for i, p := range parts {
		f.file(d+"/"+p+"/partition", fmt.Sprint(i+1))
		f.link("/sys/class/block/"+p, d+"/"+p)
	}
}

func (f fakeSys) made(n string, of ...string) string {
	d := "/sys/devices/virtual/" + n
	f.file(d+"/size", "1000000")
	os.MkdirAll(f.root+d+"/slaves", 0o755)
	f.link("/sys/block/"+n, d)
	f.link("/sys/class/block/"+n, d)
	for _, s := range of {
		f.link(d+"/slaves/"+s, "/sys/class/block/"+s)
	}
	return d
}

func (f fakeSys) md(n string, degraded int, of ...string) {
	f.file(f.made(n, of...)+"/md/degraded", fmt.Sprint(degraded))
}

func (f fakeSys) dm(n, name string, of ...string) { f.file(f.made(n, of...)+"/dm/name", name) }

func (f fakeSys) stats(kv ...any) {
	s := "   7       0 loop0 5 0 999 0 5 0 999 0 0 0 0\n"
	for i := 0; i < len(kv); i += 3 {
		s += fmt.Sprintf("   8 %d %s 1 0 %d 0 1 0 %d 0 0 0 0 0 0 0 0\n", i, kv[i], kv[i+1], kv[i+2])
	}
	f.file("/proc/diskstats", s)
}

func (f fakeSys) zfs(pool, state, iostats string, written ...int) {
	d := "/proc/spl/kstat/zfs/" + pool
	f.file(d+"/state", state)
	f.file(d+"/iostats", "26 1 0x01 25 6800 1 2\nname                            type data\ntrim_bytes_written              4    777\n"+iostats)
	for i, n := range written {
		f.file(fmt.Sprintf("%s/objset-0x%d", d, i), fmt.Sprintf("41 1 0x01 7 2160 1 2\nname type data\ndataset_name 7 %s/a\nwrites 4 3\nnwritten 4 %d\nnread 4 999999\n", pool, n))
	}
}

func brief(us []ioUnit) string {
	out := []string{}
	for _, u := range us {
		src := u.Pool
		if src == "" {
			src = strings.Join(u.Devs, "+")
		}
		out = append(out, u.Name+"="+src+"("+strings.Join(u.Disks, ",")+")"+u.Health)
	}
	return strings.Join(out, " ")
}

func infos(m map[string]VolumeInfo) func(Volume) (VolumeInfo, bool) {
	return func(v Volume) (VolumeInfo, bool) { i, ok := m[v.Name]; return i, ok }
}

func machine(t *testing.T) (fakeSys, []Volume, map[string]VolumeInfo) {
	f := newFakeSys(t)
	f.disk("sda", 100000, "sda1", "sda2")
	for _, d := range []string{"sdb", "sdc", "sdd"} {
		f.disk(d, 100000, d+"1", d+"2")
	}
	f.disk("sde", 100000)
	f.disk("sdf", 100000)
	f.disk("sdz", 500)
	f.disk("sdaa", 500)
	f.disk("sr0", 700) // a disc in the drive
	f.disk("sdg", 0)   // an empty card reader
	f.dm("dm-0", "ubuntu--vg-ubuntu--lv", "sda2")
	// A hybrid volume: two arrays in one volume group.
	f.md("md127", 0, "sdb1", "sdc1", "sdd1")
	f.md("md126", 0, "sdc2", "sdd2")
	f.dm("dm-1", "nas_volume1_ab12-data", "md126", "md127")
	f.file("/sys/dev/block/x", "")
	f.link("/sys/dev/block/253:0", "/sys/class/block/dm-0")
	f.link("/sys/dev/block/8:1", "/sys/class/block/sda1")
	f.file("/proc/self/mountinfo", "22 1 0:5 / /proc rw - proc proc rw\n30 1 253:0 / / rw,relatime shared:1 - ext4 /dev/mapper/ubuntu--vg-ubuntu--lv rw\n31 30 8:1 / /boot rw - ext4 /dev/sda1 rw")
	f.zfs("volume2", "ONLINE", "arc_read_bytes 4 1000\narc_write_bytes 4 2000\ndirect_read_bytes 4 10\ndirect_write_bytes 4 20\n")
	vols := []Volume{{Name: "volume1", Kind: "md", Tag: "ab12"}, {Name: "volume2", Kind: "zfs"}}
	info := map[string]VolumeInfo{
		"volume1": {Health: "healthy", Size: 1000, Used: 400},
		"volume2": {Health: "healthy", Size: 2000, Used: 0, Members: []Member{{"sde", "ONLINE", "資料"}, {"sdf", "ONLINE", "快取"}}},
	}
	return f, vols, info
}

func TestUnits(t *testing.T) {
	f, vols, info := machine(t)
	us, disks := f.units(vols, infos(info))
	if g, w := brief(us), "volume1=dm-1(sdb,sdc,sdd)healthy volume2=volume2(sde,sdf)healthy 系統碟=sda(sda) 硬碟 sdz=sdz(sdz) 硬碟 sdaa=sdaa(sdaa)"; g != w {
		t.Errorf("\n got %s\nwant %s", g, w)
	}
	if g := strings.Join(disks, " "); g != "sda sdb sdc sdd sde sdf sdz sdaa" {
		t.Error(g)
	}
	if us[0].Used != 400 || us[0].Size != 1000 || us[1].Used != 0 || us[3].Used != -1 || us[3].Size != 500<<20 {
		t.Errorf("space: %+v", us)
	}
	sp := f.speeds(us, disks, map[string]ioRate{"sdb": {1, 2}})
	if sp[1] != (diskSpeed{"sdb", "Disk sdb", 100000 << 20, "volume1", 1, 2}) || sp[0].Of != "系統碟" || sp[6].Of != "" {
		t.Errorf("%+v", sp)
	}
}

func TestUnitsTrouble(t *testing.T) {
	f, vols, info := machine(t)
	// The kernel knows at once that a disk is missing.
	f.file("/sys/devices/virtual/md126/md/degraded", "1")
	f.zfs("volume2", "DEGRADED", "")
	us, _ := f.units(vols, infos(info))
	if us[0].Health != "degraded" || us[1].Health != "degraded" {
		t.Error(brief(us))
	}
	// But volumeInfo knows that it is being rebuilt.
	info["volume1"] = VolumeInfo{Health: "rebuilding"}
	if us, _ = f.units(vols, infos(info)); us[0].Health != "rebuilding" {
		t.Error(brief(us))
	}
	f.zfs("volume2", "SUSPENDED", "")
	os.Remove(f.root + "/sys/devices/virtual/dm-1/dm/name")
	info["volume1"] = VolumeInfo{Health: "healthy", Members: []Member{{Disk: "sdb"}, {Disk: "sdc"}, {Disk: "sdd"}}}
	us, _ = f.units(vols, infos(info))
	if us[0].Health != "failed" || us[1].Health != "failed" || len(us) != 5 {
		t.Error(brief(us))
	}
	// Not one disk on its own as long as the disks of a pool are not known.
	if us, _ = f.units(vols, infos(nil)); len(us) != 3 {
		t.Error(brief(us))
	}
	// No volume at all, then without any disk.
	if us, _ = f.units(nil, infos(nil)); us[0].Kind != "system" || len(us) != 8 {
		t.Error(brief(us))
	}
	if us, _ = newFakeSys(t).units(nil, infos(nil)); len(us) != 0 {
		t.Error(brief(us))
	}
}

func TestUnitsSystemMirror(t *testing.T) {
	f := newFakeSys(t)
	f.disk("nvme0n1", 100000, "nvme0n1p3", "nvme0n1p4")
	f.disk("nvme1n1", 100000, "nvme1n1p3", "nvme1n1p4")
	f.disk("sda", 100000, "sda1")
	f.md("md0", 0, "nvme0n1p3", "nvme1n1p3")
	f.md("md1", 0, "nvme0n1p4", "nvme1n1p4")
	f.md("md5", 0, "sda1") // somebody else's
	f.link("/sys/dev/block/9:0", "/sys/class/block/md0")
	f.link("/sys/dev/block/9:1", "/sys/class/block/md1")
	f.file("/proc/self/mountinfo", "30 1 9:1 / / rw - ext4 /dev/md1 rw\n31 30 9:0 / /boot rw - ext4 /dev/md0 rw")
	us, _ := f.units(nil, infos(nil))
	if g := brief(us); g != "系統碟=md0+md1(nvme0n1,nvme1n1) 硬碟 sda=sda(sda)" {
		t.Error(g)
	}
	// The same with ZFS: the pool, and both disks through /boot.
	f.file("/proc/self/mountinfo", "30 1 0:30 / / rw - zfs nas-system/ROOT/nas rw\n31 30 9:0 / /boot rw - ext4 /dev/md0 rw")
	us, _ = f.units(nil, infos(nil))
	if g := brief(us); g != "系統碟=nas-system(nvme0n1,nvme1n1) 硬碟 sda=sda(sda)" {
		t.Error(g)
	}
	// btrfs has a device number of its own.
	f.link("/dev/mapper/x", "/sys/class/block/sda1")
	f.file("/proc/self/mountinfo", "30 1 0:40 /@ / rw - btrfs /dev/mapper/x rw")
	us, _ = f.units(nil, infos(nil))
	if us[0].ID != "system" || !slices.Equal(us[0].Disks, []string{"sda"}) {
		t.Error(brief(us))
	}
}

func TestCount(t *testing.T) {
	f, vols, info := machine(t)
	us, _ := f.units(vols, infos(info))
	read := func() map[string]ioCount {
		ds, out := f.diskstats(), map[string]ioCount{}
		for _, u := range us {
			out[u.ID] = f.count(u, ds)
		}
		return out
	}
	f.stats("sda", 0, 0, "sdb", 0, 0, "sdc", 0, 0, "sdd", 0, 0, "md127", 0, 0, "dm-1", 0, 0, "sde", 0, 0)
	a := read()
	// 1 MB for the volume is 1.5 MB on its disks, and is counted once.
	f.stats("sda", 2, 4, "sdb", 0, 1000, "sdc", 0, 1000, "sdd", 0, 1000, "md127", 0, 2000, "dm-1", 6, 2000, "sde", 8, 8)
	f.zfs("volume2", "ONLINE", "arc_read_bytes 4 5000\narc_write_bytes 4 7000\ndirect_read_bytes 4 510\ndirect_write_bytes 4 20\n")
	b := read()
	for id, want := range map[string]ioRate{"volume1": {6 * 256, 2000 * 256}, "volume2": {4500 / 2, 2500}, "system": {512, 1024}} {
		if g := b[id].since(a[id], 2); g != want {
			t.Error(id, g, want)
		}
	}
	if g := a["volume1"].since(b["volume1"], 2); g != (ioRate{}) {
		t.Error("counters that start again", g)
	}
	if g := b["volume1"].since(a["volume1"], 0); g != (ioRate{}) {
		t.Error("no time in between", g)
	}
	c := b["volume1"]
	c.src = "dm-9"
	if g := c.since(a["volume1"], 1); g != (ioRate{}) {
		t.Error("another device", g)
	}
}

// ZFS before 2.3 does not count for the pool.
func TestCountOldZFS(t *testing.T) {
	f := newFakeSys(t)
	u := ioUnit{Pool: "volume2", Data: []string{"sde", "sdf"}}
	f.stats("sde", 0, 0, "sdf", 0, 0)
	f.zfs("volume2", "ONLINE", "", 100, 5000)
	a := f.count(u, f.diskstats())
	f.stats("sde", 4, 999, "sdf", 2, 999)
	f.zfs("volume2", "ONLINE", "", 1100, 7000, 9999999) // the third was mounted in between
	b := f.count(u, f.diskstats())
	if g := b.since(a, 1); g != (ioRate{6 * 512, 3000}) {
		t.Error(g)
	}
	os.Remove(f.root + "/proc/spl/kstat/zfs/volume2/objset-0x1")
	if g := f.count(u, f.diskstats()).since(b, 1); g != (ioRate{}) {
		t.Error("a file system went away", g)
	}
	os.RemoveAll(f.root + "/proc/spl")
	if g := f.count(u, f.diskstats()).since(b, 1); g != (ioRate{}) {
		t.Error("the pool went away", g)
	}
}

func TestUnitHistory(t *testing.T) {
	l := []Sample{{}, {io: map[string]ioRate{"volume1": {1, 2}}}, {io: map[string]ioRate{"volume1": {3, 4}, "gone": {5, 6}}}}
	h := unitHistories([]ioUnit{{ID: "volume1"}, {ID: "new"}}, l)
	if len(h) != 2 || !slices.Equal(h[0].Read, []int64{0, 1, 3}) || !slices.Equal(h[0].Write, []int64{0, 2, 4}) || h[0].R != 3 || !slices.Equal(h[1].Read, []int64{0, 0, 0}) {
		t.Errorf("%+v", h)
	}
	if h := unitHistories([]ioUnit{{ID: "a"}}, nil); h[0].Read == nil || h[0].R != 0 {
		t.Errorf("before the first sample: %+v", h)
	}
}

func TestParseMem(t *testing.T) {
	m := parseMem("MemTotal:  100 kB\nMemFree: 1 kB\nMemAvailable: 40 kB\nSwapCached: 5 kB\nSwapTotal: 50 kB\nSwapFree: 20 kB\n")
	if m != (memory{102400, 40960, 51200, 20480}) {
		t.Errorf("%+v", m)
	}
	if m := parseMem("MemTotal: 100 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB"); m.swapTotal != 0 {
		t.Errorf("%+v", m)
	}
}

func TestRememberInfo(t *testing.T) {
	v := Volume{Name: "remember", Kind: "zfs"}
	rememberInfo(VolumeInfo{Volume: v, Health: "healthy", Members: []Member{{Disk: "sdx"}}})
	rememberInfo(VolumeInfo{Volume: v, Health: "failed"})
	if i, ok := lastInfo(v); !ok || i.Health != "failed" || len(i.Members) != 1 {
		t.Errorf("%+v", i)
	}
	v.Kind, v.Tag = "md", "new"
	if _, ok := lastInfo(v); ok {
		t.Error("an earlier volume with this name")
	}
	rememberInfo(VolumeInfo{Volume: v})
	if i, _ := lastInfo(v); len(i.Members) != 0 {
		t.Errorf("%+v", i)
	}
}

// What one line for the page costs, with 12 volumes of 3 disks, half of them
// ZFS with 40 file systems each and the old counters.
func BenchmarkCount(b *testing.B) {
	t := &testing.T{}
	f := fakeSys{t, sysTree{b.TempDir()}}
	var vols []Volume
	info, st := map[string]VolumeInfo{}, []any{}
	for v := range 12 {
		n, ds := fmt.Sprint("volume", v+1), []string{}
		for d := range 3 {
			x := fmt.Sprintf("sd%c%c", 'a'+v, 'a'+d)
			ds = append(ds, x+"1")
			f.disk(x, 1000, x+"1")
			st = append(st, x, 1, 2)
			info[n] = VolumeInfo{Members: append(info[n].Members, Member{Disk: x, Role: "資料"})}
		}
		if v%2 == 0 {
			f.md(fmt.Sprint("md", v), 0, ds...)
			f.dm(fmt.Sprint("dm-", v), "nas_"+n+"_x-data", fmt.Sprint("md", v))
			vols = append(vols, Volume{Name: n, Kind: "md", Tag: "x"})
			st = append(st, fmt.Sprint("dm-", v), 5, 6)
		} else {
			f.zfs(n, "ONLINE", "", make([]int, 40)...)
			vols = append(vols, Volume{Name: n, Kind: "zfs"})
		}
	}
	f.stats(st...)
	us, _ := f.units(vols, infos(info))
	if len(us) != 12 {
		b.Fatal(brief(us))
	}
	b.Run("count", func(b *testing.B) {
		for b.Loop() {
			ds := f.diskstats()
			for _, u := range us {
				f.count(u, ds)
			}
		}
	})
	b.Run("units", func(b *testing.B) {
		for b.Loop() {
			f.units(vols, infos(info))
		}
	})
}
