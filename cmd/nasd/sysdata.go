package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

/*
Data on the disks that the NAS starts from

The installer gives the system a part of fixed size and leaves the rest of the
disk as an empty part named nas-data. Nothing uses it until an administrator
reads what can go wrong and makes a volume there. A mirrored system gives a
mirrored volume. It is a volume like any other, but it lives and dies with the
disks of the system: replacing one of them moves both, and a full volume can
never take room from the system.

What a volume lies on is read from the disks and not kept in the settings, so
that it stays right after going back a version or a new installation.

A NAS from before has a system part that fills the disk. Neither ext4 in use
nor ZFS can be made smaller, so there is no such part and no offer.
*/

const (
	dataPart = 5
	dataName = "nas-data"
	gib      = 1 << 30
	sysWear  = 70 // percent of its life from which a system disk with data is worth a word
)

// sysSplit divides a new system disk. The system keeps room for updates, the
// images of Docker and, unless it is on ZFS, the swap files with their growth. Both are 0 when too
// little would be left for data: then the system gets everything.
func sysSplit(disk, boot int64, zfs bool) (sys, data int64) {
	sys = 80 * gib
	if zfs {
		sys = 48 * gib // swap is in /boot
	}
	sys = min(max(sys, disk/5), 200*gib) / mib * mib
	// 100 MiB stay free, so that a new disk of the same size always fits.
	data = (disk - sysFront(boot) - sys - 100*mib) / mib * mib
	if data < 10*gib {
		return 0, 0
	}
	return sys, data
}

// partName is the name of a partition in its GPT.
func partName(part string) string {
	b, _ := os.ReadFile("/sys/class/block/" + part + "/uevent")
	for _, l := range strings.Split(string(b), "\n") {
		if n, ok := strings.CutPrefix(l, "PARTNAME="); ok {
			return n
		}
	}
	return ""
}

func partSize(part string) int64 { return sectors("/sys/class/block/" + part + "/size") }

// systemDisks are the disks this NAS runs from.
func systemDisks() []string { return systemMirror().names() }

func (m sysMirror) names() []string {
	l := []string{}
	if m.Kind != "" {
		for _, d := range m.Disks {
			l = append(l, d.Name)
		}
		return l
	}
	_, dev := sysTree{}.mount("/")
	l, _ = sysTree{}.under(dev)
	return l
}

// volumeParts lists the partitions or disks that a volume is made of.
func volumeParts(v Volume) []string {
	l := []string{}
	if v.Kind == "zfs" {
		out, _ := run("zpool", "status", "-PL", v.Name)
		for _, s := range strings.Split(out, "\n") {
			if f := strings.Fields(s); len(f) > 1 && strings.HasPrefix(f[0], "/dev/") {
				l = append(l, filepath.Base(f[0]))
			}
		}
		return l
	}
	for _, a := range mdArrays(v) {
		for _, m := range a.Members {
			l = append(l, m.Part)
		}
	}
	return l
}

// placeOf tells whether a volume made of these partitions is on the disks of
// the system ("yes"), on those of an earlier system ("old") or neither.
func placeOf(parts []string) string {
	if !slices.ContainsFunc(parts, func(p string) bool { return partName(p) == dataName }) {
		return ""
	}
	sys := systemDisks()
	if slices.ContainsFunc(parts, func(p string) bool { return slices.Contains(sys, baseDisk(p)) }) {
		return "yes"
	}
	return "old"
}

var errOnSystem = errors.New("這個儲存空間在系統碟上，不能單獨變更硬碟或模式")

type sysData struct {
	// State is none (no such part), free, old (something from before is in
	// it), used (by Volume) or broken (a system disk is missing).
	State  string   `json:"state"`
	Volume string   `json:"volume"`
	Disks  []string `json:"disks"`
	Size   int64    `json:"size"`
	System int64    `json:"system"` // bytes of the part with the system
	Mirror bool     `json:"mirror"`
	Risks  []Risk   `json:"risks"`
	parts  []string
}

