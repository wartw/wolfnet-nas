package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSysSplit(t *testing.T) {
	for _, c := range []struct {
		disk      int64
		mode      string
		sys, data int64 // GiB, data rounded down
	}{
		{120e9, "single", 80, 21},
		{120e9, "raid1", 80, 21},
		{120e9, "zfs", 48, 21},
		{256e9, "single", 80, 147},
		{500e9, "zfs", 93, 329},
		{4000e9, "single", 200, 3514},
		{64e9, "single", 0, 0}, // the limit for a new disk is higher, but it must not break
	} {
		boot := bootSize(c.mode)
		sys, data := sysSplit(c.disk, boot, c.mode == "zfs")
		if sys/gib != c.sys || data/gib != c.data {
			t.Errorf("%+v: %d %d", c, sys/gib, data/gib)
		}
		if sysFront(boot)+sys+data > c.disk-100*mib {
			t.Error(c, "no room left for a slightly smaller disk")
		}
		// Enough for the system itself, swap at its largest, what stays free next to it, and some images.
		if need := int64(swapMax + 10*gib + 30*gib); sys > 0 && c.mode != "zfs" && sys < need {
			t.Error(c, "too small for swap")
		}
	}
}

func TestSysLayoutWithData(t *testing.T) {
	if _, err := exec.LookPath("sfdisk"); err != nil {
		t.Skip("no sfdisk")
	}
	image := func(size int64) string {
		f := filepath.Join(t.TempDir(), "sda")
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(f, size); err != nil {
			t.Fatal(err)
		}
		return f
	}
	write := func(f, table string) string {
		c := exec.Command("sfdisk", "--no-reread", "--no-tell-kernel", f)
		c.Stdin = strings.NewReader(table)
		if o, err := c.CombinedOutput(); err != nil {
			t.Fatal(string(o), table)
		}
		o, _ := exec.Command("sfdisk", "--dump", f).Output()
		return strings.ReplaceAll(string(o), f, "/dev/sda")
	}
	const size = 120034123776
	boot := bootSize("single")
	sys, data := sysSplit(size, boot, false)
	dump := write(image(size), sysLayout(boot, sys, data))
	if strings.Count(dump, "/dev/sda") != 6 || !strings.Contains(dump, `name="nas-data"`) {
		t.Fatal(dump)
	}
	// A new disk that is a little smaller takes the same parts.
	same, err := sameLayout(dump, "/dev/sdb")
	if err != nil || !strings.Contains(same, `/dev/sdb5 : name="nas-data", type=`) {
		t.Fatal(same, err)
	}
	f := image(size - 90*mib)
	if d := write(f, strings.ReplaceAll(same, "/dev/sdb", f)); !strings.Contains(d, `name="nas-data"`) {
		t.Fatal(d)
	}
}

func dataDisk(name string, size, boot, sys int64, last string) string {
	n := func(x int64) string { b, _ := json.Marshal(x); return string(b) }
	p := "/dev/" + name
	return `{"name":"` + name + `","path":"` + p + `","type":"disk","size":` + n(size) + `,"children":[
	{"name":"` + name + `1","path":"` + p + `1","type":"part","size":1048576},
	{"name":"` + name + `2","path":"` + p + `2","type":"part","size":536870912,"fstype":"vfat","label":"NASEFI"},
	{"name":"` + name + `3","path":"` + p + `3","type":"part","size":` + n(boot) + `,"fstype":"ext4","label":"nas-boot"},
	{"name":"` + name + `4","path":"` + p + `4","type":"part","size":` + n(sys) + `,"fstype":"ext4","label":"nas-root"},
	{"name":"` + name + `5","path":"` + p + `5","type":"part","size":20000000000,"partlabel":"nas-data"` + last + `}]}`
}

