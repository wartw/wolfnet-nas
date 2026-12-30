package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

/*
The mirror that the NAS itself starts from, as the installer made it: on each
disk a part for BIOS, one for UEFI, one half of the /boot mirror and one half
of the system (md or ZFS). Nobody can log in to repair it, so the page has to
tell when a disk is gone and put a new one in.
*/

// sysLayout is for a new system. It had 2 GiB for /boot up to 0.7.11, so a disk
// that joins a system later gets the parts that this one has, see sameLayout.
// With sys 0 the system gets the rest; otherwise a part for data follows, and
// data 0 gives that one the rest. See sysdata.go.
func sysLayout(boot, sys, data int64) string {
	const linux = "type=0FC63DAF-8483-4772-8E79-3D69D8477DE4\n"
	size := func(n int64) string {
		if n == 0 {
			return ""
		}
		return fmt.Sprintf("size=%dKiB, ", n>>10)
	}
	s := "label: gpt\nsize=1MiB, type=21686148-6449-6E6F-744E-656564454649\nsize=512MiB, type=C12A7328-F81F-11D2-BA4B-00A0C93EC93B\n" +
		size(boot) + linux + size(sys) + linux
	if sys > 0 {
		s += size(data) + `name="` + dataName + `", ` + linux
	}
	return s
}

// sysFront is the number of bytes in front of the part with the system.
func sysFront(boot int64) int64 { return boot + 514*mib }

var (
	rePartNum  = regexp.MustCompile(`(\d+)$`)
	rePartKind = regexp.MustCompile(`^[0-9A-Fa-f-]{36}$`)
)

// sameLayout turns what sfdisk tells about a system disk into the parts of
// another one. The last takes the rest, as on every system disk.
func sameLayout(dump, disk string) (string, error) {
	type part struct {
		num, start, size int64
		kind, name       string
	}
	l, sector := []part{}, int64(512)
	for _, s := range strings.Split(dump, "\n") {
		name, val, ok := strings.Cut(s, ":")
		if name, val = strings.TrimSpace(name), strings.TrimSpace(val); ok && name == "sector-size" {
			sector, _ = strconv.ParseInt(val, 10, 64)
		}
		if !ok || !strings.HasPrefix(name, "/dev/") {
			continue
		}
		p := part{}
		p.num, _ = strconv.ParseInt(rePartNum.FindString(name), 10, 64)
		for _, f := range strings.Split(val, ",") {
			switch k, v, _ := strings.Cut(strings.TrimSpace(f), "="); k {
			case "start":
				p.start, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			case "size":
				p.size, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			case "type":
				p.kind = v
			case "name":
				p.name = strings.Trim(v, `"`)
			}
		}
		l = append(l, p)
	}
	slices.SortFunc(l, func(a, b part) int { return cmp.Compare(a.start, b.start) })
	out := "label: gpt\n"
	for i, p := range l {
		if p.num < 1 || p.size < 1 || sector < 512 || !rePartKind.MatchString(p.kind) {
			l = nil
			break
		}
		out += partOf(disk, int(p.num)) + " : "
		if i < len(l)-1 {
			out += fmt.Sprintf("size=%dKiB, ", p.size*sector>>10)
		}
		if p.name == dataName {
			out += `name="` + dataName + `", `
		}
		out += "type=" + p.kind + "\n"
	}
	if len(l) < 4 {
		return "", errors.New("讀不到現有系統硬碟的分割區")
	}
	return out, nil
}

const sysBoot = 10 << 30

// bootSize is the part for /boot of a new system. ZFS cannot hold files for
// swap, so there they lie in /boot, which is ext4 and has a mirror as well.
// With 2 GB for what the file system needs, 10 GB stay for the kernels.
func bootSize(mode string) int64 {
	if mode == "zfs" {
		return sysBoot + swapMax + 2<<30
	}
	return sysBoot
}

type sysDisk struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
}

