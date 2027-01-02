# dst-no-privileges-install-script

面向 **Debian 12+ 极简容器** 的《饥荒：联机版》（Don't Starve Together）专用服务器无特权初始化脚本。

脚本假设容器**只有 `/home/container` 可写**：不执行 `apt` / `dpkg --add-architecture`，不安装系统软件包，也不配置 swap、sysctl、防火墙、端口、cron 或 systemd。所有运行时文件、静态工具、SteamCMD 和 DST 服务端都安装到 `/home/container` 下。

## 适用环境

| 要求 | 说明 |
| --- | --- |
| 操作系统 | 仅支持 Debian，主版本号 `>= 12`（从 `/etc/os-release` 判断） |
| CPU 架构 | `x86_64` |
| 执行用户 | `root` |
| 必需目录 | `/home/container` 存在且可写 |
| 必需用户 | `container` 必须已存在（不再要求 `www`） |
| 根文件系统 | 推荐只读；脚本不会依赖写入 `/home/container` 以外的路径 |
| 基础命令 | `tar`、`gzip`、`sha256sum`、`sha1sum`、`dpkg-deb`、`perl`（极简 Debian 容器通常自带） |

## 脚本做什么

1. **环境校验**：检查 root、Debian 12+、x86_64、`/home/container`、`container` 用户和基础命令。
2. **安装静态/兼容工具**：下载并校验 `screen`、`wget`、`jq`、`curl` 到 `/home/container/bin`，在 `/home/container/{screen,wget,jq,curl}` 创建包装入口。
   - `screen` 使用静态/旧 glibc 兼容构建，设置 `SCREENDIR=/home/container/.screen`。
   - `wget`、`curl` 自动使用 `/home/container/ca-certificates.crt`。
3. **准备 i386 运行库**：从 Debian 12 官方仓库下载 `.deb` 并用 `dpkg-deb -x` 解压到 `/home/container/steamcmd/i386-rootfs`，不向系统安装任何包，也不添加 i386 架构。
4. **初始化 SteamCMD**：
   - 下载官方 `steamcmd_linux.tar.gz` 并让新版 SteamCMD 自更新出 `linux64/steamcmd`。
   - 通过 `LD_PRELOAD` 的 `certpreload64.so` 将 SteamCMD 硬编码的 `/etc/ssl` 读取重定向到 `/home/container/steamcmd/i386-rootfs/etc/ssl`，无需写入 `/etc`。
   - 通过同一预加载库将 Breakpad 硬编码的 `/tmp/dumps*` 重定向到 `/home/container/.tmp/dumps*`，适配只读根文件系统。
   - 用 `steamcmd.sh` 包装脚本运行 `linux64/steamcmd`，并同步更新 SteamCMD 的 `.installed` 清单大小/mtime/CRC32/SHA1，避免反复自更新。
   - 执行 `./steamcmd.sh +quit` 验证 SteamCMD 可用。
5. **安装 DST 服务端**：
   - 使用 SteamCMD 匿名安装/更新 app `343050` 到 `/home/container/dst`。
   - 从 Debian 12 `.deb` 解压 `libcurl-gnutls` 及其依赖到 `/home/container/dst/bin64/lib64`。
   - 如果存在面板释放的 `/home/container/dmp_files/luajit`，生成 LuaJIT 启动包装。
6. **修正属主**：将 `/home/container/bin`、`steamcmd`、`dst`、`dmp`、`startup.sh`、CA 证书和 `.screen` 交给 `container:container`。
7. **可选安装 DMP 面板（panel 阶段）**：自动下载面板本体与内置 EasyTier Hub 二进制（SHA256 校验，支持 `GITHUB_MIRROR`/代理）到 `/home/container/dmp/`，并在 `/home/container/startup.sh` 生成启动脚本，安装结束时打印部署指引。详见下文「安装阶段与 DMP 面板」。
8. **可选图形化向导**：设置 `DST_USE_WIZARD=1` 时先启动 `wizard/` 中的 Go + Vue 引导程序，支持服务器直连或 EasyTier 客户端出口节点下载、隐藏 Token 状态页、流量统计和失败回滚。详见 [wizard/README.md](wizard/README.md)。

