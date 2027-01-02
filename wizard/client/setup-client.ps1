# Quick EasyTier exit-node client setup for Windows.
# Downloads the server-provided client config from the temporary wizard URL,
# then separately downloads the EasyTier core binary from the GitHub release
# or configured mirror, and runs it in the foreground.
param(
    [Parameter(Mandatory=$true)][string]$ConfigUrl,
    [string]$ZipUrl = $env:EASYTIER_ZIP_URL,
    [string]$GithubMirror = $env:GITHUB_MIRROR,
    [string]$ReleaseTag = $env:EASYTIER_RELEASE_TAG
)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
if (-not $ReleaseTag) { $ReleaseTag = 'latest' }

function Fail([string]$msg) {
    Write-Host "[dst-client] 错误: $msg" -ForegroundColor Red
    exit 1
}
function Log([string]$msg) {
    Write-Host "[dst-client] $msg" -ForegroundColor Cyan
}
function MirrorUrl([string]$raw) {
    if (-not $GithubMirror) { return $raw }
    $m = $GithubMirror.TrimEnd('/')
    if ($m.Contains('{url}')) { return $m.Replace('{url}', $raw) }
    return $m + '/' + $raw
}
function DownloadFile([string]$url, [string]$dest, [bool]$noProxy = $false) {
    try {
        if ($noProxy) {
            $req = [System.Net.HttpWebRequest]::Create($url)
            $req.Proxy = $null
            $req.Timeout = 120000
            $req.UserAgent = 'dst-install-wizard-client'
            $resp = $req.GetResponse()
            try {
                $in = $resp.GetResponseStream()
                $out = [System.IO.File]::Create($dest)
                try { $in.CopyTo($out) } finally { $out.Close() }
            } finally { $resp.Close() }
        } else {
            Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $dest -Headers @{ 'User-Agent' = 'dst-install-wizard-client' }
        }
    } catch {
        Fail "下载失败 $url : $($_.Exception.Message)"
    }
}

$arch = 'x86_64'
try {
    $osArch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()
    if ($osArch -eq 'Arm64') { $arch = 'arm64' }
} catch { }

$work = Join-Path $env:TEMP ("dst-easytier-client-" + [System.Security.Principal.WindowsIdentity]::GetCurrent().User.Value)
New-Item -ItemType Directory -Force -Path $work | Out-Null
$config = Join-Path $work 'easytier-client.toml'
$zip = Join-Path $work 'easytier-client.zip'

Write-Host @"
========================================================================
EasyTier 出口客户端即将启动。
请保持本窗口与网络运行：
  - 不要断开互联网
  - 不要休眠、待机或关机
  - 不要关闭本窗口或停止脚本
否则服务器下载会中断并进入恢复流程。
========================================================================
"@ -ForegroundColor Yellow

Log "从临时服务下载客户端配置: $ConfigUrl"
DownloadFile $ConfigUrl $config $true
if (-not (Test-Path $config) -or (Get-Item $config).Length -eq 0) { Fail '客户端配置下载失败' }
$cfgText = Get-Content -Raw -Encoding UTF8 $config
if ($cfgText -notmatch '\[network_identity\]') { Fail '客户端配置内容异常' }
if ($cfgText -notmatch '\[\[peer\]\]') { Fail '客户端配置缺少 peer' }

if (-not $ZipUrl) {
    if ($ReleaseTag -eq 'latest') {
        $apiUrl = 'https://api.github.com/repos/QEStudio/EasyTier/releases/latest'
    } else {
        $apiUrl = "https://api.github.com/repos/QEStudio/EasyTier/releases/tags/$ReleaseTag"
    }
    $apiUrl = MirrorUrl $apiUrl
    Log "查询 EasyTier 发布信息: $apiUrl"
    $apiJsonPath = Join-Path $work 'release.json'
    DownloadFile $apiUrl $apiJsonPath $false
    try {
        $rel = Get-Content -Raw -Encoding UTF8 $apiJsonPath | ConvertFrom-Json
        $asset = $rel.assets | Where-Object { $_.name -match "^easytier-windows-$arch(?:-.*)?\.zip$" } | Select-Object -First 1
        if ($asset) { $ZipUrl = $asset.browser_download_url }
    } catch { }
    if (-not $ZipUrl) { Fail "Release 中未找到 easytier-windows-$arch 压缩包；可用 EASYTIER_ZIP_URL 指定" }
    $ZipUrl = MirrorUrl $ZipUrl
}

Log "下载 EasyTier 客户端程序: $ZipUrl"
DownloadFile $ZipUrl $zip $false
if (-not (Test-Path $zip) -or (Get-Item $zip).Length -eq 0) { Fail 'EasyTier 主程序下载失败' }

$extract = Join-Path $work 'extract'
if (Test-Path $extract) { Remove-Item -Recurse -Force $extract }
New-Item -ItemType Directory -Force -Path $extract | Out-Null
try { Expand-Archive -Path $zip -DestinationPath $extract -Force }
catch { Fail "解压 EasyTier 失败: $($_.Exception.Message)" }
$core = Get-ChildItem -Path $extract -Recurse -File -Filter 'easytier-core.exe' | Select-Object -First 1
if (-not $core) { Fail 'EasyTier 压缩包中未找到 easytier-core.exe' }
$coreDest = Join-Path $work 'easytier-core.exe'
Copy-Item -Force $core.FullName $coreDest
Log 'EasyTier 客户端已加载配置，开始连接服务器并作为出口节点运行'
Log '按 Ctrl+C 可停止客户端（停止后服务器会尝试恢复）'
$stateDir = Join-Path $work 'state'
New-Item -ItemType Directory -Force -Path $stateDir | Out-Null
& $coreDest -c $config --state-dir $stateDir --file-log-level off
