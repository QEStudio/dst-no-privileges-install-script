#!/usr/bin/env bash
# DST no-privileges install script for Debian >= 12 containers where only
# /home/container is writable.
#
# It deliberately does NOT:
#   - run apt / dpkg --add-architecture / yum or install system packages
#   - configure swap / sysctl / firewall / ports / cron / systemd
#   - write anywhere outside /home/container
#
# It DOES:
#   - optionally launch the Go + Vue graphical wizard when DST_USE_WIZARD=1
#   - validate the container environment
#   - support HTTP(S)/SOCKS proxies via environment variables or an optional
#     /home/container/dst-install.conf
#   - support GitHub, Debian and SteamCMD download mirrors
#   - download self-contained screen/wget/jq/curl into /home/container/bin
#   - initialize a usable SteamCMD using libraries extracted under
#     /home/container/steamcmd
#   - install/validate the DST dedicated server (app 343050) and the runtime
#     libraries it needs into /home/container/dst
#   - optionally install the QEStudio DMP panel (with built-in EasyTier hub)
#     into /home/container/dmp and generate /home/container/startup.sh;
#     stages (base/game/panel) are selectable via an interactive prompt
#     or the DST_INSTALL_STAGES environment variable / config key

set -Eeuo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# Optional graphical installation wizard entry point.  The wizard invokes this
# script with DST_WIZARD_CHILD=1 to perform the actual installation.
if [[ "${DST_USE_WIZARD:-0}" == "1" && "${DST_WIZARD_CHILD:-0}" != "1" ]]; then
    if [[ -x "$SCRIPT_DIR/wizard/run.sh" ]]; then
        exec "$SCRIPT_DIR/wizard/run.sh"
    elif [[ -x "$SCRIPT_DIR/wizard/dst-install-wizard-linux-amd64" ]]; then
        exec "$SCRIPT_DIR/wizard/dst-install-wizard-linux-amd64"
    else
        printf '[dst-wizard] 错误: 未找到 wizard/run.sh 或预编译向导程序\n' >&2
        exit 1
    fi
fi

WORK_DIR="/home/container"
BIN_DIR="$WORK_DIR/bin"
STEAM_DIR="$WORK_DIR/steamcmd"
DST_DIR="$WORK_DIR/dst"
SYSROOT="$STEAM_DIR/i386-rootfs"
CA_BUNDLE="$WORK_DIR/ca-certificates.crt"
TMP_ROOT=""

DEFAULT_SCREEN_URL="https://raw.githubusercontent.com/zoobab/screen-static-coreos/a7c737611d86a24fafd0c308f28104c7dc0aae31/bin/screen"
SCREEN_SHA="1bbafe8c12befb2a7172c792b44f74abc1a87ae930faa6f7de7278e4e11fb75d"
DEFAULT_WGET_URL="https://github.com/supriyo-biswas/static-builds/releases/download/wget-1.25.0/wget-1.25.0-linux-x86_64.tar.gz"
WGET_SHA="a3ff31f9282acb505e98a5c0064670f0a4d59e86e1e95534d8c7bf5dd1500cc4"
DEFAULT_JQ_URL="https://github.com/jqlang/jq/releases/download/jq-1.8.2/jq-linux-amd64"
JQ_SHA="b1c22172dd303f3be49e935aa56aa48a8b7a46e0bc838b4997d3bb451495870f"
DEFAULT_CURL_URL="https://github.com/moparisthebest/static-curl/releases/download/v8.21.0/curl-amd64"
CURL_SHA="e45ae1805ceb3f816e9768fbbaba05d98a2dc9c5577f66395f37660941d88e19"

# DMP panel (QEStudio custom build) + forked EasyTier hub binaries.
# Pinned releases with SHA256 verification; override with PANEL_URL /
# PANEL_SHA256 / EASYTIER_CORE_URL / EASYTIER_CLI_URL (+ *_SHA256) env vars.
DEFAULT_PANEL_URL="https://github.com/QEStudio/dst-management-platform-api/releases/download/panel-dmp21/dmp-linux-amd64"
PANEL_SHA="2866c558b5e2fe6c59098742dcce09a30625b918cb9668780251f93962fee29f"
DEFAULT_ET_CORE_URL="https://github.com/QEStudio/EasyTier/releases/download/v2.7.2-dmp.2/easytier-core-linux-x86_64"
ET_CORE_SHA="bf71a6ce33c1ab1842ca9042a4cf034d63f36c31f485cddaae699f05b8f29b49"
DEFAULT_ET_CLI_URL="https://github.com/QEStudio/EasyTier/releases/download/v2.7.2-dmp.2/easytier-cli-linux-x86_64"
ET_CLI_SHA="92ff4f2b7450f81fb37dbe44de75474f9c26435ef8165bf0905ec663f7a2c159"
PANEL_DIR="$WORK_DIR/dmp"

DEFAULT_STEAMCMD_URLS=(
    "https://steamcdn-a.akamaihd.net/client/installer/steamcmd_linux.tar.gz"
    "https://media.steampowered.com/client/installer/steamcmd_linux.tar.gz"
)

log() { printf '[dst-install] %s\n' "$*" >&2; }
die() {
    log "错误: $*"
    printf '==>dmp@@ 安装失败 @@dmp<==\n' >&2
    exit 1
}

on_err() {
    local rc=$?
    # The ERR trap still fires when errexit is disabled (for example around
    # SteamCMD commands that intentionally return non-zero).  Only treat an
    # error as fatal when errexit is active.
    if [[ $- != *e* ]]; then
        return 0
    fi
    log "命令失败（第 ${1:-?} 行，退出码 $rc）"
    printf '==>dmp@@ 安装失败 @@dmp<==\n' >&2
    exit "$rc"
}
trap 'on_err $LINENO' ERR

cleanup() {
    if [[ -n "${TMP_ROOT:-}" && -d "$TMP_ROOT" ]]; then
        rm -rf -- "$TMP_ROOT"
    fi
}
trap cleanup EXIT

