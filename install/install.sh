#!/bin/bash
# 安裝或更新 NAS 系統。重複執行是安全的，不會更動資料和設定。
# --configure：由 .deb 套件呼叫，相依套件已經由 apt 裝好，這裡不能再執行 apt。
set -euo pipefail
cd "$(dirname "$(readlink -f "$0")")"

# 0.7.8 以前的主程式更新失敗時，只會顯示標準輸出的最後一行。所以錯誤也寫到標準輸出，而且放在最後
exec 2>&1
die() { echo "錯誤：$*"; exit 1; }
[ "$(id -u)" = 0 ] || die "請用 sudo 執行"
. /etc/os-release
if [ "${ID:-}" != ubuntu ] || [[ ! " 24.04 26.04 " == *" ${VERSION_ID:-} "* ]]; then
  [ "${NAS_FORCE:-}" = 1 ] || die "只在 Ubuntu Server 24.04 和 26.04 測試過，這台是 ${PRETTY_NAME:-未知系統}。要強制安裝請加 NAS_FORCE=1"
fi
[ "$(uname -m)" = x86_64 ] || die "目前只提供 x86_64 版本"
for b in nasd versitygw rclone nas-cloud lego workerd nas-tailscale; do [ -x "bin/$b" ] || die "安裝檔不完整，缺少 bin/$b"; done

# apt 失敗時，說明真正的原因：最後一段 E: 訊息的第一行，或是哪個套件裝不起來
apt_install() {
  local log rc=0; log=$(mktemp -p "${TMPDIR:-/run}")
  LC_ALL=C.UTF-8 apt-get -o DPkg::Lock::Timeout=1800 install -y -q --no-upgrade --no-install-recommends "$@" 2>&1 | tee "$log" || rc=1
  why=$(awk '/^E: /{ if (!e) w=$0; e=1; next } { e=0 } /^dpkg: error processing /&&!d{ d=$0 } END{ print w ~ /Sub-process/ && d ? d : w }' "$log")
  rm -f "$log"
  return $rc
}
# 24.04 的 6.x 核心把 iSCSI、光纖通道和部分 RAID 模組放在另一個套件。7.0 以後的核心（包括 26.04）
# 已經併入 linux-modules，沒有這個套件。所以只在存在時安裝，裝不起來也不能讓整個更新失敗
extra=linux-modules-extra-$(uname -r)
has_extra() { [[ $(LC_ALL=C apt-cache policy "$extra" 2>/dev/null || true) == *"Candidate: "[0-9]* ]]; }

running() { [ -d /run/systemd/system ]; } # 製作開機映像檔時沒有執行中的系統
# 只限制全新安裝。更新、重新安裝和修復現有的 NAS 不檢查。deb/preinst 有同樣的檢查，要一起改
if running && [ ! -d /var/lib/nasd ] && [ "${NAS_FORCE:-}" != 1 ]; then
  small=$(lsblk -nbrso SIZE,TYPE "$(findmnt -nvo SOURCE /)" 2>/dev/null | awk '$2=="disk"&&$1<119.5e9{printf "%.0f", $1/1e9; exit}' || true)
  [ -z "$small" ] || die "系統硬碟只有 $small GB，至少要 120 GB 才能安裝。要強制安裝請加 NAS_FORCE=1"
