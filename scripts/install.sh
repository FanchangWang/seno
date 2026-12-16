#!/bin/sh
# seno 一键脚本：安装、升级、回滚、卸载都在这里，单文件不依赖别的脚本。
#
# 新机器：
#   curl -fsSL https://github.com/<repo>/releases/latest/download/install.sh | sudo sh
#   sudo sh install.sh                       # 用最新 release
#   sudo sh install.sh -v v0.1.0             # 指定版本
#   sudo sh install.sh -b ./seno-linux-armv7 # 用本地二进制（离线/自编译）
#
# 升级与回滚（config/ 与数据库不动，只换二进制重启）：
#   sudo sh install.sh                       # 升到最新
#   sudo sh install.sh -v v0.1.0             # 切到指定版本
#
# 卸载：
#   sudo sh install.sh --uninstall           # 停服务、删 unit，保留配置
#   sudo sh install.sh --uninstall --purge   # 连安装目录一起删
#
# 其它参数：
#   -p DIR        安装根，默认 /opt/seno
#   --no-geo      不预下载 geoip.dat / geosite.dat
#   --no-start    只装不启动
#
# 安装根的结构：
#   /opt/seno/
#     seno                二进制
#     config/             配置 + 运行期数据（首次启动会走引导页写入）
#       data/             geoip.dat / geosite.dat（脚本预先下好，省掉引导页干等）
set -e

SENO_REPO=${SENO_REPO:-FanchangWang/seno}
# 与 internal/rule/geowarm.go 的 PrewarmMirrors 保持一致；空项表示直连。
SENO_MIRRORS=${SENO_MIRRORS:-" https://gh-proxy.org https://ghproxy.net"}
# 与 internal/rule/geowarm.go 的默认地址一致。
SENO_GEOSITE_URL=${SENO_GEOSITE_URL:-https://github.com/v2fly/domain-list-community/releases/latest/download/dlc.dat}
SENO_GEOIP_URL=${SENO_GEOIP_URL:-https://github.com/Loyalsoldier/geoip/releases/latest/download/geoip-only-cn-private.dat}

UNIT=/etc/systemd/system/seno.service
ROOT=/opt/seno
MODE=install
BIN=
TAG=
START=1
GEO=1
PURGE=0

log() { printf '%s\n' "$*"; }
die() {
	printf '%s\n' "$*" >&2
	exit 1
}

usage() {
	cat <<'TXT'
用法：sh install.sh [选项]

  -v vX.Y.Z     指定版本，默认取最新 release
  -b 文件       用本地二进制（离线、自编译、dist/ 里的产物）
  -p DIR        安装根，默认 /opt/seno
  --no-geo      不预下载 geoip.dat / geosite.dat
  --no-start    只装不启动
  --uninstall   卸载：停服务、删 unit，保留 config/
  --purge       配合 --uninstall，连安装目录一起删
  -h, --help    显示这段帮助

安装、升级、回滚、卸载是同一个脚本：装了就是升级，-v 指到旧版本就是回滚。
TXT
}

while [ $# -gt 0 ]; do
	case "$1" in
	-b) BIN=$2; shift 2 ;;
	-v) TAG=$2; shift 2 ;;
	-p) ROOT=$2; shift 2 ;;
	--no-geo) GEO=0; shift ;;
	--no-start) START=0; shift ;;
	--uninstall) MODE=uninstall; shift ;;
	--purge) PURGE=1; shift ;;
	-h | --help) usage; exit 0 ;;
	*) BIN=$1; shift ;;
	esac
done

[ "$(id -u)" = 0 ] || die "需要 root 权限：sudo sh $0"

# ---------- 下载：release 资产 ----------

have_curl() { command -v curl >/dev/null 2>&1; }
have_wget() { command -v wget >/dev/null 2>&1; }

arch() {
	case "$(uname -m)" in
	x86_64 | amd64) printf 'amd64' ;;
	aarch64 | arm64) printf 'arm64' ;;
	armv7l | armv6l | arm) printf 'armv7' ;;
	*) die "不支持的架构：$(uname -m)。可以到 releases 页手动下载对应文件。" ;;
	esac
}

# fetch <url> <dest>
fetch() {
	_url=$1
	_dst=$2
	if have_curl; then
		curl -fsSL --connect-timeout 15 --retry 2 -o "$_dst" "$_url"
	elif have_wget; then
		wget -q -T 20 -O "$_dst" "$_url"
	else
		die "需要 curl 或 wget 才能下载"
	fi
}

# 挡住"下回来其实是一个 HTML 报错页"的情况，否则装上去就是 cannot execute binary file。
is_binary() {
	[ -s "$1" ] || return 1
	head -c 4 "$1" 2>/dev/null | grep -q '^ELF' && return 0
	[ "$(wc -c <"$1" | tr -d ' ')" -gt 1048576 ]
}

