package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

/*
The rescue stick holds the Linux kernel of this NAS, a small system that lives
in memory with nasd in it, and a boot loader for both kinds of firmware. It is
one FAT partition, so an update file can be copied to it with any computer.
*/

const rescueSize = 768 << 20 // of an image file

const rescueHook = `#!/bin/sh
case "$1" in prereqs) exit 0;; esac
. /usr/share/initramfs-tools/hook-functions
mkdir -p "$DESTDIR/nas/bin" "$DESTDIR/mnt"
copy_exec /opt/nas/bin/nasd /nas/bin/nasd
for b in mount umount findmnt lsblk blkid findfs chroot cp mkdir tar gzip rm sync e2fsck xfs_repair btrfs journalctl lvm dmsetup udevadm modprobe wipefs sfdisk mke2fs mkfs.vfat mdadm zpool zfs unsquashfs; do
  p=$(command -v "$b") || continue
  copy_exec "$(readlink -f "$p")" "/nas/bin/$b"
done
ln -s mke2fs "$DESTDIR/nas/bin/mkfs.ext4"
cp /etc/mke2fs.conf "$DESTDIR/etc/" 2>/dev/null || true
# Without these udev never looks at what is in a CD drive, and the ISO is not found when it is a CD.
mkdir -p "$DESTDIR/usr/lib/udev/rules.d"
copy_exec /usr/lib/udev/cdrom_id
cp /usr/lib/udev/rules.d/60-cdrom_id.rules "$DESTDIR/usr/lib/udev/rules.d/"
manual_add_modules zfs raid1 squashfs isofs loop ext4 xfs btrfs vfat exfat ntfs3 nls_iso8859-1 nls_cp437 nls_utf8 usb-storage uas sr_mod dm-mod hid-generic usbhid xhci-pci ehci-pci
`

const rescueScript = `# Boot script of the NAS rescue stick. It never goes on to a normal start.
mount_top() { :; }
mount_premount() { :; }
mount_bottom() { :; }
mountroot() {
	modprobe -a dm-mod usbhid hid-generic 2>/dev/null
	while :; do
		LC_ALL=C.UTF-8 /nas/bin/nasd rescue --usb </dev/console >/dev/console 2>/run/nas-rescue.err
		cat /run/nas-rescue.err >/dev/console
		sleep 5
	done
}
`