除面板的 `startup.sh` 外，端口、进程守护等仍由面板负责，本脚本不处理。

## 使用方式

在满足上述条件的容器内以 root 执行：

```bash
bash /path/to/install.sh
```

安装完成时输出：

```text
==>dmp@@ 安装完成 @@dmp<==
```

失败时输出：

```text
==>dmp@@ 安装失败 @@dmp<==
```

脚本可重复执行：已存在的静态工具、i386 运行库、SteamCMD 和 DST 运行库会跳过重复准备，DST 服务端会通过 SteamCMD 校验/更新。

## 一条命令部署

新实例上以 root 执行一条命令即可完成全部部署：

```bash
curl -fsSL https://raw.githubusercontent.com/QEStudio/dst-no-privileges-install-script/main/bootstrap.sh | bash
```

`bootstrap.sh` 会把安装脚本（共 5 个文件，约 6MB）下载到 `/home/container/dst-installer/`，然后以默认全量阶段 `base,game,panel` 执行其中的 `install.sh`；其余资源全部由 `install.sh` 从互联网下载（GitHub Release / Steam CDN / Debian 镜像，面板 `dmp` 与 EasyTier 二进制同样走 `GITHUB_MIRROR` 并做 SHA256 校验）。只装面板等子集时先设置环境变量：

```bash
export DST_INSTALL_STAGES=panel
curl -fsSL https://raw.githubusercontent.com/QEStudio/dst-no-privileges-install-script/main/bootstrap.sh | bash
```

网络需要 GitHub 镜像时（第一条命令里的地址也要拼镜像前缀，同时 export 给后续下载用）：

```bash
export GITHUB_MIRROR=https://ghfast.top/
curl -fsSL https://ghfast.top/https://raw.githubusercontent.com/QEStudio/dst-no-privileges-install-script/main/bootstrap.sh | bash
```

只预置脚本、暂不安装：`export DST_BOOTSTRAP_ONLY_DOWNLOAD=1` 后再运行上面的命令。

前提与 `install.sh` 相同：root、Debian 12+、x86_64、`/home/container` 可写、存在 `container` 用户，基础镜像自带 `curl`/`wget` 与 `tar`。部署完成后别忘了把 `bash /home/container/startup.sh` 加入容器 `start.sh`（见下文），安装结束时脚本也会打印这条指引。

## 安装阶段与 DMP 面板

脚本启动时会引导选择安装阶段（三个阶段可自由组合）：

| 阶段 | 内容 |
| --- | --- |
| `base` | 基础环境：`screen`/`wget`/`jq`/`curl` 静态工具 + i386 运行库 |
| `game` | 游戏本体：SteamCMD 初始化 + DST 服务端（app 343050） |
| `panel` | DMP 面板：面板本体 + 内置 EasyTier Hub 二进制，并生成 `startup.sh` |

- **交互终端运行**：脚本会先打印阶段说明并等待输入，回车 = 全部（`base,game,panel`），也可只输入 `panel` 单独装面板。
- **非交互运行**（管道、图形向导）：默认与旧版本一致，只装 `base,game`；需要面板时先设置环境变量或写入配置：

```bash
DST_INSTALL_STAGES=base,game,panel bash install.sh
# 或只装面板：
DST_INSTALL_STAGES=panel bash install.sh
```

图形化向导（`wizard/run.sh`、`DST_USE_WIZARD=1`）会透传父进程环境变量，所以运行向导前先 `export DST_INSTALL_STAGES=base,game,panel`，向导触发的安装就会同时装上面板。

