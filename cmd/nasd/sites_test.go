package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeHost answers commands by a piece of their text and keeps what was run.
type fakeHost struct {
	answers [][2]string // first match wins; "!" in front of the answer is an error
	ran     []string
}

func (f *fakeHost) sh(cmd string) (string, error) {
	f.ran = append(f.ran, cmd)
	for _, a := range f.answers {
		if strings.Contains(cmd, a[0]) {
			if e, bad := strings.CutPrefix(a[1], "!"); bad {
				return "", errors.New(e)
			}
			return a[1], nil
		}
	}
	return "", nil
}

func (f *fakeHost) put(file, cmd string) error {
	f.ran = append(f.ran, "PUT "+file+" < "+cmd)
	return nil
}

// order checks that the pieces were run one after the other.
func (f *fakeHost) order(t *testing.T, want ...string) {
	t.Helper()
	i := 0
	for _, r := range f.ran {
		if i < len(want) && strings.Contains(r, want[i]) {
			i++
		}
	}
	if i < len(want) {
		t.Errorf("missing %q in\n%s", want[i], strings.Join(f.ran, "\n"))
	}
}

func (f *fakeHost) never(t *testing.T, bad string) {
	t.Helper()
	for _, r := range f.ran {
		if strings.Contains(r, bad) {
			t.Errorf("must not run %q", r)
		}
	}
}

func TestSitePVE(t *testing.T) {
	f := &fakeHost{answers: [][2]string{{"pvesh", `[{"vmid":100,"name":"web","node":"a","status":"running","type":"qemu"},{"vmid":101,"name":"ct","node":"a","status":"stopped","type":"lxc"},{"vmid":102,"name":"else","node":"b","type":"qemu"},{"vmid":103,"name":"tpl","node":"a","type":"qemu","template":1}]` + "\n\na\n"}}}
	l, err := pveList(f.sh)
	if err != nil || len(l) != 2 || l[0].State != "running" || l[1].State != "off" {
		t.Fatal(l, err)
	}
	pveBackup(f.sh, l[0], f.put)
	pveBackup(f.sh, l[1], f.put)
	f.order(t, "PUT vzdump-100.vma < vzdump '100'", "PUT vzdump-101.tar")
}

const virtXML = `<domain><devices><disk type="file" device="disk"><source file="/v/a b.qcow2"/><target dev="vda"/></disk><disk type="file" device="cdrom"><target dev="sda"/></disk></devices></domain>`

func TestSiteLibvirt(t *testing.T) {
	v := SiteVM{ID: "u1", Name: "x", State: "running"}
	f := &fakeHost{answers: [][2]string{{"--quiesce", "!no agent"}, {"dumpxml", virtXML}, {"backing-chain", `[{"filename":"/v/a b.qcow2"},{"filename":"/v/base.qcow2"}]`}}}
	if err := virtBackup(f.sh, v, f.put); err != nil {
		t.Fatal(err)
	}
	f.order(t, "PUT domain.xml", "snapshot-create-as", "PUT vda-a b.qcow2 < cat -- '/v/a b.qcow2'", "PUT vda-base1-base.qcow2", "blockcommit", "rm -f -- '/v/a b.qcow2.nas-backup'")
	// The overlay is only deleted once its changes are in the disk.
	f.answers = append([][2]string{{"blockcommit", "!busy"}}, f.answers...)
	f.ran = nil
	if err := virtBackup(f.sh, v, f.put); err == nil {
		t.Error("a failed commit must be reported")
	}
	f.never(t, "rm -f")
	// Off: no snapshot needed.
	f.ran, v.State = nil, "off"
	if err := virtBackup(f.sh, v, f.put); err != nil {
		t.Error(err)
	}
	f.never(t, "snapshot-create-as")
	// Off with an overlay left over: do not touch it.
	f = &fakeHost{answers: [][2]string{{"dumpxml", strings.Replace(virtXML, "b.qcow2", "b.qcow2.nas-backup", 1)}}}
	if virtBackup(f.sh, v, f.put) == nil {
		t.Error("must refuse")
	}
	f.never(t, "rm -f")
	f = &fakeHost{answers: [][2]string{{"dumpxml", strings.Replace(virtXML, `type="file" device="disk"`, `type="network" device="disk"`, 1)}}}
	if virtBackup(f.sh, v, f.put) == nil {
		t.Error("network disks must be refused")
	}
}