func systemData() sysData {
	m := systemMirror()
	s := sysData{State: "none", Disks: m.names(), Mirror: m.Kind != "", Risks: []Risk{}}
	for _, d := range s.Disks {
		p := partOf(d, dataPart)
		if partName(p) != dataName {
			return s
		}
		s.parts = append(s.parts, p)
		if n := partSize(p); s.Size == 0 || n < s.Size {
			s.Size = n
		}
		s.System = partSize(partOf(d, 4))
	}
	if len(s.parts) == 0 {
		return s
	}
	for _, v := range view().Volumes {
		if slices.ContainsFunc(volumeParts(v), func(p string) bool { return slices.Contains(s.parts, p) }) {
			s.State, s.Volume = "used", v.Name
			return s
		}
	}
	s.Risks = sysRisks(s.Mirror)
	switch {
	case m.Kind != "" && (m.Health == "degraded" || len(s.Disks) < m.Want):
		s.State = "broken"
	case slices.ContainsFunc(s.parts, func(p string) bool { return !blankPart(p) }):
		s.State = "old"
	default:
		s.State = "free"
	}
	return s
}

// blankPart: nothing uses the partition and nothing known is on it.
func blankPart(p string) bool {
	if e, err := os.ReadDir("/sys/class/block/" + p + "/holders"); err != nil || len(e) > 0 {
		return false
	}
	return probePart("/dev/"+p) == ""
}

// sysRisks is what has to be accepted, one by one, before data goes there.
func sysRisks(mirror bool) []Risk {
	lost := "系統碟只有一顆，沒有備援。它壞掉時，系統和放在這裡的資料會一起消失。"
	wear := "存放資料會增加寫入量，硬碟壽命會更快用完。寫壞時不只資料讀不到，NAS 也可能一起無法開機。"
	if mirror {
		lost = "系統碟是鏡像，壞一顆時系統和資料都還在。全部壞掉時，系統和放在這裡的資料會一起消失。"
		wear = "存放資料會增加寫入量，硬碟壽命會更快用完。鏡像的每顆硬碟寫入量相同，可能在差不多的時間壞掉，那時系統和資料會一起失效。"
	}
	return []Risk{
		{"lost", lost},
		{"wear", wear},
		{"slow", "大量讀寫會和系統搶同一組硬碟，這段時間網頁和其他服務會變慢。"},
		{"backup", "換一組新的系統碟時，這裡的資料不會跟著過去。重要的資料要另外備份到資料硬碟、USB 或雲端，快照和鏡像都不能代替備份。"},
	}
}

type sysVolumeReq struct {
	FS      string   `json:"fs"` // btrfs, ext4, xfs, zfs
	Accept  []string `json:"accept"`
	Confirm string   `json:"confirm"` // name of the first system disk
	Wipe    bool     `json:"wipe"`
}

func (r sysVolumeReq) check(s sysData) error {
	switch s.State {
	case "none":
		return errors.New("這台 NAS 的系統碟沒有預留存放資料的空間")
	case "used":
		return fmt.Errorf("這個空間已經是 %s", s.Volume)
	case "broken":
		return errors.New("系統硬碟少了一顆，請先更換")
	case "old":
		if !r.Wipe {
			return errors.New("這個空間裡有之前的資料。請先加回來，或勾選清除")
		}
	}
	if !slices.Contains([]string{"btrfs", "ext4", "xfs", "zfs"}, r.FS) {
		return errors.New("不支援的檔案系統")
	}
	for _, x := range s.Risks {
		if !slices.Contains(r.Accept, x.ID) {
			return errors.New("每一項風險都要確認才能繼續")
		}
	}
	if r.Confirm != s.Disks[0] {
		return errors.New("請輸入系統碟的名稱確認")
	}
	return nil
}

// disksNamed are the disks with these kernel names.
func disksNamed(names []string) ([]Disk, error) {
	all, err := listDisks()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(d Disk) bool { return !slices.Contains(names, d.Name) }), nil
}

