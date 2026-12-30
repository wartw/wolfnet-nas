package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSwapLines(t *testing.T) {
	const root = "UUID=a / ext4 defaults 0 1\n"
	for _, c := range []struct {
		tab, mine string
		others    bool
	}{
		{root, "", false},
		{root + "/swap.img none swap sw,nofail,x-nas.swap 0 0\n", "/swap.img", false},
		{root + "/swap.img none swap sw,nofail,x-nas.swap 0 0\n/swap-2.img none swap sw,nofail,x-nas.swap 0 0\n", "/swap.img /swap-2.img", false},
		{root + "#/swap.img none swap sw,nofail,x-nas.swap 0 0\n", "", true},
		{root + "/swap.img\tnone\tswap\tsw\t0\t0\n", "", true},
		{root + "# /swap.img none swap sw 0 0\n", "", true},
		{root + "UUID=b swap swap defaults 0 0\n", "", true},
		{root + "# swap was on /dev/sda5 during installation\n# a swap file\n", "", false},
		{root + "UUID=c /volume1 btrfs noatime 0 0\n", "", false},
	} {
		if m, o := swapLines(c.tab); strings.Join(m, " ") != c.mine || o != c.others {
			t.Errorf("%q: %q %v", c.tab, m, o)
		}
	}
	l := []string{"/swap.img", "/swap-2.img"}
	a := swapEdit(root, l)
	if m, _ := swapLines(a); !slices.Equal(m, l) || !strings.HasPrefix(a, root) || swapEdit(a, l) != a || swapEdit(a, nil) != root {
		t.Error(a)
	}
	// Other people's lines stay, and so do ours when a volume changes.
	other := root + "/dev/sdb1 none swap sw 0 0\n"
	if swapEdit(swapEdit(other, l), nil) != other || strings.Count(fstabEdit(a, "volume1", "x /volume1 btrfs y 0 0"), swapMark) != 2 {
		t.Error("lost a line")
	}
}

func TestParseSwaps(t *testing.T) {
	l := parseSwaps("Filename\t\t\tType\t\tSize\t\tUsed\t\tPriority\n/swap.img                               file\t\t2097148\t\t12\t\t-2\n/dev/zram0                              partition\t1024\t\t0\t\t100\n")
	if len(l) != 2 || l[0] != (swapDev{"/swap.img", 2097148 << 10, 12 << 10}) || l[1].Name != "/dev/zram0" {
		t.Error(l)
	}
	if len(parseSwaps("Filename\tType\tSize\tUsed\tPriority\n")) != 0 {
		t.Error("the headline is no swap")
	}
}

func TestSwapPlace(t *testing.T) {
	const G = 1 << 30
	for _, c := range []struct {
		name  string
		root  swapDir
		boot  swapDir
		taken string
		path  string
		why   string
	}{
		{"new system", swapDir{"/", "ext4", 90 * G}, swapDir{"/boot", "ext4", 9 * G}, "", "/swap.img", ""},
		{"XFS, one partition", swapDir{"/", "xfs", 25 * G}, swapDir{"/boot", "", 25 * G}, "", "/swap.img", ""},
		{"the second", swapDir{"/", "ext4", 90 * G}, swapDir{"/boot", "ext4", 9 * G}, "/swap.img", "/swap-2.img", ""},
		{"new system on ZFS", swapDir{"/", "zfs", 60 * G}, swapDir{"/boot", "ext4", 40 * G}, "", "/boot/nas-swap/swap-1", ""},
		{"system on ZFS up to 0.7.11", swapDir{"/", "zfs", 90 * G}, swapDir{"/boot", "ext4", 1 * G}, "", "", "ZFS"},
		{"Btrfs", swapDir{"/", "btrfs", 90 * G}, swapDir{"/boot", "ext4", 1 * G}, "", "", "Btrfs"},
		{"disk of 32 GB", swapDir{"/", "ext4", 20 * G}, swapDir{"/boot", "ext4", 1 * G}, "", "/swap.img", ""},
		{"disk of 16 GB", swapDir{"/", "ext4", 8 * G}, swapDir{"/boot", "ext4", 1 * G}, "", "", "空間不夠"},
		{"nearly full", swapDir{"/", "ext4", 18 * G}, swapDir{"/boot", "ext4", 1 * G}, "", "", "空間不夠"},
	} {
		p, why := swapPlace([]swapDir{c.root, c.boot}, swapMin, func(p string) bool { return p == c.taken })
		if p != c.path || (why == "") != (c.why == "") || !strings.Contains(why, c.why) {
			t.Errorf("%s: %q %q", c.name, p, why)
		}
	}
	if swapSpare < 8e9 || (swapMax-swapMin)%swapStep != 0 || zramSize(4*G) != 2*G || zramSize(64*G) != 4*G {
		t.Error("sizes")
	}
	for have, want := range map[int64]int64{0: 10 * G, 4*G - 4096: 6 * G, 9*G + G/2: 1 * G, 10*G - 4096: 0, 10*G - 40<<20: 0, 16 * G: 0} {
		if n := swapMissing(have); n != want {
			t.Error("missing", have, n)
		}
	}
}