`panel` 阶段下载的内容（固定在 `install.sh` 顶部，带 SHA256 校验；可用 `PANEL_URL`/`PANEL_SHA256`、`EASYTIER_CORE_URL`/`EASYTIER_CORE_SHA256`、`EASYTIER_CLI_URL`/`EASYTIER_CLI_SHA256` 覆盖，见 `dst-install.conf.example`）：

- 面板本体：`QEStudio/dst-management-platform-api` Release `panel-dmp21` 的 `dmp-linux-amd64` → `/home/container/dmp/dmp`
- EasyTier Hub（魔改版，含每设备密钥设备模式，与原版协议不互通）：`QEStudio/EasyTier` Release `v2.7.2-dmp.2` 的 `easytier-core-linux-x86_64`、`easytier-cli-linux-x86_64` → `/home/container/dmp/easytier-core`、`/home/container/dmp/easytier-cli`

下载先落到临时目录，校验通过后原子替换目标文件；临时目录在脚本退出时自动清理，安装目录保持干净（只有 `dmp/`、`easytier-core`、`easytier-cli` 三个二进制和运行时生成的 `data/`、`panel.log`、`panel.pid`）。

安装结束会打印部署指引，并在项目目录生成 `/home/container/startup.sh`。**请在容器的 `start.sh` 中加入一行**，面板就会随容器启动：

```bash
bash /home/container/startup.sh
```

`startup.sh` 的行为：

- 以 root 被 `start.sh` 拉起时自动切换到 `container` 用户运行；以普通用户执行时直接运行。
- 设置与安装脚本一致的 `HOME`/`TMPDIR`/`PATH`/`XDG_*` 环境，工作目录为 `/home/container`。
- 端口跟随环境变量 `SERVER_PORT`（容器平台注入的映射端口），未设置时依次使用 `PANEL_PORT`、8080。
- 通过 `dmp/panel.pid` 防重复启动；日志写入 `dmp/panel.log`，停止面板执行 `kill $(cat /home/container/dmp/panel.pid)`。
- 也可以随时手动执行 `bash /home/container/startup.sh` 启动面板。

终端太窄导致日志折叠错位时，可以运行仓库根目录的小工具把终端设为很长（默认 2048 列）：

```bash
bash wide-term.sh        # 或自定义：bash wide-term.sh 4096
```


## 代理与镜像源

脚本支持通过**环境变量**或**配置文件**设置代理和下载镜像源。

优先级：**环境变量 > 配置文件 > 内置默认值**。

配置文件默认路径：`/home/container/dst-install.conf`，也可以通过环境变量 `DST_INSTALL_CONFIG=/path/to/conf` 指定。配置文件只解析白名单里的 `KEY=VALUE`，不会执行其中的 shell 代码。

示例配置文件见仓库中的 `dst-install.conf.example`：

```ini
# 通用代理：同时补齐 HTTP_PROXY / HTTPS_PROXY / ALL_PROXY 及小写变量
DST_PROXY=http://user:pass@127.0.0.1:7890

# 也可以分别设置（支持 HTTP/HTTPS/SOCKS5 代理，具体取决于工具）
# HTTP_PROXY=http://127.0.0.1:7890
# HTTPS_PROXY=http://127.0.0.1:7890
# ALL_PROXY=socks5://127.0.0.1:1080
# NO_PROXY=localhost,127.0.0.1,.local

# GitHub 镜像：默认作为前缀拼接到原始 GitHub URL 前
# 也支持模板写法：GITHUB_MIRROR=https://mirror.example.com/?url={url}
GITHUB_MIRROR=https://ghfast.top/

# Debian 镜像：填写 Debian 仓库根地址，脚本会拼接 /pool/main/...
DEBIAN_MIRROR=https://mirrors.tuna.tsinghua.edu.cn/debian

# SteamCMD 压缩包镜像：脚本会拼接 /client/installer/steamcmd_linux.tar.gz
STEAMCMD_MIRROR=https://mirror.example.com/steam

# 或者直接指定 SteamCMD 压缩包的完整 URL（优先级高于 STEAMCMD_MIRROR）
# STEAMCMD_URL=https://example.com/steamcmd_linux.tar.gz

# 单独覆盖四个静态工具的完整下载地址（优先级高于 GITHUB_MIRROR）
# SCREEN_URL=https://example.com/screen
# WGET_URL=https://example.com/wget-1.25.0-linux-x86_64.tar.gz
# JQ_URL=https://example.com/jq-linux-amd64
# CURL_URL=https://example.com/curl-amd64
```

