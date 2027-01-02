# DST 图形化安装向导（Go + Vue）

`wizard/` 是 `dst-no-privileges-install-script` 内置的可选图形化安装入口。它使用 Go 单文件静态后端（内嵌 Vue 3 前端与控制脚本），在安装期间临时通过 `SERVER_PORT` 提供隐藏 Token 页面，并支持通过 EasyTier 让客户端成为下载流量出口。

原有 `install.sh` 默认行为不变；需要图形化安装时运行本向导，或使用 `DST_USE_WIZARD=1 bash install.sh`。

## 功能

- 启动时尝试把终端宽度设为 2048 列（`COLUMNS=2048` + `stty cols 2048`），安装日志仍实时输出到当前终端。
- 在 `SERVER_PORT` 同时监听：
  - **TCP**：临时 HTTP 页面与 API
  - **UDP**：EasyTier 服务端监听端口
- 隐藏随机路径 `/__dst/<随机token>/`，Token 链接打印在终端；未授权或错误路径只显示“饥荒服务器正在安装”状态页，包含安装开始时间、安装时长、当前状态与 EasyTier 流量概览。
- 两种安装模式：
  1. **服务器网络直连**：直接运行 `install.sh`，沿用服务器环境中的代理/镜像配置。
  2. **客户端网络（EasyTier）**：
     - 服务器端以 `no_tun = true` 运行 `easytier-core`，启用本地 SOCKS5 portal，并设置 `exit_nodes = [客户端虚拟 IP]`。
     - 启动时自动识别服务器公网 IP（用于访问链接和客户端配置中的 EasyTier 节点地址），页面等待页显示公网 IP 并支持点击刷新；设置 `DST_PUBLIC_HOST` 可手动覆盖。
    - 生成 EasyTier 客户端配置，页面提供 Linux / Windows 快速配置命令与独立配置文件/脚本链接。
     - 客户端脚本只从临时服务获取**配置文件与脚本**；EasyTier 主程序由客户端脚本从 `QEStudio/EasyTier` 的 GitHub Release 或镜像单独下载，**不由临时服务托管**。首次下载后会缓存在客户端临时目录，重复运行直接复用已缓存的 `easytier-core`，不会重新查询 Release 或重复下载压缩包。
     - 客户端连接后页面显示就绪并自动开始安装；也支持手动点击“重新检查 / 继续触发安装”。
     - 安装脚本通过向导内置的本地 HTTP 代理桥接（`127.0.0.1:<随机端口>`）→ EasyTier SOCKS5 → 客户端出口节点下载，`HTTP_PROXY` / `HTTPS_PROXY` / `ALL_PROXY` / `DST_PROXY` 会传给安装脚本及其子进程。
     - 向导通过 EasyTier peer 列表 + 经出口节点访问自身状态页的健康探测判断客户端是否在线。
     - 页面持续显示安装状态、开始时间、安装时长、连续错误次数、日志以及 EasyTier/代理桥接流量。
     - 安装完成生成最终流量统计、`report.json`、`report.html` 与完整日志。
- 失败恢复状态机：
  - 出口客户端断开时立即终止当前安装进程并进入恢复等待；客户端恢复连接后重置连续错误次数为 0 并继续安装（`install.sh` 可重复执行）。
  - 安装脚本非零退出会重试，连续失败达到上限后回滚。
  - 恢复超时或连续失败达到 `DST_WIZARD_MAX_ATTEMPTS`（默认 3）时判定失败并回滚：停止 EasyTier 与代理、删除安装前不存在但安装过程中创建的 `bin/steamcmd/dst/...` 等路径、清理临时状态并重置为初始待选择状态。安装前已存在的目录/文件不会被删除。

## 运行

```bash
# 直接运行向导（需要 root，与 install.sh 要求一致）
bash wizard/run.sh

# 或者通过 install.sh 启动向导
DST_USE_WIZARD=1 bash install.sh
```

`wizard/run.sh` 会使用仓库内的预编译静态二进制 `dst-install-wizard-linux-amd64`；如果不存在且本机有 Go，会自动重新构建。

默认安装完成后向导保持运行，便于浏览器查看最终页面；按 `Ctrl+C` 退出。如果是自动化执行，可设置：

```bash
DST_WIZARD_AUTO_EXIT=1 bash wizard/run.sh
```

## 环境变量

