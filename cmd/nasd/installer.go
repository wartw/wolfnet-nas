package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

/*
The installer on the ISO

It asks three things: the system disk or disks, the network, and whether they
may be wiped. The rest is a finished Ubuntu with the NAS software that is
copied to the disk. Accounts are made on the first visit of the page.

Disks that belong to a NAS volume cannot be chosen, so installing again never
costs data. When a volume lies next to the old system, only the parts of the
system are written again and the part with the data is not touched. A system
from the ISO has the root lock from the start: there is no account to log in
with, only the page and rescue mode.
*/

type installReq struct {
	Disks []string // paths
	Mode  string   // single, raid1, zfs
	Host  string
	Addr  string // "" is DHCP, otherwise 192.168.1.10/24
	Gate  string
	DNS   []string
}

type installDisk struct {
	Path, Model, Serial, Why string
	Size                     int64
	Full                     bool   // there is something on it
	Keep                     string // the volume next to the system, which stays
	boot, sys                int64  // sizes of its parts then
}

// probePart looks at a partition itself: is there anything known on it?
var probePart = func(path string) string {
	out, _ := run("blkid", "-p", "-o", "value", "-s", "TYPE", path)
	return strings.TrimSpace(out)
}

// keeps finds a volume in the data part of an earlier system.
func (x *installDisk) keeps(d blockDev, vgs map[string]string) {
	at := func(n int) (p blockDev) {
		for _, c := range d.Children {
			if c.Path == partOf(d.Path, n) {
				p = c
			}
		}
		return
	}
	p := at(dataPart)
	if p.PartName != dataName {
		return
	}
	name := ""
	p.walk(func(b blockDev) {
		if n, ok := strings.CutPrefix(firstOf(vgs[b.Path], b.Name), "nas_"); ok {
			name = n
		} else if b.FSType != "" || len(b.Children) > 0 {
			_, l, ok := strings.Cut(b.Label, ":")
			if !ok {
				l = b.Label
			}
			name = firstOf(name, l, "未知")
		}
	})
	if name == "" && probePart(p.Path) != "" { // lsblk only knows what udev told it
		name = "未知"
	}
	if name == "" {
		return
	}
	x.Keep, _, _ = strings.Cut(name, "_")
	x.boot, x.sys = at(3).Size, at(4).Size
	if at(1).Size == 0 || at(2).Size < 100*mib || x.boot < gib || x.sys < 20*gib {
		x.Why = "volume" // not one of our tables: leave it alone
	}
}

func (d installDisk) GB() string { return fmt.Sprintf("%.0f GB", float64(d.Size)/1e9) }

const (
	sysPool = "nas-system"
	// 120 GB as the label of a disk counts them; what GB shows as 120 is enough.
	// Only for a new system: one that is there may be smaller, and stays usable.
	minDisk = 119.5e9
	target  = "/mnt/nas"
	medium  = "/run/nas-medium"
)

// pvGroups tells which LVM group each disk or partition belongs to. The volumes
// are not started here, so lsblk does not show their names.
func pvGroups() map[string]string {
	m := map[string]string{}
	out, _ := run("lvm", "pvs", "--noheadings", "-o", "pv_name,vg_name")
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			m[f[0]] = f[1]
		}
	}
	return m
}

// installDisks lists the disks and why some cannot be used.
func installDisks(devs []blockDev, vgs map[string]string) []installDisk {
	l := []installDisk{}
	for _, d := range devs {
		if d.Type != "disk" || d.Size < 1<<30 || d.RO || strings.HasPrefix(d.Name, "zram") || strings.HasPrefix(d.Name, "nbd") {
			continue
		}
		x := installDisk{Path: d.Path, Model: strings.TrimSpace(d.Model), Serial: d.Serial, Size: d.Size}
		vol, medium, sys := false, false, false
		x.keeps(d, vgs)
		d.walk(func(b blockDev) {
			if b.FSType != "" || len(b.Children) > 0 {
				x.Full = true
			}
			for _, m := range b.Mounts {
				medium = medium || m != ""
			}
			medium = medium || b.FSType == "iso9660" && b.Label == isoLabel || b.Label == "NASRESCUE"
			sys = sys || strings.HasPrefix(b.Label, "nas-boot") || b.Label == sysPool || b.Label == "nas-root" || strings.HasSuffix(b.Label, ":nas-root") || strings.HasSuffix(b.Label, ":nas-boot")
			if b.PartName == dataName {
				return // see keeps
			}
			vol = vol || strings.HasPrefix(b.Name, "nas_") || strings.HasPrefix(vgs[b.Path], "nas_") || b.FSType == "zfs_member" && b.Label != sysPool || b.FSType == "linux_raid_member"
		})
		switch {
		case medium:
			continue // the stick or disc we run from
		case vol && !sys:
			x.Why = "volume"
		case x.Why != "":
		case d.Size < minDisk:
			x.Why = "small"
		}
		l = append(l, x)
	}
	return l
}

