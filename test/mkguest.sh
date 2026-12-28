#!/bin/bash
# Makes a tiny guest system as a bootable image: $1. It gets an IP, serves its
# disk at /cgi-bin/d (?w=text writes), and obeys the power button.
set -e
export DEBIAN_FRONTEND=noninteractive
apt-get install -y -q --no-install-recommends busybox-static grub-pc-bin grub-efi-amd64-bin grub-common xorriso mtools >/dev/null
T=$(mktemp -d); trap 'rm -rf $T' EXIT; R=$T/root; mkdir -p $R/{bin,proc,sys,dev,www/cgi-bin,etc/acpi/PWRF,tmp} $T/iso/boot/grub
cp "$(dpkg -L busybox-static | grep bin/busybox)" $R/bin/busybox
cat > $R/init <<'I'
#!/bin/busybox sh
/bin/busybox --install -s /bin
mount -t proc p /proc; mount -t sysfs s /sys; mount -t devtmpfs d /dev
ip link set lo up; ip link set eth0 up
cat > /tmp/u <<'U'
#!/bin/sh
[ "$1" = bound ] && ip addr add $ip/$mask dev eth0
U
chmod +x /tmp/u; udhcpc -i eth0 -s /tmp/u -t 30 -T 2 -b
httpd -h /www
echo 'poweroff -f' > /etc/acpi/PWRF/00000080; chmod +x /etc/acpi/PWRF/00000080
echo "GUEST READY $(ip -4 addr show eth0 | grep inet)" | tee /dev/tty0 /dev/ttyS0
acpid -d >/dev/null 2>&1 &
exec setsid sh -c 'exec sh </dev/tty1 >/dev/tty1 2>&1'
I
cat > $R/www/cgi-bin/d <<'C'
#!/bin/sh
D=/dev/vda; [ -b $D ] || D=/dev/sda
printf 'Content-Type: text/plain\r\n\r\n'
case "$QUERY_STRING" in w=*) printf '%-512s' "${QUERY_STRING#w=}" | dd of=$D bs=512 count=1 conv=fsync 2>/dev/null;; esac
echo "disk=$(dd if=$D bs=512 count=1 iflag=direct 2>/dev/null | tr -d '\0' | tr -d ' ') size=$(cat /sys/block/${D#/dev/}/size) cpus=$(grep -c ^processor /proc/cpuinfo) mem=$(awk '/MemTotal/{print $2}' /proc/meminfo) efi=$([ -d /sys/firmware/efi ] && echo 1 || echo 0) up=$(cut -d. -f1 /proc/uptime)"
C
chmod +x $R/init $R/www/cgi-bin/d
(cd $R && find . | cpio -o -H newc --quiet | gzip -1) > $T/iso/boot/i
cp "$(ls /boot/vmlinuz-*-generic | head -1)" $T/iso/boot/k
printf 'set timeout=0\nmenuentry g { linux /boot/k console=ttyS0 console=tty0 mitigations=off quiet\n initrd /boot/i }\n' > $T/iso/boot/grub/grub.cfg
grub-mkrescue -o "$1" $T/iso 2>/dev/null
