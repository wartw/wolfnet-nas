package main

import (
	"archive/tar"
	"bytes"
	"encoding/xml"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func testVM() VM {
	return VM{ID: newUUID(), Name: `A <b> & "c"`, OS: "linux", Volume: "volume1", CPUs: 1, MemMB: 256, UEFI: true, Video: "virtio", Weight: 100,
		Disks: []VMDisk{{File: "disk0a1b2c.qcow2", Bus: "virtio", GB: 3}, {File: "disk0a1b2d.qcow2", Bus: "sata", GB: 5, SSD: true, IOPS: 100}},
		Nics:  []VMNic{{Net: "nat", Model: "virtio", MAC: newMAC()}}, PCI: []string{"0000:01:00.0"}, USB: []string{"046d:c52b"}}
}

func TestVMXML(t *testing.T) {
	v := testVM()
	for _, os := range []string{"linux", "windows", "other"} {
		v.OS = os
		x := v.xml()
		d := xml.NewDecoder(strings.NewReader(x))
		for {
			if _, err := d.Token(); err != nil {
				if err.Error() != "EOF" {
					t.Fatal(err, x)
				}
				break
			}
		}
		for _, w := range []string{"A &lt;b&gt; &amp;", "dev='vda'", "dev='sda'", "total_iops_sec>100<", "bus='0x01' slot='0x00' function='0x0'", v.sock()} {
			if !strings.Contains(x, w) {
				t.Error(os, "lacks", w)
			}
		}
	}
	if !reVMID.MatchString(v.ID) || !reMAC.MatchString(v.Nics[0].MAC) {
		t.Error(v.ID, v.Nics[0].MAC)
	}
}

func TestVMCheck(t *testing.T) {
	base := testVM()
	other := testVM()
	other.Name = "other"
	s := State{VMs: []VM{other}, Users: []User{{Name: "bob"}}}
	ok := base
	ok.Users = []string{"bob", "ghost"}
	if err := ok.check(s); err != nil || len(ok.Users) != 1 {
		t.Fatal(err, ok.Users)
	}
	for n, f := range map[string]func(*VM){
		"same name":   func(v *VM) { v.Name = "OTHER" },
		"no name":     func(v *VM) { v.Name = " " },
		"cpus":        func(v *VM) { v.CPUs = 100000 },
		"memory":      func(v *VM) { v.MemMB = 1 << 40 },
		"file":        func(v *VM) { v.Disks = []VMDisk{{File: "../../etc/passwd", Bus: "sata", GB: 1}} },
		"file twice":  func(v *VM) { v.Disks = []VMDisk{base.Disks[0], base.Disks[0]} },
		"bus":         func(v *VM) { v.Disks = []VMDisk{{File: "disk01.qcow2", Bus: "x'", GB: 1}} },
		"ide uefi":    func(v *VM) { v.Disks = []VMDisk{{File: "disk01.qcow2", Bus: "ide", GB: 1}} },
		"secure bios": func(v *VM) { v.UEFI, v.Secure = false, true },
		"iso":         func(v *VM) { v.ISOs = []string{"../x.iso"} },
		"net":         func(v *VM) { v.Nics = []VMNic{{Net: "bridge:x'/>", Model: "virtio"}} },
		"same mac":    func(v *VM) { v.Nics = other.Nics },
		"multicast":   func(v *VM) { v.Nics = []VMNic{{Net: "nat", Model: "virtio", MAC: "01:00:00:00:00:01"}} },
		"usb":         func(v *VM) { v.USB = []string{"1"} },
		"pci":         func(v *VM) { v.PCI = []string{"0000:01:00.9"} },
		"video":       func(v *VM) { v.Video = "x" },
		"keep":        func(v *VM) { v.Every = 1; v.Keep = 0 },
	} {
		v := testVM()
		f(&v)
		if v.check(s) == nil {
			t.Error("accepted:", n)
		}
	}
}

func TestOVA(t *testing.T) {
	d := t.TempDir()
	v := testVM()
	os.WriteFile(d+"/disk1.vmdk", []byte("first"), 0o600)
	os.WriteFile(d+"/disk2.vmdk", []byte("second"), 0o600)
	var b bytes.Buffer
	if err := writeOVA(&b, v, d, []int64{5, 6}); err != nil {
		t.Fatal(err)
	}
	n, out := VM{}, t.TempDir()
	l, err := unpackOVA(func(string) {}, bytes.NewReader(b.Bytes()), out, &n)
	if err != nil || len(l) != 2 || n.CPUs != 1 || n.MemMB != 256 {
		t.Fatal(err, l, n)
	}
	if x, _ := os.ReadFile(l[1]); string(x) != "second" {
		t.Error("disks mixed up")
	}
	// Names in the archive must not lead out of the folder.
	b.Reset()
	w := tar.NewWriter(&b)
	for n, x := range map[string]string{"../../evil.vmdk": "x", "a.ovf": strings.ReplaceAll(v.ovf([]int64{1, 1}), "disk1.vmdk", "../../evil.vmdk")} {
		w.WriteHeader(&tar.Header{Name: n, Size: int64(len(x)), Mode: 0o644})
		w.Write([]byte(x))
	}
	w.Close()
	l, err = unpackOVA(func(string) {}, &b, out+"/", &n)
	if err == nil {
		for _, f := range l {
			if filepath.Dir(f) != out {
				t.Error("left the folder:", f)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(out, "../../evil.vmdk")); err == nil {
		t.Error("wrote outside")
	}
}

func TestStatsAndNames(t *testing.T) {
	m := parseStats("Domain: 'nas-abc'\n  cpu.time=5\n  balloon.usable=7\n\nDomain: 'other'\n")
	if m["abc"]["cpu.time"] != "5" || m["abc"]["balloon.usable"] != "7" {
		t.Error(m)
	}
	if b := bridgeName("enxaabbccddeeff"); len(b) > 15 || b == bridgeName("enxaabbccddee00") {
		t.Error(b)
	}
	s := State{}
	s.Net.Ifs = []NetIf{{Name: "eth0", Share: true}, {Name: "eth1"}}
	if s.ifNow("eth0") != "vb-eth0" || s.ifNow("eth1") != "eth1" {
		t.Error("ifNow")
	}
	s.VMs = []VM{{Name: "a", Nics: []VMNic{{Net: "bridge:eth0"}, {Net: "bridge:eth1"}}}}
	if s.sharedBy(s.Net) != "" || s.sharedBy(NetConf{Ifs: []NetIf{{Name: "eth0"}}}) != "a" {
		t.Error("sharedBy")
	}
	if n := pciNames("0000:00:02.0 \"VGA compatible controller\" \"Intel Corporation\" \"UHD 630\" -r02 \"\" \"\"\n"); n["0000:00:02.0"] != "Intel Corporation UHD 630" {
		t.Error(n)
	}
	if nvBranch("libnvidia-compute-580-server nvidia-x") != "580-server" {
		t.Error("branch")
	}
}

func TestFamilyAndGPU(t *testing.T) {
	l := []PCIDev{{Addr: "a", Name: "GPU", Class: "gpu", With: []string{"b"}, Render: "/dev/dri/renderD128", Driver: "i915"}, {Addr: "b", Name: "Audio", Class: "audio", With: []string{"a"}}, {Addr: "c", Name: "Net", With: []string{"x"}}, {Addr: "d", Name: "SATA", Blocked: "used"}}
	if f, err := family(l, "a"); err != nil || len(f) != 2 {
		t.Error(f, err)
	}
	for _, a := range []string{"c", "d", "z"} {
		if _, err := family(l, a); err == nil {
			t.Error("allowed", a)
		}
	}
	if y, err := gpuCompose([]string{"app"}, l); err != nil || !strings.Contains(y, "/dev/dri") || strings.Contains(y, "nvidia") {
		t.Error(y, err)
	}
	l[0].Driver = "nvidia"
	if y, err := gpuCompose([]string{"app"}, l); err != nil || !strings.Contains(y, "nvidia") {
		t.Error(y, err)
	}
	if _, err := gpuCompose([]string{"app"}, l[1:]); err == nil {
		t.Error("no card, no error")
	}
}

func TestDiskVolumes(t *testing.T) {
	v := VM{ID: "a1", Volume: "vol1", Disks: []VMDisk{{File: "d0.qcow2"}, {File: "d1.qcow2", Volume: "vol2"}, {File: "d2.qcow2", Volume: "vol2"}}}
	if l := v.vols(); !slices.Equal(l, []string{"vol1", "vol2"}) {
		t.Fatal(l)
	}
	if a, b := v.disk(v.Disks[0]), v.disk(v.Disks[1]); a != vmRoot("vol1")+"/a1/d0.qcow2" || b != vmRoot("vol2")+"/a1/d1.qcow2" {
		t.Fatal(a, b)
	}
}
