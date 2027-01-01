package main

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type EasyTierManager struct {
	app *App

	core string
	cli  string

	serverConfigPath string
	network          NetworkConfig

	cmd     *exec.Cmd
	cmdDone chan error
	exited  chan struct{}

	rpcAddr   string
	socksAddr string

	connected atomic.Bool
	stopping  atomic.Bool
	stopCh    chan struct{}
	doneCh    chan struct{}
	stopOnce  sync.Once
}

func freeTCPPort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func mirrorURL(mirror, raw string) string {
	mirror = trimSlash(strings.TrimSpace(mirror))
	if mirror == "" {
		return raw
	}
	if strings.Contains(mirror, "{url}") {
		return strings.ReplaceAll(mirror, "{url}", raw)
	}
	return mirror + "/" + raw
}

func httpClientWithProxy() *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
	}
	return &http.Client{Transport: tr}
}

func (m *EasyTierManager) ensureBinaries() error {
	cfg := m.app.cfg
	if cfg.EasyTierCore != "" && cfg.EasyTierCLI != "" {
		if isExecutable(cfg.EasyTierCore) && isExecutable(cfg.EasyTierCLI) {
			m.core = cfg.EasyTierCore
			m.cli = cfg.EasyTierCLI
			m.app.logf("使用环境变量指定的 EasyTier: %s", m.core)
			return nil
		}
		return fmt.Errorf("EASYTIER_CORE_BIN/EASYTIER_CLI_BIN 指定的文件不可执行")
	}
	corePath := filepath.Join(cfg.EasyTierDir, "easytier-core")
	cliPath := filepath.Join(cfg.EasyTierDir, "easytier-cli")
	if isExecutable(corePath) && isExecutable(cliPath) {
		m.core = corePath
		m.cli = cliPath
		m.app.logf("使用已存在的 EasyTier: %s", corePath)
		return nil
	}
	m.app.logf("未找到 EasyTier 服务端程序，正在从 QEStudio/EasyTier 发布页下载...")
	if err := m.downloadEasyTier(); err != nil {
		return fmt.Errorf("下载 EasyTier 失败: %w", err)
	}
	if !isExecutable(corePath) || !isExecutable(cliPath) {
		return errors.New("EasyTier 下载完成但缺少 easytier-core/easytier-cli")
	}
	m.core = corePath
	m.cli = cliPath
	return nil
}

func isExecutable(path string) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() || st.Mode().Perm()&0o111 == 0 {
		return false
	}
	return true
}

type githubRelease struct {
	Assets []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

func (m *EasyTierManager) downloadEasyTier() error {
	cfg := m.app.cfg
	zipURL := cfg.EasyTierZipURL
	if zipURL == "" {
		tag := cfg.EasyTierTag
		if tag == "" {
			tag = "latest"
		}
		apiURL := "https://api.github.com/repos/QEStudio/EasyTier/releases/latest"
		if tag != "latest" {
			apiURL = "https://api.github.com/repos/QEStudio/EasyTier/releases/tags/" + url.PathEscape(tag)
		}
		apiURL = mirrorURL(cfg.GitHubMirror, apiURL)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "dst-install-wizard")
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := httpClientWithProxy().Do(req)
		if err != nil {
			return fmt.Errorf("查询 GitHub Release 失败: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return fmt.Errorf("查询 GitHub Release 返回 %s: %s", resp.Status, strings.TrimSpace(string(body)))
		}
		var rel githubRelease
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rel); err != nil {
			return fmt.Errorf("解析 GitHub Release 失败: %w", err)
		}
		re := regexp.MustCompile(`(?i)^easytier-linux-x86_64(?:-.*)?\.zip$`)
		for _, asset := range rel.Assets {
			if re.MatchString(asset.Name) && asset.BrowserDownloadURL != "" {
				zipURL = mirrorURL(cfg.GitHubMirror, asset.BrowserDownloadURL)
				m.app.logf("找到 EasyTier 发布包: %s", asset.Name)
				break
			}
		}
		if zipURL == "" {
			names := make([]string, 0, len(rel.Assets))
			for _, a := range rel.Assets {
				names = append(names, a.Name)
			}
			return fmt.Errorf("Release 中未找到 easytier-linux-x86_64*.zip（现有: %s）", strings.Join(names, ", "))
		}
	}
	if err := os.MkdirAll(cfg.EasyTierDir, 0o755); err != nil {
		return err
	}
	zipPath := filepath.Join(cfg.StateDir, "easytier-linux-x86_64.zip")
	m.app.logf("下载 EasyTier: %s", zipURL)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, zipURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "dst-install-wizard")
	resp, err := httpClientWithProxy().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载返回 %s", resp.Status)
	}
	tmp := zipPath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, zipPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return extractEasyTierZip(zipPath, cfg.EasyTierDir)
}

