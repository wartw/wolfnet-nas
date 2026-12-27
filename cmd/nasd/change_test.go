package main

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestChangeOptions(t *testing.T) {
	get := func(v Volume, n int, id string) ChangeOpt {
		for _, o := range changeOptions(v, n) {
			if o.ID == id {
				return o
			}
		}
		return ChangeOpt{Why: "missing"}
	}
	for _, c := range []struct {
		kind, level, fs string
		n               int
		id              string
		ok              bool
	}{
		{"md", "raid1", "btrfs", 2, "to:raid5", true},
		{"md", "raid1", "btrfs", 3, "to:raid5", false},
		{"md", "raid5", "btrfs", 4, "remove", true},
		{"md", "raid5", "btrfs", 3, "remove", false}, // would leave 2
		{"md", "raid5", "xfs", 4, "remove", false},
		{"md", "raid5", "ext4", 3, "to:raid1", false},
		{"md", "raid5", "xfs", 3, "to:raid6", true},
		{"md", "raid6", "xfs", 4, "to:raid5", true}, // same size
		{"md", "raid10", "btrfs", 4, "to", false},
		{"md", "hybrid1", "btrfs", 3, "add", true},
		{"zfs", "raidz1", "zfs", 3, "to", false},
		{"zfs", "raidz1", "zfs", 3, "remove", false},
		{"zfs", "raidz1", "zfs", 3, "move", true},
		{"zfs", "mirror", "zfs", 2, "remove", false},
		{"zfs", "mirror", "zfs", 2, "to:stripe", true},
		{"zfs", "stripe", "zfs", 1, "remove", false},
	} {
		if o := get(Volume{Kind: c.kind, Level: c.level, FS: c.fs}, c.n, c.id); (o.Why == "") != c.ok {
			t.Errorf("%+v: %q", c, o.Why)
		}
	}
	for _, l := range levels {
		for _, o := range changeOptions(Volume{Kind: l.Kind, Level: l.ID, FS: "btrfs"}, 4) {
			if o.ID != "move" && findLevel(l.Kind, o.Level) == nil {
				t.Errorf("%s: %+v", l.ID, o)
			}
		}
	}
}

func TestHybridAfter(t *testing.T) {
	r5 := func(n int, s int64) hyArray { return hyArray{"raid5", n, s} }
	r1 := func(n int, s int64) hyArray { return hyArray{"raid1", n, s} }
	for name, c := range map[string]struct {
		lv           string
		arr          []hyArray
		used, usable []int64
		want         []hyArray
	}{
		"third disk":              {"hybrid1", []hyArray{r1(2, 1000)}, []int64{1000, 1000, 0}, []int64{1000, 1000, 1000}, []hyArray{r5(3, 1000)}},
		"larger disk joins both":  {"hybrid1", []hyArray{r5(3, 1000), r1(2, 1000)}, []int64{1000, 2000, 2000, 0}, []int64{1000, 2000, 2000, 2000}, []hyArray{r5(4, 1000), r5(3, 1000)}},
		"two were swapped":        {"hybrid1", []hyArray{r5(3, 1000)}, []int64{1000, 1000, 1000}, []int64{1000, 3000, 3000}, []hyArray{r5(3, 1000), r1(2, 2000)}},
		"only one has space left": {"hybrid1", []hyArray{r5(3, 1000)}, []int64{1000, 1000, 1000}, []int64{1000, 1000, 3000}, []hyArray{r5(3, 1000)}},
		"two failures need four":  {"hybrid2", []hyArray{{"raid6", 4, 1000}}, []int64{1000, 1000, 1000, 1000}, []int64{1000, 3000, 3000, 3000}, []hyArray{{"raid6", 4, 1000}}},
	} {
		got, err := hybridAfter(c.lv, c.arr, c.used, c.usable)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	if _, err := hybridAfter("hybrid1", []hyArray{r1(2, 1000)}, []int64{1000, 1000, 0}, []int64{1000, 1000, 900}); err == nil {
		t.Error("a disk that is too small was accepted")
	}
}

func TestParseGroups(t *testing.T) {
	plain := "  pool: v\n state: ONLINE\nconfig:\n\n\tNAME               STATE     READ WRITE CKSUM\n\tv                  ONLINE       0     0     0\n\t  mirror-0         ONLINE       0     0     0\n\t    /dev/disk/by-id/ata-A-part1  ONLINE       0     0     0\n\t    /dev/disk/by-id/ata-B-part1  ONLINE       0     0     0\n\t  /dev/disk/by-id/ata-C-part1  ONLINE       0     0     0\n\tcache\n\t  /dev/disk/by-id/ata-D-part1  ONLINE       0     0     0\n\nerrors: No known data errors\n"
	real := strings.NewReplacer("/dev/disk/by-id/ata-A-part1", "/dev/sda1", "/dev/disk/by-id/ata-B-part1", "/dev/sdb1", "/dev/disk/by-id/ata-C-part1", "/dev/sdc1", "/dev/disk/by-id/ata-D-part1", "/dev/sdd1").Replace(plain)
	g := parseGroups(plain, real, "v")
	if len(g) != 2 || g[0].Name != "mirror-0" || !reflect.DeepEqual(g[0].Disks, []string{"sda", "sdb"}) || g[1].Type != "disk" || g[1].Disks[0] != "sdc" || g[1].Devs[0] != "/dev/disk/by-id/ata-C-part1" {
		t.Errorf("%+v", g)
	}
	if l := zfsLevel(g[:1]); l != "mirror" {
		t.Error(l)
	}
}

func TestPlanNeedsEveryConfirmation(t *testing.T) {
	save := func() {
		plans.m["tok"] = savedPlan{"volume1", ChangeReq{}, &ChangePlan{Risks: []Risk{{"backup", "a"}, {"drop", "b"}}}, time.Now()}
	}
	save()
	for name, r := range map[string]ChangeReq{
		"wrong token": {Token: "x", Accept: []string{"backup", "drop"}, Confirm: "volume1"},
		"one risk":    {Token: "tok", Accept: []string{"backup"}, Confirm: "volume1"},
		"no name":     {Token: "tok", Accept: []string{"backup", "drop"}},
	} {
		if _, err := takePlan("volume1", r); err == nil {
			t.Error("accepted:", name)
		}
	}
	ok := ChangeReq{Token: "tok", Accept: []string{"drop", "backup"}, Confirm: "volume1"}
	if _, err := takePlan("volume2", ok); err == nil {
		t.Error("accepted for another volume")
	}
	if _, err := takePlan("volume1", ok); err != nil {
		t.Error(err)
	}
	if _, err := takePlan("volume1", ok); err == nil {
		t.Error("used twice")
	}
	save()
	o := plans.m["tok"]
	o.at = time.Now().Add(-time.Hour)
	plans.m["tok"] = o
	if _, err := takePlan("volume1", ok); err == nil {
		t.Error("accepted an old check")
	}
}
