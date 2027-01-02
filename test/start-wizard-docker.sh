#!/usr/bin/env bash
# 启动一个 Debian 12 只读 Docker 容器用于手动测试图形化安装向导。
# 用法:
#   bash test/start-wizard-docker.sh            # 启动（默认运行真实 install.sh，会下载 SteamCMD/运行库/DST）
#   bash test/start-wizard-docker.sh cleanup    # 清理容器和临时文件
# 可选环境变量:
#   SERVER_PORT=18080           指定端口（默认自动寻找空闲的 TCP+UDP 端口）
#   USE_MOCK=1                  使用 mock 安装脚本，仅快速验证 UI/EasyTier/代理桥（非真实安装）
#   MOCK_DELAY=5                mock 安装脚本模拟耗时秒数
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
NAME="dst-wizard-manual"
IMAGE="dst-no-priv-test:debian12"
STATE_DIR="${DST_WIZARD_TEST_DIR:-/tmp/dst-wizard-manual}"
RELEASE_TAG="${EASYTIER_RELEASE_TAG:-v2.7.2-dmp.1}"
ZIP_URL="${EASYTIER_ZIP_URL:-https://github.com/QEStudio/EasyTier/releases/download/${RELEASE_TAG}/easytier-linux-x86_64-${RELEASE_TAG}.zip}"

log() { printf '[wizard-test] %s\n' "$*"; }
die() { printf '[wizard-test] 错误: %s\n' "$*" >&2; exit 1; }

cleanup_all() {
    docker rm -f "$NAME" >/dev/null 2>&1 || true
    if [[ -d "$STATE_DIR" ]]; then
        docker run --rm -v "$STATE_DIR:/cleanup" debian:12 \
            bash -c 'find /cleanup/home -mindepth 1 -maxdepth 1 -exec rm -rf {} +' >/dev/null 2>&1 || true
        rm -rf "$STATE_DIR"
    fi
}

if [[ "${1:-start}" == "cleanup" || "${1:-start}" == "down" || "${1:-start}" == "stop" ]]; then
    cleanup_all
    log "已清理测试容器和临时目录"
    exit 0
fi

command -v docker >/dev/null || die "需要 docker"
docker info >/dev/null 2>&1 || die "Docker 守护进程不可用"
cleanup_all

if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
    log "构建 Debian 12 测试镜像..."
    docker build -t "$IMAGE" "$ROOT/test"
fi

GATEWAY="$(docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}' 2>/dev/null || true)"
[[ -n "$GATEWAY" ]] || GATEWAY="172.17.0.1"
PORT="${SERVER_PORT:-$(python3 - <<'PY'
import socket
for p in range(18080, 18600):
    ok = True
    for typ in (socket.SOCK_STREAM, socket.SOCK_DGRAM):
        s = socket.socket(socket.AF_INET, typ)
        try:
            s.bind(('0.0.0.0', p))
        except OSError:
            ok = False
        finally:
            s.close()
    if ok:
        print(p)
        break
PY
)}"
[[ -n "$PORT" ]] || die "找不到空闲端口"

mkdir -p "$STATE_DIR/home" "$STATE_DIR/testfiles" "$STATE_DIR/easytier" "$STATE_DIR/extract" "$STATE_DIR/client-state"

log "下载 EasyTier Linux 发布包..."
curl -fsSL "$ZIP_URL" -o "$STATE_DIR/easytier.zip"
unzip -q "$STATE_DIR/easytier.zip" -d "$STATE_DIR/extract"
CORE="$(find "$STATE_DIR/extract" -type f -name easytier-core | head -1)"
CLI="$(find "$STATE_DIR/extract" -type f -name easytier-cli | head -1)"
[[ -n "$CORE" && -n "$CLI" ]] || die "发布包中缺少 easytier-core/easytier-cli"
install -m 0755 "$CORE" "$STATE_DIR/easytier/easytier-core"
install -m 0755 "$CLI" "$STATE_DIR/easytier/easytier-cli"
touch "$STATE_DIR/testfiles/empty.conf"