func extractEasyTierZip(zipPath, destDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	found := map[string]bool{}
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() {
			continue
		}
		base := filepath.Base(zf.Name)
		if base != "easytier-core" && base != "easytier-cli" {
			continue
		}
		if found[base] {
			continue
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		out := filepath.Join(destDir, base)
		tmp := out + ".tmp"
		f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			rc.Close()
			return err
		}
		_, copyErr := io.Copy(f, rc)
		rc.Close()
		closeErr := f.Close()
		if copyErr != nil {
			_ = os.Remove(tmp)
			return copyErr
		}
		if closeErr != nil {
			_ = os.Remove(tmp)
			return closeErr
		}
		if err := os.Chmod(tmp, 0o755); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, out); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		found[base] = true
	}
	if !found["easytier-core"] || !found["easytier-cli"] {
		return fmt.Errorf("压缩包内缺少 easytier-core/easytier-cli (找到: core=%v cli=%v)", found["easytier-core"], found["easytier-cli"])
	}
	return nil
}

func setEnvOverrides(env []string, kv ...string) []string {
	for i := 0; i+1 < len(kv); i += 2 {
		key, val := kv[i], kv[i+1]
		prefix := key + "="
		replaced := false
		for j, e := range env {
			if strings.HasPrefix(e, prefix) {
				env[j] = prefix + val
				replaced = true
			}
		}
		if !replaced {
			env = append(env, prefix+val)
		}
	}
	return env
}

func cleanETEnv() []string {
	out := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "ET_") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func (m *EasyTierManager) cliOutput(args ...string) (string, error) {
	full := append([]string{"-p", m.rpcAddr, "-o", "json"}, args...)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.cli, full...)
	cmd.Env = cleanETEnv()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (m *EasyTierManager) start() error {
	if err := m.ensureBinaries(); err != nil {
		return err
	}
	cfg := m.app.cfg
	rpcPort, err := freeTCPPort()
	if err != nil {
		return err
	}
	socksPort, err := freeTCPPort()
	if err != nil {
		return err
	}
	// Avoid accidentally allocating the same port twice.
	for socksPort == rpcPort {
		socksPort, err = freeTCPPort()
		if err != nil {
			return err
		}
	}
	m.rpcAddr = fmt.Sprintf("127.0.0.1:%d", rpcPort)
	m.socksAddr = fmt.Sprintf("127.0.0.1:%d", socksPort)
	third := 20 + (time.Now().UnixNano() % 200)
	if third < 1 || third > 250 {
		third = 66
	}
	subnet := fmt.Sprintf("10.%d.%d.0/24", 66, third)
	serverIP := fmt.Sprintf("10.66.%d.1", third)
	clientIP := fmt.Sprintf("10.66.%d.2", third)
	netName := "dst-" + randomHex(4)
	netSecret := randomHex(16)
	m.network = NetworkConfig{
		Name:      netName,
		Secret:    netSecret,
		ServerIP:  serverIP,
		ClientIP:  clientIP,
		Subnet:    subnet,
		UDPPort:   cfg.Port,
		RPCPort:   rpcPort,
		SocksPort: socksPort,
	}
	m.serverConfigPath = filepath.Join(cfg.StateDir, "easytier-server.toml")
	serverTOML := fmt.Sprintf(`instance_name = "dst-wizard-server"
ipv4 = "%s/24"
listeners = ["udp://0.0.0.0:%d"]
exit_nodes = ["%s"]
socks5_proxy = "socks5://127.0.0.1:%d"

[network_identity]
network_name = "%s"
network_secret = "%s"

[flags]
no_tun = true
enable_encryption = true
bind_device = false
`, serverIP, cfg.Port, clientIP, socksPort, netName, netSecret)
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(m.serverConfigPath, []byte(serverTOML), 0o600); err != nil {
		return err
	}
	m.app.mu.Lock()
	m.app.network = m.network
	m.app.networkReady = true
	m.app.easytier = m
	m.app.mu.Unlock()

	m.app.logf("启动 EasyTier 服务端: UDP :%d, 虚拟网段 %s, 出口节点 %s", cfg.Port, subnet, clientIP)
	etStateDir := filepath.Join(cfg.StateDir, "easytier-server-state")
	_ = os.MkdirAll(etStateDir, 0o700)
	tmpDir := filepath.Join(cfg.WorkDir, ".tmp")
	_ = os.MkdirAll(tmpDir, 0o755)
	cmd := exec.Command(m.core, "-c", m.serverConfigPath, "-r", m.rpcAddr, "--state-dir", etStateDir, "--file-log-level", "off")
	cmd.Env = setEnvOverrides(cleanETEnv(), "HOME", cfg.WorkDir, "TMPDIR", tmpDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	lw := &prefixedLineWriter{app: m.app, prefix: "[easytier] "}
	cmd.Stdout = lw
	cmd.Stderr = lw
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 EasyTier 失败: %w", err)
	}
	m.cmd = cmd
	m.cmdDone = make(chan error, 1)
	m.exited = make(chan struct{})
	go func() {
		err := cmd.Wait()
		lw.flush()
		m.cmdDone <- err
		close(m.exited)
	}()
	// Wait for the local RPC portal to come up.
	deadline := time.Now().Add(20 * time.Second)
	for {
		select {
		case <-m.exited:
			err := <-m.cmdDone
			m.cmdDone <- err
			return fmt.Errorf("EasyTier 提前退出: %v", err)
		default:
		}
		if _, err := m.cliOutput("node"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			m.killProcess()
			return errors.New("等待 EasyTier RPC 就绪超时")
		}
		time.Sleep(300 * time.Millisecond)
	}
	m.stopCh = make(chan struct{})
	m.doneCh = make(chan struct{})
	go m.monitor()
	m.app.logf("EasyTier 服务端已就绪，等待客户端作为出口节点连接 UDP :%d", cfg.Port)
	return nil
}