type sysMirror struct {
	Kind     string    `json:"kind"` // raid1, zfs, or empty when there is no mirror
	Want     int       `json:"want"`
	Disks    []sysDisk `json:"disks"`
	Health   string    `json:"health"` // healthy, degraded, rebuilding
	Progress float64   `json:"progress"`
	Need     int64     `json:"need"` // bytes a new disk must have
}

type zleaf struct{ Name, State string }

// mirrorLeaves lists the devices under "mirror" in the output of zpool
// status. While one is replaced, both sides are listed.
func mirrorLeaves(out string) []zleaf {
	l, in := []zleaf{}, false
	for _, s := range strings.Split(out, "\n") {
		f := strings.Fields(s)
		switch {
		case len(f) < 2 || strings.HasPrefix(s, "errors:"):
			in = false
		case strings.HasPrefix(f[0], "mirror-"):
			in = true
		case in && strings.HasPrefix(f[0], "replacing-"), in && strings.HasPrefix(f[0], "spare-"):
		case in:
			l = append(l, zleaf{f[0], f[1]})
		}
	}
	return l
}

// needs lowers the size a new disk must have to that of the disk with this
// part, so that one of the same size always fits.
func (m *sysMirror) needs(part string) {
	if d := baseDisk(part); partName(partOf(d, dataPart)) == dataName {
		part = partOf(d, dataPart)
	}
	d := "/sys/class/block/" + part
	if n := sectors(d + "/size"); n > 0 && (m.Need == 0 || n+sectors(d+"/start") < m.Need) {
		m.Need = n + sectors(d+"/start")
	}
}

// sectors reads a size in bytes. The kernel always counts 512 bytes as one.
func sectors(file string) int64 {
	n, _ := strconv.ParseInt(sysStr(file), 10, 64)
	return n * 512
}

func systemMirror() sysMirror {
	m := sysMirror{Health: "healthy", Progress: -1, Disks: []sysDisk{}}
	state := map[string]bool{}
	see := func(disk string, ok bool) {
		if old, known := state[disk]; disk != "" {
			state[disk] = ok && (old || !known)
		}
	}
	as := sysArrays()
	if len(as) == 0 {
		return m
	}
	for _, a := range as {
		if len(a.Members) > 0 && !slices.ContainsFunc(a.Members, func(x mdMember) bool { return strings.Contains(x.State, "in_sync") }) {
			continue // not started; watchSystem sees to it
		}
		n, _ := strconv.Atoi(sysStr("/sys/block/" + a.Dev + "/md/raid_disks"))
		m.Want = max(m.Want, n)
		for _, x := range a.Members {
			see(x.Disk, strings.Contains(x.State, "in_sync"))
		}
		if a.Degraded > 0 {
			m.Health = "degraded"
		}
		if a.Degraded > 0 && a.Action == "recover" || a.Action == "resync" {
			m.Progress = max(m.Progress, a.Progress, 0)
		}
		if a.Name == "nas-root" {
			m.Kind = "raid1"
			for _, x := range a.Members {
				m.needs(x.Part)
			}
		}
	}
	if m.Kind == "" {
		out, err := run("zpool", "status", "-PL", sysPool)
		if err != nil {
			return m
		}
		m.Kind, m.Want = "zfs", max(m.Want, 2)
		z := parseZpool(out, sysPool)
		for _, x := range mirrorLeaves(out) {
			d := ""
			if strings.HasPrefix(x.Name, "/dev/") {
				d = baseDisk(filepath.Base(x.Name))
			}
			see(d, x.State == "ONLINE")
			m.needs(filepath.Base(x.Name))
		}
		if z.Health != "healthy" {
			m.Health = "degraded"
		}
		if z.Progress >= 0 && strings.Contains(out, "resilver in progress") {
			m.Progress = z.Progress
		}
	}
	if m.Progress >= 0 {
		m.Health = "rebuilding"
	}
	for d, ok := range state {
		m.Disks = append(m.Disks, sysDisk{d, ok})
	}
	slices.SortFunc(m.Disks, func(a, b sysDisk) int { return strings.Compare(a.Name, b.Name) })
	return m
}