MOCK_DELAY="${MOCK_DELAY:-5}"
cat > "$STATE_DIR/testfiles/mock.sh" <<MOCK
#!/usr/bin/env bash
set -e
mkdir -p /home/container/dst
echo "[mock] 开始通过向导代理桥下载测试流量..."
sleep $MOCK_DELAY
proxy="\${HTTP_PROXY:-\${http_proxy:-}}"
proxy="\${proxy#http://}"
phost="\${proxy%%:*}"; pport="\${proxy##*:}"
[[ -n "\$phost" && -n "\$pport" ]] || { echo "missing proxy env"; exit 1; }
echo "[mock] 通过代理访问 http://$GATEWAY:$PORT/__public/status"
exec 3<>/dev/tcp/\$phost/\$pport
printf 'GET http://$GATEWAY:$PORT/__public/status HTTP/1.1\\r\\nHost: $GATEWAY:$PORT\\r\\nConnection: close\\r\\n\\r\\n' >&3
resp=\$(timeout 20 cat <&3)
echo "\$resp" | head -c 500; echo
echo "\$resp" | grep -q '"phase"'
echo "[mock] 代理请求成功"
echo "manual-docker-proxy-ok" > /home/container/dst/proxy-check
sleep 2
echo "==>dmp@@ 安装完成 @@dmp<=="
MOCK
chmod +x "$STATE_DIR/testfiles/mock.sh"

if [[ "${USE_MOCK:-0}" == "1" ]]; then
    INSTALL_SCRIPT="/opt/test/mock.sh"
    log "使用 mock 安装脚本（快速验证 UI、EasyTier 出口与代理桥；非真实安装）"
else
    INSTALL_SCRIPT="/repo/install.sh"
    log "使用真实 install.sh（将下载 SteamCMD/DST 等，可能耗时较长）"
fi

CID="$(docker run -d --name "$NAME" --read-only \
  -p "$PORT:$PORT/tcp" -p "$PORT:$PORT/udp" \
  -v "$STATE_DIR/home:/home/container" \
  -v "$STATE_DIR/testfiles:/opt/test:ro" \
  -v "$STATE_DIR/easytier:/opt/easytier:ro" \
  -v "$ROOT:/repo:ro" \
  -e HOME=/home/container \
  -e DST_USE_WIZARD=1 \
  -e SERVER_PORT="$PORT" \
  -e DST_PUBLIC_HOST="$GATEWAY" \
  -e DST_INSTALL_SCRIPT="$INSTALL_SCRIPT" \
  -e DST_INSTALL_CONFIG=/opt/test/empty.conf \
  -e DST_WIZARD_STATE_DIR=/home/container/.dst-wizard \
  -e DST_EASYTIER_DIR=/home/container/easytier \
  -e EASYTIER_CORE_BIN=/opt/easytier/easytier-core \
  -e EASYTIER_CLI_BIN=/opt/easytier/easytier-cli \
  -e DST_WIZARD_MAX_ATTEMPTS=2 \
  "$IMAGE" bash /repo/install.sh)"

TOKEN=""
for _ in $(seq 1 30); do
    sleep 0.5
    TOKEN="$(docker logs "$CID" 2>&1 | sed -n 's/.*\/__dst\/\([0-9a-f]*\)\/.*/\1/p' | head -1 || true)"
    [[ -n "$TOKEN" ]] && break
done
if [[ -z "$TOKEN" ]]; then
    docker logs "$CID" 2>&1 || true
    die "向导未在预期时间启动"
fi

cat <<INFO

============================================================
测试容器已启动: $NAME  （内部 Docker 网关地址: $GATEWAY）
端口: TCP/UDP $PORT

隐藏 Token 页面:
  http://127.0.0.1:$PORT/__dst/$TOKEN/

未授权状态页:
  http://127.0.0.1:$PORT/

建议测试步骤:
1. 浏览器打开“隐藏 Token 页面”。
2. 点击“使用 EasyTier 出口安装”，查看等待客户端页面、警告提示、配置命令。
3. 点击“复制命令”，把 Linux 快速配置命令粘贴到宿主机另一个终端运行；
   客户端会从页面服务下载配置，并单独从 GitHub Release 下载 EasyTier。
4. 客户端连接后页面会自动进入“正在安装”→“安装完成”，可查看实时日志、
   流量统计、最终报告路径，并点击“下载日志”。
5. 如需测试直连模式：先执行下面清理命令，再重新运行本脚本并在页面点击“开始直接安装”。
6. 只想快速看 UI/代理流程而不下载真实 DST：加 USE_MOCK=1 启动。

清理测试环境:
  bash test/start-wizard-docker.sh cleanup
============================================================
INFO
