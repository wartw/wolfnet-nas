#!/bin/sh
# Puts the backup agent of the NAS on this computer.
# The command that the NAS shows runs it: sh -s CODE ADDRESS PIN
set -eu
[ "$(id -u)" = 0 ] || { echo "請用 root 執行（指令前面加 sudo）" >&2; exit 1; }
[ $# = 3 ] || { echo "請複製 NAS 上顯示的完整指令" >&2; exit 1; }
case "$(uname -m)" in x86_64) A=amd64 ;; aarch64 | arm64) A=arm64 ;; *) echo "不支援這種處理器：$(uname -m)" >&2; exit 1 ;; esac
command -v systemctl >/dev/null || { echo "需要使用 systemd 的 Linux" >&2; exit 1; }
D=$(mktemp -d); trap 'rm -rf "$D"' EXIT
curl -fsSk --pinnedpubkey "sha256//$3" -o "$D/nas-agent" "https://$2/bin/nas-agent-linux-$A"
chmod 755 "$D/nas-agent"
"$D/nas-agent" install "$1"