func bootEFI(d string) string { return partOf("/dev/"+d, 2) }

// bootFiles makes one disk of the mirror able to start the NAS alone.
func bootFiles(d string) error {
	dir, err := os.MkdirTemp("/run", "nas-efi-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	if _, err := run("mount", "-t", "vfat", bootEFI(d), dir); err != nil {
		return err
	}
	defer run("umount", dir)
	_, err = run("grub-install", "--target=x86_64-efi", "--efi-directory="+dir, "--removable", "--no-nvram")
	// The signed GRUB reads its settings from this folder only, wherever it was started from.
	_, err2 := run("grub-install", "--target=x86_64-efi", "--efi-directory="+dir, "--bootloader-id=ubuntu", "--no-nvram")
	if _, e := os.Stat(dir + "/EFI/ubuntu/grub.cfg"); err == nil && err2 == nil && e != nil {
		err2 = errors.New("UEFI 開機設定沒有寫入新硬碟")
	}
	_, err3 := run("grub-install", "--target=i386-pc", "/dev/"+d)
	return errors.Join(err, err2, err3)
}

// refreshBoot renews the boot files of every system disk. A package update
// only renews those of one.
func refreshBoot() error {
	m := systemMirror()
	errs := []error{}
	for _, d := range m.Disks {
		if m.Kind != "" && d.OK {
			errs = append(errs, bootFiles(d.Name))
		}
	}
	return errors.Join(errs...)
}

var reEFI = regexp.MustCompile(`(?m)^\S+(\s+/boot/efi\s)`)

// useEFI has the part for UEFI of this disk mounted from now on.
func useEFI(d string) error {
	id, err := run("blkid", "-o", "value", "-s", "UUID", bootEFI(d))
	if err != nil {
		return err
	}
	run("umount", "/boot/efi")
	if err := changeFstab(func(tab string) string { return reEFI.ReplaceAllString(tab, "UUID="+strings.TrimSpace(id)+"${1}") }); err != nil {
		return err
	}
	run("systemctl", "daemon-reload")
	_, err = run("mount", "/boot/efi")
	return err
}

type sysReplace struct {
	Disk    string `json:"disk"` // id of the new one
	Old     string `json:"old"`  // kernel name, empty when it is gone already
	Confirm string `json:"confirm"`
}

func replaceSystemDisk(r sysReplace) (*Job, error) {
	m := systemMirror()
	if m.Kind == "" {
		return nil, errors.New("系統不是裝在鏡像上，不能更換硬碟")
	}
	if m.Health == "rebuilding" {
		return nil, errors.New("系統硬碟正在重建，請等它完成")
	}
	i := slices.IndexFunc(m.Disks, func(d sysDisk) bool { return d.Name == r.Old })
	switch {
	case r.Old != "" && i < 0:
		return nil, errors.New("找不到要更換的系統硬碟")
	case r.Old == "" && m.Health == "healthy":
		return nil, errors.New("系統硬碟都正常。要更換時，請選擇舊的硬碟")
	case r.Old != "" && m.Disks[i].OK && !slices.ContainsFunc(m.Disks, func(d sysDisk) bool { return d.OK && d.Name != r.Old }):
		// It is the only good one: the new disk has to be added next to it.
		return nil, errors.New("這是唯一正常的系統硬碟，請先補上缺少的那一顆")
	}
	if r.Old != "" && m.Disks[i].OK {
		// The other disk may have the system already, but not yet the data.
		for _, v := range systemVolumes() {
			if x := volumeInfo(v); x.Health != "healthy" || x.Progress >= 0 {
				return nil, errors.New(v.Name + " 還沒有複製完成，或正在檢查，請等它完成再更換")
			}
		}
	}
	ds, err := pickDisks([]string{r.Disk}, true)
	if err != nil {
		return nil, err
	}
	if r.Confirm != ds[0].Name {
		return nil, errors.New("請輸入新硬碟的名稱確認")
	}
	if ds[0].Size < m.Need {
		return nil, fmt.Errorf("%s 太小，至少要 %d GB", ds[0].Name, (m.Need+999999999)/1000000000)
	}
	if err := refuseWeak(ds); err != nil {
		return nil, err
	}
	return startJob("更換系統硬碟", func(log func(string)) error {
		if !claim(systemCare) {
			return errBusy
		}
		defer release(systemCare)
		opMu.Lock()
		defer opMu.Unlock()
		ds, err := pickDisks([]string{r.Disk}, true)
		if err != nil {
			return err
		}
		return m.replace(ds[0], r.Old, log)
	}), nil
}