# ---------------------------------------------------------------------------
# Optional configuration file and network settings
# ---------------------------------------------------------------------------
# Config file format: KEY=VALUE, one per line.  Only whitelisted keys are read
# and values are never executed as shell code.  Environment variables take
# precedence over the config file.
load_config() {
    local config="${DST_INSTALL_CONFIG:-$WORK_DIR/dst-install.conf}"
    [[ -f "$config" ]] || return 0
    log "加载配置文件: $config"
    local line key value
    while IFS= read -r line || [[ -n "$line" ]]; do
        line="${line%$'\r'}"
        line="${line#"${line%%[![:space:]]*}"}"
        line="${line%"${line##*[![:space:]]}"}"
        [[ -z "$line" || "$line" == \#* ]] && continue
        [[ "$line" == *=* ]] || { log "忽略无效配置行: $line"; continue; }
        key="${line%%=*}"
        value="${line#*=}"
        key="${key%"${key##*[![:space:]]}"}"
        key="${key#"${key%%[![:space:]]*}"}"
        value="${value#"${value%%[![:space:]]*}"}"
        value="${value%"${value##*[![:space:]]}"}"
        case "$key" in
            DST_PROXY|HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|NO_PROXY|\
            http_proxy|https_proxy|all_proxy|no_proxy|\
            GITHUB_MIRROR|DEBIAN_MIRROR|STEAMCMD_MIRROR|STEAMCMD_URL|\
            SCREEN_URL|WGET_URL|JQ_URL|CURL_URL|\
            DST_INSTALL_STAGES|PANEL_URL|PANEL_SHA256|\
            EASYTIER_CORE_URL|EASYTIER_CLI_URL|EASYTIER_CORE_SHA256|EASYTIER_CLI_SHA256)
                ;;
            *)
                log "忽略未知配置项: $key"
                continue
                ;;
        esac
        if [[ ${#value} -ge 2 ]]; then
            if [[ "$value" == \"*\" || "$value" == \'*\' ]]; then
                value="${value:1:${#value}-2}"
            fi
        fi
        if [[ ! -v "$key" ]]; then
            printf -v "$key" '%s' "$value"
            export "$key"
        fi
    done < "$config"
}

sync_proxy_pair() {
    local upper="$1" lower="$2"
    local u="${!upper:-}" l="${!lower:-}"
    if [[ -n "$u" && -z "$l" ]]; then
        printf -v "$lower" '%s' "$u"
        export "$lower"
    elif [[ -n "$l" && -z "$u" ]]; then
        printf -v "$upper" '%s' "$l"
        export "$upper"
    fi
}

normalize_proxy_env() {
    local proxy="${DST_PROXY:-}"
    local var
    if [[ -n "$proxy" ]]; then
        for var in HTTP_PROXY HTTPS_PROXY ALL_PROXY; do
            if [[ -z "${!var:-}" ]]; then
                printf -v "$var" '%s' "$proxy"
                export "$var"
            fi
        done
    fi
    local allproxy="${ALL_PROXY:-${all_proxy:-}}"
    if [[ -n "$allproxy" ]]; then
        if [[ -z "${HTTP_PROXY:-${http_proxy:-}}" ]]; then
            HTTP_PROXY="$allproxy"; http_proxy="$allproxy"
            export HTTP_PROXY http_proxy
        fi
        if [[ -z "${HTTPS_PROXY:-${https_proxy:-}}" ]]; then
            HTTPS_PROXY="$allproxy"; https_proxy="$allproxy"
            export HTTPS_PROXY https_proxy
        fi
    fi
    sync_proxy_pair HTTP_PROXY http_proxy
    sync_proxy_pair HTTPS_PROXY https_proxy
    sync_proxy_pair ALL_PROXY all_proxy
    sync_proxy_pair NO_PROXY no_proxy
}

trim_trailing_slashes() {
    local url="$1"
    while [[ "$url" == */ ]]; do
        url="${url%/}"
    done
    printf '%s' "$url"
}

resolve_github_url() {
    local url="$1"
    local mirror="${GITHUB_MIRROR:-}"
    if [[ -z "$mirror" ]]; then
        printf '%s\n' "$url"
    elif [[ "$mirror" == *"{url}"* ]]; then
        printf '%s\n' "${mirror//\{url\}/$url}"
    else
        printf '%s/%s\n' "$(trim_trailing_slashes "$mirror")" "$url"
    fi
}

setup_mirrors() {
    DEBIAN_MIRROR="${DEBIAN_MIRROR:-https://deb.debian.org/debian}"
    DEBIAN_MIRROR="$(trim_trailing_slashes "$DEBIAN_MIRROR")"

    if [[ -z "${SCREEN_URL:-}" ]]; then
        SCREEN_URL="$(resolve_github_url "$DEFAULT_SCREEN_URL")"
    fi
    if [[ -z "${WGET_URL:-}" ]]; then
        WGET_URL="$(resolve_github_url "$DEFAULT_WGET_URL")"
    fi
    if [[ -z "${JQ_URL:-}" ]]; then
        JQ_URL="$(resolve_github_url "$DEFAULT_JQ_URL")"
    fi
    if [[ -z "${CURL_URL:-}" ]]; then
        CURL_URL="$(resolve_github_url "$DEFAULT_CURL_URL")"
    fi

    STEAMCMD_URLS=()
    if [[ -n "${STEAMCMD_URL:-}" ]]; then
        STEAMCMD_URLS+=("$STEAMCMD_URL")
    fi
    if [[ -n "${STEAMCMD_MIRROR:-}" ]]; then
        STEAMCMD_URLS+=("$(trim_trailing_slashes "$STEAMCMD_MIRROR")/client/installer/steamcmd_linux.tar.gz")
    fi
    STEAMCMD_URLS+=("${DEFAULT_STEAMCMD_URLS[@]}")

    if [[ -n "${GITHUB_MIRROR:-}" ]]; then
        log "GitHub 镜像: $GITHUB_MIRROR"
    fi
    log "Debian 镜像: $DEBIAN_MIRROR"
    if [[ -n "${STEAMCMD_URL:-}" || -n "${STEAMCMD_MIRROR:-}" ]]; then
        log "SteamCMD 下载源: ${STEAMCMD_URLS[0]}"
    fi
    local proxy_var proxy_enabled=""
    for proxy_var in HTTP_PROXY http_proxy HTTPS_PROXY https_proxy ALL_PROXY all_proxy; do
        if [[ -n "${!proxy_var:-}" ]]; then
            proxy_enabled=1
            break
        fi
    done
    if [[ -n "$proxy_enabled" ]]; then
        log "代理已启用（HTTP_PROXY/HTTPS_PROXY/ALL_PROXY）"
    fi
}

# ---------------------------------------------------------------------------
# Environment validation
# ---------------------------------------------------------------------------
check_environment() {
    [[ "${EUID:-$(id -u)}" -eq 0 ]] || die "必须使用 root 执行此脚本"

    if [[ ! -r /etc/os-release ]]; then
        die "无法读取 /etc/os-release，仅支持 Debian 12+"
    fi
    # shellcheck disable=SC1091
    . /etc/os-release

    if [[ "${ID:-}" != "debian" ]]; then
        die "仅支持 Debian 12+，当前系统: ${PRETTY_NAME:-${ID:-unknown}}"
    fi

    local major="${VERSION_ID:-0}"
    major="${major%%.*}"
    if [[ ! "$major" =~ ^[0-9]+$ ]] || (( major < 12 )); then
        die "需要 Debian 12 或更高版本，当前版本: ${VERSION_ID:-unknown}"
    fi

    if [[ "$(uname -m)" != "x86_64" ]]; then
        die "仅支持 x86_64 架构，当前: $(uname -m)"
    fi

    if [[ ! -d "$WORK_DIR" ]]; then
        die "缺少目录 /home/container"
    fi
    if [[ ! -w "$WORK_DIR" ]]; then
        die "/home/container 不可写"
    fi

    if ! id container >/dev/null 2>&1; then
        die "缺少必需用户: container"
    fi

    if [[ ! -x "$SCRIPT_DIR/bootstrap/fetch-linux-amd64" ]]; then
        die "缺少可执行文件 bootstrap/fetch-linux-amd64"
    fi

    for cmd in tar gzip sha256sum sha1sum dpkg-deb perl; do
        command -v "$cmd" >/dev/null 2>&1 || die "缺少基础命令: $cmd"
    done
}

# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------
fetch_url() {
    local url="$1" dest="$2"
    mkdir -p "$(dirname "$dest")"
    local attempt
    for attempt in 1 2 3; do
        rm -f -- "$dest"
        if "$SCRIPT_DIR/bootstrap/fetch-linux-amd64" "$url" "$dest"; then
            return 0
        fi
        log "下载失败（第 $attempt 次）: $url"
        if (( attempt < 3 )); then
            sleep 2
        fi
    done
    die "下载失败: $url"
}

sha256_of() {
    sha256sum "$1" | awk '{print $1}'
}

download_checked() {
    local url="$1" dest="$2" expected="$3"
    fetch_url "$url" "$dest"
    local got
    got="$(sha256_of "$dest")"
    if [[ "$got" != "$expected" ]]; then
        rm -f -- "$dest"
        die "SHA256 校验失败: $url（期望 $expected，实际 $got）"
    fi
}

# Return newest Debian pool .deb filename matching regex.
latest_deb_name() {
    local pool_dir="$1" regex="$2"
    local index="$TMP_ROOT/index-${pool_dir//\//_}.html"
    if [[ ! -s "$index" ]]; then
        fetch_url "$DEBIAN_MIRROR/pool/main/$pool_dir/" "$index"
    fi
    local name
    name="$(perl -pe 's/&#43;/+/g; s/&#x2[bB];/+/g; s/&amp;/\&/g; s/%2[bB]/+/g; s/%7[eE]/~/g' "$index" \
        | grep -oE "$regex" | sort -uV | tail -n1 || true)"
    if [[ -z "$name" ]]; then
        printf '在 Debian 仓库中找不到匹配的软件包: pool/%s %s\n' "$pool_dir" "$regex" >&2
        return 1
    fi
    printf '%s\n' "$name"
}

# Download a matching Debian .deb into $TMP_ROOT/debs and print its path.
download_deb() {
    local pool_dir="$1" regex="$2"
    local name
    if ! name="$(latest_deb_name "$pool_dir" "$regex")"; then
        die "在 Debian 仓库中找不到匹配的软件包: pool/$pool_dir $regex"
    fi
    [[ -n "$name" ]] || die "在 Debian 仓库中找不到匹配的软件包: pool/$pool_dir $regex"
    local dest="$TMP_ROOT/debs/$name"
    if [[ ! -s "$dest" ]]; then
        fetch_url "$DEBIAN_MIRROR/pool/main/$pool_dir/$name" "$dest"
    fi
    printf '%s\n' "$dest"
}

# Extract a Debian package into a rootfs directory.
extract_deb_to() {
    local rootfs="$1" pool_dir="$2" regex="$3"
    local deb
    if ! deb="$(download_deb "$pool_dir" "$regex")"; then
        die "下载 Debian 软件包失败: pool/$pool_dir $regex"
    fi
    [[ -n "$deb" && -f "$deb" ]] || die "Debian 软件包文件不存在: pool/$pool_dir $regex"
    mkdir -p "$rootfs"
    dpkg-deb -x "$deb" "$rootfs"
}

install_wrapper() {
    local name="$1" target="$2" content="$3"
    rm -f -- "$BIN_DIR/$name" "$WORK_DIR/$name"
    printf '%s\n' "$content" > "$BIN_DIR/$name"
    chmod 0755 "$BIN_DIR/$name"
    printf '%s\n' "$content" > "$WORK_DIR/$name"
    chmod 0755 "$WORK_DIR/$name"
}

# Replace symlinks with real files and break hardlinks under a directory.
# Some panel storage backends do not reliably preserve links.
materialize_links() {
    local root="$1"
    [[ -d "$root" ]] || return 0
    local link target tmp
    while IFS= read -r -d '' link; do
        target="$(readlink -f -- "$link" 2>/dev/null || true)"
        if [[ -n "$target" && -f "$target" ]]; then
            rm -f -- "$link"
            cp -L --preserve=mode,timestamps -- "$target" "$link"
        elif [[ -n "$target" && -d "$target" ]]; then
            rm -f -- "$link"
            cp -aL --preserve=mode,timestamps -- "$target" "$link"
        else
            rm -f -- "$link"
            log "已移除失效符号链接: $link"
        fi
    done < <(find "$root" -type l -print0 2>/dev/null)

    while IFS= read -r -d '' link; do
        tmp="${link}.dmp-unlink.$$"
        if cp --preserve=mode,timestamps -- "$link" "$tmp" && mv -f -- "$tmp" "$link"; then
            :
        else
            rm -f -- "$tmp"
        fi
    done < <(find "$root" -type f -links +1 -print0 2>/dev/null)
}

# ---------------------------------------------------------------------------
# 1. Self-contained tools
# ---------------------------------------------------------------------------
install_tools() {
    log "安装静态工具到 $BIN_DIR ..."
    mkdir -p "$BIN_DIR"

    # screen (static build, old-glibc compatible)
    if [[ ! -x "$BIN_DIR/.screen.bin" ]]; then
        download_checked "$SCREEN_URL" "$TMP_ROOT/screen" "$SCREEN_SHA"
        install -m 0755 "$TMP_ROOT/screen" "$BIN_DIR/.screen.bin"
        "$BIN_DIR/.screen.bin" -v >/dev/null 2>&1 || die "screen 无法运行"
    fi
    install_wrapper screen "$BIN_DIR/.screen.bin" '#!/usr/bin/env bash
ROOT="/home/container"
export SCREENDIR="${SCREENDIR:-$ROOT/.screen}"
mkdir -p "$SCREENDIR" 2>/dev/null || true
chmod 700 "$SCREENDIR" 2>/dev/null || true
exec "$ROOT/bin/.screen.bin" "$@"'

    # wget (static musl build)
    if [[ ! -x "$BIN_DIR/.wget.bin" ]]; then
        download_checked "$WGET_URL" "$TMP_ROOT/wget.tar.gz" "$WGET_SHA"
        mkdir -p "$TMP_ROOT/wget"
        tar -xzf "$TMP_ROOT/wget.tar.gz" -C "$TMP_ROOT/wget"
        [[ -f "$TMP_ROOT/wget/bin/wget" ]] || die "wget 压缩包结构异常"
        install -m 0755 "$TMP_ROOT/wget/bin/wget" "$BIN_DIR/.wget.bin"
        "$BIN_DIR/.wget.bin" --version >/dev/null 2>&1 || die "wget 无法运行"
    fi
    install_wrapper wget "$BIN_DIR/.wget.bin" '#!/usr/bin/env bash
ROOT="/home/container"
# Load proxy settings from the optional config file without executing it.
CONFIG_FILE="${DST_INSTALL_CONFIG:-$ROOT/dst-install.conf}"
if [ -f "$CONFIG_FILE" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
        line="${line#"${line%%[![:space:]]*}"}"
        line="${line%"${line##*[![:space:]]}"}"
        [ -z "$line" ] && continue
        case "$line" in \#*) continue;; esac
        case "$line" in *=*) ;; *) continue;; esac
        key="${line%%=*}"
        value="${line#*=}"
        key="${key%"${key##*[![:space:]]}"}"
        key="${key#"${key%%[![:space:]]*}"}"
        value="${value#"${value%%[![:space:]]*}"}"
        value="${value%"${value##*[![:space:]]}"}"
        case "$key" in
            DST_PROXY|HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|NO_PROXY|http_proxy|https_proxy|all_proxy|no_proxy) ;;
            *) continue ;;
        esac
        case "$value" in
            \"*\") value="${value:1:${#value}-2}" ;;
        esac
        if [ -z "${!key+x}" ]; then printf -v "$key" "%s" "$value"; export "$key"; fi
    done < "$CONFIG_FILE"
fi
if [ -n "${DST_PROXY:-}" ]; then
    for _proxy_var in HTTP_PROXY HTTPS_PROXY ALL_PROXY; do
        if [ -z "${!_proxy_var:-}" ]; then printf -v "$_proxy_var" "%s" "$DST_PROXY"; export "$_proxy_var"; fi
    done
fi
_proxy_all="${ALL_PROXY:-${all_proxy:-}}"
if [ -n "$_proxy_all" ]; then
    if [ -z "${HTTP_PROXY:-${http_proxy:-}}" ]; then export HTTP_PROXY="$_proxy_all" http_proxy="$_proxy_all"; fi
    if [ -z "${HTTPS_PROXY:-${https_proxy:-}}" ]; then export HTTPS_PROXY="$_proxy_all" https_proxy="$_proxy_all"; fi
fi
for _proxy_pair in HTTP_PROXY:http_proxy HTTPS_PROXY:https_proxy ALL_PROXY:all_proxy NO_PROXY:no_proxy; do
    _upper="${_proxy_pair%%:*}"
    _lower="${_proxy_pair#*:}"
    if [ -n "${!_upper:-}" ] && [ -z "${!_lower:-}" ]; then printf -v "$_lower" "%s" "${!_upper}"; export "$_lower"; fi
    if [ -n "${!_lower:-}" ] && [ -z "${!_upper:-}" ]; then printf -v "$_upper" "%s" "${!_lower}"; export "$_upper"; fi
done
unset CONFIG_FILE line key value _proxy_var _proxy_all _proxy_pair _upper _lower 2>/dev/null || true
if [ -z "${SSL_CERT_FILE:-}" ] && [ -f "$ROOT/ca-certificates.crt" ]; then
    export SSL_CERT_FILE="$ROOT/ca-certificates.crt"
fi
exec "$ROOT/bin/.wget.bin" "$@"'

    # jq (static build)
    if [[ ! -x "$BIN_DIR/.jq.bin" ]]; then
        download_checked "$JQ_URL" "$TMP_ROOT/jq" "$JQ_SHA"
        install -m 0755 "$TMP_ROOT/jq" "$BIN_DIR/.jq.bin"
        "$BIN_DIR/.jq.bin" --version >/dev/null 2>&1 || die "jq 无法运行"
    fi
    install_wrapper jq "$BIN_DIR/.jq.bin" '#!/usr/bin/env bash
ROOT="/home/container"
exec "$ROOT/bin/.jq.bin" "$@"'

    # curl (static musl build)
    if [[ ! -x "$BIN_DIR/.curl.bin" ]]; then
        download_checked "$CURL_URL" "$TMP_ROOT/curl" "$CURL_SHA"
        install -m 0755 "$TMP_ROOT/curl" "$BIN_DIR/.curl.bin"
        "$BIN_DIR/.curl.bin" --version >/dev/null 2>&1 || die "curl 无法运行"
    fi
    install_wrapper curl "$BIN_DIR/.curl.bin" '#!/usr/bin/env bash
ROOT="/home/container"
# Load proxy settings from the optional config file without executing it.
CONFIG_FILE="${DST_INSTALL_CONFIG:-$ROOT/dst-install.conf}"
if [ -f "$CONFIG_FILE" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
        line="${line#"${line%%[![:space:]]*}"}"
        line="${line%"${line##*[![:space:]]}"}"
        [ -z "$line" ] && continue
        case "$line" in \#*) continue;; esac
        case "$line" in *=*) ;; *) continue;; esac
        key="${line%%=*}"
        value="${line#*=}"
        key="${key%"${key##*[![:space:]]}"}"
        key="${key#"${key%%[![:space:]]*}"}"
        value="${value#"${value%%[![:space:]]*}"}"
        value="${value%"${value##*[![:space:]]}"}"
        case "$key" in
            DST_PROXY|HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|NO_PROXY|http_proxy|https_proxy|all_proxy|no_proxy) ;;
            *) continue ;;
        esac
        case "$value" in
            \"*\") value="${value:1:${#value}-2}" ;;
        esac
        if [ -z "${!key+x}" ]; then printf -v "$key" "%s" "$value"; export "$key"; fi
    done < "$CONFIG_FILE"
fi
if [ -n "${DST_PROXY:-}" ]; then
    for _proxy_var in HTTP_PROXY HTTPS_PROXY ALL_PROXY; do
        if [ -z "${!_proxy_var:-}" ]; then printf -v "$_proxy_var" "%s" "$DST_PROXY"; export "$_proxy_var"; fi
    done
fi
_proxy_all="${ALL_PROXY:-${all_proxy:-}}"
if [ -n "$_proxy_all" ]; then
    if [ -z "${HTTP_PROXY:-${http_proxy:-}}" ]; then export HTTP_PROXY="$_proxy_all" http_proxy="$_proxy_all"; fi
    if [ -z "${HTTPS_PROXY:-${https_proxy:-}}" ]; then export HTTPS_PROXY="$_proxy_all" https_proxy="$_proxy_all"; fi
fi
for _proxy_pair in HTTP_PROXY:http_proxy HTTPS_PROXY:https_proxy ALL_PROXY:all_proxy NO_PROXY:no_proxy; do
    _upper="${_proxy_pair%%:*}"
    _lower="${_proxy_pair#*:}"
    if [ -n "${!_upper:-}" ] && [ -z "${!_lower:-}" ]; then printf -v "$_lower" "%s" "${!_upper}"; export "$_lower"; fi
    if [ -n "${!_lower:-}" ] && [ -z "${!_upper:-}" ]; then printf -v "$_upper" "%s" "${!_lower}"; export "$_upper"; fi
done
unset CONFIG_FILE line key value _proxy_var _proxy_all _proxy_pair _upper _lower 2>/dev/null || true
if [ -z "${CURL_CA_BUNDLE:-}" ] && [ -f "$ROOT/ca-certificates.crt" ]; then
    export CURL_CA_BUNDLE="$ROOT/ca-certificates.crt"
fi
if [ -z "${SSL_CERT_FILE:-}" ] && [ -f "$ROOT/ca-certificates.crt" ]; then
    export SSL_CERT_FILE="$ROOT/ca-certificates.crt"
fi
exec "$ROOT/bin/.curl.bin" "$@"'

    local screen_ver wget_ver jq_ver curl_ver
    screen_ver="$(screen -v 2>&1 || true)"; screen_ver="${screen_ver%%$'\n'*}"
    wget_ver="$(wget --version 2>&1 || true)"; wget_ver="${wget_ver%%$'\n'*}"
    jq_ver="$(jq --version 2>&1 || true)"; jq_ver="${jq_ver%%$'\n'*}"
    curl_ver="$(curl --version 2>&1 || true)"; curl_ver="${curl_ver%%$'\n'*}"
    log "静态工具安装完成: screen=$screen_ver, wget=$wget_ver, jq=$jq_ver, curl=$curl_ver"
}

# ---------------------------------------------------------------------------
# 2. i386 runtime extracted into /home/container (no apt/dpkg --add-architecture)
# ---------------------------------------------------------------------------
prepare_i386_rootfs() {
    log "准备 SteamCMD 所需的 i386 运行库（仅解压到 $SYSROOT）..."
    mkdir -p "$SYSROOT"

    local need_pkgs=0
    if [[ ! -x "$SYSROOT/lib/i386-linux-gnu/ld-linux.so.2" \
       || ! -f "$SYSROOT/lib/i386-linux-gnu/libc.so.6" \
       || ! -f "$SYSROOT/lib/i386-linux-gnu/libgcc_s.so.1" \
       || ! -f "$SYSROOT/usr/lib/i386-linux-gnu/libstdc++.so.6" ]]; then
        need_pkgs=1
    fi

    if (( need_pkgs )); then
        extract_deb_to "$SYSROOT" "g/glibc" 'libc6_2\.36-[0-9A-Za-z.+~%-]*_i386\.deb'
        extract_deb_to "$SYSROOT" "g/gcc-12" 'libgcc-s1_12\.[0-9]+[0-9A-Za-z.+~%-]*_i386\.deb'
        extract_deb_to "$SYSROOT" "g/gcc-12" 'libstdc\+\+6_12\.[0-9]+[0-9A-Za-z.+~%-]*_i386\.deb'
    fi

    if [[ ! -s "$SYSROOT/etc/ssl/certs/ca-certificates.crt" ]]; then
        extract_deb_to "$SYSROOT" "c/ca-certificates" 'ca-certificates_20230311\+deb12u[0-9]+_all\.deb'
        mkdir -p "$SYSROOT/etc/ssl/certs"
        cat "$SYSROOT"/usr/share/ca-certificates/mozilla/*.crt > "$SYSROOT/etc/ssl/certs/ca-certificates.crt"
    fi

    [[ -s "$SYSROOT/etc/ssl/certs/ca-certificates.crt" ]] || die "生成 CA 证书失败"
    cp -f "$SYSROOT/etc/ssl/certs/ca-certificates.crt" "$CA_BUNDLE"
    chmod 0644 "$CA_BUNDLE"
    materialize_links "$SYSROOT"
    log "i386 运行库与 CA 证书准备完成"
}

# ---------------------------------------------------------------------------
# 3. SteamCMD
# ---------------------------------------------------------------------------
install_steamcmd_wrapper() {
    local wrapper="$STEAM_DIR/steamcmd.sh"
    local saved="$STEAM_DIR/.dmp-steamcmd-wrapper.sh"

    cat > "$saved" <<'EOF'
#!/usr/bin/env bash
set -u
STEAMROOT="$(cd "$(dirname "$0")" && echo "$PWD")"
SELF="$STEAMROOT/.dmp-steamcmd-wrapper.sh"
SYSROOT="$STEAMROOT/i386-rootfs"
ROOT="/home/container"
# Load proxy settings from the optional config file without executing it.
CONFIG_FILE="${DST_INSTALL_CONFIG:-$ROOT/dst-install.conf}"
if [ -f "$CONFIG_FILE" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
        line="${line#"${line%%[![:space:]]*}"}"
        line="${line%"${line##*[![:space:]]}"}"
        [ -z "$line" ] && continue
        case "$line" in \#*) continue;; esac
        case "$line" in *=*) ;; *) continue;; esac
        key="${line%%=*}"
        value="${line#*=}"
        key="${key%"${key##*[![:space:]]}"}"
        key="${key#"${key%%[![:space:]]*}"}"
        value="${value#"${value%%[![:space:]]*}"}"
        value="${value%"${value##*[![:space:]]}"}"
        case "$key" in
            DST_PROXY|HTTP_PROXY|HTTPS_PROXY|ALL_PROXY|NO_PROXY|http_proxy|https_proxy|all_proxy|no_proxy) ;;
            *) continue ;;
        esac
        case "$value" in
            \"*\") value="${value:1:${#value}-2}" ;;
        esac
        if [ -z "${!key+x}" ]; then printf -v "$key" "%s" "$value"; export "$key"; fi
    done < "$CONFIG_FILE"
fi
if [ -n "${DST_PROXY:-}" ]; then
    for _proxy_var in HTTP_PROXY HTTPS_PROXY ALL_PROXY; do
        if [ -z "${!_proxy_var:-}" ]; then printf -v "$_proxy_var" "%s" "$DST_PROXY"; export "$_proxy_var"; fi
    done
fi
_proxy_all="${ALL_PROXY:-${all_proxy:-}}"
if [ -n "$_proxy_all" ]; then
    if [ -z "${HTTP_PROXY:-${http_proxy:-}}" ]; then export HTTP_PROXY="$_proxy_all" http_proxy="$_proxy_all"; fi
    if [ -z "${HTTPS_PROXY:-${https_proxy:-}}" ]; then export HTTPS_PROXY="$_proxy_all" https_proxy="$_proxy_all"; fi
fi
for _proxy_pair in HTTP_PROXY:http_proxy HTTPS_PROXY:https_proxy ALL_PROXY:all_proxy NO_PROXY:no_proxy; do
    _upper="${_proxy_pair%%:*}"
    _lower="${_proxy_pair#*:}"
    if [ -n "${!_upper:-}" ] && [ -z "${!_lower:-}" ]; then printf -v "$_lower" "%s" "${!_upper}"; export "$_lower"; fi
    if [ -n "${!_lower:-}" ] && [ -z "${!_upper:-}" ]; then printf -v "$_upper" "%s" "${!_lower}"; export "$_upper"; fi
done
unset CONFIG_FILE line key value _proxy_var _proxy_all _proxy_pair _upper _lower 2>/dev/null || true

update_steamcmd_manifest() {
    local f size mtime crc sha
    for f in "$STEAMROOT"/package/*.installed; do
        [ -f "$f" ] || continue
        size=$(stat -c%s "$STEAMROOT/steamcmd.sh" 2>/dev/null || echo 0)
        mtime=$(stat -c%Y "$STEAMROOT/steamcmd.sh" 2>/dev/null || echo 0)
        crc=$(gzip -c "$STEAMROOT/steamcmd.sh" 2>/dev/null | tail -c 8 | head -c 4 | od -An -tu4 | tr -d ' ')
        [ -n "$crc" ] || continue
        perl -0777 -i -pe "s/^steamcmd\\.sh,.*\$/steamcmd.sh,$size;$mtime;$crc/m" "$f" 2>/dev/null || continue
        if [ -f "$f" ]; then
            sha=$(head -n -1 "$f" 2>/dev/null | sha1sum | awk '{print toupper($1)}')
            [ -n "$sha" ] || continue
            perl -0777 -i -pe "s/^SHA1=.*\$/SHA1=$sha/m" "$f" 2>/dev/null || true
        fi
    done
}

restore_self() {
    if [ -f "$SELF" ]; then
        cp -f "$SELF" "$STEAMROOT/steamcmd.sh" 2>/dev/null || true
        chmod +x "$STEAMROOT/steamcmd.sh" 2>/dev/null || true
        update_steamcmd_manifest
    fi
}

export HOME="${HOME:-/home/container}"
export TMPDIR="${TMPDIR:-$HOME/.tmp}"
mkdir -p "$TMPDIR" 2>/dev/null || true
export DMP_SSL_ROOT="$SYSROOT/etc/ssl"
export DMP_TMP_ROOT="$TMPDIR"

if [ ! -x "$STEAMROOT/linux64/steamcmd" ]; then
    echo "SteamCMD 未完成初始化: 缺少 $STEAMROOT/linux64/steamcmd" >&2
    restore_self
    exit 127
fi

export LD_PRELOAD="$STEAMROOT/certpreload64.so${LD_PRELOAD:+:$LD_PRELOAD}"

while true; do
    "$STEAMROOT/linux64/steamcmd" "$@"
    rc=$?
    restore_self
    if [ "$rc" -eq 42 ]; then
        continue
    fi
    exit "$rc"
done
EOF
    install -m 0755 "$saved" "$wrapper"
    chmod 0755 "$saved"
    sync_steamcmd_manifest
}

sync_steamcmd_manifest() {
    local f size mtime crc sha
    for f in "$STEAM_DIR"/package/*.installed; do
        [[ -f "$f" ]] || continue
        size="$(stat -c%s "$STEAM_DIR/steamcmd.sh" 2>/dev/null || echo 0)"
        mtime="$(stat -c%Y "$STEAM_DIR/steamcmd.sh" 2>/dev/null || echo 0)"
        crc="$(gzip -c "$STEAM_DIR/steamcmd.sh" 2>/dev/null | tail -c 8 | head -c 4 | od -An -tu4 | tr -d ' ')"
        [[ -n "$crc" ]] || continue
        perl -0777 -i -pe "s/^steamcmd\\.sh,.*\$/steamcmd.sh,$size;$mtime;$crc/m" "$f" 2>/dev/null || continue
        if [[ -f "$f" ]]; then
            sha="$(head -n -1 "$f" 2>/dev/null | sha1sum | awk '{print toupper($1)}')"
            [[ -n "$sha" ]] || continue
            perl -0777 -i -pe "s/^SHA1=.*\$/SHA1=$sha/m" "$f" 2>/dev/null || true
        fi
    done
}

prepare_steamcmd() {
    log "准备 SteamCMD ..."
    mkdir -p "$STEAM_DIR"

    if [[ ! -x "$STEAM_DIR/linux32/steamcmd" ]]; then
        local downloaded=0
        local url
        for url in "${STEAMCMD_URLS[@]}"; do
            if fetch_url "$url" "$TMP_ROOT/steamcmd_linux.tar.gz"; then
                downloaded=1
                break
            fi
            log "下载 SteamCMD 失败，尝试下一个地址: $url"
        done
        (( downloaded )) || die "无法下载 steamcmd_linux.tar.gz"
        rm -rf -- "$STEAM_DIR/linux32" "$STEAM_DIR/linux64" "$STEAM_DIR/public" \
            "$STEAM_DIR/package" "$STEAM_DIR/siteserverui" "$STEAM_DIR/steamcmd.sh"
        tar -xzf "$TMP_ROOT/steamcmd_linux.tar.gz" -C "$STEAM_DIR"
    fi

    # Loader placed at steamcmd/linux32/ld-linux.so.2 so SteamCMD computes
    # its root as /home/container/steamcmd from /proc/self/exe.
    if [[ ! -x "$STEAM_DIR/linux32/ld-linux.so.2" ]]; then
        cp "$SYSROOT/lib/i386-linux-gnu/ld-linux.so.2" "$STEAM_DIR/linux32/ld-linux.so.2"
        chmod 0755 "$STEAM_DIR/linux32/ld-linux.so.2"
    fi

    cp -f "$SCRIPT_DIR/lib/certpreload64.so" "$STEAM_DIR/certpreload64.so"
    chmod 0644 "$STEAM_DIR/certpreload64.so"

    if [[ ! -x "$STEAM_DIR/linux64/steamcmd" ]]; then
        log "首次初始化 SteamCMD（自更新约 40MB）..."
        local loader="$STEAM_DIR/linux32/ld-linux.so.2"
        local libs="$STEAM_DIR/linux32:$SYSROOT/lib/i386-linux-gnu:$SYSROOT/usr/lib/i386-linux-gnu"
        local attempt rc
        for attempt in 1 2 3; do
            if [[ -x "$STEAM_DIR/linux64/steamcmd" ]]; then
                break
            fi
            if HOME="$WORK_DIR" TMPDIR="$TMPDIR" "$loader" --library-path "$libs" \
                "$STEAM_DIR/linux32/steamcmd" +quit > "$TMP_ROOT/steamcmd-bootstrap.log" 2>&1; then
                rc=0
            else
                rc=$?
            fi
            log "SteamCMD 自更新第 $attempt 次退出码: $rc"
            if [[ -x "$STEAM_DIR/linux64/steamcmd" ]]; then
                break
            fi
            if (( attempt == 3 )); then
                tail -n 60 "$TMP_ROOT/steamcmd-bootstrap.log" >&2 || true
                die "SteamCMD 初始化失败"
            fi
        done
    fi

    install_steamcmd_wrapper

    log "验证 SteamCMD 是否可用 ..."
    local verify_rc
    if ( cd "$STEAM_DIR" && ./steamcmd.sh +quit ) > "$TMP_ROOT/steamcmd-verify.log" 2>&1; then
        verify_rc=0
    else
        verify_rc=$?
    fi
    if (( verify_rc != 0 )); then
        tail -n 60 "$TMP_ROOT/steamcmd-verify.log" >&2 || true
        die "SteamCMD 验证失败（退出码 $verify_rc）"
    fi
    install_steamcmd_wrapper
    log "SteamCMD 验证通过"
}

# ---------------------------------------------------------------------------
# 4. DST server and runtime libs
# ---------------------------------------------------------------------------
install_dst() {
    log "安装/更新 DST 服务端（app 343050），首次下载体积较大，请耐心等待 ..."
    local dst_exe="$DST_DIR/bin64/dontstarve_dedicated_server_nullrenderer_x64"

    cd "$STEAM_DIR"
    if ! ./steamcmd.sh +force_install_dir "$DST_DIR" +login anonymous +app_update 343050 validate +quit; then
        log "首次 SteamCMD 执行返回非零，若文件不完整将重试 ..."
    fi

    if [[ ! -f "$dst_exe" ]]; then
        log "DST 文件不完整，重试安装 ..."
        ./steamcmd.sh +force_install_dir "$DST_DIR" +login anonymous +app_update 343050 validate +quit \
            || die "DST 服务端安装失败"
    fi

    [[ -f "$dst_exe" ]] || die "未找到 $dst_exe"

    # PR77 清理可能损坏的 acf 文件
    rm -f "$DST_DIR/steamapps/appmanifest_343050.acf"

    install_dst_runtime_libs
    install_luajit_wrapper
}

# Extract Debian 12 amd64 libcurl-gnutls and its runtime deps into dst/bin64/lib64.
install_dst_runtime_libs() {
    local libdir="$DST_DIR/bin64/lib64"
    mkdir -p "$libdir"

    if [[ -f "$libdir/libcurl-gnutls.so.4" && -f "$libdir/libnghttp2.so.14" \
       && -f "$libdir/libbrotlidec.so.1" && -f "$libdir/libldap-2.5.so.0" ]]; then
        log "DST 运行库已存在，跳过"
        return 0
    fi

    log "准备 DST 所需的 libcurl-gnutls 运行库（仅解压到 $libdir）..."
    local root="$TMP_ROOT/curlroot"
    mkdir -p "$root"

    local spec pool regex
    local specs=(
        "c/curl|libcurl3-gnutls_7\\.88\\.1-[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "b/brotli|libbrotli1_1\\.0\\.9-[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "k/krb5|libkrb5support0_1\\.20\\.1-[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "k/krb5|libk5crypto3_1\\.20\\.1-[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "k/keyutils|libkeyutils1_1\\.6\\.3-[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "k/krb5|libkrb5-3_1\\.20\\.1-[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "k/krb5|libgssapi-krb5-2_1\\.20\\.1-[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "o/openssl|libssl3_3\\.0\\.[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "c/cyrus-sasl2|libsasl2-modules-db_2\\.1\\.28[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "c/cyrus-sasl2|libsasl2-2_2\\.1\\.28[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "o/openldap|libldap-2\\.5-0_2\\.5\\.13[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "n/nghttp2|libnghttp2-14_1\\.52\\.0[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "libp/libpsl|libpsl5_0\\.21\\.2[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "r/rtmpdump|librtmp1_2\\.4[0-9A-Za-z.+~%-]*_amd64\\.deb"
        "libs/libssh2|libssh2-1_1\\.10\\.0[0-9A-Za-z.+~%-]*_amd64\\.deb"
    )

    for spec in "${specs[@]}"; do
        pool="${spec%%|*}"
        regex="${spec#*|}"
        extract_deb_to "$root" "$pool" "$regex"
    done

    local d
    for d in "$root/usr/lib/x86_64-linux-gnu" "$root/lib/x86_64-linux-gnu"; do
        if [[ -d "$d" ]]; then
            cp -Lf "$d"/*.so* "$libdir"/ 2>/dev/null || true
        fi
    done
    materialize_links "$libdir"

    [[ -f "$libdir/libcurl-gnutls.so.4" ]] || die "libcurl-gnutls.so.4 准备失败"
    log "DST 运行库准备完成"
}

install_luajit_wrapper() {
    local luajit_dir="$WORK_DIR/dmp_files/luajit"
    local luajit_wrapper="$DST_DIR/bin64/dontstarve_dedicated_server_nullrenderer_x64_luajit"
    local dst_exe="$DST_DIR/bin64/dontstarve_dedicated_server_nullrenderer_x64"

    if [[ -d "$luajit_dir" ]] && compgen -G "$luajit_dir/*" >/dev/null; then
        cp -Lf "$luajit_dir"/* "$DST_DIR/bin64/"
        cat > "$luajit_wrapper" <<'EOF'
#!/usr/bin/env bash
export LD_PRELOAD=./libpreload.so
exec ./dontstarve_dedicated_server_nullrenderer_x64 "$@"
EOF
        chmod --reference="$dst_exe" "$luajit_wrapper"
        log "已安装 LuaJIT 启动包装"
    else
        log "未发现 dmp_files/luajit，跳过 LuaJIT 启动包装（面板启动后会自动释放）"
    fi
}

fix_ownership() {
    if id container >/dev/null 2>&1; then
        local path
        for path in "$WORK_DIR/bin" "$WORK_DIR/steamcmd" "$WORK_DIR/dst" \
                    "$WORK_DIR/dmp" "$WORK_DIR/startup.sh" \
                    "$WORK_DIR/.tmp" "$WORK_DIR/Steam" \
                    "$WORK_DIR/.cache" "$WORK_DIR/.config" "$WORK_DIR/.local"; do
            if [[ -e "$path" ]]; then
                chown -R container:container "$path" 2>/dev/null || true
            fi
        done
        chown container:container "$WORK_DIR/ca-certificates.crt" 2>/dev/null || true
        for path in screen wget jq curl; do
            if [[ -f "$WORK_DIR/$path" ]]; then
                chown container:container "$WORK_DIR/$path" 2>/dev/null || true
            fi
        done
    fi
    if mkdir -p "$WORK_DIR/.screen" 2>/dev/null; then
        chmod 700 "$WORK_DIR/.screen" 2>/dev/null || true
        chown container:container "$WORK_DIR/.screen" 2>/dev/null || true
    fi
}

# ---------------------------------------------------------------------------
# 2. Optional stages: base tools / game / DMP panel (guided selection)
# ---------------------------------------------------------------------------
STAGES_CSV=""

stage_enabled() {
    case ",$STAGES_CSV," in
        *",$1,"*) return 0 ;;
        *) return 1 ;;
    esac
}

choose_stages() {
    local raw="${DST_INSTALL_STAGES:-}"
    if [[ -z "$raw" && -t 0 ]]; then
        printf '\n==> 请选择要安装的阶段（引导安装）\n' >&2
        printf '    base   基础环境：screen/wget/jq/curl 静态工具与 i386 运行库\n' >&2
        printf '    game   游戏本体：SteamCMD 与 DST 服务端 (app 343050)\n' >&2
        printf '    panel  DMP 面板：面板本体 + 内置 EasyTier Hub，并生成 startup.sh\n' >&2
        printf '请输入阶段列表（逗号或空格分隔，回车 = 全部：base,game,panel）: ' >&2
        local answer=""
        if ! IFS= read -r answer; then
            answer=""
        fi
        raw="${answer:-base,game,panel}"
    fi
    if [[ -z "$raw" ]]; then
        # 非交互（管道/图形向导）默认与旧版本一致：仅基础 + 游戏。
        # 需要面板时设置 DST_INSTALL_STAGES=base,game,panel（向导会透传环境变量）。
        raw="base,game"
        log "非交互模式：默认安装阶段为 base,game（设置 DST_INSTALL_STAGES 可包含 panel）"
    fi
    raw="$(printf '%s' "$raw" | tr '[:upper:]' '[:lower:]' | tr -s ' ,;' ',,,' | sed 's/,\+/,/g')"
    raw="${raw#,}"
    raw="${raw%,}"
    [[ -n "$raw" ]] || die "安装阶段列表为空"
    [[ "$raw" != "all" ]] || raw="base,game,panel"
    local token
    local oldIFS="$IFS"
    IFS=','
    for token in $raw; do
        case "$token" in
            base|game|panel) ;;
            *) IFS="$oldIFS"; die "未知安装阶段: $token（可选 base,game,panel）" ;;
        esac
    done
    IFS="$oldIFS"
    STAGES_CSV="$raw"
    log "安装阶段: $STAGES_CSV"
}

# Download a panel/EasyTier asset. GitHub URLs go through GITHUB_MIRROR;
# when a SHA256 pin is available the download is verified against it.
panel_download() {
    local url="$1" dest="$2" sha="${3:-}"
    case "$url" in
        https://github.com/*) url="$(resolve_github_url "$url")" ;;
    esac
    if [[ -n "$sha" ]]; then
        download_checked "$url" "$dest" "$sha"
    else
        fetch_url "$url" "$dest"
        log "未提供 SHA256，未校验完整性: $url（实际 $(sha256_of "$dest")）"
    fi
}

write_startup_sh() {
    local dest="$WORK_DIR/startup.sh"
    log "生成启动脚本: $dest"
    cat > "$dest" <<'PANEL_STARTUP_EOF'
#!/bin/bash
# DMP 面板自动启动脚本（由 dst 无特权安装脚本生成）。
# 在容器启动脚本 start.sh 中加入一行即可随容器启动面板：
#   bash /home/container/startup.sh
set -u

WORK_DIR="/home/container"
PANEL_DIR="$WORK_DIR/dmp"
PANEL_BIN="$PANEL_DIR/dmp"
PID_FILE="$PANEL_DIR/panel.pid"
LOG_FILE="$PANEL_DIR/panel.log"

# 若被 start.sh 以 root 拉起，切换到 container 用户运行（仅切换一次）。
if [[ "${EUID:-$(id -u)}" -eq 0 && -z "${DMP_PANEL_DROPPED_PRIV:-}" ]] && id container >/dev/null 2>&1; then
    drop_env=(DMP_PANEL_DROPPED_PRIV=1 "PATH=$PATH" "HOME=$WORK_DIR")
    [[ -n "${SERVER_PORT:-}" ]] && drop_env+=("SERVER_PORT=$SERVER_PORT")
    [[ -n "${PANEL_PORT:-}" ]] && drop_env+=("PANEL_PORT=$PANEL_PORT")
    if command -v setpriv >/dev/null 2>&1; then
        exec setpriv --reuid=container --regid=container --clear-groups env "${drop_env[@]}" bash "$0" "$@"
    elif command -v runuser >/dev/null 2>&1; then
        exec runuser -u container -- env "${drop_env[@]}" bash "$0" "$@"
    fi
    echo "[startup] 警告: 以 root 运行且无法切换到 container 用户，请确认 start.sh 的运行用户" >&2
fi

cd "$WORK_DIR" || exit 1
export HOME="$WORK_DIR"
export TMPDIR="$WORK_DIR/.tmp"
export PATH="$WORK_DIR/bin:$WORK_DIR:$PATH"
export XDG_CACHE_HOME="$WORK_DIR/.cache"
export XDG_CONFIG_HOME="$WORK_DIR/.config"
export XDG_DATA_HOME="$WORK_DIR/.local/share"
mkdir -p "$TMPDIR" "$WORK_DIR/.cache" "$WORK_DIR/.config" "$WORK_DIR/.local/share" "$PANEL_DIR"

if [[ -f "$PID_FILE" ]]; then
    old_pid="$(cat "$PID_FILE" 2>/dev/null || true)"
    if [[ "$old_pid" =~ ^[0-9]+$ ]] && kill -0 "$old_pid" 2>/dev/null; then
        echo "[startup] DMP 面板已在运行 (pid $old_pid)，跳过重复启动"
        exit 0
    fi
fi

# 面板端口：优先容器注入的 SERVER_PORT，否则 PANEL_PORT，再否则 8080。
PORT="${SERVER_PORT:-${PANEL_PORT:-8080}}"
export SERVER_PORT="$PORT"

echo "[startup] 启动 DMP 面板: $PANEL_BIN -bind $PORT"
nohup "$PANEL_BIN" -bind "$PORT" -dbpath "$PANEL_DIR/data" \
    -easytier-core "$PANEL_DIR/easytier-core" \
    -easytier-cli "$PANEL_DIR/easytier-cli" \
    >>"$LOG_FILE" 2>&1 &
echo $! > "$PID_FILE"
echo "[startup] 已启动 (pid $(cat "$PID_FILE"))，日志: $LOG_FILE"
echo "[startup] 面板地址: http://<服务器IP>:$PORT"
PANEL_STARTUP_EOF
    chmod 0755 "$dest"
}

install_panel() {
    log "安装 DMP 面板到 $PANEL_DIR（面板本体 + EasyTier Hub）..."
    mkdir -p "$PANEL_DIR"
    local tmp="$TMP_ROOT/panel"
    mkdir -p "$tmp"

    local panel_url="${PANEL_URL:-$DEFAULT_PANEL_URL}"
    local panel_sha="$PANEL_SHA"
    if [[ -n "${PANEL_URL:-}" ]]; then
        panel_sha="${PANEL_SHA256:-}"
    else
        panel_sha="${PANEL_SHA256:-$PANEL_SHA}"
    fi
    panel_download "$panel_url" "$tmp/dmp" "$panel_sha"
    chmod 0755 "$tmp/dmp"
    mv -f -- "$tmp/dmp" "$PANEL_DIR/dmp"

    local core_url="${EASYTIER_CORE_URL:-$DEFAULT_ET_CORE_URL}"
    local core_sha="$ET_CORE_SHA"
    if [[ -n "${EASYTIER_CORE_URL:-}" ]]; then
        core_sha="${EASYTIER_CORE_SHA256:-}"
    else
        core_sha="${EASYTIER_CORE_SHA256:-$ET_CORE_SHA}"
    fi
    panel_download "$core_url" "$tmp/easytier-core" "$core_sha"
    chmod 0755 "$tmp/easytier-core"
    mv -f -- "$tmp/easytier-core" "$PANEL_DIR/easytier-core"

    local cli_url="${EASYTIER_CLI_URL:-$DEFAULT_ET_CLI_URL}"
    local cli_sha="$ET_CLI_SHA"
    if [[ -n "${EASYTIER_CLI_URL:-}" ]]; then
        cli_sha="${EASYTIER_CLI_SHA256:-}"
    else
        cli_sha="${EASYTIER_CLI_SHA256:-$ET_CLI_SHA}"
    fi
    panel_download "$cli_url" "$tmp/easytier-cli" "$cli_sha"
    chmod 0755 "$tmp/easytier-cli"
    mv -f -- "$tmp/easytier-cli" "$PANEL_DIR/easytier-cli"

    write_startup_sh
    log "DMP 面板与 EasyTier Hub 已安装到 $PANEL_DIR"
}

print_panel_guidance() {
    printf '\n'
    log "===== DMP 面板部署指引 ====="
    log "启动脚本已生成: $WORK_DIR/startup.sh"
    log "请在容器启动脚本 start.sh 中加入一行（面板随容器自启；重复执行会自动跳过已运行的面板）:"
    printf '    bash %s/startup.sh\n' "$WORK_DIR"
    log "手动启动面板: bash $WORK_DIR/startup.sh"
    log "面板日志: $PANEL_DIR/panel.log ；停止面板: kill \$(cat $PANEL_DIR/panel.pid)"
    log "面板端口默认跟随环境变量 SERVER_PORT（未设置时使用 PANEL_PORT 或 8080）"
    log "终端宽度太窄时可运行（把终端设为很长）: bash $SCRIPT_DIR/wide-term.sh"
    log "==========================="
}

# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------
check_environment
load_config
normalize_proxy_env
setup_mirrors
choose_stages

export HOME="$WORK_DIR"
export TMPDIR="$WORK_DIR/.tmp"
export PATH="$BIN_DIR:$WORK_DIR:$PATH"
export XDG_CACHE_HOME="$WORK_DIR/.cache"
export XDG_CONFIG_HOME="$WORK_DIR/.config"
export XDG_DATA_HOME="$WORK_DIR/.local/share"
umask 022

mkdir -p "$TMPDIR" "$BIN_DIR" "$STEAM_DIR" "$DST_DIR"
TMP_ROOT="$(mktemp -d "$TMPDIR/dst-install.XXXXXX")"

log "环境检查通过: Debian $(. /etc/os-release; printf '%s' "${VERSION_ID:-?}") $(uname -m), root, /home/container, user container"

if stage_enabled base; then
    install_tools
    prepare_i386_rootfs
fi
if stage_enabled game; then
    prepare_steamcmd
    install_dst
fi
if stage_enabled panel; then
    install_panel
fi
materialize_links "$BIN_DIR"
materialize_links "$STEAM_DIR"
materialize_links "$DST_DIR"
fix_ownership

if stage_enabled panel; then
    print_panel_guidance
fi

log "安装完成"
printf '==>dmp@@ 安装完成 @@dmp<==\n'