func TestSiteESXi(t *testing.T) {
	siteWait = time.Millisecond
	f := &fakeHost{answers: [][2]string{
		{"getallvms", "Vmid   Name   File   Guest OS   Version   Annotation\n12     My VM      [datastore1] My VM/My VM.vmx     ubuntu64Guest   vmx-19\n13     off   [ds 2] off/off.vmx   otherGuest   vmx-19\n---\nConfigFile,\n/vmfs/volumes/5f/My VM/My VM.vmx,\n"},
		{"ls -1", "My VM.vmx\nMy VM.vmdk\nMy VM-flat.vmdk\nMy VM-ctk.vmdk\nMy VM.nvram\nvmware.log\n"},
		{"snapshot.get", "Get Snapshot:\n|-ROOT\n--Snapshot Name        : nas-backup\n--Snapshot Id        : 7\n--Snapshot Desciption  : made\n"},
	}}
	l, err := esxList(f.sh)
	if err != nil || len(l) != 2 || l[0].State != "running" || l[1].State != "off" || l[1].Note != "/vmfs/volumes/ds 2/off/off.vmx" {
		t.Fatal(l, err)
	}
	if err := esxBackup(f.sh, l[0], f.put); err != nil {
		t.Fatal(err)
	}
	f.order(t, "snapshot.create '12'", "PUT My VM.vmdk", "PUT My VM-flat.vmdk", "snapshot.remove '12' 7")
	f.never(t, "PUT vmware.log")
	f.never(t, "PUT My VM-ctk")
}

func TestSiteXen(t *testing.T) {
	const snap = "11111111-2222-3333-4444-555555555555"
	f := &fakeHost{answers: [][2]string{{"vm-snapshot", snap + "\n"}}}
	if err := xenBackup(f.sh, SiteVM{ID: "a", State: "running"}, f.put); err != nil {
		t.Fatal(err)
	}
	f.order(t, "vm-snapshot uuid='a'", "PUT vm.xva < xe vm-export uuid='"+snap, "snapshot-uninstall snapshot-uuid="+snap)
	f = &fakeHost{answers: [][2]string{{"vm-snapshot", "\n"}}}
	if xenBackup(f.sh, SiteVM{ID: "a", State: "running"}, f.put) == nil {
		t.Error("must refuse an answer without an id")
	}
	f.never(t, "snapshot-uninstall")
}

func TestSiteHyperV(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	f := &fakeHost{answers: [][2]string{{"powershell", "D:\\vm\\nas-backup-" + id + "\r\n"}}}
	if err := hvBackup(f.sh, SiteVM{ID: id, State: "running"}, f.put); err != nil {
		t.Fatal(err)
	}
	f.order(t, "powershell", `PUT export.tar < tar.exe -cf - -C "D:\vm\nas-backup-`, "powershell")
	if hvBackup(f.sh, SiteVM{ID: "'; evil"}, f.put) == nil {
		t.Error("must refuse")
	}
}

// Only whole versions count, and machines do not push each other out.
func TestVersionParts(t *testing.T) {
	now := time.Now()
	mk := func(id, vm string, h int, tags ...string) rawVersion {
		return rawVersion{ID: id, Tags: append(tags, "vm:"+vm), Paths: []string{"/" + id}, came: now.Add(-time.Duration(h) * time.Hour)}
	}
	vs, loose := group([]rawVersion{mk("a1", "A", 5, "part:s1"), mk("a2", "A", 5, "part:s1"), mk("a", "A", 5, "set:s1"), mk("b1", "B", 1, "part:s2"), mk("b", "B", 1, "set:s2"), mk("c1", "A", 0, "part:s3")})
	if len(vs) != 2 || len(vs[1].Parts) != 2 || len(loose) != 1 || loose[0].ID != "c1" {
		t.Fatal(vs, loose)
	}
	if old := (KeepRule{Last: 1}).expired(vs); len(old) != 0 {
		t.Error("the only version of a machine was dropped:", old)
	}
}
