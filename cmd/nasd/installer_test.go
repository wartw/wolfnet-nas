package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestInstallDisks(t *testing.T) {
	var d []blockDev
	json.Unmarshal([]byte(`[
	{"name":"sda","path":"/dev/sda","type":"disk","size":240000000000},
	{"name":"sdb","path":"/dev/sdb","type":"disk","size":240000000000,"children":[{"name":"sdb1","path":"/dev/sdb1","type":"part","fstype":"ntfs"}]},
	{"name":"sdc","path":"/dev/sdc","type":"disk","size":8000000000000,"children":[{"name":"sdc1","path":"/dev/sdc1","type":"part","fstype":"zfs_member","label":"volume1"}]},
	{"name":"sdd","path":"/dev/sdd","type":"disk","size":8000000000000,"children":[{"name":"sdd1","path":"/dev/sdd1","type":"part","fstype":"LVM2_member"}]},
	{"name":"sde","path":"/dev/sde","type":"disk","size":8000000000000,"children":[{"name":"sde1","path":"/dev/sde1","type":"part","fstype":"linux_raid_member","label":"x:nas_volume2_1"}]},
	{"name":"sdf","path":"/dev/sdf","type":"disk","size":8000000000},
	{"name":"sdg","path":"/dev/sdg","type":"disk","size":32000000000,"tran":"usb","children":[{"name":"sdg1","path":"/dev/sdg1","type":"part","fstype":"iso9660","label":"NAS_INSTALL"}]},
	{"name":"nvme0n1","path":"/dev/nvme0n1","type":"disk","size":240000000000,"children":[{"name":"nvme0n1p3","path":"/dev/nvme0n1p3","type":"part","fstype":"linux_raid_member","label":"any:nas-boot"},{"name":"nvme0n1p4","path":"/dev/nvme0n1p4","type":"part","fstype":"zfs_member","label":"nas-system"}]},
	{"name":"sdh","path":"/dev/sdh","type":"disk","size":240000000000,"children":[{"name":"sdh3","path":"/dev/sdh3","type":"part","fstype":"LVM2_member"}]}]`), &d)
	l := installDisks(d, map[string]string{"/dev/sdd1": "nas_volume3_ab", "/dev/sdh3": "ubuntu-vg"})
	got := ""
	for _, x := range l {
		got += strings.TrimPrefix(x.Path, "/dev/") + "=" + x.Why
		if x.Full {
			got += "!"
		}
		got += " "
	}
	if got != "sda= sdb=! sdc=volume! sdd=volume! sde=volume! sdf=small nvme0n1=! sdh=! " {
		t.Error(got)
	}
	for _, c := range []struct {
		q  installReq
		ok bool
	}{
		{installReq{Disks: []string{"/dev/sda"}, Mode: "single"}, true},
		{installReq{Disks: []string{"/dev/sda", "/dev/sdb"}, Mode: "single"}, false},
		{installReq{Disks: []string{"/dev/sda", "/dev/sdb"}, Mode: "raid1"}, true},
		{installReq{Disks: []string{"/dev/sda", "/dev/sda"}, Mode: "zfs"}, false},
		{installReq{Disks: []string{"/dev/sdc"}, Mode: "single"}, false},
		{installReq{Disks: []string{"/dev/sda"}, Mode: "single", Addr: "192.168.1.10/24", Gate: "192.168.1.1", DNS: []string{"1.1.1.1"}}, true},
		{installReq{Disks: []string{"/dev/sda"}, Mode: "single", Addr: "192.168.1.10"}, false},
		{installReq{Disks: []string{"/dev/sda"}, Mode: "single", Addr: "192.168.1.10/24", Gate: "192.168.2.1"}, false},
		{installReq{Disks: []string{"/dev/sda"}, Mode: "single", Addr: "192.168.1.10/24", DNS: []string{"x"}}, false},
		{installReq{Disks: []string{"/dev/sda"}, Mode: "single", Host: "bad name"}, false},
	} {
		if err := c.q.check(l); (err == nil) != c.ok {
			t.Error(c.q, err)
		}
	}
	p := installPlan(installReq{Addr: "192.168.1.10/24", Gate: "192.168.1.1", DNS: []string{"1.1.1.1"}}, []string{"eno1", "eno2"})
	if err := p.check([]string{"eno1", "eno2"}); err != nil {
		t.Error(err)
	}
	if s := p.plan(); !strings.Contains(s, "192.168.1.10/24") || !strings.Contains(s, "1.1.1.1") {
		t.Error(s)
	}
	if partOf("/dev/nvme0n1", 2) != "/dev/nvme0n1p2" || partOf("/dev/sda", 2) != "/dev/sda2" {
		t.Error("partition names")
	}
}

func TestConsoleErr(t *testing.T) {
	for _, e := range []error{errNoMedium, errNoKernel, errNoInitrd, errNoMenu, errors.New("busy")} {
		if s := consoleErr(e); s == "" || strings.Contains(s, "?") {
			t.Errorf("%v: %q", e, s)
		}
	}
	if s := consoleErr(errors.New("找不到硬碟 /dev/vda")); !strings.Contains(s, "/dev/vda") || !strings.Contains(s, "browser") {
		t.Error(s)
	}
}

func TestRescueHookReadsCDs(t *testing.T) {
	for _, s := range []string{"copy_exec /usr/lib/udev/cdrom_id", "60-cdrom_id.rules", "sr_mod", "isofs"} {
		if !strings.Contains(rescueHook, s) {
			t.Error("missing", s)
		}
	}
}