| 变量 | 说明 |
| --- | --- |
| `SERVER_PORT` | 临时 HTTP(TCP) 与 EasyTier(UDP) 使用的端口；未设置时默认 8080 |
| `DST_PUBLIC_HOST` / `SERVER_IP` / `PUBLIC_IP` | 终端打印访问链接与出口健康探测使用的服务器公网 IP/域名；未设置时终端链接尝试探测本机出口 IP。页面通过实际访问的 Host 生成客户端配置，因此浏览器用公网 IP 打开 Token 链接时客户端配置会使用该公网地址 |
| `DST_INSTALL_SCRIPT` | 要执行的安装脚本路径；默认优先查找 `../install.sh` |
| `DST_WORK_DIR` | 容器可写目录，默认 `/home/container` |
| `DST_WIZARD_STATE_DIR` | 向导状态/报告/日志目录，默认 `/home/container/.dst-wizard` |
| `DST_EASYTIER_DIR` | 服务端 EasyTier 文件目录，默认 `/home/container/easytier` |
| `EASYTIER_CORE_BIN` / `EASYTIER_CLI_BIN` | 使用已经准备好的 `easytier-core` / `easytier-cli` 路径（便于在发布页建立前测试） |
| `EASYTIER_ZIP_URL` / `EASYTIER_CLIENT_ZIP_URL` | 直接指定 EasyTier 压缩包 URL；前者也用于服务端下载，后者作为客户端命令/脚本的默认下载地址提示 |
| `EASYTIER_RELEASE_TAG` | 使用 `QEStudio/EasyTier` 的指定 Release tag，默认 `latest` |
| `GITHUB_MIRROR` | GitHub 镜像前缀或 `{url}` 模板，适用于 Release API 与下载地址 |
| `DST_WIZARD_MAX_ATTEMPTS` | 连续失败/恢复尝试上限，默认 3 |
| `DST_WIZARD_RECOVERY_TIMEOUT` | 单次等待客户端恢复的秒数，默认 45 |
| `DST_WIZARD_AUTO_EXIT` | 完成/回滚后是否自动退出，默认 false（保持页面运行） |
| `DST_INSTALL_CONFIG` | 安装配置路径，默认 `/home/container/dst-install.conf`；向导会读取白名单中的向导/EasyTier/代理/镜像配置 |

### EasyTier Release 约定

服务端和客户端脚本默认通过 GitHub API 查找 `QEStudio/EasyTier` Release 中的压缩包：

- Linux 服务端/客户端：`easytier-linux-x86_64-*.zip`（客户端 aarch64 为 `easytier-linux-aarch64-*.zip`），zip 内包含 `easytier-core`（服务端还需要 `easytier-cli`）。
- Windows 客户端：`easytier-windows-x86_64-*.zip`，zip 内包含 `easytier-core.exe`。

魔改版已发布：`https://github.com/QEStudio/EasyTier/releases/tag/v2.7.2-dmp.1`，默认 `latest` 会自动获取该 Release。也可以指定版本或使用本地构建产物测试：

```bash
# 使用指定 Release tag
EASYTIER_RELEASE_TAG=v2.7.2-dmp.1 bash wizard/run.sh

# 方式 A：直接使用 easytier-fork 构建产物
EASYTIER_CORE_BIN=/path/to/easytier-core \
EASYTIER_CLI_BIN=/path/to/easytier-cli \
SERVER_PORT=8080 DST_PUBLIC_HOST=<服务器公网IP> \
bash wizard/run.sh

# 方式 B：指定 zip 下载地址
EASYTIER_ZIP_URL=https://example.com/easytier-linux-x86_64-v2.7.2-dmp.1.zip bash wizard/run.sh
```

服务端 EasyTier 使用 `no_tun + socks5_proxy + exit_nodes`，客户端配置使用 `no_tun + enable_exit_node`，因此两端都不需要 TUN/root 特权。

## 客户端快速配置

向导页面会生成带隐藏 Token 的客户端配置链接与脚本链接：

- Linux：`client/setup-client.sh`，依赖 `bash`、`curl` 或 `wget`、`unzip` 或 `python3`。
- Windows：`client/setup-client.ps1`，使用系统自带 PowerShell 与 `Expand-Archive`。

脚本会提示用户**不要断开网络、不要休眠/关机/停止脚本**，下载配置后在前台运行 EasyTier；用户停止客户端会导致服务器进入恢复流程。

Windows 脚本以 UTF-8 with BOM 保存，兼容 Windows PowerShell 5.1；已在 Windows 10（2GB 内存虚拟机、PowerShell 5.1）中验证配置/脚本下载、EasyTier 独立下载、出口节点连接及代理流量转发。

## 文件结构

```text
wizard/
├── dst-install-wizard-linux-amd64   预编译静态 Go 后端（已嵌入 web/ 与 client/）
├── run.sh                           启动脚本
├── go.mod
├── main.go / config.go / state.go  入口、配置与状态
├── flow.go                         安装流程、重试恢复、回滚
├── easytier.go                     EasyTier 服务端配置、启动、探测与流量统计
├── proxy.go                        本地 HTTP 代理 → EasyTier SOCKS5 桥接
├── web.go / assets.go              HTTP 路由、隐藏 Token 与嵌入资源
├── web/
│   ├── index.html                  Vue 3 主页面
│   ├── app.js                      Vue 前端逻辑
│   ├── style.css
│   ├── vue.global.prod.js          Vue 3 生产版运行时
│   └── blocked.html                未授权访问状态页
└── client/
    ├── setup-client.sh             Linux 客户端快速配置
    └── setup-client.ps1            Windows 客户端快速配置
```

## 构建

```bash
cd wizard
go vet ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o dst-install-wizard-linux-amd64 .
```

前端不需要额外构建步骤，Vue 3 运行时已作为静态文件嵌入 Go 二进制。
