#!/bin/bash
# 產生開機安裝 ISO：dist/wolfnet-nas-<版本>-amd64.iso。要先執行 ./build.sh，並用 root 在 Ubuntu 24.04 執行。
# ISO 裡是裝好 NAS 的 Ubuntu 26.04（壓縮成一個檔案），加上 nasd 的安裝程式和救援模式。
set -euo pipefail
cd "$(dirname "$(readlink -f "$0")")/.."
[ "$(id -u)" = 0 ] || { echo "請用 sudo 執行" >&2; exit 1; }
VER=$(sed -n 's/^var version = "\(.*\)"/\1/p' cmd/nasd/main.go)
DEB=$PWD/dist/wolfnet-nas_${VER}_amd64.deb OUT=$PWD/dist/wolfnet-nas-$VER-amd64.iso
MIRROR=${MIRROR:-http://archive.ubuntu.com/ubuntu} SUITE=${SUITE:-resolute} LABEL=NAS_INSTALL
[ -f "$DEB" ] || { echo "找不到 $DEB，請先執行 ./build.sh" >&2; exit 1; }
for c in mmdebstrap mksquashfs xorriso mcopy mkfs.vfat grub-mkimage /usr/lib/grub/i386-pc/boot_hybrid.img; do
  command -v "$c" >/dev/null || [ -f "$c" ] && continue
  apt-get update -q; DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends mmdebstrap squashfs-tools xorriso mtools dosfstools grub-common grub-pc-bin; break
done

W=${WORK:-$(mktemp -d /var/tmp/nas-iso-XXXXXX)}; R=$W/root I=$W/iso
clean() { for m in dev/pts dev proc sys; do umount -l "$R/$m" 2>/dev/null || true; done; [ -n "${WORK:-}" ] || rm -rf "$W"; }
trap clean EXIT
mkdir -p "$W"; chmod 755 "$W"; rm -rf --one-file-system "$I" "$R"; mkdir -p "$I/nas" "$I/boot/grub/i386-pc" "$I/EFI/boot"

echo "== Ubuntu"
# 沒有任何可以登入的帳號。相依套件的服務在這裡不能啟動
mmdebstrap --variant=minbase --components=main,restricted,universe \
  ${APT_PROXY:+--aptopt="Acquire::https::Proxy \"$APT_PROXY\""} \
  --include=ubuntu-minimal,systemd-sysv,systemd-resolved,systemd-timesyncd,dbus,netplan.io,iproute2,kmod,tzdata,linux-image-generic,linux-firmware,intel-microcode,amd64-microcode,zfs-initramfs,mdadm,squashfs-tools,initramfs-tools,zstd,needrestart,ubuntu-release-upgrader-core,ca-certificates,python3-apt,efibootmgr \
  --aptopt='Apt::Install-Recommends "false"' \
  --customize-hook='printf "#!/bin/sh\nexit 101\n" > "$1/usr/sbin/policy-rc.d"; chmod 755 "$1/usr/sbin/policy-rc.d"' \
  "$SUITE" "$R" \
  "deb $MIRROR $SUITE main restricted universe" "deb $MIRROR $SUITE-updates main restricted universe" "deb $MIRROR $SUITE-security main restricted universe"

echo "== NAS"
cp "$DEB" "$R/root/nas.deb"
mount --bind /dev "$R/dev"; mount -t devpts devpts "$R/dev/pts"
for m in proc sys; do mountpoint -q "$R/$m" || mount -t ${m/sys/sysfs} $m "$R/$m"; done # mmdebstrap 可能留著 /sys
rm -f "$R/etc/resolv.conf"; cp -L /etc/resolv.conf "$R/etc/resolv.conf"
if [ -n "${APT_PROXY:-}" ]; then echo "Acquire::https::Proxy \"$APT_PROXY\";" > "$R/etc/apt/apt.conf.d/00build"; fi
inroot() { chroot "$R" /usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root LC_ALL=C.UTF-8 DEBIAN_FRONTEND=noninteractive "$@"; }
inroot apt-get update -q
inroot apt-get install -y -q --no-install-recommends /root/nas.deb
inroot systemctl enable systemd-networkd systemd-resolved systemd-timesyncd ssh
inroot systemctl disable nut-server nut-monitor # 設定 UPS 時 nasd 會啟用
inroot passwd -l root
KREL=$(ls "$R/lib/modules" | sort -V | tail -1)
inroot /opt/nas/bin/nasd rescue-initrd "$KREL" /root/initrd
# 少一個工具，安裝到一半才會失敗，所以在這裡就停
L=$(inroot lsinitramfs /root/initrd)
for t in unsquashfs sfdisk wipefs mdadm zpool zfs mke2fs mkfs.vfat blkid chroot udevadm nasd; do
  grep -q "nas/bin/$t\$" <<< "$L" || { echo "安裝程式裡少了 $t"; exit 1; }
done
for t in udev/cdrom_id udev/rules.d/60-cdrom_id.rules; do # 少了就認不出掛成光碟的 ISO
  grep -q "$t\$" <<< "$L" || { echo "安裝程式裡少了 $t"; exit 1; }
done
for t in nft iptables bsdtar sgdisk efibootmgr vgcreate mkfs.xfs mkfs.btrfs mkfs.vfat mkswap sfdisk blkdiscard /opt/nas/agent/restic-linux-amd64; do # 防火牆和還原其他電腦用
  inroot sh -c "command -v $t" > /dev/null || { echo "系統裡少了 $t"; exit 1; }
done
mv "$R/root/initrd" "$I/nas/initrd"; cp "$R/boot/vmlinuz-$KREL" "$I/nas/vmlinuz"

echo "== 壓縮"
inroot apt-get clean
rm -rf "$R"/root/nas.deb "$R"/var/lib/apt/lists/* "$R"/tmp/* "$R"/var/tmp/* "$R"/etc/ssh/ssh_host_* "$R"/etc/apt/apt.conf.d/{00build,99mmdebstrap} "$R"/usr/sbin/policy-rc.d "$R"/boot/initrd.img-* "$R"/var/lib/nasd/state.json "$R"/etc/hostname "$R"/etc/ssl/private/ssl-cert-snakeoil.key "$R"/var/cache/debconf/*-old
: > "$R/etc/machine-id"; rm -f "$R/var/lib/dbus/machine-id" "$R/etc/resolv.conf"
ln -s ../run/systemd/resolve/stub-resolv.conf "$R/etc/resolv.conf"
printf 'deb %s %s main restricted universe multiverse\n' http://archive.ubuntu.com/ubuntu $SUITE http://archive.ubuntu.com/ubuntu $SUITE-updates http://security.ubuntu.com/ubuntu $SUITE-security > "$R/etc/apt/sources.list"
for m in dev/pts dev proc sys; do umount -l "$R/$m"; done
mksquashfs "$R" "$I/nas/system.squashfs" -noappend -quiet -comp zstd -Xcompression-level ${ZSTD:-19} -b 1M

echo "== ISO"
cat > "$I/boot/grub/grub.cfg" <<G
set timeout=8
insmod all_video
search --no-floppy --label --set=root $LABEL
menuentry "Install NAS $VER" {
	linux /nas/vmlinuz boot=nas nas=install panic=30 consoleblank=0 console=ttyS0,115200 console=tty0
	initrd /nas/initrd
}
menuentry "NAS Rescue" {
	linux /nas/vmlinuz boot=nas panic=30 consoleblank=0 console=ttyS0,115200 console=tty0
	initrd /nas/initrd
}
G
# UEFI：微軟和 Ubuntu 簽章的開機程式，開啟安全開機也能用
S=$R/usr/lib/shim; for f in shimx64.efi.signed.latest shimx64.efi.signed; do [ ! -e "$S/$f" ] || { cp -L "$S/$f" "$I/EFI/boot/bootx64.efi"; break; }; done
cp "$S/mmx64.efi" "$I/EFI/boot/mmx64.efi"
cp "$R/usr/lib/grub/x86_64-efi-signed/gcdx64.efi.signed" "$I/EFI/boot/grubx64.efi"
truncate -s 12M "$W/efi.img"; mkfs.vfat -n NASEFI "$W/efi.img" >/dev/null
mmd -i "$W/efi.img" ::/EFI ::/EFI/boot ::/boot ::/boot/grub
mcopy -i "$W/efi.img" "$I"/EFI/boot/*.efi ::/EFI/boot/; mcopy -i "$W/efi.img" "$I/boot/grub/grub.cfg" ::/boot/grub/
# BIOS
grub-mkimage -O i386-pc-eltorito -p /boot/grub -o "$I/boot/grub/i386-pc/eltorito.img" biosdisk iso9660 part_msdos part_gpt fat normal linux search search_label configfile all_video echo test
{ [ ! -f LICENSE ] || cp LICENSE "$I/"; cp "$R/usr/lib/wolfnet-nas/THIRD-PARTY.txt.gz" "$I/"; }
pkgs=$(chroot "$R" dpkg-query -W -f '${Package} ${Version} ${source:Package}\n'); printf '%s\n' "$pkgs" > "$I/PACKAGES.txt"
rm -f "$OUT"
xorriso -as mkisofs -quiet -r -V $LABEL -J -joliet-long -iso-level 3 \
  --grub2-mbr /usr/lib/grub/i386-pc/boot_hybrid.img --protective-msdos-label -partition_offset 16 --mbr-force-bootable \
  -append_partition 2 28732ac11ff8d211ba4b00a0c93ec93b "$W/efi.img" -appended_part_as_gpt -iso_mbr_part_type a2a0d0ebe5b9334487c068b6b72699c7 \
  -c /boot.catalog -b /boot/grub/i386-pc/eltorito.img -no-emul-boot -boot-load-size 4 -boot-info-table --grub2-boot-info \
  -eltorito-alt-boot -e '--interval:appended_partition_2:::' -no-emul-boot -o "$OUT" "$I"
size=$(stat -c %s "$OUT"); echo "$((size / 1000000)) MB"
[ "$size" -lt 2147483648 ] || { echo "ISO 超過 2 GiB，GitHub Release 放不下" >&2; exit 1; }
(cd dist && sha256sum "$(basename "$OUT")" | tee "$(basename "$OUT").sha256")
if [ -n "${SUDO_UID:-}" ]; then chown "$SUDO_UID:$SUDO_GID" dist/*.iso*; fi