func (m sysMirror) replace(d Disk, old string, log func(string)) error {
	i := slices.IndexFunc(m.Disks, func(x sysDisk) bool { return x.OK })
	if i < 0 {
		return errors.New("找不到正常的系統硬碟")
	}
	dump, err := run("sfdisk", "--dump", "/dev/"+m.Disks[i].Name)
	if err != nil {
		return err
	}
	layout, err := sameLayout(dump, d.Path)
	if err != nil {
		return err
	}
	vols := systemVolumes()
	for i, v := range vols {
		if !claim(v.Name) {
			for _, x := range vols[:i] {
				release(x.Name)
			}
			return errBusy
		}
	}
	defer func() {
		for _, v := range vols {
			release(v.Name)
		}
	}()
	if err := cleanDisk(log, d); err != nil {
		return err
	}
	if _, err := runOpt(cmdOpt{Stdin: layout}, "sfdisk", "--wipe", "always", "--wipe-partitions", "always", d.Path); err != nil {
		return err
	}
	run("udevadm", "settle", "--timeout=30")
	if _, err := run("mkfs.vfat", "-F", "32", "-n", "NASEFI", bootEFI(d.Name)); err != nil {
		return err
	}
	for _, a := range sysArrays() {
		dev, n := "/dev/"+a.Dev, 3
		if a.Name == "nas-root" {
			n = 4
		}
		part := partOf(d.Path, n)
		run("mdadm", dev, "--remove", "failed")
		run("mdadm", dev, "--remove", "detached")
		if _, err := run("mdadm", dev, "--add", part); err != nil {
			return err
		}
		for _, x := range a.Members {
			if x.Disk == old && strings.Contains(x.State, "in_sync") {
				if _, err := run("mdadm", dev, "--replace", "/dev/"+x.Part, "--with", part); err != nil {
					return err
				}
			}
		}
	}
	if m.Kind == "zfs" {
		real, err := run("zpool", "status", "-PL", sysPool)
		if err != nil {
			return err
		}
		raw, err := run("zpool", "status", "-P", sysPool)
		if err != nil {
			return err
		}
		from := ""
		names := mirrorLeaves(raw)
		for i, x := range mirrorLeaves(real) {
			mine := old != "" && strings.HasPrefix(x.Name, "/dev/") && baseDisk(filepath.Base(x.Name)) == old
			if i < len(names) && (mine || old == "" && x.State != "ONLINE") {
				from = names[i].Name
			}
		}
		if from == "" {
			return errors.New("找不到要更換的系統硬碟")
		}
		if err := steps(log, []string{"zpool", "replace", "-f", sysPool, from, stablePart(d, 4)}); err != nil {
			return err
		}
	}
	log("複製系統到新硬碟\n")
	for last := -10.0; ; time.Sleep(5 * time.Second) {
		now := systemMirror()
		// md calls it "recover" also while it replaces a working disk.
		busy := slices.ContainsFunc(sysArrays(), func(a mdArray) bool { return a.Action == "recover" || a.Action == "resync" })
		if now.Progress >= last+10 {
			log(fmt.Sprintf("已完成 %.0f%%\n", now.Progress))
			last = now.Progress
		}
		if now.Health == "healthy" && !busy {
			break
		}
		if now.Health == "degraded" && !busy {
			time.Sleep(5 * time.Second) // the next array may be about to start
			if x := systemMirror(); x.Health == "degraded" {
				return errors.New("新硬碟沒有加入成功，系統仍然只有一顆正常的硬碟")
			}
		}
	}
	for _, a := range sysArrays() {
		run("mdadm", "/dev/"+a.Dev, "--remove", "failed")
	}
	log("安裝開機程式\n")
	if err := bootFiles(d.Name); err != nil {
		return err
	}
	if err := useEFI(d.Name); err != nil {
		return err
	}
	// The data comes last: from here on the new disk can start the NAS alone.
	for _, v := range vols {
		log("複製 " + v.Name + " 的資料到新硬碟，時間依資料空間的大小而定\n")
		if err := dataTo(log, v, d, old); err != nil {
			return fmt.Errorf("系統已經複製完成，但 %s 沒有：%w", v.Name, err)
		}
		if err := waitData(log, v, old); err != nil {
			return fmt.Errorf("系統已經複製完成，但 %w", err)
		}
	}
	if old != "" {
		log("舊硬碟 " + old + " 可以拔掉了\n")
	}
	event("info", "系統硬碟已更換，鏡像恢復正常")
	return nil
}