# 国内直连 api.github.com 会间歇性被重置，重试几次再认输。
api_json() {
	url=$1
	body=""
	_try=0
	while [ "$_try" -lt 3 ]; do
		if have_curl; then
			body=$(curl -fsSL --connect-timeout 10 --retry 2 "$url" 2>/dev/null) || body=""
		fi
		[ -n "$body" ] && break
		_try=$((_try + 1))
		[ "$_try" -lt 3 ] && sleep 2
	done
	printf '%s' "$body"
}

latest_tag() {
	if [ -n "$TAG" ]; then
		printf '%s' "$TAG"
		return 0
	fi
	body=$(api_json "https://api.github.com/repos/$SENO_REPO/releases/latest")
	tag=$(printf '%s' "$body" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)
	if [ -n "$tag" ]; then
		printf '%s' "$tag"
		return 0
	fi
	# api.github.com 不通时（国内直连常被重置、加速源也不代理 api），
	# 退一步读 /releases/latest 的跳转地址，里面就带着 tag。
	for prefix in $SENO_MIRRORS; do
		tag=$(curl -sS -o /dev/null -D - -m 20 "$prefix/https://github.com/$SENO_REPO/releases/latest" 2>/dev/null |
			tr -d '\r' | sed -n 's#.*releases/tag/\([^[:space:]]*\).*#\1#p' | head -n 1)
		[ -n "$tag" ] && break
	done
	[ -n "$tag" ] || die "取不到最新版本号。
网络连不上 GitHub。可以先 -v vX.Y.Z 指定版本，或用 -b 指定本地二进制。"
	printf '%s' "$tag"
}

# 直连 GitHub，不通就依次换加速源。
download_release() {
	_tag=$1
	_asset=$2
	_dest=$3
	base="https://github.com/$SENO_REPO/releases/download/$_tag/$_asset"

	for prefix in $SENO_MIRRORS; do
		[ -n "$prefix" ] && log "下载 $_asset（经 $prefix）" || log "下载 $_asset（直连）"
		fetch "$prefix/$base" "$_dest" || true
		if is_binary "$_dest"; then
			return 0
		fi
		rm -f "$_dest"
	done
	die "下载 $_asset 失败，所有加速源都不可用。稍后重试，或用 -b 指定本地二进制。"
}

# geo 只按大小判成功（HTML 报错页很小）。
fetch_geo() {
	_dir=$1
	_url=$2
	_name=$3
	_out="$_dir/$_name"
	[ -s "$_out" ] && return 0
	tmp="$_out.part"
	for prefix in $SENO_MIRRORS; do
		[ -n "$prefix" ] && log "  下载 $_name（经 $prefix）" || log "  下载 $_name（直连）"
		fetch "$prefix/$_url" "$tmp" || true
		if [ -s "$tmp" ] && [ "$(wc -c <"$tmp" | tr -d ' ')" -gt 1048576 ]; then
			mv -f "$tmp" "$_out"
			return 0
		fi
		rm -f "$tmp"
	done
	log "  $_name 没下下来，程序首次启动会自己再试一次"
	return 1
}

# ---------- 服务 ----------

stop_service() {
	systemctl stop seno 2>/dev/null || true
	# 手工 nohup 起来的实例也要停：两个实例会抢同一个端口。
	pkill -9 -f "$ROOT/seno serve" 2>/dev/null || true
	sleep 1
}

# 强杀会留下指向已消失 TUN 的分流规则，不清掉会"代理没了整机断网"。
clear_rules() {
	for _p in 9000 9001 9002 9010; do
		ip rule del priority "$_p" 2>/dev/null || true
	done
	ip route flush table 2022 2>/dev/null || true
}

write_unit() {
	cat >"$UNIT" <<EOF
[Unit]
Description=Seno - 检测驱动选路的单进程代理（TUN + DNS + Web UI）
After=network-online.target
Wants=network-online.target
# 开机时 DHCP 可能还没写好默认路由（进程自己会等 30 秒），
# 万一仍失败，别让 systemd 在 5 次之后就彻底放弃。
StartLimitIntervalSec=0

[Service]
Type=simple
WorkingDirectory=$ROOT
ExecStart=$ROOT/seno serve -config config/config.yaml
Restart=always
RestartSec=5

# TUN 与 ip rule/route 需要 CAP_NET_ADMIN，绑 53 需要 CAP_NET_BIND_SERVICE。
# 其余能力全关：进程即使被攻破也拿不到更多权限。
CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_BIND_SERVICE CAP_NET_RAW
AmbientCapabilities=CAP_NET_ADMIN CAP_NET_BIND_SERVICE CAP_NET_RAW
NoNewPrivileges=true

# 小内存设备（1 GB 级）的双保险：
#   MemoryMax 把内核 OOM 限制在 cgroup 内，只杀 seno，不连累 sshd；
#   OOMScoreAdjust=300 让内核优先挑它，而不是先杀 SSH。
MemoryMax=600M
OOMScoreAdjust=300
# GOGC=60：小内存机器上 Go 默认 100 会让堆翻倍才回收。
Environment=GOGC=60
Environment=SENO_MEM_SOFT_MB=380
Environment=SENO_MEM_HARD_MB=480

LimitNOFILE=65535
StandardOutput=append:$ROOT/config/logs/seno.out
StandardError=append:$ROOT/config/logs/seno.out

[Install]
WantedBy=multi-user.target
EOF
	chmod 644 "$UNIT"
}