func TestInstallDiskSize(t *testing.T) {
	for size, why := range map[int64]string{
		120034123776: "", // what every maker sells as 120 GB
		120 << 30:    "", // "120G" of a virtual machine
		120000000000: "",
		119000000000: "small",
		64 << 30:     "small",
		14100000000:  "small", // enough up to 0.7.11
	} {
		l := installDisks([]blockDev{{Name: "sda", Path: "/dev/sda", Type: "disk", Size: size}, {Name: "sdb", Path: "/dev/sdb", Type: "disk", Size: 240e9}}, nil)
		if l[0].Why != why || (l[0].GB() == "120 GB") && why != "" {
			t.Error(size, l[0].GB(), l[0].Why)
		}
		for _, q := range []installReq{{Disks: []string{"/dev/sda"}, Mode: "single"}, {Disks: []string{"/dev/sda", "/dev/sdb"}, Mode: "raid1"}, {Disks: []string{"/dev/sdb", "/dev/sda"}, Mode: "zfs"}} {
			if err := q.check(l); (err == nil) != (why == "") || err != nil && !strings.Contains(err.Error(), "120 GB") {
				t.Error(size, q.Mode, err)
			}
		}
	}
	// The scripts for an Ubuntu that is there have to agree.
	for _, f := range []string{"../../install/install.sh", "../../install/deb/preinst"} {
		if b, _ := os.ReadFile(f); !strings.Contains(string(b), fmt.Sprintf("$1<%.1fe9", minDisk/1e9)) {
			t.Error(f, "has another limit")
		}
	}
}

func TestSysLayout(t *testing.T) {
	for mode, kib := range map[string]string{"single": "size=10485760KiB,", "raid1": "size=10485760KiB,", "zfs": "size=44040192KiB,"} {
		if l := sysLayout(bootSize(mode), 0, 0); !strings.Contains(l, kib) || strings.Count(l, "\n") != 5 {
			t.Error(mode, l)
		}
	}
}

func TestSameLayout(t *testing.T) {
	const head = "label: gpt\nlabel-id: 0A0B0C0D-0000-4000-8000-000000000001\ndevice: /dev/sda\nunit: sectors\nfirst-lba: 34\nlast-lba: 41943006\nsector-size: 512\n\n"
	const types = "21686148-6449-6E6F-744E-656564454649 C12A7328-F81F-11D2-BA4B-00A0C93EC93B 0FC63DAF-8483-4772-8E79-3D69D8477DE4 0FC63DAF-8483-4772-8E79-3D69D8477DE4"
	k := strings.Fields(types)
	// As 0.7.11 made it
	old := head + "/dev/sda1 : start=        2048, size=        2048, type=" + k[0] + ", uuid=0A0B0C0D-0000-4000-8000-000000000002\n" +
		"/dev/sda2 : start=        4096, size=     1048576, type=" + k[1] + ", uuid=0A0B0C0D-0000-4000-8000-000000000003\n" +
		"/dev/sda3 : start=     1052672, size=     4194304, type=" + k[2] + ", uuid=0A0B0C0D-0000-4000-8000-000000000004\n" +
		"/dev/sda4 : start=     5246976, size=    36694016, type=" + k[3] + ", uuid=0A0B0C0D-0000-4000-8000-000000000005\n"
	want := "label: gpt\n/dev/nvme0n1p1 : size=1024KiB, type=" + k[0] + "\n/dev/nvme0n1p2 : size=524288KiB, type=" + k[1] + "\n/dev/nvme0n1p3 : size=2097152KiB, type=" + k[2] + "\n/dev/nvme0n1p4 : type=" + k[3] + "\n"
	if l, err := sameLayout(old, "/dev/nvme0n1"); l != want || err != nil {
		t.Error(l, err)
	}
	// One more part behind it, on a disk with sectors of 4096 bytes
	five := strings.Replace(old, "sector-size: 512", "sector-size: 4096", 1) + "/dev/sda5 : start=50000000, size=100, type=" + k[3] + "\n"
	if l, _ := sameLayout(five, "/dev/sdb"); !strings.Contains(l, "/dev/sdb4 : size=146776064KiB, type=") || !strings.HasSuffix(l, "/dev/sdb5 : type="+k[3]+"\n") {
		t.Error(l)
	}
	for _, bad := range []string{"", head, strings.Replace(old, k[2], "83", 1), old[:len(old)/2]} {
		if l, err := sameLayout(bad, "/dev/sdb"); err == nil {
			t.Error("accepted", l)
		}
	}
}

func TestLeftovers(t *testing.T) {
	d := blockDev{Path: "/dev/vda", Type: "disk", Children: []blockDev{
		{Path: "/dev/vda3", Type: "part", Children: []blockDev{{Path: "/dev/md127", Type: "md"}}},
		{Path: "/dev/vda4", Type: "part", Children: []blockDev{{Path: "/dev/md126", Type: "raid1", Children: []blockDev{{Path: "/dev/mapper/x", Type: "lvm"}}}}},
		{Path: "/dev/vda2", Type: "part", FSType: "vfat"},
	}}
	got := []string{}
	for _, c := range leftovers(d) {
		got = append(got, c.Path)
	}
	if want := []string{"/dev/mapper/x", "/dev/md126", "/dev/md127"}; !slices.Equal(got, want) {
		t.Fatalf("leftovers = %v, want %v", got, want)
	}
}