func stablePart(d Disk, n int) string {
	if id := byID(d); strings.HasPrefix(id, "/dev/disk/") {
		if p := fmt.Sprintf("%s-part%d", id, n); exists(p) {
			return p
		}
	}
	return partOf(d.Path, n)
}

// startBoot starts the mirror of /boot when a disk of it is missing. Early in
// the start nothing else does that: the timer meant for it only begins when a
// disk appears after the system took over from the first stage.
func startBoot(wait time.Duration) error {
	for t := time.Now(); ; time.Sleep(time.Second) {
		found, idle := false, ""
		ds, _ := filepath.Glob("/sys/block/md*")
		for _, d := range ds {
			ms, _ := os.ReadDir(d + "/slaves")
			if len(ms) == 0 {
				continue
			}
			out, _ := run("mdadm", "--examine", "--export", "/dev/"+ms[0].Name())
			if !reBootName.MatchString(out) {
				continue
			}
			found = true
			if s := sysStr(d + "/md/array_state"); s == "inactive" || s == "clear" {
				idle = "/dev/" + filepath.Base(d)
			}
		}
		if found && idle == "" {
			return nil
		}
		if time.Since(t) >= wait {
			if idle == "" {
				return errors.New("找不到開機分割區的鏡像")
			}
			_, err := run("mdadm", "--run", idle)
			return err
		}
	}
}

var reBootName = regexp.MustCompile(`(?m)^MD_NAME=(\S+:)?nas-boot$`)

const bootUnit = `# Written by the NAS installer
[Unit]
Description=Start the boot mirror also without one of its disks
DefaultDependencies=no
After=systemd-udev-trigger.service
Before=local-fs-pre.target shutdown.target
Wants=local-fs-pre.target
Conflicts=shutdown.target

[Service]
Type=oneshot
ExecStart=/opt/nas/bin/nasd start-boot
TimeoutStartSec=90

[Install]
WantedBy=local-fs.target
`

// mountBoot repairs a start that went on without /boot. A kernel update
// would otherwise write to the wrong place.
func mountBoot() {
	b, _ := os.ReadFile("/etc/fstab")
	if !reBootTab.Match(b) || isMounted("/boot") {
		return
	}
	startBoot(0)
	if _, err := run("mount", "/boot"); err != nil {
		alert("boot", err.Error(), "error", "開機分割區沒有掛載，系統更新和下次開機可能失敗："+err.Error())
		return
	}
	run("mount", "/boot/efi")
	alert("boot", "", "", "")
}

var reBootTab = regexp.MustCompile(`(?m)^\S+\s+/boot\s`)

func watchSystem() {
	mountBoot()
	switch m := systemMirror(); {
	case m.Kind == "":
	case m.Health == "degraded":
		alert("sysdisk", "degraded", "error", "系統硬碟少了一顆，NAS 仍可使用，但剩下的那顆壞掉就無法開機。請到「儲存空間」更換")
	default:
		alert("sysdisk", "", "", "")
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }
