#!/usr/bin/env bash
# OllamaDeck installer for Ubuntu 22.04+ / Debian 12+ (amd64 / arm64). Works on CPU-only machines,
# and inside Docker containers without systemd (e.g. Vast.ai instances) - "container mode".
# One-liner (downloads the latest GitHub Release of this machine's channel):
#   curl -fsSL https://raw.githubusercontent.com/OllamaDeckPanel/ollama-deck-panel/main/scripts/install.sh | sudo bash
# Channels: main (tags vX.Y.Z, the default) and commercial (tags vX.Y.Z-commercial, pre-releases).
# The channel is saved in /etc/ollamadeck/ollamadeck.env (OLLAMADECK_CHANNEL), so re-running the same
# one-liner later updates within the same channel. Switch with --channel main|commercial.
#   curl -fsSL .../install.sh | sudo bash -s -- --port 9090 --no-lan
# Or run inside an extracted release folder:
#   sudo ./install.sh [--port 9090] [--bind 0.0.0.0] [--lan-port 8081 | --no-lan]
#                     [--skip-ollama] [--skip-cloudflared] [--proxy http://host:port]
#                     [--no-quick-tunnel] [--container]
#   sudo ./install.sh --uninstall [--purge]
# SPDX-License-Identifier: AGPL-3.0-or-later
set -euo pipefail

PORT=9090
BIND=0.0.0.0
LAN_PORT=8081
TUNNEL_PORT=8080
SKIP_OLLAMA=0
SKIP_CF=0
PROXY=""
ODK_VERSION="latest"
CHANNEL=""     # main | commercial; empty = keep this machine's channel (main on a fresh install)
REPO="${OLLAMADECK_REPO:-OllamaDeckPanel/ollama-deck-panel}"
UNINSTALL=0
PURGE=0
QUICK=1
FORCE_CONTAINER=0
MANAGER=0
DB_MODE=auto   # auto: PostgreSQL on systemd hosts, SQLite in containers
DB_URL=""

BIN=/usr/local/bin/ollamadeck
DATA=/var/lib/ollamadeck
ETC=/etc/ollamadeck
UNIT=/etc/systemd/system/ollamadeck.service
SUDOERS=/etc/sudoers.d/ollamadeck
CF_BIN=/usr/local/bin/cloudflared
START=/usr/local/bin/ollamadeck-start
LOG=/var/log/ollamadeck.log

c_green() { printf '\033[32m%s\033[0m\n' "$*"; }
c_yellow() { printf '\033[33m%s\033[0m\n' "$*"; }
c_red() { printf '\033[31m%s\033[0m\n' "$*" >&2; }
step() { printf '\n\033[1;34m==> %s\033[0m\n' "$*"; }
die() { c_red "错误: $*"; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --port) PORT="$2"; shift 2 ;;
    --bind) BIND="$2"; shift 2 ;;
    --lan-port) LAN_PORT="$2"; shift 2 ;;
    --no-lan) LAN_PORT=""; shift ;;
    --tunnel-port) TUNNEL_PORT="$2"; shift 2 ;;
    --skip-ollama) SKIP_OLLAMA=1; shift ;;
    --skip-cloudflared) SKIP_CF=1; shift ;;
    --proxy) PROXY="$2"; shift 2 ;;
    --version) ODK_VERSION="$2"; shift 2 ;;
    --channel) CHANNEL="$2"; shift 2 ;;
    --uninstall) UNINSTALL=1; shift ;;
    --purge) PURGE=1; shift ;;
    --no-quick-tunnel) QUICK=0; shift ;;
    --container) FORCE_CONTAINER=1; shift ;;
    --manager) MANAGER=1; SKIP_OLLAMA=1; shift ;;
    --sqlite) DB_MODE=sqlite; shift ;;
    --postgres) DB_MODE=postgres; DB_URL="$2"; shift 2 ;;
    -h|--help) echo "用法: install.sh [--manager] [--sqlite | --postgres URL] [--port N] [--bind ADDR] [--lan-port N|--no-lan] [--skip-ollama] [--skip-cloudflared] [--proxy URL] [--channel main|commercial] [--version vX.Y.Z[-commercial]] [--no-quick-tunnel] [--container] [--uninstall [--purge]]"; exit 0 ;;
    *) die "未知参数: $1" ;;
  esac
done

[ "$(id -u)" -eq 0 ] || die "请用 root 运行：sudo $0 $*"

# ---------- release channel ----------
# A version string ending in -commercial belongs to the commercial channel, anything else to main.
channel_of() { case "$1" in *-commercial) echo commercial ;; *) echo main ;; esac; }
case "$CHANNEL" in ""|main|commercial) ;; *) die "--channel 只能是 main 或 commercial" ;; esac
SAVED_CHANNEL=""
if [ -f "$ETC/ollamadeck.env" ]; then
  SAVED_CHANNEL=$(sed -n 's/^OLLAMADECK_CHANNEL=//p' "$ETC/ollamadeck.env" | tail -1)
fi
if [ -z "$SAVED_CHANNEL" ] && [ -x "$BIN" ]; then
  # installed before channels existed: go by the installed version
  SAVED_CHANNEL=$(channel_of "$("$BIN" version 2>/dev/null || true)")
fi
if [ "$ODK_VERSION" != latest ]; then
  case "$ODK_VERSION" in v*) ;; *) ODK_VERSION="v$ODK_VERSION" ;; esac
  VCH=$(channel_of "$ODK_VERSION")
  [ -n "$CHANNEL" ] && [ "$CHANNEL" != "$VCH" ] && die "--version $ODK_VERSION 属于 $VCH 版本线，与 --channel $CHANNEL 不一致"
  CHANNEL=$VCH
fi
CHANNEL=${CHANNEL:-${SAVED_CHANNEL:-main}}
if [ -n "$SAVED_CHANNEL" ] && [ "$SAVED_CHANNEL" != "$CHANNEL" ]; then
  c_yellow "注意：这台机器原来是 $SAVED_CHANNEL 版本线，这次将切换到 $CHANNEL。"
fi

# systemd host, or a container without systemd (Docker / Vast.ai / RunPod ...)
MODE=systemd
if [ "$FORCE_CONTAINER" -eq 1 ] || [ ! -d /run/systemd/system ]; then MODE=container; fi
IS_VAST=0
if [ -n "${VAST_CONTAINERLABEL:-}${CONTAINER_ID:-}" ] || [ -f /root/onstart.sh ]; then IS_VAST=1; fi

stop_container_panel() {
  if [ -f "$DATA/ollamadeck.pid" ]; then
    kill "$(cat "$DATA/ollamadeck.pid")" 2>/dev/null || true
    for _ in $(seq 1 20); do kill -0 "$(cat "$DATA/ollamadeck.pid")" 2>/dev/null || break; sleep 0.3; done
    rm -f "$DATA/ollamadeck.pid"
  fi
  pkill -f "^$BIN serve" 2>/dev/null || true
}

if [ "$UNINSTALL" -eq 1 ]; then
  step "卸载 OllamaDeck"
  if [ "$MODE" = container ]; then
    stop_container_panel
    rm -f "$START"
    if [ -f /root/onstart.sh ]; then sed -i '/ollamadeck-start/d' /root/onstart.sh; fi
  else
    systemctl disable --now ollamadeck 2>/dev/null || true
  fi
  rm -f "$UNIT" "$SUDOERS" "$BIN" "$BIN.prev"
  rm -rf /var/lib/ollamadeck-update
  if [ "$MODE" = systemd ]; then systemctl daemon-reload; fi
  if [ "$PURGE" -eq 1 ]; then
    rm -rf "$DATA" "$ETC"
    userdel ollamadeck 2>/dev/null || true
    c_yellow "已删除数据目录 $DATA 和配置 $ETC"
  else
    c_yellow "保留了数据目录 $DATA（用户、密钥、日志）。彻底删除请加 --purge"
  fi
  c_green "OllamaDeck 已卸载。Ollama、模型和 cloudflared 未动。"
  echo "如需同时卸载 Ollama：sudo systemctl disable --now ollama && sudo rm -f /usr/local/bin/ollama /etc/systemd/system/ollama.service && sudo rm -rf /usr/local/lib/ollama /etc/systemd/system/ollama.service.d"
  echo "模型文件默认在 /usr/share/ollama/.ollama/models"
  exit 0
fi

HERE=""
if [ -n "${BASH_SOURCE[0]:-}" ] && [ -f "${BASH_SOURCE[0]}" ]; then
  HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
