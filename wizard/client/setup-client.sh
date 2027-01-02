#!/usr/bin/env bash
# Quick EasyTier exit-node client setup for Linux.
# Downloads the server-provided client config from the temporary wizard URL,
# then separately downloads the EasyTier core binary from the GitHub release
# or configured mirror, and runs it in the foreground.
set -Eeuo pipefail

CONFIG_URL="${CONFIG_URL:-}"
ZIP_URL="${EASYTIER_ZIP_URL:-}"
GITHUB_MIRROR="${GITHUB_MIRROR:-}"
RELEASE_TAG="${EASYTIER_RELEASE_TAG:-latest}"

die() { printf '[dst-client] 错误: %s\n' "$*" >&2; exit 1; }
log() { printf '[dst-client] %s\n' "$*" >&2; }

while [[ $# -gt 0 ]]; do
    case "$1" in
        --config-url) CONFIG_URL="${2:-}"; shift 2 ;;
        --zip-url) ZIP_URL="${2:-}"; shift 2 ;;
        --mirror) GITHUB_MIRROR="${2:-}"; shift 2 ;;
        --tag) RELEASE_TAG="${2:-}"; shift 2 ;;
        -h|--help)
            cat <<'USAGE'
用法:
  bash setup-client.sh --config-url <URL> [--zip-url <URL>] [--mirror <URL>] [--tag <版本>]

环境变量:
  EASYTIER_ZIP_URL    直接指定 EasyTier 发布 zip 下载地址
  GITHUB_MIRROR       GitHub 镜像前缀，或包含 {url} 的模板
  EASYTIER_RELEASE_TAG  默认 latest
USAGE
            exit 0
            ;;
        *) die "未知参数: $1" ;;
    esac
done

[[ "$(uname -s)" == "Linux" ]] || die "此脚本仅支持 Linux；Windows 请使用 setup-client.ps1"
[[ -n "$CONFIG_URL" ]] || die "缺少 --config-url 参数"

case "$(uname -m)" in
    x86_64|amd64) ARCH="x86_64" ;;
    aarch64|arm64) ARCH="aarch64" ;;
    *) die "暂不支持的 Linux 架构: $(uname -m)" ;;
esac

WORKDIR="${TMPDIR:-/tmp}/dst-easytier-client-$(id -u)"
mkdir -p "$WORKDIR"
chmod 700 "$WORKDIR"
CONFIG="$WORKDIR/easytier-client.toml"
ZIP="$WORKDIR/easytier-client.zip"

cat >&2 <<'MSG'
========================================================================
EasyTier 出口客户端即将启动。
请保持本终端运行：
  - 不要断开互联网
  - 不要休眠、待机或关机
  - 不要关闭本终端或停止脚本
否则服务器下载会中断并进入恢复流程。
========================================================================
MSG

download_file() {
    local url="$1" dest="$2" no_proxy_mode="${3:-}"
    rm -f "$dest"
    if command -v curl >/dev/null 2>&1; then
        if [[ "$no_proxy_mode" == "noproxy" ]]; then
            curl -fsSL --noproxy '*' --connect-timeout 15 --max-time 120 "$url" -o "$dest"
        else
            curl -fsSL --connect-timeout 20 --max-time 900 "$url" -o "$dest"
        fi
    elif command -v wget >/dev/null 2>&1; then
        if [[ "$no_proxy_mode" == "noproxy" ]]; then
            wget -q --no-proxy -T 30 -O "$dest" "$url"
        else
            wget -q -T 60 -O "$dest" "$url"
        fi
    else
        die "客户端需要 curl 或 wget 用于下载"
    fi
}

mirror_url() {
    local raw="$1" mirror="${GITHUB_MIRROR%/}"
    if [[ -z "$mirror" ]]; then
        printf '%s' "$raw"
    elif [[ "$mirror" == *"{url}"* ]]; then
        printf '%s' "${mirror//\{url\}/$raw}"
    else
        printf '%s/%s' "$mirror" "$raw"
    fi
}

