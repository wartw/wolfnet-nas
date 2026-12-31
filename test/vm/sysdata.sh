#!/bin/bash
# 系統碟存資料（#22）的整套虛擬機測試，用 test/sysdata_test.py 和 test/vm 的工具。
# 用法：sysdata.sh ISO zfs|raid1。ISO 要用測試版建置：root 沒有鎖，/root/.ssh 有 $KEY.pub。
set -uo pipefail
here=$(dirname "$(readlink -f "$0")"); ISO=$(readlink -f "$1"); KIND=$2
VM=${VM:-/tmp/vm}; export VM
export NAS_SH="ssh -q -i $KEY -p 2222 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=20 root@127.0.0.1"
cd "$here/.."
bad=0
t() { echo "::group::$*"; python3 -u "$@"; r=$?; echo "::endgroup::"; [ $r = 0 ] || { echo "::error::失敗：$*"; bad=$((bad + 1)); }; return $r; }
up() { for _ in $(seq 120); do $NAS_SH true 2>/dev/null && return 0; sleep 5; done; echo "::error::虛擬機沒有回應"; return 1; }
restart() { "$here/stop.sh"; "$here/start.sh" "$@"; }
DATA=2 DATASIZE=128G "$here/iso.sh" "$ISO" "$KIND" 2 || exit 1
up
t sysdata_test.py make btrfs mark same
if [ "$KIND" = zfs ]; then
  # 不中斷地把第一顆系統碟換成 NASDISK3，資料一起過去
  t sysdata_test.py replace NASDISK3 same
else
  # 拔掉一顆，換上 NASDISK3，複製到一半斷電再開機，要自己接著做完
  "$here/stop.sh"; mv "$VM/d2.qcow2" "$VM/out-d2.qcow2"; "$here/start.sh"; up
  (python3 -u sysdata_test.py heal NASDISK3 > "$VM/heal.log" 2>&1 &)
  sleep 90; echo "== 複製到一半斷電"; tail -5 "$VM/heal.log"; restart; up
  t vm/whole.py && t sysdata_test.py same
  # 重新安裝：保留有資料的 NASDISK1，另一顆用全新的 NASDISK4
  "$here/stop.sh"; mv "$VM/d3.qcow2" "$VM/out-d3.qcow2"  # NASDISK4 is still blank
  "$here/start.sh" "$ISO"; t vm/install.py raid1 2; restart; up
  t sysdata_test.py adopt same
fi
# 有這種儲存空間時的救援模式
"$here/stop.sh"; "$here/start.sh" "$ISO"; python3 "$here/qmp.py" menu 2; t vm/rescue.py
sleep 20; restart; up; t sysdata_test.py same
t sysdata_test.py drop grow
echo "失敗的步驟：$bad"; exit $((bad > 0))
