package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	"nasos/internal/link"
)

func testLayout() link.Layout {
	return link.Layout{Boot: "uefi", Arch: "amd64", Disks: []link.LayoutDisk{
		{Name: "/dev/sda", Size: 20 << 30, Sector: 512, Table: "gpt", ID: "11111111-2222-3333-4444-555555555555", Parts: []link.LayoutPart{
			{Num: 1, Path: "/dev/sda1", Start: 2048, Size: 1 << 20, Type: "C12A7328-F81F-11D2-BA4B-00A0C93EC93B", UUID: "11111111-2222-3333-4444-555555555501"},
			{Num: 2, Path: "/dev/sda2", Start: 2048 + 1<<20, Size: 38 << 20, Type: "0FC63DAF-8483-4772-8E79-3D69D8477DE4", UUID: "11111111-2222-3333-4444-555555555502", Name: "root"}}},
		{Name: "/dev/sdb", Size: 8 << 30, Sector: 512, Table: "gpt", Parts: []link.LayoutPart{{Num: 1, Path: "/dev/sdb1", Start: 2048, Size: 1 << 20, Type: "0FC63DAF-8483-4772-8E79-3D69D8477DE4"}}},
	}, FS: []link.LayoutFS{
		{Dev: "/dev/sda2", Type: "ext4", UUID: "11111111-2222-3333-4444-555555555510", Mount: "/", Used: 3 << 30},
		{Dev: "/dev/sda1", Type: "vfat", UUID: "ABCD-1234", Mount: "/boot/efi", Size: 512 << 20},
		{Dev: "/dev/md0", Type: "ext4", Mount: "/data"},
	}}
}

func TestPlanPC(t *testing.T) {
	p, err := planPC(testLayout())
	if err != nil || len(p.disks) != 1 || len(p.fs) != 2 || len(p.notes) != 1 {
		t.Fatal(p, err)
	}
	d := p.disks[0]
	if l := d.least(); l < 4<<30 || l > 5<<30 {
		t.Error("least", l)
	}
	if _, err := d.script(2 << 30); err == nil {
		t.Error("too small a disk must be refused")
	}
	// Really divide files of several sizes, and read the result back.
	if _, err := exec.LookPath("sfdisk"); err != nil {
		t.Skip()
	}
	for _, size := range []int64{d.least(), 20 << 30, 64 << 30} {
		f := t.TempDir() + "/disk"
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		os.Truncate(f, size)
		s, err := d.script(size)
		if err != nil {
			t.Fatal(err)
		}
		c := exec.Command("sfdisk", f)
		c.Stdin = strings.NewReader(s)
		if o, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%s\n%s", o, s)
		}
		o, _ := exec.Command("sfdisk", "--dump", f).Output()
		if !strings.Contains(string(o), "start=     1050624") || !strings.Contains(string(o), "11111111-2222-3333-4444-555555555502") || !strings.Contains(string(o), `name="root"`) {
			t.Error(string(o))
		}
	}
	l := testLayout()
	l.FS[0].Dev = "/dev/md1"
	if _, err := planPC(l); err == nil {
		t.Error("a system on RAID must be refused")
	}
	l = testLayout()
	l.Disks[0].Parts[1].Type = "x\n1 : start=1"
	p, _ = planPC(l)
	if _, err := p.disks[0].script(20 << 30); err == nil {
		t.Error("evil layout")
	}
}

func TestMkfsPC(t *testing.T) {
	for _, typ := range []string{"ext4", "xfs", "btrfs", "vfat", "swap", "ext3"} {
		f := t.TempDir() + "/fs"
		os.WriteFile(f, nil, 0o600)
		os.Truncate(f, 512<<20)
		u := "11111111-2222-3333-4444-555555555510"
		if typ == "vfat" {
			u = "ABCD-1234"
		}
		c := mkfsPC(link.LayoutFS{Type: typ, UUID: u, Label: "LBL", Size: 512 << 20}, f)
		if _, err := exec.LookPath(c[0]); err != nil {
			t.Log("no", c[0])
			continue
		}
		if o, err := exec.Command(c[0], c[1:]...).CombinedOutput(); err != nil {
			t.Errorf("%v: %s", c, o)
			continue
		}
		o, _ := exec.Command("blkid", "-p", "-o", "export", f).Output()
		if !strings.Contains(string(o), "UUID="+u) || !strings.Contains(string(o), "LABEL=LBL") {
			t.Errorf("%s: %s", typ, o)
		}
	}
	if mkfsPC(link.LayoutFS{Type: "zfs"}, "x") != nil {
		t.Error("zfs")
	}
}

func TestCopyImage(t *testing.T) {
	in := append(append(bytes.Repeat([]byte{1}, 4<<20), make([]byte, 8<<20)...), 7, 8)
	f, _ := os.Create(t.TempDir() + "/x")
	defer f.Close()
	n, err := copyImage(f, bytes.NewReader(in), true, func(int64) {})
	b, _ := os.ReadFile(f.Name())
	if err != nil || n != int64(len(in)) || !bytes.Equal(b, in) {
		t.Error(n, err)
	}
}