func TestInstallKeepsData(t *testing.T) {
	var d []blockDev
	const boot, sys = 10 * gib, 80 * gib
	if err := json.Unmarshal([]byte("["+strings.Join([]string{
		dataDisk("sda", 120e9, boot, sys, ""),
		dataDisk("sdb", 120e9, boot, sys, `,"fstype":"linux_raid_member","label":"any:volume1_a1b2-0"`),
		dataDisk("sdc", 240e9, boot, sys, `,"fstype":"linux_raid_member","label":"any:volume2_c3d4-0","children":[{"name":"md127","path":"/dev/md127","type":"raid1","fstype":"LVM2_member"}]`),
		dataDisk("sdd", 240e9, boot, sys, `,"fstype":"zfs_member","label":"volume3"`),
		dataDisk("sde", 240e9, 2*mib, sys, `,"fstype":"zfs_member","label":"volume4"`),
		`{"name":"sdf","path":"/dev/sdf","type":"disk","size":240000000000}`,
	}, ",")+"]"), &d); err != nil {
		t.Fatal(err)
	}
	defer func(f func(string) string) { probePart = f }(probePart)
	probePart = func(string) string { return "" }
	l := installDisks(d, map[string]string{"/dev/md127": "nas_volume2_c3d4"})
	got := ""
	for _, x := range l {
		got += strings.TrimPrefix(x.Path, "/dev/") + "=" + x.Keep + "/" + x.Why + " "
	}
	if got != "sda=/ sdb=volume1/ sdc=volume2/ sdd=volume3/ sde=volume4/volume sdf=/ " {
		t.Fatal(got)
	}
	probePart = func(p string) string { return map[string]string{"/dev/sda5": "btrfs"}[p] }
	if x := installDisks(d[:1], nil); x[0].Keep == "" {
		t.Error("data that udev did not report would be wiped")
	}
	for _, c := range []struct {
		mode  string
		disks string
		sys   int64
		ok    bool
	}{
		{"single", "sda", 80 * gib, true},
		{"single", "sdb", sys, true},
		{"raid1", "sdb sda", sys, true},
		{"raid1", "sdf sdb", sys, true}, // the new one gets the table of the other
		{"zfs", "sdb sda", 0, false},    // its /boot has no room for swap
		{"single", "sde", 0, false},
	} {
		q := installReq{Mode: c.mode}
		pick := []installDisk{}
		for _, n := range strings.Fields(c.disks) {
			q.Disks = append(q.Disks, "/dev/"+n)
			pick = append(pick, l[slices.IndexFunc(l, func(x installDisk) bool { return x.Path == "/dev/"+n })])
		}
		if err := q.check(l); (err == nil) != c.ok {
			t.Error(c, err)
			continue
		}
		if _, s, _, err := q.split(pick); c.ok && (err != nil || s != c.sys) {
			t.Error(c, s, err)
		}
	}
}

func TestSysVolumeNeedsEveryRisk(t *testing.T) {
	s := sysData{State: "free", Disks: []string{"sda"}, Risks: sysRisks(false)}
	all := []string{}
	for _, r := range s.Risks {
		all = append(all, r.ID)
	}
	ok := sysVolumeReq{FS: "btrfs", Accept: all, Confirm: "sda"}
	if err := ok.check(s); err != nil {
		t.Fatal(err)
	}
	for i := range all {
		q := ok
		q.Accept = slices.Delete(slices.Clone(all), i, i+1)
		if q.check(s) == nil {
			t.Error("made without", all[i])
		}
	}
	for n, q := range map[string]sysVolumeReq{"name": {FS: "btrfs", Accept: all}, "fs": {FS: "ntfs", Accept: all, Confirm: "sda"}} {
		if q.check(s) == nil {
			t.Error(n)
		}
	}
	for _, st := range []string{"none", "used", "broken", "old"} {
		s.State = st
		if ok.check(s) == nil {
			t.Error(st)
		}
	}
	ok.Wipe = true // only now, "old" was left over
	if err := ok.check(s); err != nil {
		t.Error(err)
	}
	// What the user has to hear: data lost, faster wear, the system goes too.
	for _, m := range []bool{false, true} {
		b, _ := json.Marshal(sysRisks(m))
		for _, w := range []string{"一起消失", "壽命會更快用完", "系統", "備份"} {
			if !strings.Contains(string(b), w) {
				t.Error(m, w)
			}
		}
	}
}