func createSysVolume(r sysVolumeReq) (*Job, error) {
	s := systemData()
	if err := r.check(s); err != nil {
		return nil, err
	}
	ds, err := disksNamed(s.Disks)
	if err != nil {
		return nil, err
	}
	if err := refuseWeak(ds); err != nil {
		return nil, err
	}
	return startJob("在系統碟建立儲存空間", func(log func(string)) error {
		if !claim(systemCare) {
			return errBusy
		}
		defer release(systemCare)
		opMu.Lock()
		defer opMu.Unlock()
		s := systemData()
		if err := r.check(s); err != nil {
			return err
		}
		if s.State == "old" {
			for _, d := range ds {
				if err := diskLocked(d); err != nil {
					return err
				}
			}
		}
		for _, p := range s.parts {
			if err := cleanPart(log, p); err != nil {
				return err
			}
		}
		v := Volume{Name: freeVolumeName(), Kind: "md", Level: "basic", FS: r.FS}
		if r.FS == "zfs" {
			v.Kind, v.Level = "zfs", "stripe"
		}
		if s.Mirror {
			v.Level = map[string]string{"md": "raid1", "zfs": "mirror"}[v.Kind]
		}
		if v.Kind == "zfs" {
			paths := []string{}
			for _, d := range ds {
				paths = append(paths, stablePart(d, dataPart))
			}
			if err := createPool(log, v, paths); err != nil {
				return err
			}
		} else {
			paths := []string{}
			for _, p := range s.parts {
				paths = append(paths, "/dev/"+p)
			}
			for _, m := range []string{"raid1", "dm_mod"} {
				run("modprobe", m)
			}
			v.Tag = randHex(2)
			if err := makeArray(log, v.md()+"0", "raid1", paths); err != nil {
				return err
			}
			if err := finishMD(log, &v, []string{"/dev/md/" + v.md() + "0"}); err != nil {
				return err
			}
		}
		return addVolume(v)
	}), nil
}

// cleanPart empties one partition of a disk that stays in use.
func cleanPart(log func(string), p string) error {
	devs, err := lsblk()
	if err != nil {
		return err
	}
	mds := []string{}
	for _, b := range devs {
		b.walk(func(c blockDev) {
			if c.Name != p {
				return
			}
			c.walk(func(x blockDev) {
				switch {
				case strings.HasPrefix(x.Type, "raid") || x.Type == "linear" || x.Type == "md":
					mds = append(mds, x.Path)
				case x.Type == "lvm":
					runOpt(cmdOpt{Log: log}, "dmsetup", "remove", "--retry", x.Path)
				}
			})
		})
	}
	for _, m := range mds {
		run("wipefs", "-a", m)
		run("mdadm", "--stop", m)
	}
	run("mdadm", "--zero-superblock", "/dev/"+p)
	run("zpool", "labelclear", "-f", "/dev/"+p)
	if err := steps(log, []string{"wipefs", "-a", "/dev/" + p}); err != nil {
		return fmt.Errorf("%s 仍被占用，無法清除：%w", p, err)
	}
	run("udevadm", "settle")
	return nil
}

// growSystem gives the empty part to the system. Partition, mirror and file
// system all grow while they are in use.
func growSystem(confirm string) (*Job, error) {
	ok := func() (sysData, error) {
		s := systemData()
		if s.State != "free" {
			return s, errors.New("沒有可以交給系統的空間")
		}
		if m := systemMirror(); m.Kind != "" && m.Health != "healthy" {
			return s, errors.New("系統硬碟正在重建，請等它完成")
		}
		if confirm != s.Disks[0] {
			return s, errors.New("請輸入系統碟的名稱確認")
		}
		return s, nil
	}
	if _, err := ok(); err != nil {
		return nil, err
	}
	return startJob("把剩餘空間交給系統", func(log func(string)) error {
		if !claim(systemCare) {
			return errBusy
		}
		defer release(systemCare)
		opMu.Lock()
		defer opMu.Unlock()
		s, err := ok()
		if err != nil {
			return err
		}
		for _, d := range s.Disks {
			if err := growPart(log, d); err != nil {
				return err
			}
		}
		return growRoot(log)
	}), nil
}