// makeRescue writes a rescue stick to a USB disk or to a file.
func makeRescue(target string, log func(string)) error {
	rel, err := run("uname", "-r")
	if err != nil {
		return err
	}
	rel = strings.TrimSpace(rel)
	kernel := "/boot/vmlinuz-" + rel
	if _, err := os.Stat(kernel); err != nil {
		return errors.New("找不到目前使用的核心，請重新開機後再試")
	}
	tmp, err := os.MkdirTemp("/var/tmp", "nas-rescue-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	log("建立救援系統，約需 3 分鐘\n")
	id := "nas-rescue-" + randHex(8)
	if err := makeInitrd(rel, tmp+"/initrd", tmp+"/conf", log); err != nil {
		return err
	}

	log("寫入隨身碟\n")
	dev := target
	if !strings.HasPrefix(target, "/dev/") {
		f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if err := errors.Join(f.Truncate(rescueSize), f.Close()); err != nil {
			return err
		}
	} else if _, err := run("wipefs", "-a", dev); err != nil {
		return err
	}
	if _, err := runOpt(cmdOpt{Stdin: "label: dos\nstart=2048, type=c, bootable\n"}, "sfdisk", "--wipe", "always", target); err != nil {
		return err
	}
	if dev == target && !strings.HasPrefix(target, "/dev/") {
		out, err := run("losetup", "-P", "-f", "--show", target)
		if err != nil {
			return err
		}
		dev = strings.TrimSpace(out)
		defer run("losetup", "-d", dev)
	}
	run("udevadm", "settle", "--timeout=30")
	part := dev + "1"
	if c := dev[len(dev)-1]; c >= '0' && c <= '9' {
		part = dev + "p1"
	}
	if _, err := run("mkfs.vfat", "-F", "32", "-n", "NASRESCUE", part); err != nil {
		return err
	}
	dir := tmp + "/m"
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	if _, err := run("mount", "-t", "vfat", part, dir); err != nil {
		return err
	}
	err = func() error {
		cfg := fmt.Sprintf(`set timeout=5
insmod part_msdos
insmod fat
search --no-floppy --file --set=root /nas/%s
menuentry "NAS Rescue" {
	linux /nas/vmlinuz boot=nas panic=30 consoleblank=0 console=ttyS0,115200 console=tty0
	initrd /nas/initrd
}
`, id)
		read := "這是 NAS 救援隨身碟。\r\n\r\n1. 插到 NAS，開機時在主機板的開機選單選這支隨身碟。\r\n2. 用螢幕和鍵盤操作，或在瀏覽器開啟 https://NAS的位址:5001。\r\n3. 要安裝更新，先把 .nas 檔複製到隨身碟最上層。\r\n4. 修好後拔掉隨身碟再開機。\r\n"
		for _, d := range []string{"nas", "boot/grub", "EFI/BOOT", "EFI/ubuntu"} {
			if err := os.MkdirAll(dir+"/"+d, 0o755); err != nil {
				return err
			}
		}
		if err := steps(func(string) {},
			[]string{"cp", kernel, dir + "/nas/vmlinuz"},
			[]string{"cp", tmp + "/initrd", dir + "/nas/initrd"},
			[]string{"grub-install", "--target=i386-pc", "--boot-directory=" + dir + "/boot", "--modules=part_msdos fat", dev},
			[]string{"grub-install", "--target=x86_64-efi", "--removable", "--no-nvram", "--efi-directory=" + dir, "--boot-directory=" + dir + "/boot"}); err != nil {
			return err
		}
		// The signed boot loader looks in its own folder.
		for p, s := range map[string]string{"nas/" + id: "", "boot/grub/grub.cfg": cfg, "EFI/ubuntu/grub.cfg": cfg, "EFI/BOOT/grub.cfg": cfg, "README.txt": read} {
			if err := os.WriteFile(dir+"/"+p, []byte(s), 0o644); err != nil {
				return err
			}
		}
		return nil
	}()
	log("完成寫入，正在等隨身碟存好\n")
	run("sync")
	if _, e := run("umount", dir); e != nil && err == nil {
		err = e
	}
	return err
}

// makeInitrd builds the small system that rescue mode and the installer run in.
// conf is a folder for its settings that does not exist yet.
func makeInitrd(rel, out, conf string, log func(string)) error {
	if _, err := run("cp", "-a", "/etc/initramfs-tools", conf); err != nil {
		return err
	}
	for _, f := range []struct {
		p, s string
		m    os.FileMode
	}{
		{"conf.d/zz-nas", "MODULES=most\nBOOT=nas\nCOMPRESS=zstd\nRESUME=none\n", 0o644},
		{"hooks/nas-rescue", rescueHook, 0o755},
		{"scripts/nas", rescueScript, 0o644},
	} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(conf+"/"+f.p), 0o755), os.WriteFile(conf+"/"+f.p, []byte(f.s), f.m), os.Chmod(conf+"/"+f.p, f.m)); err != nil {
			return err
		}
	}
	_, err := runOpt(cmdOpt{Timeout: 30 * time.Minute, Log: log}, "mkinitramfs", "-d", conf, "-o", out, rel)
	return err
}

// rescueStick makes a stick from the page.
func rescueStick(id, confirm string) (*Job, error) {
	ds, err := pickDisks([]string{id}, true)
	if err != nil {
		return nil, err
	}
	d := ds[0]
	if d.Tran != "usb" {
		return nil, errors.New("只能選 USB 隨身碟")
	}
	if d.Size < 900<<20 {
		return nil, errors.New("隨身碟至少要 1 GB")
	}
	if confirm != d.Name {
		return nil, errors.New("請輸入隨身碟的代號 " + d.Name)
	}
	return startJob("製作救援 USB", func(log func(string)) error {
		opMu.Lock()
		defer opMu.Unlock()
		if _, err := pickDisks([]string{id}, true); err != nil {
			return err
		}
		return makeRescue(d.Path, log)
	}), nil
}