do_uninstall() {
	stop_service
	systemctl disable seno 2>/dev/null || true
	rm -f "$UNIT"
	systemctl daemon-reload 2>/dev/null || true
	clear_rules
	if [ "$PURGE" = 1 ]; then
		rm -rf "$ROOT"
		log "已删除 $ROOT（含配置与数据库）"
	else
		rm -f "$ROOT/seno" "$ROOT/seno.new" "$ROOT/seno.new.tmp"
		log "已卸载服务，保留 $ROOT/config（连数据一起删加 --purge）"
	fi
	exit 0
}

# ---------- 主流程 ----------

[ "$(uname -s)" = Linux ] || die "这个脚本只负责 Linux；Windows 直接用 release 里的 seno-windows-amd64.exe"

if [ "$MODE" = uninstall ]; then
	do_uninstall
fi

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

# 被 curl 直接喂给 sh 时 $0 是 "sh"（不是文件），只有确实在跑本脚本文件时才去找 ../dist。
SCRIPT_DIR=
case "$0" in
*install.sh) SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd) ;;
esac

FRESH=0
[ -f "$ROOT/seno" ] || FRESH=1

# 1) 二进制来源：-b 指定 > 仓库里构建好的 dist/ > release 下载
if [ -z "$BIN" ]; then
	_arch=$(arch)
	_asset="seno-linux-$_arch"
	_cand=
	[ -n "$SCRIPT_DIR" ] && _cand="$SCRIPT_DIR/../dist/$_asset"
	if [ -n "$_cand" ] && [ -f "$_cand" ]; then
		BIN=$_cand
		log "使用本地二进制 $BIN"
	else
		_ver=$(latest_tag)
		log "从 release 取 seno $_ver（linux/$_arch）"
		BIN="$TMP/$_asset"
		download_release "$_ver" "$_asset" "$BIN"
	fi
fi
[ -f "$BIN" ] || die "找不到 $BIN"

# 2) 停服务、换二进制。先写临时文件再 mv：
#    直接覆盖正在执行的 ELF 会报 Text file busy，mv 是原子的。
if [ "$FRESH" = 1 ]; then
	log "安装到 $ROOT"
	mkdir -p "$ROOT/config"
else
	log "升级 $ROOT/seno"
fi
stop_service
mkdir -p "$ROOT/config"
cp "$BIN" "$ROOT/seno.new.tmp"
chmod 755 "$ROOT/seno.new.tmp"
mv -f "$ROOT/seno.new.tmp" "$ROOT/seno"
log "已写入 $ROOT/seno"

# 3) geo 数据：程序首次启动会自己下，但那是在引导页里干等十几 MB。
if [ "$GEO" = 1 ]; then
	mkdir -p "$ROOT/config/data"
	log "检查 geo 数据"
	fetch_geo "$ROOT/config/data" "$SENO_GEOSITE_URL" geosite.dat || true
	fetch_geo "$ROOT/config/data" "$SENO_GEOIP_URL" geoip.dat || true
fi

# 4) 没有 systemd（容器、精简系统）就用 nohup 兜底，别让脚本假装装好了。
if [ ! -d /run/systemd/system ]; then
	clear_rules
	mkdir -p "$ROOT/config/logs"
	if [ "$START" = 1 ]; then
		(cd "$ROOT" && setsid nohup ./seno serve -config config/config.yaml >>config/logs/seno.out 2>&1 </dev/null &)
		sleep 8
		"$ROOT/seno" version 2>/dev/null || true
		pgrep -a seno || log "seno 未启动，查看 $ROOT/config/logs/seno.out"
	else
		log "未启动。手动启动：cd $ROOT && ./seno serve -config config/config.yaml"
	fi
	exit 0
fi

# 5) systemd
mkdir -p "$ROOT/config/logs"
write_unit
systemctl daemon-reload
systemctl enable seno >/dev/null 2>&1 || true

if [ "$START" = 1 ]; then
	systemctl restart seno
	sleep 4
	"$ROOT/seno" version 2>/dev/null || true
	systemctl --no-pager --lines=6 status seno || true
	log ""
	log "面板：http://<本机IP>:9090（还没有 config/config.yaml 时先起引导页）"
else
	log "已写入 systemd unit（未启动）：systemctl start seno"
fi