fi
export DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a
if [ "${1:-}" != --configure ]; then
  echo "== 安裝系統套件（需要幾分鐘）"
  # 上次安裝若因斷電等原因中斷，要先完成，否則 apt 會拒絕執行
  # 別的程式正在安裝套件時，最多等 30 分鐘
  for i in $(seq 180); do
    out=$(dpkg --force-confdef --force-confold --configure -a 2>&1) && break
    [[ $out == *"lock"* ]] || { echo "$out"; die "上次中斷的套件安裝無法完成：$(grep -m1 '^dpkg: error' <<< "$out" || tail -n 1 <<< "$out")"; }
    [ "$i" = 180 ] && die "等了 30 分鐘，其他程式仍在安裝套件"
    [ "$i" = 1 ] && echo "其他程式正在安裝套件，等它完成"
    sleep 10
  done
  # 沒有網路時（例如用 USB 更新）略過，只要缺少的套件都裝好了就能繼續
  for i in $(seq 60); do
    out=$(apt-get update -q 2>&1) && break
    [[ $out == *"lock"* ]] || { echo "$out"; echo "無法更新套件清單，先用現有的"; break; }
    sleep 10
  done
  # shellcheck disable=SC2046
  apt_install $(cat packages) || die "無法安裝系統套件：${why:-apt-get 沒有說明原因}"
  if has_extra; then
    apt_install "$extra" || echo "略過 $extra：${why:-裝不起來}。iSCSI 和光纖通道可能不能用，其他功能不受影響"
  fi
elif running && has_extra && ! dpkg -s "$extra" >/dev/null 2>&1; then
  # 核心模組跟著核心版本，不能寫在相依套件裡。等 apt 結束後再裝
  systemd-run --quiet --collect --unit=nas-modules /bin/sh -c 'DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=1800 install -y -q "linux-modules-extra-$(uname -r)" && systemctl restart nasd' || true
fi

echo "== 安裝程式"
install -d /opt/nas/bin
for b in nasd versitygw rclone nas-cloud lego workerd nas-tailscale; do
  install -m 755 "bin/$b" "/opt/nas/bin/.$b.new"
  mv -f "/opt/nas/bin/.$b.new" "/opt/nas/bin/$b"
done
# 發給其他電腦的備份代理程式
if [ -d agent ]; then rm -rf /opt/nas/agent.new; cp -r agent /opt/nas/agent.new; chmod -R u=rwX,go=rX /opt/nas/agent.new; rm -rf /opt/nas/agent; mv /opt/nas/agent.new /opt/nas/agent; fi
if [ ! -d /var/lib/nasd ]; then
  install -d -m 700 /var/lib/nasd /var/lib/nasd/original
  for f in /etc/samba/smb.conf /etc/vsftpd.conf; do
    if [ -f "$f" ]; then cp -a "$f" /var/lib/nasd/original/; fi
  done
  systemctl disable --now vsftpd nmbd >/dev/null 2>&1 || true
fi
install -m 644 nasd.service nas-target.service /etc/systemd/system/
# nasd 自己還原區塊儲存設定，避免兩邊互相覆蓋
systemctl disable --now rtslib-fb-targetctl >/dev/null 2>&1 || true
# 套件更新後 needrestart 會重啟服務。nasd 是靜態編譯，不需要重啟，重啟反而會中斷工作
if [ -d /etc/needrestart/conf.d ]; then echo '$nrconf{override_rc}{qr(^nasd\.service$)} = 0;' > /etc/needrestart/conf.d/nasd.conf; fi
# 操作記錄和勒索偵測靠 Samba 的稽核訊息，不能因為量大而被丟棄
install -d /etc/systemd/system/smbd.service.d
printf '[Service]\nLogRateLimitIntervalSec=0\n' > /etc/systemd/system/smbd.service.d/nas.conf
systemctl enable nasd nas-target >/dev/null
running || exit 0
systemctl daemon-reload
systemctl try-restart smbd
systemctl start nas-target
systemctl restart nasd

for _ in $(seq 60); do
  if curl -sko /dev/null https://127.0.0.1:5001/api/hello 2>/dev/null; then break; fi
  sleep 1
done
systemctl is-active --quiet nasd || { journalctl -u nasd -n 20 --no-pager; die "服務沒有啟動"; }
echo
echo "完成。請在同一個網路的電腦或手機開啟："
hostname -I | tr ' ' '\n' | grep -E '^[0-9.]+$' | grep -v '^172\.17\.' | sed 's|.*|  https://&:5001|'
echo "瀏覽器會提醒憑證不受信任，這是自簽憑證的正常現象。第一次開啟時會請你建立管理員。"
