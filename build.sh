#!/bin/bash
# 產生 dist/ 裡的安裝檔：nas-<版本>-amd64.tar.gz 和 wolfnet-nas_<版本>_amd64.deb。需要 Go 1.27.4 以上、dpkg-deb 和網路。
set -euo pipefail
cd "$(dirname "$0")"
VER=$(sed -n 's/^var version = "\(.*\)"/\1/p' cmd/nasd/main.go)
VGW=v1.12.0
RCLONE=v1.76.1
LEGO=v5.10.3
RESTIC=v0.20.0
TAILSCALE=v1.106.8
# 函式的執行引擎。固定版本，換新版前要先測過，並一起改 cmd/nasd/fn.go 的 fnDate。
# 雜湊值和 npm 上這個版本的 dist.integrity 相同
WORKERD=1.20261225.1
WORKERD_SHA512=b559bbeb30ea6708e42fb6974fab4c6961f9c6226c7cd00cbaa1e4be9b408cc6938453c3cb4b5e0cff1733ab1ac8bd152ac1bbd57638e8ca433dddb5b1bfc977
export CGO_ENABLED=0 GOOS=linux GOARCH=amd64
OUT=dist/nas-$VER-amd64
rm -rf "$OUT"; mkdir -p "$OUT/bin" dist/cache
go build -trimpath -ldflags="-s -w" -o "$OUT/bin/nasd" ./cmd/nasd
# Go 會用 sum.golang.org 核對下載的原始碼
[ -x dist/cache/versitygw-$VGW-r2 ] || { GOBIN=$PWD/dist/cache go install -trimpath -ldflags="-s -w -X main.Version=$VGW" github.com/versity/versitygw/cmd/versitygw@$VGW; mv dist/cache/versitygw dist/cache/versitygw-$VGW-r2; }
[ -x dist/cache/rclone-$RCLONE ] || { GOBIN=$PWD/dist/cache go install -trimpath -ldflags="-s -w -X github.com/rclone/rclone/fs.Version=$RCLONE" github.com/rclone/rclone@$RCLONE; mv dist/cache/rclone dist/cache/rclone-$RCLONE; }
# 掛載外部儲存用的 rclone。只放需要的部分，並改兩行：檔案沒有延伸屬性時回答「沒有」，不要回答「不支援」，
# 否則 Samba 會拒絕改名和刪除
[ -x dist/cache/nas-cloud-$RCLONE ] || {
  j=$(go mod download -json github.com/rclone/rclone@$RCLONE) || { echo "$j" >&2; exit 1; }
  d=$(sed -n 's/^\t"Dir": "\(.*\)",$/\1/p' <<< "$j") o=$(mktemp -d); cp -r "$d/." "$o"; chmod -R u+w "$o"
  sed -i '/) Listxattr(/,/^}/s/return 0, syscall.ENOSYS.*/return 0, 0/' "$o/cmd/mount2/node.go"
  sed -i 's/^\t\tDisableXAttrs:\( *\)true,/\t\tDisableXAttrs:\1false,/' "$o/cmd/mount2/mount.go"
  [ "$(diff -r "$d/cmd/mount2" "$o/cmd/mount2" | grep -c '^>')" = 2 ] || { echo 'rclone 的 mount2 已改變，請檢查 build.sh' >&2; exit 1; }
  { echo 'package all'; for b in local $(sed -n '/^var remoteTypes/,/^}/s/^\t{"\([a-z0-9]*\)".*/\1/p' cmd/nasd/backup.go); do echo "import _ \"github.com/rclone/rclone/backend/$b\""; done; } > "$o/backend/all/all.go"
  { echo 'package all'; for c in cmd cmd/mount2 cmd/version; do echo "import _ \"github.com/rclone/rclone/$c\""; done; } > "$o/cmd/all/all.go"
  (cd "$o" && go build -trimpath -ldflags="-s -w -X github.com/rclone/rclone/fs.Version=$RCLONE" -o "$OLDPWD/dist/cache/nas-cloud-$RCLONE" .); rm -rf "$o"
}
[ -x dist/cache/lego-$LEGO ] || { GOBIN=$PWD/dist/cache go install -trimpath -ldflags="-s -w -X main.version=$LEGO" github.com/go-acme/lego/v5@$LEGO; mv dist/cache/lego dist/cache/lego-$LEGO; }
# Tailscale，程式和指令合成一個檔。拿掉會在 NAS 上多開權限或用不到的功能：SSH、網頁伺服器、接收檔案、
# 自己更新、傳送記錄、在路由器上開埠、由管理網頁遠端設定等
[ -x dist/cache/nas-tailscale-$TAILSCALE ] || {
  t=ts_include_cli; for x in ssh serve webclient taildrop drive clientupdate logtail portmapper debugportmapper remoteconfig portlist posture appconnectors conn25 \
    advertiseexitnode useexitnode relayserver outboundproxy acme aws cloud kube bird tap tpm syspolicy synology systray desktop_sessions webbrowser flashappliance \
    identityfederation oauthkey wakeonlan captiveportal debug debugeventbus dbus networkmanager resolved dns tailnetlock completion completion_scripts; do t+=,ts_omit_$x; done
  GOBIN=$PWD/dist/cache go install -trimpath -tags "$t" -ldflags="-s -w -X tailscale.com/version.longStamp=${TAILSCALE#v} -X tailscale.com/version.shortStamp=${TAILSCALE#v}" tailscale.com/cmd/tailscaled@$TAILSCALE
  mv dist/cache/tailscaled dist/cache/nas-tailscale-$TAILSCALE
}
# 備份代理程式和它用的 restic，由 NAS 發給要備份的電腦
mkdir -p "$OUT/agent"
go run ./cmd/nas-agent/winres "$VER" cmd/nas-agent/rsrc_windows_amd64.syso
for p in linux/amd64 linux/arm64 windows/amd64; do
  os=${p%/*} arch=${p#*/}; e=; [ $os = windows ] && e=.exe
  GOOS=$os GOARCH=$arch go build -trimpath -ldflags="-s -w -X main.version=$VER" -o "$OUT/agent/nas-agent-$os-$arch$e" ./cmd/nas-agent
  r=dist/cache/restic-$RESTIC-$os-$arch$e
  # go install 不能替其他系統指定 GOBIN，所以先取得原始碼再編譯
  [ -x $r ] || { j=$(go mod download -json github.com/restic/restic@$RESTIC) || { echo "$j" >&2; exit 1; }; d=$(sed -n 's/^\t"Dir": "\(.*\)",$/\1/p' <<< "$j"); (cd "$d" && GOOS=$os GOARCH=$arch go build -trimpath -ldflags="-s -w" -o "$OLDPWD/$r" ./cmd/restic); }
  cp $r "$OUT/agent/restic-$os-$arch$e"
