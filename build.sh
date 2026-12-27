#!/bin/bash
# 產生 dist/nas-<版本>-amd64.tar.gz。需要 Go 1.25 以上和網路。
set -euo pipefail
cd "$(dirname "$0")"
VER=$(sed -n 's/^var version = "\(.*\)"/\1/p' cmd/nasd/main.go)
VGW=v1.12.0
RCLONE=v1.76.1
LEGO=v5.10.3
export CGO_ENABLED=0 GOOS=linux GOARCH=amd64
OUT=dist/nas-$VER-amd64
rm -rf "$OUT"; mkdir -p "$OUT/bin" dist/cache
go build -trimpath -ldflags="-s -w" -o "$OUT/bin/nasd" ./cmd/nasd
# Go 會用 sum.golang.org 核對下載的原始碼
[ -x dist/cache/versitygw-$VGW-r2 ] || { GOBIN=$PWD/dist/cache go install -trimpath -ldflags="-s -w -X main.Version=$VGW" github.com/versity/versitygw/cmd/versitygw@$VGW; mv dist/cache/versitygw dist/cache/versitygw-$VGW-r2; }
[ -x dist/cache/rclone-$RCLONE ] || { GOBIN=$PWD/dist/cache go install -trimpath -ldflags="-s -w -X github.com/rclone/rclone/fs.Version=$RCLONE" github.com/rclone/rclone@$RCLONE; mv dist/cache/rclone dist/cache/rclone-$RCLONE; }
[ -x dist/cache/lego-$LEGO ] || { GOBIN=$PWD/dist/cache go install -trimpath -ldflags="-s -w -X main.version=$LEGO" github.com/go-acme/lego/v5@$LEGO; mv dist/cache/lego dist/cache/lego-$LEGO; }
cp dist/cache/lego-$LEGO "$OUT/bin/lego"
cp dist/cache/versitygw-$VGW-r2 "$OUT/bin/versitygw"; cp dist/cache/rclone-$RCLONE "$OUT/bin/rclone"
cp install/install.sh install/nasd.service install/nas-target.service "$OUT/"; chmod +x "$OUT/install.sh"
if [ -f README.md ]; then cp README.md "$OUT/"; fi
tar -C dist --owner=0 --group=0 -czf "$OUT.tar.gz" "nas-$VER-amd64"
(cd dist && sha256sum "nas-$VER-amd64.tar.gz" | tee "nas-$VER-amd64.tar.gz.sha256")
