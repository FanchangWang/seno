#!/bin/sh
# seno 构建脚本（Linux / macOS）
#
#   ./scripts/build.sh              # 全部目标（linux/amd64 + linux/armv7 + linux/arm64 + windows/amd64）
#   ./scripts/build.sh armv7        # 只编 armv7
#   ./scripts/build.sh arm64        # 只编 arm64
#   ./scripts/build.sh amd64
#   ./scripts/build.sh win
#   VERSION=v0.1.2 ./scripts/build.sh
#
# 产物落在仓库根目录的 dist/。纯 Go 交叉编译，不需要 cgo。
set -e

cd "$(dirname "$0")/.."
OUT=dist
VERSION=${VERSION:-v0.1.2}
LDFLAGS="-s -w -X github.com/FanchangWang/seno/internal/version.Version=$VERSION"

mkdir -p "$OUT"
export CGO_ENABLED=0
export GOTOOLCHAIN=${GOTOOLCHAIN:-auto}

build_win() {
	echo "构建 windows/amd64 -> $OUT/seno-windows-amd64.exe"
	GOOS=windows GOARCH=amd64 go build -tags with_gvisor -trimpath -ldflags "$LDFLAGS" \
		-o "$OUT/seno-windows-amd64.exe" ./cmd/seno
}

build_armv7() {
	echo "构建 linux/arm/v7 -> $OUT/seno-linux-armv7"
	GOOS=linux GOARCH=arm GOARM=7 go build -tags with_gvisor -trimpath -ldflags "$LDFLAGS" \
		-o "$OUT/seno-linux-armv7" ./cmd/seno
}

build_arm64() {
	echo "构建 linux/arm64 -> $OUT/seno-linux-arm64"
	GOOS=linux GOARCH=arm64 go build -tags with_gvisor -trimpath -ldflags "$LDFLAGS" \
		-o "$OUT/seno-linux-arm64" ./cmd/seno
}

build_amd64() {
	echo "构建 linux/amd64 -> $OUT/seno-linux-amd64"
	GOOS=linux GOARCH=amd64 go build -tags with_gvisor -trimpath -ldflags "$LDFLAGS" \
		-o "$OUT/seno-linux-amd64" ./cmd/seno
}

case "${1:-all}" in
	win) build_win ;;
	armv7) build_armv7 ;;
	arm64) build_arm64 ;;
	amd64) build_amd64 ;;
	all) build_amd64; build_armv7; build_arm64; build_win ;;
	*) echo "用法: $0 [all|win|armv7|arm64|amd64]" >&2; exit 2 ;;
esac

ls -l "$OUT"