done
cp dist/cache/lego-$LEGO "$OUT/bin/lego"; cp dist/cache/nas-tailscale-$TAILSCALE "$OUT/bin/nas-tailscale"
cp dist/cache/versitygw-$VGW-r2 "$OUT/bin/versitygw"; cp dist/cache/rclone-$RCLONE "$OUT/bin/rclone"; cp dist/cache/nas-cloud-$RCLONE "$OUT/bin/nas-cloud"
[ -x dist/cache/workerd-$WORKERD ] || {
  o=$(mktemp -d)
  curl -sSfL --retry 3 -o "$o/w.tgz" "https://registry.npmjs.org/@cloudflare/workerd-linux-64/-/workerd-linux-64-$WORKERD.tgz"
  echo "$WORKERD_SHA512  $o/w.tgz" | sha512sum -c --quiet
  tar -xzf "$o/w.tgz" -C "$o" package/bin/workerd; install -m 755 "$o/package/bin/workerd" dist/cache/workerd-$WORKERD; rm -rf "$o"
}
cp dist/cache/workerd-$WORKERD "$OUT/bin/workerd"
cp install/install.sh install/nasd.service install/nas-target.service install/packages "$OUT/"; chmod +x "$OUT/install.sh"
cp README.md LICENSE "$OUT/"
# 各元件要求附上的授權全文
notices() {
  local mods; mods=$(go env GOMODCACHE)
  printf 'Go standard library\n\n'; cat "$(go env GOROOT)/LICENSE"
  for b in "$OUT"/bin/* "$OUT"/agent/*; do case $b in */workerd) ;; *) go version -m "$b";; esac; done | awk '$1=="mod"||$1=="dep"{n=$2;v=$3} $1=="=>"{n=$2;v=$3} n&&v!="(devel)"{print n"@"v}' | sort -u | while read -r m; do
    d=$mods/$(sed 's/[A-Z]/!\L&/g' <<< "$m")
    [ -d "$d" ] || continue # 本專案自己
    find "$d" -maxdepth 1 -type f \( -iname 'licen[cs]e*' -o -iname 'copying*' -o -iname 'notice*' \) 2>/dev/null | sort | while read -r f; do printf '\n\n======== %s (%s)\n\n' "$m" "$(basename "$f")"; cat "$f"; done
  done
  printf '\n\n======== workerd %s, https://github.com/cloudflare/workerd (LICENSE)\n\nCopyright (c) 2017-2026 Cloudflare, Inc. It contains V8 (BSD-3-Clause), BoringSSL, SQLite, ICU, Cap'"'"'n Proto and other libraries; their licenses are listed in its repository.\n\n' "$WORKERD"
  cat install/workerd.LICENSE
}
notices | gzip -9n > "$OUT/THIRD-PARTY.txt.gz"
tar -C dist --owner=0 --group=0 -czf "$OUT.tar.gz" "nas-$VER-amd64"

# Ubuntu 套件：同樣的檔案，由 postinst 呼叫 install.sh --configure
DEB=dist/deb; rm -rf "$DEB"; install -d "$DEB/DEBIAN" "$DEB/usr/lib/wolfnet-nas"
cp -a "$OUT/." "$DEB/usr/lib/wolfnet-nas/"
sed "s/@VERSION@/$VER/; s/@SIZE@/$(du -sk "$DEB/usr" | cut -f1)/; s/@DEPENDS@/$(tr -s ' \n' ' ' < install/packages | sed 's/ $//; s/ /, /g')/" install/deb/control > "$DEB/DEBIAN/control"
install -m 755 install/deb/preinst install/deb/postinst install/deb/prerm install/deb/postrm "$DEB/DEBIAN/"
dpkg-deb --root-owner-group -Zxz --build "$DEB" "dist/wolfnet-nas_${VER}_amd64.deb" >/dev/null; rm -rf "$DEB"
for f in "nas-$VER-amd64.tar.gz" "wolfnet-nas_${VER}_amd64.deb"; do (cd dist && sha256sum "$f" | tee "$f.sha256"); done
