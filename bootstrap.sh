#!/bin/bash
# bootstrap.sh — 一条命令部署入口：
#   curl -fsSL https://raw.githubusercontent.com/QEStudio/dst-no-privileges-install-script/main/bootstrap.sh | bash
#
# 它只做四件事：下载安装脚本所需文件到 /home/container/dst-installer/，
# 然后以默认全量阶段（base,game,panel）执行其中的 install.sh。
# 其余资源（静态工具/SteamCMD/游戏/面板/EasyTier）全部由 install.sh 自己下载。
#
# 可选环境变量：
#   DST_INSTALL_STAGES   阶段列表，默认 base,game,panel（可只设 panel 等）
#   GITHUB_MIRROR        GitHub 镜像前缀或 {url} 模板（与 install.sh 一致）
#   DST_INSTALLER_DIR    脚本存放目录，默认 /home/container/dst-installer
#   DST_BOOTSTRAP_ONLY_DOWNLOAD=1  只下载文件不执行安装（预置脚本时用）
set -eu

REPO_RAW="https://raw.githubusercontent.com/QEStudio/dst-no-privileges-install-script/main"
DIR="${DST_INSTALLER_DIR:-/home/container/dst-installer}"
export DST_INSTALL_STAGES="${DST_INSTALL_STAGES:-base,game,panel}"

mirror_url() {
    local url="$1"
    if [[ -n "${GITHUB_MIRROR:-}" ]]; then
        if [[ "$GITHUB_MIRROR" == *"{url}"* ]]; then
            printf '%s' "${GITHUB_MIRROR//\{url\}/$url}"
        else
            printf '%s/%s' "${GITHUB_MIRROR%/}" "$url"
        fi
    else
        printf '%s' "$url"
    fi
}

dl() {
    local url="$1" dest="$2"
    mkdir -p "$(dirname "$dest")"
    echo "[bootstrap] 下载: $url" >&2
    if command -v curl >/dev/null 2>&1; then
        curl -fsSL "$url" -o "$dest"
    elif command -v wget >/dev/null 2>&1; then
        wget -q -O "$dest" "$url"
    else
        echo "[bootstrap] 错误: 缺少 curl 或 wget，无法下载" >&2
        exit 1
    fi
}

for f in install.sh wide-term.sh bootstrap/fetch-linux-amd64 \
    bootstrap/ca-certificates.crt lib/certpreload64.so; do
    dl "$(mirror_url "$REPO_RAW/$f")" "$DIR/$f"
done
chmod +x "$DIR/install.sh" "$DIR/wide-term.sh" "$DIR/bootstrap/fetch-linux-amd64" 2>/dev/null || true

if [[ "${DST_BOOTSTRAP_ONLY_DOWNLOAD:-0}" == "1" ]]; then
    echo "[bootstrap] 已预置到 $DIR（DST_BOOTSTRAP_ONLY_DOWNLOAD=1，未执行安装）" >&2
    exit 0
fi

echo "[bootstrap] 开始安装（阶段: $DST_INSTALL_STAGES）..." >&2
if [[ -r /dev/tty ]]; then
    exec bash "$DIR/install.sh" "$@" < /dev/tty
else
    exec bash "$DIR/install.sh" "$@"
fi