// growPart removes the data part of a disk and lets the one with the system
// reach to the end. Both happen in one write of the table.
func growPart(log func(string), d string) error {
	p := partOf(d, 4)
	before := partSize(p)
	block, _ := strconv.ParseInt(sysStr("/sys/block/"+d+"/queue/logical_block_size"), 10, 64)
	start, _ := strconv.ParseInt(sysStr("/sys/class/block/"+p+"/start"), 10, 64)
	id, err := run("lsblk", "-dno", "PARTUUID", "/dev/"+p)
	if id = strings.TrimSpace(id); err != nil || id == "" || start < 1 || block < 512 {
		return errors.New("讀不到系統分割區的位置")
	}
	if err := steps(log, []string{"sgdisk", "-a", "1", "-d", fmt.Sprint(dataPart), "-d", "4", "-n", fmt.Sprintf("4:%d:0", start*512/block), "-t", "4:8300", "-u", "4:" + id, "/dev/" + d}); err != nil {
		return err
	}
	// The kernel does not read the whole table of a disk in use.
	run("partx", "-d", "--nr", fmt.Sprint(dataPart), "/dev/"+d)
	run("partx", "-u", "--nr", "4", "/dev/"+d)
	run("udevadm", "settle")
	if partSize(p) <= before {
		return errors.New("系統分割區已經變大，但要重新開機才會生效")
	}
	return nil
}

func growRoot(log func(string)) error {
	fs, dev := sysTree{}.mount("/")
	if fs == "zfs" {
		out, err := run("zpool", "status", "-P", sysPool)
		if err != nil {
			return err
		}
		for _, l := range mirrorLeaves(out) {
			if err := steps(log, []string{"zpool", "online", "-e", sysPool, l.Name}); err != nil {
				return err
			}
		}
		return nil
	}
	for _, a := range sysArrays() {
		if a.Name == "nas-root" {
			if err := steps(log, []string{"mdadm", "--grow", "/dev/" + a.Dev, "--size=max"}); err != nil {
				return err
			}
		}
	}
	return steps(log, []string{"resize2fs", "/dev/" + dev})
}

// ---- a new disk in the mirror ----

// systemVolumes are the volumes on the disks of the system.
func systemVolumes() []Volume {
	return slices.DeleteFunc(slices.Clone(view().Volumes), func(v Volume) bool { return placeOf(volumeParts(v)) != "yes" })
}

// dataTo puts the data part of a new system disk into the mirror of a volume,
// in the place of the disk old or of one that is gone.
func dataTo(log func(string), v Volume, d Disk, old string) error {
	part := partOf(d.Name, dataPart)
	if partName(part) != dataName {
		return errors.New(d.Name + " 上沒有存放資料的空間")
	}
	if v.Kind == "zfs" {
		real, err := run("zpool", "status", "-PL", v.Name)
		if err != nil {
			return err
		}
		raw, err := run("zpool", "status", "-P", v.Name)
		if err != nil {
			return err
		}
		from := ""
		names, all := zleaves(raw, v.Name), zleaves(real, v.Name)
		for i, x := range all {
			mine := old != "" && strings.HasPrefix(x.Name, "/dev/") && baseDisk(filepath.Base(x.Name)) == old
			if i < len(names) && (mine || from == "" && x.State != "ONLINE") {
				from = names[i].Name
			}
		}
		if from == "" {
			return nil
		}
		return steps(log, []string{"zpool", "replace", "-f", v.Name, from, stablePart(d, dataPart)})
	}
	for _, a := range mdArrays(v) {
		dev, from := "/dev/"+a.Dev, ""
		for _, m := range a.Members {
			if m.Disk == old && old != "" && strings.Contains(m.State, "in_sync") {
				from = m.Part
			}
		}
		if from == "" && a.Degraded == 0 {
			continue
		}
		run("mdadm", dev, "--remove", "failed")
		run("mdadm", dev, "--remove", "detached")
		if err := steps(log, []string{"mdadm", dev, "--add", "/dev/" + part}); err != nil {
			return err
		}
		if from != "" {
			if err := steps(log, []string{"mdadm", dev, "--replace", "/dev/" + from, "--with", "/dev/" + part}); err != nil {
				return err
			}
		}
	}
	return nil
}

