package main

import (
	"encoding/json"
	"errors"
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