fi

step "检查系统"
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) die "不支持的架构: $(uname -m)（只支持 amd64 / arm64）" ;;
esac
. /etc/os-release 2>/dev/null || true
echo "系统: ${PRETTY_NAME:-unknown} · 架构: $ARCH"
if [ "$MODE" = container ]; then
  if [ "$IS_VAST" -eq 1 ]; then V="（看起来是 Vast.ai 实例）"; else V=""; fi
  c_yellow "没有检测到 systemd，使用容器模式$V：面板以 root 运行，并由面板直接启动和管理 Ollama。"
fi
case "${ID:-}" in
  ubuntu|debian) ;;
  *) c_yellow "提示：首批只在 Ubuntu 22.04+ / Debian 12+ 上测试过，其他发行版可能需要手动处理依赖。" ;;
esac
if grep -qE '^flags.* avx2( |$)' /proc/cpuinfo 2>/dev/null; then :; elif [ "$ARCH" = amd64 ]; then
  c_yellow "提示：CPU 不支持 AVX2，纯 CPU 推理会比较慢，建议使用 1.5B 及以下的小模型。"
fi
HAS_GPU=0
for d in /sys/bus/pci/devices/*; do
  [ -f "$d/class" ] || continue
  case "$(cat "$d/class")" in 0x03*) ;; *) continue ;; esac
  case "$(cat "$d/vendor" 2>/dev/null)" in 0x10de|0x1002) HAS_GPU=1 ;; esac
done
if [ "$HAS_GPU" -eq 1 ]; then
  echo "检测到 NVIDIA/AMD 显卡（能否用上 GPU 取决于驱动，安装后在面板里查看）"
else
  echo "未检测到独立显卡：Ollama 将以纯 CPU 模式运行（完全支持）"
fi

if [ -n "$PROXY" ]; then
  export http_proxy="$PROXY" https_proxy="$PROXY" HTTP_PROXY="$PROXY" HTTPS_PROXY="$PROXY"
fi

if [ -n "$HERE" ] && [ -f "$HERE/ollamadeck-linux-$ARCH" ]; then
  SRC_DIR="$HERE"
  echo "使用本地发布包: $SRC_DIR"
else
  command -v curl >/dev/null || { apt-get update -q && apt-get install -y -q curl ca-certificates; }
  if [ "$ODK_VERSION" = "latest" ]; then
    # newest release of this channel (the API lists newest first; drafts are not visible)
    if [ "$CHANNEL" = commercial ]; then PAT='^v[0-9]+\.[0-9]+\.[0-9]+-commercial$'; else PAT='^v[0-9]+\.[0-9]+\.[0-9]+$'; fi
    TAG=$(curl -fsSL --retry 3 -H "Accept: application/vnd.github+json" "https://api.github.com/repos/$REPO/releases?per_page=50" 2>/dev/null \
      | grep -oE '"tag_name": *"[^"]+"' | sed -E 's/.*"([^"]+)"$/\1/' | grep -E "$PAT" | head -1 || true)
    if [ -n "$TAG" ]; then
      ODK_VERSION=$TAG
    elif [ "$CHANNEL" = commercial ]; then
      die "没有找到商用版（*-commercial）的 Release。请用 --version vX.Y.Z-commercial 指定版本，或检查能否访问 api.github.com"
    fi
  fi
  if [ "$ODK_VERSION" = "latest" ]; then
    BASE="https://github.com/$REPO/releases/latest/download"
  else
    BASE="https://github.com/$REPO/releases/download/$ODK_VERSION"
  fi
  SRC_DIR="$(mktemp -d)"
  trap 'rm -rf "$SRC_DIR"' EXIT
  echo "从 GitHub Releases 下载（$REPO，$ODK_VERSION）"
  if ! curl -fL --retry 3 --progress-bar -o "$SRC_DIR/ollamadeck-linux-$ARCH" "$BASE/ollamadeck-linux-$ARCH"; then
    c_red "下载失败: $BASE/ollamadeck-linux-$ARCH"
    c_yellow "如果刚刚发布了新 Release，GitHub Actions 需要约 3–5 分钟编译上传安装包，请稍后重试。"
    c_yellow "也可以检查服务器能否访问 github.com，或加 --proxy http://代理地址:端口"
    exit 1
  fi
  curl -fsSL --retry 3 -o "$SRC_DIR/SHA256SUMS" "$BASE/SHA256SUMS" || c_yellow "未能下载 SHA256SUMS，跳过校验"
fi
BIN_SRC="$SRC_DIR/ollamadeck-linux-$ARCH"
if [ -f "$SRC_DIR/SHA256SUMS" ] && command -v sha256sum >/dev/null; then
  (cd "$SRC_DIR" && grep " ollamadeck-linux-$ARCH\$" SHA256SUMS | sha256sum -c --status) || die "二进制校验失败，文件可能损坏"
  echo "二进制 SHA-256 校验通过"
fi

step "安装依赖"
if command -v apt-get >/dev/null; then
  NEED=""
  PAIRS="curl:curl zstd:zstd lspci:pciutils"
  if [ "$MODE" = systemd ]; then PAIRS="$PAIRS sudo:sudo"; fi
  for pair in $PAIRS; do
    command -v "${pair%%:*}" >/dev/null || NEED="$NEED ${pair##*:}"
  done
  [ -f /etc/ssl/certs/ca-certificates.crt ] || NEED="$NEED ca-certificates"
  if [ -n "$NEED" ]; then
    DEBIAN_FRONTEND=noninteractive apt-get update -q
    DEBIAN_FRONTEND=noninteractive apt-get install -y -q $NEED
  else
    echo "依赖已齐全"
  fi
else
  for b in curl; do command -v $b >/dev/null || die "缺少 $b，请先手动安装"; done
fi

step "安装 OllamaDeck 程序"
WAS_RUNNING=0
mkdir -p "$DATA" "$ETC"
if [ "$MODE" = systemd ]; then
  systemctl is-active --quiet ollamadeck 2>/dev/null && WAS_RUNNING=1
else
  stop_container_panel
fi
install -m 0755 "$BIN_SRC" "$BIN.new" && mv -f "$BIN.new" "$BIN"
echo "$("$BIN" version) → $BIN"

if [ "$MODE" = systemd ]; then
  id ollamadeck >/dev/null 2>&1 || useradd --system --home-dir "$DATA" --shell /usr/sbin/nologin ollamadeck
  # allow reading Ollama journal logs and GGUF files owned by group ollama if present
  getent group systemd-journal >/dev/null && usermod -aG systemd-journal ollamadeck || true
  chown -R ollamadeck:ollamadeck "$DATA"
fi
chmod 750 "$DATA"

if [ ! -f "$ETC/ollamadeck.env" ]; then
  cat > "$ETC/ollamadeck.env" <<EOF
# OllamaDeck 配置。修改后执行: sudo systemctl restart ollamadeck
# 面板（Web 管理界面）
OLLAMADECK_PANEL_ADDR=$BIND:$PORT
# 公网网关入口，仅供本机 cloudflared 使用，请保持 127.0.0.1
OLLAMADECK_TUNNEL_ADDR=127.0.0.1:$TUNNEL_PORT
# 局域网网关入口（留空关闭）
OLLAMADECK_LAN_ADDR=${LAN_PORT:+0.0.0.0:$LAN_PORT}
OLLAMADECK_OLLAMA_URL=http://127.0.0.1:11434
OLLAMADECK_DATA=$DATA
OLLAMADECK_BIN=$BIN
OLLAMADECK_CLOUDFLARED=$CF_BIN
EOF
  echo "已写入 $ETC/ollamadeck.env"
else
  echo "保留已有配置 $ETC/ollamadeck.env"
fi
set_env() { # set_env KEY VALUE: add or replace a line in the env file
  if grep -q "^$1=" "$ETC/ollamadeck.env"; then sed -i "s|^$1=.*|$1=$2|" "$ETC/ollamadeck.env"; else echo "$1=$2" >> "$ETC/ollamadeck.env"; fi
}
if [ "$MODE" = container ]; then set_env OLLAMADECK_MANAGE_OLLAMA 1; else set_env OLLAMADECK_MANAGE_OLLAMA 0; fi
# remember the release channel so a later plain re-run updates within it
INSTALLED_CHANNEL=$(channel_of "$("$BIN" version 2>/dev/null || true)")
set_env OLLAMADECK_CHANNEL "$INSTALLED_CHANNEL"
# open a temporary trycloudflare.com URL for the panel on first start (can be turned off in the panel)
if [ "$QUICK" -eq 1 ]; then set_env OLLAMADECK_QUICK_TUNNEL 1; else set_env OLLAMADECK_QUICK_TUNNEL 0; fi
# manager-only install (separate VPS): no local Ollama, models run on remote devices
if [ "$MANAGER" -eq 1 ]; then set_env OLLAMADECK_LOCAL_OLLAMA 0; fi
chmod 644 "$ETC/ollamadeck.env"

# ---------- database: PostgreSQL by default on systemd hosts ----------
if [ "$DB_MODE" = auto ]; then
  if [ "$MODE" = systemd ]; then DB_MODE=postgres; else DB_MODE=sqlite; fi
fi
if [ "$DB_MODE" = postgres ] && ! grep -q "^OLLAMADECK_DATABASE_URL=postgres" "$ETC/ollamadeck.env"; then
  step "配置 PostgreSQL 数据库"
  if [ -z "$DB_URL" ]; then
    if ! command -v psql >/dev/null 2>&1 || ! command -v pg_lsclusters >/dev/null 2>&1; then
      command -v apt-get >/dev/null || die "自动安装 PostgreSQL 只支持 Debian/Ubuntu。请自备数据库并用 --postgres postgres://用户:密码@主机/库 指定，或用 --sqlite"
      DEBIAN_FRONTEND=noninteractive apt-get update -q
      DEBIAN_FRONTEND=noninteractive apt-get install -y -q postgresql
    fi
    systemctl enable --now postgresql >/dev/null 2>&1 || true
    for _ in $(seq 1 20); do su postgres -c "psql -tAc 'select 1'" >/dev/null 2>&1 && break; sleep 0.5; done
    su postgres -c "psql -tAc 'select 1'" >/dev/null 2>&1 || die "PostgreSQL 没有启动，查看 journalctl -u postgresql"
    PGPW=$(head -c 32 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 28)
    if su postgres -c "psql -tAc \"select 1 from pg_roles where rolname='ollamadeck'\"" | grep -q 1; then
      su postgres -c "psql -qc \"ALTER ROLE ollamadeck WITH LOGIN PASSWORD '$PGPW'\""
    else
      su postgres -c "psql -qc \"CREATE ROLE ollamadeck WITH LOGIN PASSWORD '$PGPW'\""
    fi
    su postgres -c "psql -tAc \"select 1 from pg_database where datname='ollamadeck'\"" | grep -q 1 || su postgres -c "createdb -O ollamadeck ollamadeck"
    DB_URL="postgres://ollamadeck:$PGPW@127.0.0.1:5432/ollamadeck?sslmode=disable"
    echo "已创建数据库 ollamadeck（只监听本机）"
  fi
  # existing SQLite data (upgrade from v0.3 or earlier): copy it over once
  if [ -f "$DATA/data.db" ]; then
    echo "发现旧的 SQLite 数据，迁移到 PostgreSQL"
    if [ "$MODE" = systemd ]; then systemctl stop ollamadeck 2>/dev/null || true; fi
    if OLLAMADECK_DATA="$DATA" "$BIN" migrate-to-postgres "$DB_URL"; then
      mv "$DATA/data.db" "$DATA/data.db.migrated-$(date +%Y%m%d%H%M%S)"
      rm -f "$DATA/data.db-wal" "$DATA/data.db-shm"
      [ "$MODE" = systemd ] && chown -R ollamadeck:ollamadeck "$DATA"
    else
      c_yellow "迁移没有完成（目标库已有数据时会停止以免覆盖）。继续使用 SQLite，可以之后手动运行: sudo ollamadeck migrate-to-postgres URL"
      DB_URL=""
    fi
  fi
  if [ -n "$DB_URL" ]; then
    set_env OLLAMADECK_DATABASE_URL "$DB_URL"
    chmod 640 "$ETC/ollamadeck.env"
    [ "$MODE" = systemd ] && chgrp ollamadeck "$ETC/ollamadeck.env"
    echo "数据库: PostgreSQL（连接串保存在 $ETC/ollamadeck.env）"
  fi
fi

if [ "$MODE" = systemd ]; then
  cat > "$SUDOERS" <<EOF
# OllamaDeck: the panel may run only its own fixed-action helper as root
ollamadeck ALL=(root) NOPASSWD: $BIN helper *
EOF
  chmod 440 "$SUDOERS"
  visudo -cf "$SUDOERS" >/dev/null || { rm -f "$SUDOERS"; die "sudoers 校验失败"; }
fi

if [ "$SKIP_OLLAMA" -eq 0 ]; then
  step "安装 Ollama"
  if command -v ollama >/dev/null 2>&1; then
    echo "已安装: Ollama $(ollama --version 2>&1 | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | tail -1)"
    if [ "$MODE" = systemd ] && [ ! -f /etc/systemd/system/ollama.service.d/ollamadeck.conf ]; then
      echo "写入 systemd 覆盖配置，让 Ollama 只监听 127.0.0.1"
      echo '{}' | "$BIN" helper ollama-env
    fi
  else
    ARGS=(install-ollama)
    [ -n "$PROXY" ] && ARGS+=(--proxy "$PROXY")
    "$BIN" helper "${ARGS[@]}" || c_yellow "Ollama 安装失败，可稍后在面板「Ollama 服务」页重试。"
  fi
else
  echo "跳过 Ollama 安装（--skip-ollama）"
fi

if [ "$SKIP_CF" -eq 0 ]; then
  step "安装 cloudflared"
  if [ -x "$CF_BIN" ] || command -v cloudflared >/dev/null 2>&1; then
    echo "已安装: $( ("$CF_BIN" --version 2>/dev/null || cloudflared --version) | head -1)"
  else
    URL="https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-linux-$ARCH"
    if curl -fL --retry 3 --progress-bar -o "$CF_BIN.tmp" "$URL"; then
      chmod 755 "$CF_BIN.tmp" && mv "$CF_BIN.tmp" "$CF_BIN"
      echo "已安装: $("$CF_BIN" --version | head -1)"
    else
      rm -f "$CF_BIN.tmp"
      c_yellow "cloudflared 下载失败（不影响局域网使用）。需要外网访问时可手动下载到 $CF_BIN 后重启面板。"
    fi
  fi
fi

CODE=""
QUICK_URL=""
wait_quick_url() {
  [ "$QUICK" -eq 1 ] || return 0
  [ -x "$CF_BIN" ] || command -v cloudflared >/dev/null 2>&1 || return 0
  echo "正在申请 Cloudflare 临时地址（最多等 40 秒）…"
  for _ in $(seq 1 80); do
    if [ -s "$DATA/quick-tunnel-panel" ]; then QUICK_URL=$(head -1 "$DATA/quick-tunnel-panel"); return 0; fi
    sleep 0.5
  done
  c_yellow "暂时没拿到临时地址（可能是网络或 Cloudflare 限流），稍后可在面板「外网访问」页查看或重新开启。"
}

if [ "$MODE" = container ]; then
step "启动 OllamaDeck（容器模式）"
cat > "$START" <<EOF
#!/usr/bin/env bash
# Start OllamaDeck in a container without systemd. Safe to run more than once.
if [ -f $DATA/ollamadeck.pid ] && kill -0 "\$(cat $DATA/ollamadeck.pid)" 2>/dev/null; then exit 0; fi
set -a; . $ETC/ollamadeck.env; set +a
nohup setsid $BIN serve >> $LOG 2>&1 < /dev/null &
echo \$! > $DATA/ollamadeck.pid
EOF
chmod 755 "$START"
# restart automatically when the container restarts (Vast.ai runs /root/onstart.sh on every start)
if [ -f /root/onstart.sh ]; then
  grep -q ollamadeck-start /root/onstart.sh || echo "$START" >> /root/onstart.sh
  echo "已加入 /root/onstart.sh，实例重启后自动启动"
fi
"$START"
for _ in $(seq 1 40); do
  curl -fs -o /dev/null "http://127.0.0.1:$PORT/" && break
  sleep 0.5
done
curl -fs -o /dev/null "http://127.0.0.1:$PORT/" || { tail -n 30 "$LOG"; die "OllamaDeck 启动失败，见上方日志（完整日志 $LOG）"; }
else
step "配置 systemd 服务"
cat > "$UNIT" <<EOF
[Unit]
Description=OllamaDeck - Ollama management panel and API gateway
After=network-online.target ollama.service
Wants=network-online.target

[Service]
User=ollamadeck
Group=ollamadeck
# lets the panel serve bound domains on :80/:443 without running as root
AmbientCapabilities=CAP_NET_BIND_SERVICE
EnvironmentFile=$ETC/ollamadeck.env
ExecStart=$BIN serve
Restart=on-failure
RestartSec=3
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable ollamadeck >/dev/null 2>&1
if [ "$WAS_RUNNING" -eq 1 ]; then systemctl restart ollamadeck; else systemctl start ollamadeck; fi

for _ in $(seq 1 20); do
  systemctl is-active --quiet ollamadeck && break
  sleep 0.5
done
systemctl is-active --quiet ollamadeck || { journalctl -u ollamadeck -n 30 --no-pager; die "OllamaDeck 启动失败，见上方日志"; }
sleep 1
fi
wait_quick_url

IPS=$(hostname -I 2>/dev/null | tr ' ' '\n' | grep -E '^[0-9]+\.' | head -3 || true)
[ -n "$IPS" ] || IPS="服务器IP"
[ -f "$DATA/setup-code" ] && CODE=$(tr -d '\n' < "$DATA/setup-code")

echo
c_green "======================================================"
c_green " OllamaDeck 安装完成"
c_green "======================================================"
echo " 版本: $("$BIN" version)（$INSTALLED_CHANNEL 版本线）。以后更新重新运行同一条安装命令即可，会留在这个版本线。"
if [ -n "$QUICK_URL" ]; then
  c_green " 临时面板地址（Cloudflare，无需开放端口）:"
  echo "   $QUICK_URL${CODE:+/?code=$CODE}"
  echo "   这个地址重启后会变。长期使用请在面板「外网访问」里绑定自己的域名（可同时绑定面板域名），然后关闭临时地址。"
  echo
fi
if [ "$MODE" = container ]; then
  EXT=""
  [ -n "${PUBLIC_IPADDR:-}" ] && EXT=$(printenv "VAST_TCP_PORT_$PORT" 2>/dev/null || true)
  if [ -n "$EXT" ]; then
    echo " Vast 端口映射:  http://$PUBLIC_IPADDR:$EXT${CODE:+/?code=$CODE}"
  else
    echo " 容器内地址:  http://127.0.0.1:$PORT （容器端口一般不能直接从外部访问，请用上面的临时地址）"
  fi
elif [ "$BIND" = "127.0.0.1" ]; then
  echo " 面板只监听本机。在你的电脑上执行："
  echo "   ssh -L $PORT:127.0.0.1:$PORT 用户@服务器"
  echo " 然后打开 http://127.0.0.1:$PORT${CODE:+/?code=$CODE}"
else
  for ip in $IPS; do
    echo " 面板地址:  http://$ip:$PORT${CODE:+/?code=$CODE}"
  done
fi
if [ -n "$CODE" ]; then
  echo " 初始化码:  $CODE   （首次打开面板时创建管理员用）"
else
  echo " 已完成过初始化，直接用管理员账号登录。"
fi
[ -n "$LAN_PORT" ] && echo " 局域网 API: http://<服务器IP>:$LAN_PORT/v1  （需要 API 密钥）"
echo
if command -v ufw >/dev/null 2>&1 && grep -q "Status: active" <<<"$(ufw status 2>/dev/null)"; then
  c_yellow " 检测到 ufw 防火墙已启用。如需从局域网访问："
  echo "   sudo ufw allow from 192.168.0.0/16 to any port $PORT proto tcp"
  [ -n "$LAN_PORT" ] && echo "   sudo ufw allow from 192.168.0.0/16 to any port $LAN_PORT proto tcp"
fi
c_yellow " 安全建议：面板端口 $PORT 不要直接暴露到公网；对外提供 API 请用面板里的 Cloudflare Tunnel。"
if [ "$MODE" = container ]; then
  echo " 容器模式：日志 tail -f $LOG ；重启面板 pkill -f '$BIN serve'; sleep 1; $START"
  [ -f /root/onstart.sh ] || c_yellow " 想让实例重启后自动启动：在 Vast 模板的 On-start Script 里加一行 $START"
fi