// zleaves lists what a pool is made of, also without a mirror.
func zleaves(out, pool string) []zleaf {
	l, in := []zleaf{}, false
	for _, s := range strings.Split(out, "\n") {
		f := strings.Fields(s)
		switch {
		case strings.HasPrefix(s, "errors:"):
			in = false
		case len(f) < 2:
		case f[0] == "NAME" && f[1] == "STATE":
			in = true
		case !in || f[0] == pool || reGroup.MatchString(f[0]):
		default:
			l = append(l, zleaf{f[0], f[1]})
		}
	}
	return l
}

// waitData waits until the volume is whole again. The caller holds opMu.
func waitData(log func(string), v Volume, old string) error {
	opMu.Unlock()
	defer opMu.Lock()
	bad := 0
	for last := -10.0; ; time.Sleep(5 * time.Second) {
		i := volumeInfo(v)
		busy := i.Progress >= 0
		for _, a := range mdArrays(v) {
			busy = busy || a.Action == "recover" || a.Action == "resync"
		}
		if i.Progress >= last+10 {
			log(fmt.Sprintf("已完成 %.0f%%\n", i.Progress))
			last = i.Progress
		}
		if busy {
			bad = 0
			continue
		}
		if i.Health == "healthy" {
			break
		}
		if bad++; bad > 3 { // the next step may be about to start
			return errors.New(v.Name + " 沒有完成複製，仍然缺少一份")
		}
	}
	for _, a := range mdArrays(v) {
		run("mdadm", "/dev/"+a.Dev, "--remove", "failed")
		for _, m := range a.Members {
			if m.Disk == old && old != "" {
				run("mdadm", "--zero-superblock", "/dev/"+m.Part)
			}
		}
	}
	return nil
}

// rejoin goes on with a volume that did not follow the system to a new disk,
// for example when the NAS was restarted in between: one half is missing or
// still on the old disk. Only a part that is completely empty is used.
func rejoin() {
	for _, v := range view().Volumes {
		i, ok := lastInfo(v)
		if !ok || i.OnSystem != "yes" || i.Progress >= 0 || v.Level != "raid1" && v.Level != "mirror" {
			continue
		}
		sys, old := []string{}, ""
		for _, d := range systemMirror().Disks { // a broken-off change leaves the old one as failed
			if d.OK {
				sys = append(sys, d.Name)
			}
		}
		for _, m := range i.Members {
			if m.Disk != "" && !slices.Contains(sys, m.Disk) {
				old = m.Disk
			}
		}
		if i.Health == "degraded" {
			old = ""
		} else if i.Health != "healthy" || old == "" {
			continue
		}
		have := volumeParts(v)
		ds, err := disksNamed(sys)
		if err != nil || !claim(v.Name) {
			continue
		}
		opMu.Lock()
		for _, d := range ds {
			p := partOf(d.Name, dataPart)
			if partName(p) != dataName || slices.Contains(have, p) || !blankPart(p) {
				continue
			}
			if err := dataTo(func(string) {}, v, d, old); err != nil {
				event("error", v.Name+" 沒有加入新的系統硬碟："+err.Error())
			} else {
				event("info", v.Name+" 開始複製到新的系統硬碟 "+d.Name)
			}
			break
		}
		opMu.Unlock()
		release(v.Name)
	}
}

// idleData lists the data mirrors next to the system that are known but not
// started. After a new installation with one disk blank, such a mirror waits
// for its other half at boot, and nothing else would start it.
func idleData(devs []blockDev) []string {
	l := []string{}
	for _, d := range devs {
		for _, p := range d.Children {
			if p.PartName != dataName {
				continue
			}
			for _, c := range p.Children {
				if c.Type == "md" && !slices.Contains(l, c.Path) {
					l = append(l, c.Path)
				}
			}
		}
	}
	return l
}

// startKeptData starts those mirrors with the disks there are, so that the
// volume can be added back.
func startKeptData() {
	devs, _ := lsblk()
	l := idleData(devs)
	for _, m := range l {
		run("mdadm", "--run", m)
	}
	if len(l) > 0 {
		run("udevadm", "settle", "--timeout=10")
	}
}