常用环境变量写法：

```bash
DST_PROXY=http://127.0.0.1:7890 \
DEBIAN_MIRROR=https://mirrors.aliyun.com/debian \
GITHUB_MIRROR=https://ghfast.top/ \
bash /path/to/install.sh
```

说明：

- `DST_PROXY` 是便捷变量，会补齐未设置的 `HTTP_PROXY` / `HTTPS_PROXY` / `ALL_PROXY`。
- 标准的 `HTTP_PROXY`、`HTTPS_PROXY`、`ALL_PROXY`、`NO_PROXY` 以及小写形式同样有效；脚本会同步大小写变量，兼容 bootstrap 下载器、curl、wget 和 SteamCMD。
- 配置文件中的代理设置也会被生成的 `curl`、`wget`、`steamcmd.sh` 包装脚本读取，方便面板后续调用。
- 静态工具会做 SHA256 校验；镜像源只改变下载地址，不改变校验值。
- Debian 镜像必须指向仓库根目录，例如 `https://mirrors.tuna.tsinghua.edu.cn/debian`，不能带 `/pool/main`。
- SteamCMD 的 DST 服务端内容（app `343050`）通过 SteamCMD 自身的协议下载，没有简单的静态文件镜像 URL；设置代理后 SteamCMD 的 HTTP/HTTPS 流量会走代理。`STEAMCMD_URL` / `STEAMCMD_MIRROR` 只影响 `steamcmd_linux.tar.gz` 的下载。
- 如果代理使用自签名 CA 做 HTTPS 中间人解密，bootstrap 静态下载器内置的根证书不会信任该 CA；需要使用正常 HTTPS 代理隧道，或重新构建 `bootstrap/fetch-linux-amd64` 并内置对应 CA。

## 目录结构

```text
/ ├── install.sh                     主安装脚本
├── bootstrap/
│   ├── fetch-linux-amd64            静态 Go HTTPS 下载器（内置 CA）
│   ├── fetch.go                     下载器源码
│   └── ca-certificates.crt          下载器内置根证书
├── lib/
│   ├── certpreload.c                LD_PRELOAD 重定向源码
│   └── certpreload64.so             预编译 x86_64 动态库
├── wizard/                          Go + Vue 图形化安装向导（EasyTier 客户端出口）
├── wide-term.sh                     把终端宽度设为很长的2048列小工具
├── bootstrap.sh                     一条命令部署入口（下载脚本并执行安装）
├── test/
│   └── Dockerfile                   Debian 12 测试镜像
├── dst-install.conf.example         代理/镜像配置示例
└── README.md
```

安装后的 `/home/container` 主要结构：

```text
/home/container/
├── bin/                             静态工具及隐藏的真实二进制
├── screen, wget, jq, curl           独立普通包装文件（不使用软链接/硬链接）
├── ca-certificates.crt              从 Debian ca-certificates 包提取的 CA
├── steamcmd/
│   ├── steamcmd.sh                  包装脚本
│   ├── linux64/steamcmd             SteamCMD 主体
│   ├── i386-rootfs/                 SteamCMD 所需 i386 运行库与 CA
│   └── certpreload64.so             /etc/ssl 与 /tmp/dumps 重定向
├── dst/                             DST 服务端（app 343050）
├── dmp/                             DMP面板与EasyTier Hub二进制（panel阶段）
│   ├── dmp                           面板本体
│   ├── easytier-core / easytier-cli  EasyTier Hub 二进制
│   └── data/                         面板运行时数据（首次启动生成）
├── startup.sh                       面板启动脚本（需在start.sh中引用）
├── .screen/                         screen 会话目录
└── .tmp/                            临时目录
```

