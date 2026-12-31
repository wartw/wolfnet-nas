#!/bin/bash
# 用安裝 ISO 在虛擬機全新安裝 NAS，裝好後從硬碟開機。會建立並清空 $VM 裡的虛擬硬碟，只在測試機用。
# 用法：iso.sh ISO 模式(single|raid1|zfs) 硬碟數
# 環境變數：VM（資料夾，預設 /tmp/vm）、MEM（MiB）、CPUS、SIZE（每顆硬碟，預設 128G）、
# DATA（裝好後另外接上幾顆硬碟，預設 0）、DATASIZE（這些硬碟的大小，預設 32G）
set -euo pipefail
here=$(dirname "$(readlink -f "$0")")
ISO=$(readlink -f "$1") MODE=$2 N=${3:-2}
VM=${VM:-/tmp/vm}; mkdir -p "$VM"; cd "$VM"
for i in $(seq 1 "$N"); do qemu-img create -q -f qcow2 "d$i.qcow2" "${SIZE:-128G}"; done
"$here/start.sh" "$ISO"
python3 "$here/install.py" "$MODE" "$N"
"$here/stop.sh"
for i in $(seq 1 "${DATA:-0}"); do qemu-img create -q -f qcow2 "d$((N + i)).qcow2" "${DATASIZE:-32G}"; done
"$here/start.sh"