type prefixedLineWriter struct {
	app    *App
	prefix string
	mu     sync.Mutex
	buf    strings.Builder
}

func (w *prefixedLineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	for {
		s := w.buf.String()
		idx := strings.IndexByte(s, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimRight(s[:idx], "\r")
		w.buf.Reset()
		w.buf.WriteString(s[idx+1:])
		if line != "" {
			w.app.logText(w.prefix+line, false)
		}
	}
	return len(p), nil
}

func (w *prefixedLineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf.Len() > 0 {
		line := strings.TrimRight(w.buf.String(), "\r\n")
		w.buf.Reset()
		if line != "" {
			w.app.logText(w.prefix+line, false)
		}
	}
}

func (m *EasyTierManager) monitor() {
	defer close(m.doneCh)
	peerTicker := time.NewTicker(1 * time.Second)
	statsTicker := time.NewTicker(2 * time.Second)
	defer peerTicker.Stop()
	defer statsTicker.Stop()
	lastConnected := false
	for {
		select {
		case <-m.stopCh:
			return
		case <-peerTicker.C:
			conn := m.queryClientConnected()
			if conn && !m.probeExit() {
				conn = false
			}
			if conn != lastConnected {
				lastConnected = conn
				m.connected.Store(conn)
				m.app.setClientConnected(conn)
				if conn {
					m.app.logf("出口客户端已连接: %s", m.network.ClientIP)
				} else {
					m.app.logf("出口客户端连接已断开")
				}
			}
			select {
			case <-m.exited:
				m.app.logf("EasyTier 服务端进程已退出")
				m.connected.Store(false)
				m.app.setClientConnected(false)
				return
			default:
			}
		case <-statsTicker.C:
			if !m.connected.Load() {
				continue
			}
			if tr, ok := m.queryTraffic(); ok {
				m.app.setEasyTierTraffic(tr)
			}
		}
	}
}

func (m *EasyTierManager) probeExit() bool {
	host := m.app.probeHost()
	if host == "" {
		return true
	}
	host = strings.Trim(host, "[]")
	target := net.JoinHostPort(host, strconv.Itoa(m.app.cfg.Port))
	conn, err := dialViaSocks5Timeout(m.socksAddr, target, 1800*time.Millisecond)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	req := fmt.Sprintf("HEAD /__public/status HTTP/1.0\r\nHost: %s\r\nConnection: close\r\n\r\n", host)
	if _, err := io.WriteString(conn, req); err != nil {
		return false
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		return false
	}
	return strings.Contains(line, " 200 ")
}

func (m *EasyTierManager) queryClientConnected() bool {
	out, err := m.cliOutput("peer", "list")
	if err != nil {
		return false
	}
	var peers []map[string]any
	if err := json.Unmarshal([]byte(out), &peers); err != nil {
		// Fallback: string search for the client virtual IP.
		return strings.Contains(out, m.network.ClientIP)
	}
	for _, p := range peers {
		for _, key := range []string{"ipv4", "ip", "cidr"} {
			v, ok := p[key].(string)
			if !ok {
				continue
			}
			v = strings.TrimSpace(strings.Split(v, "/")[0])
			if v == m.network.ClientIP {
				return true
			}
		}
	}
	return false
}

func (m *EasyTierManager) queryTraffic() (TrafficStats, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.cli, "-p", m.rpcAddr, "stats")
	cmd.Env = cleanETEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return TrafficStats{}, false
	}
	vals := map[string]uint64{}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 4 {
			continue
		}
		name := strings.TrimSpace(parts[1])
		valStr := strings.TrimSpace(parts[2])
		if name == "" || strings.Contains(name, "Metric Name") || strings.Contains(name, "---") {
			continue
		}
		if v, ok := parseHumanBytes(valStr); ok {
			vals[name] = v
		}
	}
	choose := func(names ...string) uint64 {
		for _, n := range names {
			if v := vals[n]; v > 0 {
				return v
			}
		}
		return 0
	}
	t := TrafficStats{
		EasyTierRx:     choose("traffic_bytes_rx", "traffic_bytes_self_rx", "traffic_bytes_forwarded"),
		EasyTierTx:     choose("traffic_bytes_tx", "traffic_bytes_self_tx"),
		EasyTierRxPkts: choose("traffic_packets_rx", "traffic_packets_self_rx"),
		EasyTierTxPkts: choose("traffic_packets_tx", "traffic_packets_self_tx"),
	}
	return t, true
}