func TestSwapWatch(t *testing.T) {
	const G = 1 << 30
	w, now := swapWatch{}, time.Now()
	at := func(s int) time.Time { return now.Add(time.Duration(s) * time.Second) }
	for i, c := range []struct {
		s          int
		size, used int64
		want       bool
	}{
		{0, 0, 0, false},
		{5, 10 * G, 6 * G, false},
		{10, 10 * G, 8 * G, false},
		{30, 10 * G, 9 * G, false},
		{35, 10 * G, 3 * G, false}, // the program that ran away was ended
		{40, 10 * G, 8 * G, false},
		{65, 10 * G, 8 * G, false},
		{70, 10 * G, 8 * G, true},
		{75, 15 * G, 8 * G, false},
		{80, 15 * G, 14 * G, false}, // not again so soon
		{300, 15 * G, 14 * G, false},
		{671, 15 * G, 14 * G, true},
	} {
		if got := w.due(at(c.s), c.size, c.used); got != c.want {
			t.Error(i, c, got)
		} else if got {
			w.grown = at(c.s)
		}
	}
}

func TestSwapPlan(t *testing.T) {
	const G = 1 << 30
	for _, c := range []struct {
		name     string
		c        SwapConf
		f        swapFacts
		kind, do string
	}{
		{"new or updated NAS without swap", SwapConf{}, swapFacts{booted: true}, "", "make"},
		{"update without a restart", SwapConf{}, swapFacts{}, "", "make"},
		{"Ubuntu has made one", SwapConf{}, swapFacts{size: 4 * G, others: true}, "", "make"}, // what is missing
		{"somebody switched it off", SwapConf{}, swapFacts{others: true, booted: true}, swapOther, "leave"},
		{"the other one went away later", SwapConf{Kind: swapOther}, swapFacts{booted: true}, swapOther, "leave"},
		{"files in use", SwapConf{Kind: swapFile}, swapFacts{size: 15 * G, files: true, booted: true}, swapFile, "leave"},
		{"fstab did not start one", SwapConf{Kind: swapFile}, swapFacts{size: 10 * G, files: true, booted: true, idle: true}, swapFile, "on"},
		{"swapoff by hand, nasd starts again", SwapConf{Kind: swapFile}, swapFacts{files: true, idle: true}, swapFile, "leave"},
		{"taken out by hand", SwapConf{Kind: swapFile}, swapFacts{booted: true}, swapOther, "leave"},
		{"zram after a restart", SwapConf{Kind: swapZram}, swapFacts{booted: true}, "", "make"},
		{"zram in use", SwapConf{Kind: swapZram}, swapFacts{size: 2 * G, zram: true}, swapZram, "leave"},
		{"zram, swapoff by hand", SwapConf{Kind: swapZram}, swapFacts{zram: true}, swapZram, "leave"},
		{"off on the page", SwapConf{Off: true}, swapFacts{booted: true}, "", "leave"},
		{"settings of an older version came back: file", SwapConf{}, swapFacts{size: 10 * G, files: true}, swapFile, "leave"},
		{"settings of an older version came back: zram", SwapConf{}, swapFacts{size: 2 * G, zram: true}, swapZram, "leave"},
	} {
		if k, d := swapPlan(c.c, c.f); k != c.kind || d != c.do {
			t.Errorf("%s: %q %q, want %q %q", c.name, k, d, c.kind, c.do)
		}
	}
}
