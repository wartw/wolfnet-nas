#!/bin/bash
# notes.sh <版本>：從 CHANGELOG.md 產生發布說明。沒有單獨發布的版本，寫在包含它的那一版裡
set -euo pipefail
cd "$(dirname "$0")/.."
awk -v v="$1" '
  /^## / { on = $2 == v; if (on) found = 1; head = $0; next }
  $0 == "沒有單獨發布，包含在 " v "。" { on = 1; print head; next }
  on { print }
  END { if (!found) { print "CHANGELOG.md 沒有 " v " 的段落" > "/dev/stderr"; exit 1 } }' CHANGELOG.md | cat -s
printf '\n---\n\n目前只在虛擬機測試過，請先用沒有重要資料的硬碟試。安裝步驟、已測和未測的項目請看 [README](https://github.com/%s/blob/v%s/README.md)。\n' "${GITHUB_REPOSITORY:-wartw/wolfnet-nas}" "$1"