var whyZH = map[string]string{"volume": "屬於儲存空間或 RAID，不能選", "small": "太小，系統硬碟至少要 120 GB"}
var whyEN = map[string]string{"volume": "belongs to a volume or RAID, cannot be used", "small": "too small, 120 GB needed"}

var reNASHost = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,13}[a-zA-Z0-9])?$`)

func (q *installReq) check(ds []installDisk) error {
	if q.Host == "" {
		q.Host = "nas"
	}
	if !reNASHost.MatchString(q.Host) {
		return errors.New("主機名稱只能用英文、數字和減號，最多 15 個字")
	}
	if len(q.Disks) == 0 {
		return errors.New("請選擇系統硬碟")
	}
	seen := map[string]bool{}
	used := []installDisk{}
	for _, p := range q.Disks {
		i := slices.IndexFunc(ds, func(d installDisk) bool { return d.Path == p })
		if i < 0 || seen[p] {
			return errors.New("找不到硬碟 " + p)
		}
		if ds[i].Why != "" {
			return errors.New(p + " " + whyZH[ds[i].Why])
		}
		seen[p] = true
		used = append(used, ds[i])
	}
	if _, _, _, err := q.split(used); err != nil {
		return err
	}
	switch q.Mode {
	case "single":
		if len(q.Disks) != 1 {
			return errors.New("單顆硬碟只能選一顆。選兩顆以上時，請用 RAID 1 或 ZFS 鏡像")
		}
	case "raid1", "zfs":
		if len(q.Disks) < 2 {
			return errors.New("RAID 1 和 ZFS 鏡像至少要選兩顆硬碟")
		}
	default:
		return errors.New("請選擇模式")
	}
	if q.Addr == "" {
		q.Gate, q.DNS = "", nil
		return nil
	}
	return checkNet(q.Addr, q.Gate, q.DNS)
}

// split gives the sizes for the disks that get a new table: those of a disk
// that keeps its table, or else sizes that fit the smallest one.
func (q installReq) split(ds []installDisk) (boot, sys, data int64, err error) {
	boot = bootSize(q.Mode)
	low := int64(0)
	for _, d := range ds {
		if low == 0 || d.Size < low {
			low = d.Size
		}
	}
	sys, data = sysSplit(low, boot, q.Mode == "zfs")
	for _, d := range ds {
		if d.Keep == "" {
			continue
		}
		if d.boot < boot {
			return 0, 0, 0, fmt.Errorf("%s 上有 %s 的資料，會保留原本的分割方式，但這個模式的開機分割區需要更大。請改選原本的模式", d.Path, d.Keep)
		}
		boot, sys, data = d.boot, d.sys, 0
		break
	}
	for _, d := range ds {
		if d.Keep == "" && sys > 0 && d.Size < sysFront(boot)+sys+gib {
			return 0, 0, 0, fmt.Errorf("%s 太小，放不下和另一顆相同的分割方式", d.Path)
		}
	}
	return
}

// leftovers lists what holds the disk's partitions, the top ones first, so
// each can be stopped in turn. An array that the medium
// found only in part is not started yet: lsblk calls it "md", not "raid1", and
// it still keeps the partition busy.
func leftovers(b blockDev) []blockDev {
	l := []blockDev{}
	b.walk(func(c blockDev) {
		if c.Type == "lvm" || strings.HasPrefix(c.Type, "raid") || c.Type == "linear" || c.Type == "md" {
			l = append(l, c)
		}
	})
	slices.Reverse(l)
	return l
}

func partOf(disk string, n int) string {
	if c := disk[len(disk)-1]; c >= '0' && c <= '9' {
		return fmt.Sprintf("%sp%d", disk, n)
	}
	return fmt.Sprintf("%s%d", disk, n)
}

func (r *rescue) install(q installReq, log func(string)) (err error) {
	devs, err := lsblk()
	if err != nil {
		return err
	}
	all := installDisks(devs, pvGroups())
	if err := q.check(all); err != nil {
		return err
	}
	all = slices.DeleteFunc(all, func(d installDisk) bool { return !slices.Contains(q.Disks, d.Path) })
	bootLen, sysLen, dataLen, err := q.split(all)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, d := range all {
		keep[d.Path] = d.Keep != ""
		if d.Keep != "" {
			log("保留 " + d.Path + " 上 " + d.Keep + " 的資料\n")
		}
	}
	image := medium + "/nas/system.squashfs"
	if err := r.openMedium(); err != nil {
		return err
	}
	r.umount()
	stop := func() {
		run("umount", "-R", target)
		run("zpool", "export", sysPool)
		run("mdadm", "--stop", "/dev/md/nas-boot", "/dev/md/nas-root")
	}
	defer func() {
		run("sync")
		if err != nil {
			stop()
		}
	}()
	stop()
	log("清空硬碟並分割\n")
	for _, d := range q.Disks {
		// Leftovers of an earlier installation keep the disk busy.
		for _, b := range devs {
			if b.Path != d {
				continue
			}
			if keep[d] {
				b.Children = slices.DeleteFunc(slices.Clone(b.Children), func(c blockDev) bool { return c.PartName == dataName })
			}
			for _, c := range leftovers(b) {
				if c.Type == "lvm" {
					run("dmsetup", "remove", "--retry", c.Path)
				} else {
					run("mdadm", "--stop", c.Path)
				}
			}
			b.walk(func(c blockDev) {
				if c.Type == "part" {
					run("mdadm", "--zero-superblock", c.Path)
					run("zpool", "labelclear", "-f", c.Path)
					run("wipefs", "-a", c.Path)
				}
			})
		}
		if keep[d] {
			continue // the table stays, so nothing can happen to the data
		}
		if _, err := run("wipefs", "-a", d); err != nil {
			return err
		}
		if _, err := runOpt(cmdOpt{Stdin: sysLayout(bootLen, sysLen, dataLen)}, "sfdisk", "--wipe", "always", "--wipe-partitions", "always", d); err != nil {
			return err
		}
	}
	run("udevadm", "settle", "--timeout=30")
	parts := func(n int) []string {
		l := []string{}
		for _, d := range q.Disks {
			l = append(l, partOf(d, n))
		}
		return l
	}
	for _, p := range parts(2) {
		if _, err := run("mkfs.vfat", "-F", "32", "-n", "NASEFI", p); err != nil {
			return err
		}
	}
	boot, root := parts(3)[0], parts(4)[0]
	mirror := func(name string, n int) error {
		a := []string{"--create", "/dev/md/" + name, "--run", "--level=1", "--metadata=1.2", "--homehost=any", "--name=" + name, fmt.Sprintf("--raid-devices=%d", len(q.Disks))}
		_, err := run("mdadm", append(a, parts(n)...)...)
		return err
	}
	if q.Mode != "single" {
		log("建立鏡像\n")
		// The first sync has time until the NAS runs; copying comes first.
		os.WriteFile("/proc/sys/dev/raid/speed_limit_max", []byte("2000"), 0o644)
		if err := mirror("nas-boot", 3); err != nil {
			return err
		}
		boot = "/dev/md/nas-boot"
	}
	os.MkdirAll(target, 0o755)
	if q.Mode == "zfs" {
		run("modprobe", "zfs")
		a := []string{"create", "-f", "-o", "ashift=12", "-o", "autotrim=on", "-O", "acltype=posixacl", "-O", "xattr=sa", "-O", "relatime=on", "-O", "compression=lz4", "-O", "mountpoint=none", "-O", "canmount=off", "-R", target, sysPool, "mirror"}
		if err := steps(func(string) {}, append([]string{"zpool"}, append(a, parts(4)...)...),
			[]string{"zfs", "create", "-o", "canmount=off", "-o", "mountpoint=none", sysPool + "/ROOT"},
			[]string{"zfs", "create", "-o", "canmount=noauto", "-o", "mountpoint=/", sysPool + "/ROOT/nas"},
			[]string{"zpool", "set", "bootfs=" + sysPool + "/ROOT/nas", sysPool},
			[]string{"zfs", "mount", sysPool + "/ROOT/nas"}); err != nil {
			return err
		}
	} else {
		if q.Mode == "raid1" {
			if err := mirror("nas-root", 4); err != nil {
				return err
			}
			root = "/dev/md/nas-root"
		}
		if err := steps(func(string) {}, []string{"mkfs.ext4", "-q", "-F", "-L", "nas-root", root}, []string{"mount", "-t", "ext4", root, target}); err != nil {
			return err
		}
	}
	if err := steps(func(string) {}, []string{"mkfs.ext4", "-q", "-F", "-m", "1", "-L", "nas-boot", boot}, []string{"mkdir", "-p", target + "/boot"}, []string{"mount", "-t", "ext4", boot, target + "/boot"},
		[]string{"mkdir", "-p", target + "/boot/efi"}, []string{"mount", "-t", "vfat", parts(2)[0], target + "/boot/efi"}); err != nil {
		return err
	}

	log("複製系統，約需 5 分鐘\n")
	if _, err := runOpt(cmdOpt{Timeout: 3 * time.Hour}, "unsquashfs", "-f", "-n", "-d", target, image); err != nil {
		return err
	}

	log("設定系統\n")
	r.root, r.dev = target, root
	defer func() {
		if err != nil {
			r.root, r.dev = "", ""
		}
	}()
	id := func(dev string) string {
		out, _ := run("blkid", "-o", "value", "-s", "UUID", dev)
		return "UUID=" + strings.TrimSpace(out)
	}
	fstab := "# Written by the NAS installer\n"
	if q.Mode != "zfs" {
		fstab += id(root) + " / ext4 defaults,errors=remount-ro 0 1\n"
	}
	fstab += id(boot) + " /boot ext4 defaults,nofail,x-systemd.device-timeout=60s 0 2\n" + id(parts(2)[0]) + " /boot/efi vfat umask=0077,nofail 0 1\n"
	st := State{Services: Services{SMB: true, Workgroup: "WORKGROUP"}, S3: S3Conf{Port: 7070, Region: "us-east-1"}, RootLock: time.Now()}
	plan := installPlan(q, portFirst(netPorts(), r.fixedNet().Port))
	plan.addMACs(macs())
	st.Net = plan
	sj, _ := json.MarshalIndent(st, "", " ")
	files := []struct {
		p, s string
		m    os.FileMode
	}{
		{"/etc/fstab", fstab, 0o644},
		{"/etc/hostname", q.Host + "\n", 0o644},
		{"/etc/hosts", "127.0.0.1 localhost\n127.0.1.1 " + q.Host + "\n::1 localhost ip6-localhost ip6-loopback\n", 0o644},
		{"/etc/machine-id", "", 0o444},
		{netplanFile, plan.plan(), 0o600},
		{stateFile, string(sj), 0o600},
	}
	if q.Mode == "zfs" {
		// Ubuntu's own script for ZFS expects another layout.
		files = append(files, struct {
			p, s string
			m    os.FileMode
		}{zfsGrub, zfsGrubScript, 0o755})
	}
	if q.Mode != "single" {
		files = append(files, struct {
			p, s string
			m    os.FileMode
		}{unitDir + "/nas-boot-mirror.service", bootUnit, 0o644})
	}
	os.MkdirAll(target+filepath.Dir(stateFile), 0o700)
	for _, f := range files {
		if err := writeFile(target+f.p, f.s, f.m); err != nil {
			return err
		}
	}
	if q.Mode != "single" {
		out, err := run("mdadm", "--detail", "--scan")
		if err != nil {
			return err
		}
		keep := ""
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "nas-boot") || strings.Contains(l, "nas-root") {
				keep += l + "\n"
			}
		}
		if err := writeFile(target+"/etc/mdadm/mdadm.conf", "HOMEHOST <system>\nMAILADDR root\n"+keep, 0o644); err != nil {
			return err
		}
	}
	if err := r.binds(); err != nil {
		return err
	}
	log("安裝開機程式，約需 5 分鐘\n")
	in := func(must bool, a ...string) error {
		_, err := runOpt(cmdOpt{Timeout: time.Hour, Env: []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}}, "chroot", append([]string{target}, a...)...)
		if err != nil && must {
			return err
		}
		return nil
	}
	if q.Mode == "zfs" {
		for _, f := range []string{"/etc/grub.d/10_linux", "/etc/grub.d/10_linux_zfs"} {
			if err := in(true, "dpkg-statoverride", "--update", "--add", "root", "root", "0644", f); err != nil {
				return err
			}
		}
	}
	if q.Mode != "single" {
		if err := in(true, "systemctl", "enable", "nas-boot-mirror.service"); err != nil {
			return err
		}
	}
	if err := in(true, "ssh-keygen", "-A"); err != nil {
		return err
	}
	kernels, _ := filepath.Glob(target + "/boot/vmlinuz-*")
	if len(kernels) == 0 {
		return errNoKernel
	}
	for _, k := range kernels {
		// The image comes without them, and "-u" only renews what is there.
		rel := strings.TrimPrefix(filepath.Base(k), "vmlinuz-")
		if err := in(true, "update-initramfs", "-c", "-k", rel); err != nil {
			return err
		}
		if i, err := os.Stat(target + "/boot/initrd.img-" + rel); err != nil || i.Size() < 10<<20 {
			return errNoInitrd
		}
	}
	for _, d := range q.Disks {
		if err := in(true, "grub-install", "--target=i386-pc", d); err != nil {
			return err
		}
	}
	// Every disk gets its own boot files, so that each can start alone.
	_, noEFI := os.Stat("/sys/firmware/efi")
	for i := len(q.Disks) - 1; i >= 0; i-- {
		if i < len(q.Disks)-1 || len(q.Disks) > 1 {
			run("umount", target+"/boot/efi")
			if _, err := run("mount", "-t", "vfat", parts(2)[i], target+"/boot/efi"); err != nil {
				return err
			}
		}
		if err := in(true, "grub-install", "--target=x86_64-efi", "--efi-directory=/boot/efi", "--removable", "--no-nvram"); err != nil {
			return err
		}
		if noEFI == nil {
			in(false, "grub-install", "--target=x86_64-efi", "--efi-directory=/boot/efi", "--bootloader-id="+[]string{"NAS", "NAS2", "NAS3", "NAS4"}[min(i, 3)])
		} else {
			in(false, "grub-install", "--target=x86_64-efi", "--efi-directory=/boot/efi", "--no-nvram")
		}
	}
	if err := writeFile(target+rootKernel, rootKernelConf, 0o644); err != nil {
		return err
	}
	if err := in(true, "update-grub"); err != nil {
		return err
	}
	if b, _ := os.ReadFile(target + "/boot/grub/grub.cfg"); !strings.Contains(string(b), "initrd") || strings.Contains(string(b), "root=ZFS=/") || q.Mode == "zfs" && !strings.Contains(string(b), "root=ZFS="+sysPool+"/") {
		return errNoMenu
	}
	stateDir = target + "/var/lib/nasd"
	log("安裝完成。請拔掉安裝用的 USB 隨身碟，再重新開機。\n")
	return nil
}

const stateFile = "/var/lib/nasd/state.json"

// zfsRoot runs the script in $t. GRUB cannot read the name of a pool with new
// features, and without it the system does not find its root.
const zfsRoot = `sh "$t" > "$t.out"
sed 's|root=ZFS=/|root=ZFS=nas-system/|' "$t.out"
`

const zfsGrub = "/etc/grub.d/09_nas_zfs"

// 10_linux steps aside for ZFS when Ubuntu's 10_linux_zfs lies next to it.
const zfsGrubScript = `#!/bin/sh
# Written by the NAS installer: start entries for a system on ZFS
set -e
[ ! -e /etc/grub.d/09_nas ] || exit 0
t=$(mktemp)
trap 'rm -f "$t" "$t.out"' EXIT
cat /etc/grub.d/10_linux > "$t"
` + zfsRoot

// installPlan is the network of the new system. A fixed address goes to the
// first port that has a cable; the others ask a DHCP server.
func installPlan(q installReq, ports []string) NetConf {
	c := NetConf{On: true}
	for i, p := range ports {
		n := NetIf{Name: p, Kind: "port", Mode: "dhcp", Mode6: "auto"}
		if i == 0 && q.Addr != "" {
			n.Mode, n.Addr, n.Gateway = "static", q.Addr, q.Gate
		}
		c.Ifs = append(c.Ifs, n)
	}
	c.DNS = q.DNS
	return c
}

// netPorts lists the network ports, those with a cable first.
func netPorts() []string {
	up, down := []string{}, []string{}
	es, _ := os.ReadDir("/sys/class/net")
	for _, e := range es {
		d := "/sys/class/net/" + e.Name()
		if _, err := os.Stat(d + "/device"); err != nil {
			continue
		}
		if _, err := os.Stat(d + "/wireless"); err == nil {
			continue
		}
		if sysStr(d+"/carrier") == "1" {
			up = append(up, e.Name())
		} else {
			down = append(down, e.Name())
		}
	}
	return append(up, down...)
}

const isoLabel = "NAS_INSTALL"

var (
	errNoMedium = errors.New("找不到安裝檔，請重新插上安裝用的隨身碟或光碟")
	errNoKernel = errors.New("安裝檔裡沒有核心")
	errNoInitrd = errors.New("開機檔案沒有建立成功")
	errNoMenu   = errors.New("開機選單沒有建立成功")
)

// consoleErr is the error for the screen of the machine, which has no Chinese letters.
func consoleErr(err error) string {
	for e, s := range map[error]string{
		errNoMedium: "installation files not found. Connect the USB stick or CD again.",
		errNoKernel: "no kernel in the installation files.",
		errNoInitrd: "the boot files were not created.",
		errNoMenu:   "the boot menu was not created.",
	} {
		if errors.Is(err, e) {
			return s
		}
	}
	s := plainASCII(tail(err.Error(), 400))
	if strings.Contains(s, "??") {
		s += "\n  Open the address above in a browser to read the whole message."
	}
	return s
}

func (r *rescue) openMedium() error {
	if _, err := os.Stat(medium + "/nas/system.squashfs"); err == nil {
		return nil
	}
	os.MkdirAll(medium, 0o755)
	devs, err := lsblk()
	if err != nil {
		return err
	}
	for _, d := range devs {
		dev := ""
		d.walk(func(b blockDev) {
			if b.FSType == "iso9660" && b.Label == isoLabel && dev == "" {
				dev = b.Path
			}
		})
		// lsblk knows only what udev told it. Look at the disc itself when that is nothing.
		if dev == "" && d.Type == "rom" {
			if out, err := run("blkid", "-p", "-o", "value", "-s", "LABEL", d.Path); err == nil && strings.TrimSpace(out) == isoLabel {
				dev = d.Path
			}
		}
		if dev == "" {
			continue
		}
		if _, err := run("mount", "-t", "iso9660", "-o", "ro", dev, medium); err != nil {
			return err
		}
		if _, err := os.Stat(medium + "/nas/system.squashfs"); err == nil {
			return nil
		}
		run("umount", medium)
	}
	return errNoMedium
}

// ---- screen ----

func (r *rescue) installScreen(ask func(string) string) {
	fmt.Print("\033c\n  NAS INSTALLER  ", version, "\n\n")
	r.showNet(ask)
	devs, err := lsblk()
	if err != nil {
		fmt.Println(err)
		time.Sleep(5 * time.Second)
		return
	}
	all := installDisks(devs, pvGroups())
	ok := []installDisk{}
	fmt.Print("\n  Disks for the system, at least 120 GB each. Everything on the chosen\n  ones will be erased, except data that is marked as kept.\n\n")
	for _, d := range all {
		if d.Why == "" {
			ok = append(ok, d)
			fmt.Printf("  %2d  %-12s %8s  %s\n", len(ok), d.Path, d.GB(), plainASCII(d.Model))
			if d.Keep != "" {
				fmt.Printf("      The data of %s next to the system is kept.\n", plainASCII(d.Keep))
			}
		} else {
			fmt.Printf("   -  %-12s %8s  %s\n", d.Path, d.GB(), whyEN[d.Why])
		}
	}
	a := ask("\n  Number of the disk, two numbers for a mirror (1 2), N to set a fixed IP,\n  R for rescue mode, or Enter to refresh: ")
	if strings.EqualFold(a, "n") {
		r.askNet(ask, "")
		time.Sleep(2 * time.Second)
		return
	}
	if strings.EqualFold(a, "r") {
		r.inst = false
		r.mount()
		return
	}
	q := installReq{Mode: "single"}
	for _, f := range strings.FieldsFunc(a, func(c rune) bool { return c == ' ' || c == ',' }) {
		var i int
		if fmt.Sscan(f, &i); i < 1 || i > len(ok) {
			return
		}
		q.Disks = append(q.Disks, ok[i-1].Path)
	}
	if len(q.Disks) == 0 {
		return
	}
	if len(q.Disks) > 1 {
		q.Mode = "raid1"
		if ask("  Mirror with 1 = RAID 1 (recommended) or 2 = ZFS: ") == "2" {
			q.Mode = "zfs"
		}
	}
	n := r.fixedNet()
	l := "  IP address of the NAS, Enter for automatic, or like 192.168.1.10/24: "
	if n.Port != "" {
		l = "  IP address of the NAS, Enter to keep " + n.Addr + ", A for automatic: "
	}
	switch q.Addr = ask(l); {
	case q.Addr == "" && n.Port != "":
		q.Addr, q.Gate, q.DNS = n.Addr, n.Gate, n.DNS
	case strings.EqualFold(q.Addr, "a"):
		q.Addr = ""
	case q.Addr != "":
		q.Gate = ask("  Gateway: ")
		q.DNS = splitList(ask("  DNS servers: "))
	}
	if err := q.check(all); err != nil {
		ask("  This does not fit together. Check the address, gateway and DNS. Press Enter. ")
		return
	}
	fmt.Println("\n  ERASE and install on:", strings.Join(q.Disks, " "))
	if ask("  Type YES to start: ") != "YES" {
		return
	}
	r.finish(ask, r.doInstall(q, func(s string) { fmt.Print(".") }))
}

func (r *rescue) finish(ask func(string) string, err error) {
	if err != nil {
		fmt.Println("\n  FAILED:", consoleErr(err))
		ask("  Press Enter. ")
		return
	}
	ask("\n  Done. Remove the USB stick, then press Enter to restart. ")
	r.power(true)
}

func (r *rescue) doInstall(q installReq, out func(string)) error {
	return r.job("安裝", out, func(log func(string)) error {
		err := r.install(q, log)
		r.done = err == nil
		return err
	})
}

// ---- page ----

var installPage = template.Must(template.New("").Parse(`<!doctype html><html lang="zh-Hant"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>安裝 NAS</title>
<style>` + rescueCSS + `</style><h1>安裝 NAS</h1>
{{if .Msg}}<div class="c w" role="alert">{{.Msg}}</div>{{end}}
{{if .Busy}}<div class="c w">{{if .PC}}還原中，時間依資料量而定。{{else}}安裝中，約需 10 到 20 分鐘。{{end}}請不要關機，這個頁面會自動更新。</div><script>setTimeout(()=>location.replace("/"),3000)</script>
{{else if and .Done .PC}}<div class="c"><b>還原完成</b><p>先拔掉隨身碟，再按重新開機。</p><form method="post" action="/reboot"><button>重新開機</button></form></div>
{{else if .Done}}<div class="c"><b>安裝完成</b><p>先拔掉安裝用的 USB 隨身碟，再按重新開機。約 3 分鐘後，在瀏覽器開啟 {{if .Addr}}https://{{.Addr}}:5001{{else}}同一個網址{{end}}，建立管理員帳號。</p><form method="post" action="/reboot"><button>重新開機</button></form></div>{{end}}
{{if .Log}}<div class="c"><pre>{{.Log}}</pre></div>{{end}}
{{if not (or .Busy .Done)}}<form method="post" action="/install">
<div class="c"><b>1. 系統硬碟</b><p>選一顆，或選兩顆做鏡像，壞一顆仍能開機。每顆至少要 120 GB，建議用 SSD。系統只用一部分空間，剩下的會先留著，安裝後可以在「儲存空間」決定要不要用來存資料。</p>
{{range .Disks}}<label class="k"><input type="checkbox" name="d" value="{{.Path}}"{{if .Why}} disabled{{end}}><span>{{.Path}}　{{.GB}}　{{.Model}}{{if .Why}}<br><small>{{index $.Reason .Why}}</small>{{else if .Keep}}<br><small>系統會清空重裝，旁邊 {{.Keep}} 的資料會保留，安裝後到「儲存空間」加回來</small>{{else if .Full}}<br><small>裡面有資料，安裝會清空</small>{{end}}</span></label>{{else}}<p>找不到硬碟。</p>{{end}}
<label>選兩顆以上時<select name="m"><option value="raid1">RAID 1（建議）</option><option value="zfs">ZFS 鏡像</option></select></label></div>
<div class="c"><b>2. 網路</b><label class="k"><input type="radio" name="n" value="auto"{{if not .Net.Port}} checked{{end}}><span>自動取得 IP</span></label><label class="k"><input type="radio" name="n" value="fixed"{{if .Net.Port}} checked{{end}}><span>自己設定</span></label>
<div class="f"><label>IP 與子網路長度<input name="ip" value="{{.Net.Addr}}" placeholder="192.168.1.10/24"></label><label>閘道<input name="gw" value="{{.Net.Gate}}" placeholder="192.168.1.1"></label><label>DNS 伺服器，用空格分開<input name="dns" value="{{range .Net.DNS}}{{.}} {{end}}" placeholder="192.168.1.1 1.1.1.1"></label></div></div>
<div class="c"><b>3. 開始安裝</b><label class="k"><input type="checkbox" name="ok" value="1" required><span>我知道選擇的硬碟會清空，無法復原。只有上面寫明會保留的資料不會清空</span></label><button>清空並安裝</button></div></form>
<div class="c"><b>其他用途</b><p>這支隨身碟也可以修復 NAS，或把備份在 NAS 的電腦還原到這台主機。</p><form method="post" action="/rescue"><button class="s">救援模式</button></form> <form method="get" action="/pc"><button class="s">還原備份的電腦</button></form></div>{{end}}</html>`))

func (r *rescue) installHandler(w http.ResponseWriter, q *http.Request) {
	msg := ""
	r.lmu.Lock()
	busy := r.busy != ""
	r.lmu.Unlock()
	post := q.Method == "POST"
	// Another site must not be able to start this through the browser.
	if s := q.Header.Get("Sec-Fetch-Site"); post && s != "" && s != "same-origin" && s != "none" {
		http.Error(w, "forbidden", 403)
		return
	}
	if strings.HasPrefix(q.URL.Path, "/pc") && !busy && !r.done {
		r.pcPage(w, q)
		return
	}
	switch {
	case post && q.URL.Path == "/install" && !busy && !r.done:
		q.Body = http.MaxBytesReader(w, q.Body, 64<<10)
		q.ParseForm()
		x := installReq{Disks: q.Form["d"], Mode: q.FormValue("m")}
		if len(x.Disks) == 1 {
			x.Mode = "single"
		}
		if q.FormValue("n") == "fixed" {
			x.Addr, x.Gate = strings.TrimSpace(q.FormValue("ip")), strings.TrimSpace(q.FormValue("gw"))
			x.DNS = splitList(q.FormValue("dns"))
			if x.Addr == "" {
				msg = "請填 IP，例如 192.168.1.10/24"
			}
		}
		devs, err := lsblk()
		if err == nil {
			err = x.check(installDisks(devs, pvGroups()))
		}
		switch {
		case msg != "":
		case err != nil:
			msg = err.Error()
		case q.FormValue("ok") != "1":
			msg = "請先勾選確認"
		default:
			r.addr, _, _ = strings.Cut(x.Addr, "/")
			go r.doInstall(x, func(string) {})
			time.Sleep(300 * time.Millisecond)
			http.Redirect(w, q, "/", http.StatusSeeOther)
			return
		}
	case post && q.URL.Path == "/reboot" && r.done:
		msg = "正在重新開機"
		go func() { time.Sleep(time.Second); r.power(true) }()
	case post && q.URL.Path == "/rescue" && !busy && !r.done:
		r.inst = false
		r.mount()
		http.Redirect(w, q, "/", http.StatusSeeOther)
		return
	case q.URL.Path != "/":
		http.Redirect(w, q, "/", http.StatusSeeOther)
		return
	}
	r.lmu.Lock()
	d := map[string]any{"Msg": msg, "Busy": r.busy != "", "Done": r.done, "Log": reCSI.ReplaceAllString(tail(r.log.String(), 8000), ""), "Reason": whyZH, "Addr": r.addr, "Net": r.net, "PC": r.pc != nil}
	r.lmu.Unlock()
	if d["Busy"] == false && !r.done {
		if devs, err := lsblk(); err == nil {
			d["Disks"] = installDisks(devs, pvGroups())
		}
	}
	rescueHeaders(w)
	installPage.Execute(w, d)
}