func TestWearOfSystemDisk(t *testing.T) {
	ok := true
	d := Disk{Use: "system", Volume: "volume1", Smart: Smart{OK: &ok, Wear: 72}}
	c := HealthConf{}.orDefault()
	if v := d.judge(nil, c); v.Level != "watch" || !strings.Contains(strings.Join(v.Why, ""), "volume1") {
		t.Error(v)
	}
	d.Volume = ""
	if v := d.judge(nil, c); v.Level != "ok" {
		t.Error(v)
	}
	d.Volume, d.Smart.Wear, d.Smart.Temp = "volume1", 10, 57
	if v := d.judge(nil, c); v.Level != "watch" || strings.Contains(strings.Join(v.Why, ""), "volume1") {
		t.Error("a warm disk is not worn out", v)
	}
}

func TestSystemDevs(t *testing.T) {
	root := t.TempDir()
	put := func(p, s string) {
		os.MkdirAll(filepath.Dir(root+p), 0o755)
		os.WriteFile(root+p, []byte(s), 0o644)
	}
	for _, n := range []string{"1", "2", "3", "4", "5"} {
		put("/sys/block/sda/sda"+n+"/partition", n)
		put("/sys/block/sda/sda"+n+"/uevent", "DEVNAME=sda"+n+"\n")
	}
	if g := (sysTree{root}).systemDevs("sda"); !slices.Equal(g, []string{"sda"}) {
		t.Error(g)
	}
	put("/sys/block/sda/sda5/uevent", "DEVNAME=sda5\nPARTNAME=nas-data\n")
	if g := (sysTree{root}).systemDevs("sda"); !slices.Equal(g, []string{"sda1", "sda2", "sda3", "sda4"}) {
		t.Error(g)
	}
}

func TestZleaves(t *testing.T) {
	l := zleaves(`  pool: volume1
 state: DEGRADED
  scan: resilver in progress
config:

	NAME                       STATE     READ WRITE CKSUM
	volume1                    DEGRADED     0     0     0
	  mirror-0                 DEGRADED     0     0     0
	    /dev/sda5              ONLINE       0     0     0
	    1234567890             UNAVAIL      0     0     0  was /dev/sdb5

errors: No known data errors
`, "volume1")
	if len(l) != 2 || l[0] != (zleaf{"/dev/sda5", "ONLINE"}) || l[1] != (zleaf{"1234567890", "UNAVAIL"}) {
		t.Error(l)
	}
	if l := zleaves("config:\n\n\tNAME STATE\n\tvolume1 ONLINE 0\n\t  /dev/sda5 ONLINE 0\n\nerrors: No\n", "volume1"); len(l) != 1 {
		t.Error(l)
	}
}

func TestIdleData(t *testing.T) {
	devs := []blockDev{
		{Path: "/dev/vda", Type: "disk", Children: []blockDev{
			{Path: "/dev/vda4", Type: "part", Children: []blockDev{{Path: "/dev/md127", Type: "md"}}},
			{Path: "/dev/vda5", Type: "part", PartName: dataName, Children: []blockDev{{Path: "/dev/md125", Type: "md"}}},
		}},
		{Path: "/dev/vdb", Type: "disk", Children: []blockDev{
			{Path: "/dev/vdb5", Type: "part", PartName: dataName, Children: []blockDev{{Path: "/dev/md124", Type: "raid1"}}},
		}},
		{Path: "/dev/sdc", Type: "disk", Children: []blockDev{{Path: "/dev/sdc1", Type: "part", Children: []blockDev{{Path: "/dev/md123", Type: "md"}}}}},
	}
	if got := idleData(devs); !slices.Equal(got, []string{"/dev/md125"}) {
		t.Fatalf("idleData = %v", got)
	}
}