log "从临时服务下载客户端配置: $CONFIG_URL"
download_file "$CONFIG_URL" "$CONFIG" noproxy
[[ -s "$CONFIG" ]] || die "客户端配置下载失败"
grep -q '^\[network_identity\]' "$CONFIG" || die "客户端配置内容异常"
grep -q '^\[\[peer\]\]' "$CONFIG" || die "客户端配置缺少 peer"

EXTRACT="$WORKDIR/extract"
CORE="$WORKDIR/easytier-core"

extract_cached_zip() {
    rm -rf "$EXTRACT"
    mkdir -p "$EXTRACT"
    if command -v unzip >/dev/null 2>&1; then
        unzip -q -o "$ZIP" -d "$EXTRACT" || return 1
    elif command -v python3 >/dev/null 2>&1; then
        python3 -m zipfile -e "$ZIP" "$EXTRACT" || return 1
    else
        die "解压 EasyTier 需要 unzip 或 python3"
    fi
    local found
    found="$(find "$EXTRACT" -type f -name 'easytier-core' -print -quit)"
    [[ -n "$found" ]] || return 1
    install -m 0755 "$found" "$CORE" || return 1
}

if [[ -x "$CORE" ]]; then
    log "使用已缓存的 EasyTier 客户端: $CORE（跳过下载）"
elif [[ -s "$ZIP" ]] && log "尝试使用已缓存的压缩包: $ZIP" && extract_cached_zip; then
    log "已从缓存压缩包恢复 EasyTier 客户端: $CORE"
else
    if [[ -s "$ZIP" ]]; then
        log "缓存压缩包不可用，重新下载 EasyTier 客户端程序"
        rm -f "$ZIP" "$CORE"
    fi
    if [[ -z "$ZIP_URL" ]]; then
        if [[ "$RELEASE_TAG" == "latest" ]]; then
            API_URL="https://api.github.com/repos/QEStudio/EasyTier/releases/latest"
        else
            API_URL="https://api.github.com/repos/QEStudio/EasyTier/releases/tags/$RELEASE_TAG"
        fi
        API_URL="$(mirror_url "$API_URL")"
        log "查询 EasyTier 发布信息: $API_URL"
        API_JSON="$WORKDIR/release.json"
        download_file "$API_URL" "$API_JSON" noproxy || die "查询 EasyTier Release 失败；可通过 EASYTIER_ZIP_URL 指定下载地址"
        if command -v python3 >/dev/null 2>&1; then
            ZIP_URL="$(API_JSON="$API_JSON" ARCH="$ARCH" python3 - <<'PY'
import json, os, re, sys
try:
    data = json.load(open(os.environ['API_JSON'], encoding='utf-8'))
except Exception as e:
    sys.exit(0)
pat = re.compile(r'^easytier-linux-' + re.escape(os.environ['ARCH']) + r'(?:-.*)?\.zip$', re.I)
for asset in data.get('assets', []):
    if pat.match(asset.get('name', '')):
        print(asset.get('browser_download_url', ''))
        break
PY
)"
        else
            ZIP_URL="$(tr '{' '\n' < "$API_JSON" | grep -i "easytier-linux-${ARCH}" | sed -n 's/.*"browser_download_url"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
        fi
        [[ -n "$ZIP_URL" ]] || die "Release 中未找到 easytier-linux-${ARCH} 压缩包；可用 EASYTIER_ZIP_URL 指定"
        ZIP_URL="$(mirror_url "$ZIP_URL")"
    fi

    log "下载 EasyTier 客户端程序: $ZIP_URL"
    download_file "$ZIP_URL" "$ZIP"
    [[ -s "$ZIP" ]] || die "EasyTier 主程序下载失败"
    extract_cached_zip || die "EasyTier 压缩包解压失败或缺少 easytier-core"
fi

log "EasyTier 客户端已加载配置，开始连接服务器并作为出口节点运行"
log "按 Ctrl+C 可停止客户端（停止后服务器会尝试恢复）"
mkdir -p "$WORKDIR/state"
exec "$CORE" -c "$CONFIG" --state-dir "$WORKDIR/state" --file-log-level off