func parseHumanBytes(s string) (uint64, bool) {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, ",", "")
	if s == "" || s == "-" {
		return 0, false
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return 0, false
	}
	num, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, false
	}
	mult := float64(1)
	if len(fields) > 1 {
		switch strings.ToLower(fields[1]) {
		case "b", "bytes":
			mult = 1
		case "kib", "kb":
			mult = 1024
		case "mib", "mb":
			mult = 1024 * 1024
		case "gib", "gb":
			mult = 1024 * 1024 * 1024
		case "tib", "tb":
			mult = 1024 * 1024 * 1024 * 1024
		default:
			mult = 1
		}
	}
	if num < 0 {
		return 0, false
	}
	return uint64(num * mult), true
}

func (m *EasyTierManager) killProcess() {
	if m.cmd == nil || m.cmd.Process == nil {
		return
	}
	pid := m.cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	time.Sleep(300 * time.Millisecond)
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

func (m *EasyTierManager) stop() {
	m.stopOnce.Do(func() {
		m.stopping.Store(true)
		if m.stopCh != nil {
			close(m.stopCh)
			select {
			case <-m.doneCh:
			case <-time.After(1500 * time.Millisecond):
			}
		}
		m.killProcess()
		if m.cmdDone != nil {
			select {
			case <-m.cmdDone:
			case <-time.After(3 * time.Second):
			}
		}
	})
}

func (m *EasyTierManager) clientConfigTOML(serverHost string) string {
	host := sanitizeHost(serverHost)
	host = strings.TrimPrefix(host, "http://")
	host = strings.TrimPrefix(host, "https://")
	if idx := strings.LastIndex(host, "/"); idx >= 0 {
		host = host[:idx]
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	uri := fmt.Sprintf("udp://%s:%d", host, m.network.UDPPort)
	return fmt.Sprintf(`instance_name = "dst-client-exit"
ipv4 = "%s/24"
listeners = []
exit_nodes = []

[network_identity]
network_name = "%s"
network_secret = "%s"

[[peer]]
uri = "%s"

[flags]
no_tun = true
enable_exit_node = true
enable_encryption = true
bind_device = false
`, m.network.ClientIP, m.network.Name, m.network.Secret, uri)
}

func sanitizeHost(h string) string {
	h = strings.TrimSpace(h)
	var b strings.Builder
	for _, r := range h {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '.' || r == '-' || r == ':' || r == '[' || r == ']' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
