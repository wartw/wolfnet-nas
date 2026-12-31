#!/bin/bash
# 開啟 $VM 的虛擬機：d1.qcow2、d2.qcow2…，有參數時另外放入安裝 ISO 並從它開機。
# 有 /dev/kvm 就用硬體加速，否則用軟體模擬（很慢）。網頁在本機 5001 埠，SMB 在 4450 埠。
set -euo pipefail
VM=${VM:-/tmp/vm}; cd "$VM"
acc="-accel tcg,thread=multi -cpu max"; [ -w /dev/kvm ] && acc="-accel kvm -cpu host"
disks=(); i=0
for d in d*.qcow2; do i=$((i + 1)); disks+=(-drive "file=$d,if=none,id=d$i,cache=unsafe,discard=unmap,detect-zeroes=unmap" -device "virtio-blk-pci,drive=d$i,id=vd$i,serial=NASDISK$i,bootindex=$i"); done
iso=(); [ -z "${1:-}" ] || iso=(-drive "file=$(readlink -f "$1"),media=cdrom,if=none,id=cd,readonly=on" -device "ide-cd,drive=cd,bootindex=0")
rm -f qmp.sock
nohup qemu-system-x86_64 -machine q35 $acc -smp "${CPUS:-3}" -m "${MEM:-4096}" "${disks[@]}" "${iso[@]}" \
  -nic "user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:5001-:5001,hostfwd=tcp:127.0.0.1:4450-:445" \
  -display none -serial "file:$VM/serial.log" -qmp "unix:$VM/qmp.sock,server=on,wait=off" -pidfile "$VM/pid" >> "$VM/qemu.log" 2>&1 &
for _ in $(seq 50); do [ -S qmp.sock ] && exit 0; sleep 0.2; done
echo "虛擬機沒有啟動：$(tail -5 qemu.log)" >&2; exit 1