## Docker 测试

测试镜像基于 `debian:12`，创建 `container`(uid 1001) 及 `/home/container`：

```bash
cd test
docker build -t dst-no-priv-test:debian12 .

mkdir -p /tmp/dst-install/home/container
docker run --rm --read-only \
  -v /tmp/dst-install/home/container:/home/container \
  -v "$PWD/..:/repo:ro" \
  dst-no-priv-test:debian12 bash /repo/install.sh
```

`--read-only` 用于验证脚本在根文件系统不可写、仅 `/home/container` 可写的环境下也能完成安装。完整安装需要从 Steam 下载约数 GB 的 DST 服务端文件。

### 手动测试图形化向导（Docker）

可以一键启动一个只读 Debian 12 测试容器，默认运行真实 `install.sh`，通过向导完成实际安装流程（会下载 SteamCMD、运行库和数 GB 的 DST 服务端）：

```bash
bash test/start-wizard-docker.sh
```

脚本会打印隐藏 Token 页面地址，保持容器运行供手工测试。按页面提示点击安装模式并运行快速配置命令即可。测试完成后清理：

```bash
bash test/start-wizard-docker.sh cleanup
```

只想快速验证 UI、EasyTier 出口和代理桥而不下载真实 DST 时，使用 mock 模式：

```bash
USE_MOCK=1 bash test/start-wizard-docker.sh
```

## 注意事项

- 脚本依赖 Debian 12 的软件包版本通配（如 `libc6_2.36-*`、`libstdc++6_12.*` 等）；若未来 Debian 12 仓库版本变化导致找不到匹配包，需更新 `install.sh` 中的正则。
- 静态工具的下载地址与 SHA256 固定在 `install.sh` 顶部；面板与 EasyTier Hub 的下载地址与 SHA256 同样固定在顶部，升级版本时需同时更新 Release 与校验值。
- 面板阶段下载的 EasyTier 是 QEStudio 魔改版（`v2.7.2-dmp.2`，含每设备密钥设备模式），必须与该面板配套使用，不能与原版 EasyTier 互联；旧 Release `v2.7.2-dmp.1` 的 zip 不含设备模式，不要使用。
- 不要把 SteamCMD 二进制本身打补丁来修改 `/etc/ssl` 路径，否则自更新校验会导致重复下载；本项目使用 `LD_PRELOAD` 重定向。
- 安装产物不使用软链接或硬链接：包装脚本是独立普通文件，运行库/游戏目录中的链接会物化为真实文件，避免存储后端或同步工具导致链接失效。

## 图形化安装向导

仓库新增 `wizard/`：

- Go 静态后端内嵌 Vue 3 页面和 Linux/Windows 客户端配置脚本。
- 临时服务使用 `SERVER_PORT`：TCP 提供隐藏 Token 页面，UDP 供 EasyTier 客户端连接并作为下载出口。
- 未授权访问或错误路径只展示“饥荒服务器正在安装”状态页（开始时间、时长、状态、EasyTier 流量概览）。
- 支持服务器网络直连或 EasyTier 客户端出口下载；客户端主程序从 `QEStudio/EasyTier` Release/镜像单独下载，不由临时服务托管。
- 启动时自动识别服务器公网 IP（结果用于访问链接和客户端 EasyTier 配置，页面显示并可手动点击刷新）；显式设置 `DST_PUBLIC_HOST` 时优先使用该值。
- 支持客户端断线恢复、安装失败重试、恢复成功重置错误计数、连续失败回滚并重置状态，以及最终流量统计和完整日志报告。

```bash
# 运行图形化向导
bash wizard/run.sh

# 或通过 install.sh 启动
DST_USE_WIZARD=1 bash install.sh
```

完整说明见 [wizard/README.md](wizard/README.md)。
