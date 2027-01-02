package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	phaseIdle          = "idle"
	phaseWaitingClient = "waiting_client"
	phaseInstalling    = "installing"
	phaseRecovering    = "recovering"
	phaseSuccess       = "success"
	phaseFailed        = "failed"
)

type TrafficStats struct {
	RxBytes        uint64 `json:"rx_bytes"`
	TxBytes        uint64 `json:"tx_bytes"`
	RxPackets      uint64 `json:"rx_packets"`
	TxPackets      uint64 `json:"tx_packets"`
	BridgeRxBytes  uint64 `json:"bridge_rx_bytes"`
	BridgeTxBytes  uint64 `json:"bridge_tx_bytes"`
	EasyTierRx     uint64 `json:"easytier_rx_bytes"`
	EasyTierTx     uint64 `json:"easytier_tx_bytes"`
	EasyTierRxPkts uint64 `json:"easytier_rx_packets"`
	EasyTierTxPkts uint64 `json:"easytier_tx_packets"`
}

type NetworkConfig struct {
	Name         string `json:"name"`
	Secret       string `json:"secret"`
	ServerIP     string `json:"server_ip"`
	ClientIP     string `json:"client_ip"`
	Subnet       string `json:"subnet"`
	UDPPort      int    `json:"udp_port"`
	RPCPort      int    `json:"rpc_port"`
	SocksPort    int    `json:"socks_port"`
	ProxyPort    int    `json:"proxy_port"`
	ServerConfig string `json:"-"`
	ClientConfig string `json:"-"`
}

type LogLine struct {
	Seq  int64  `json:"seq"`
	Text string `json:"text"`
}

type App struct {
	mu sync.Mutex

	cfg      Config
	phase    string
	mode     string
	token    string
	errorMsg string
	message  string

	startedAt        time.Time
	installStartedAt time.Time
	installEndedAt   time.Time
	attempts         int
	maxAttempts      int

	clientConnected bool
	easytierReady   bool
	observedHost    string
	publicIP        string
	publicIPStatus  string
	network         NetworkConfig
	networkReady    bool

	traffic      TrafficStats
	finalTraffic TrafficStats
	easytier     *EasyTierManager
	bridge       *LocalProxy

	logs      []LogLine
	nextLogID int64
	logFile   *os.File
	logMu     sync.Mutex

	installRunning bool
	installPID     int
	installCancel  func()
	installGen     int
	installDone    chan struct{}

	preexisting   map[string]bool
	snapshotTaken bool

	monitorStop chan struct{}
	monitorDone chan struct{}
	triggerCh   chan struct{}

	httpServer *http.Server
	done       chan struct{}
	doneClosed bool
	autoExit   bool
	shutdown   bool
}

func newApp(cfg Config) (*App, error) {
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, err
	}
	logPath := filepath.Join(cfg.StateDir, "wizard.log")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	a := &App{
		cfg:            cfg,
		phase:          phaseIdle,
		token:          randomToken(24),
		startedAt:      time.Now(),
		maxAttempts:    cfg.MaxAttempts,
		logFile:        f,
		done:           make(chan struct{}),
		triggerCh:      make(chan struct{}, 1),
		autoExit:       cfg.AutoExit,
		publicIPStatus: "detecting",
	}
	return a, nil
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		fallback := time.Now().UnixNano()
		return fmt.Sprintf("%x%x", fallback, os.Getpid())
	}
	return hex.EncodeToString(b)
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func (a *App) close() {
	a.mu.Lock()
	if a.logFile != nil {
		_ = a.logFile.Close()
		a.logFile = nil
	}
	a.mu.Unlock()
}

func (a *App) logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	a.logText(msg, true)
}

func (a *App) logText(msg string, prefix bool) {
	if prefix {
		msg = fmt.Sprintf("[dst-wizard %s] %s", time.Now().Format("15:04:05"), msg)
	}
	fmt.Fprintln(os.Stdout, msg)

	a.mu.Lock()
	id := a.nextLogID
	a.nextLogID++
	a.logs = append(a.logs, LogLine{Seq: id, Text: msg})
	if len(a.logs) > 5000 {
		a.logs = append([]LogLine(nil), a.logs[len(a.logs)-5000:]...)
	}
	f := a.logFile
	a.mu.Unlock()

	if f != nil {
		a.logMu.Lock()
		_, _ = f.WriteString(msg + "\n")
		a.logMu.Unlock()
	}
}

func (a *App) setPhaseLocked(phase, msg string) {
	a.phase = phase
	if msg != "" {
		a.message = msg
	}
}

func (a *App) snapshotPaths() {
	if a.snapshotTaken {
		return
	}
	a.snapshotTaken = true
	paths := []string{
		"bin", "steamcmd", "dst", "screen", "wget", "jq", "curl",
		"ca-certificates.crt", ".tmp", "Steam", ".cache", ".config",
		".local", ".screen", "dmp_files", "easytier",
	}
	a.preexisting = make(map[string]bool, len(paths))
	for _, p := range paths {
		if _, err := os.Lstat(filepath.Join(a.cfg.WorkDir, p)); err == nil {
			a.preexisting[p] = true
		} else {
			a.preexisting[p] = false
		}
	}
}

type logWriter struct {
	app *App
	mu  sync.Mutex
	buf strings.Builder
}

func (w *logWriter) Write(p []byte) (int, error) {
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
		w.app.logText(line, false)
	}
	return len(p), nil
}

func (w *logWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf.Len() > 0 {
		line := strings.TrimRight(w.buf.String(), "\r\n")
		w.buf.Reset()
		w.app.logText(line, false)
	}
}

func (a *App) pushDone() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.doneClosed {
		a.doneClosed = true
		close(a.done)
	}
}

func (a *App) shouldAutoExit() bool {
	return a.autoExit
}

func (a *App) publicState() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.publicStateLocked()
}

func (a *App) publicStateLocked() map[string]any {
	now := time.Now()
	elapsedBase := a.startedAt
	if !a.installStartedAt.IsZero() {
		elapsedBase = a.installStartedAt
	}
	elapsed := int64(now.Sub(elapsedBase).Seconds())
	if elapsed < 0 {
		elapsed = 0
	}
	installElapsed := int64(0)
	if !a.installStartedAt.IsZero() {
		end := now
		if !a.installEndedAt.IsZero() {
			end = a.installEndedAt
		}
		installElapsed = int64(end.Sub(a.installStartedAt).Seconds())
		if installElapsed < 0 {
			installElapsed = 0
		}
	}
	publicIP := a.publicIP
	publicIPStatus := a.publicIPStatus
	if publicIP == "" {
		if h := normalizeHostInput(a.cfg.PublicHost); h != "" {
			publicIP = h
			publicIPStatus = "config"
		}
	}
	if publicIPStatus == "" {
		publicIPStatus = "detecting"
	}
	m := map[string]any{
		"phase":              a.phase,
		"public_ip":          publicIP,
		"public_ip_status":   publicIPStatus,
		"mode":               a.mode,
		"message":            a.message,
		"error":              a.errorMsg,
		"attempts":           a.attempts,
		"max_attempts":       a.maxAttempts,
		"started_at":         a.startedAt.Format(time.RFC3339),
		"install_started_at": "",
		"install_ended_at":   "",
		"elapsed_seconds":    elapsed,
		"install_elapsed":    installElapsed,
		"install_started":    !a.installStartedAt.IsZero(),
		"client_connected":   a.clientConnected,
		"easytier_ready":     a.easytierReady,
		"traffic":            a.currentTrafficLocked(),
		"final_traffic":      a.finalTraffic,
		"server_port":        a.cfg.Port,
	}
	if !a.installStartedAt.IsZero() {
		m["install_started_at"] = a.installStartedAt.Format(time.RFC3339)
	}
	if !a.installEndedAt.IsZero() {
		m["install_ended_at"] = a.installEndedAt.Format(time.RFC3339)
	}
	return m
}

func (a *App) currentTrafficLocked() TrafficStats {
	t := a.traffic
	if a.bridge != nil {
		t.BridgeRxBytes = a.bridge.RxBytes()
		t.BridgeTxBytes = a.bridge.TxBytes()
		t.RxBytes = t.EasyTierRx
		t.TxBytes = t.EasyTierTx
		t.RxPackets = t.EasyTierRxPkts
		t.TxPackets = t.EasyTierTxPkts
		if t.BridgeRxBytes > t.RxBytes {
			t.RxBytes = t.BridgeRxBytes
		}
		if t.BridgeTxBytes > t.TxBytes {
			t.TxBytes = t.BridgeTxBytes
		}
	}
	return t
}

func (a *App) setClientConnected(v bool) {
	a.mu.Lock()
	a.clientConnected = v
	a.mu.Unlock()
}

func (a *App) setEasyTierTraffic(t TrafficStats) {
	a.mu.Lock()
	a.traffic.EasyTierRx = t.EasyTierRx
	a.traffic.EasyTierTx = t.EasyTierTx
	a.traffic.EasyTierRxPkts = t.EasyTierRxPkts
	a.traffic.EasyTierTxPkts = t.EasyTierTxPkts
	a.mu.Unlock()
}

func (a *App) fullState() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.publicStateLocked()
	m["network"] = a.network
	m["client_zip_url"] = a.cfg.ClientZipURL
	m["github_mirror"] = a.cfg.GitHubMirror
	m["install_script"] = a.cfg.InstallScript
	m["state_dir"] = a.cfg.StateDir
	m["report_json"] = filepath.Join(a.cfg.StateDir, "report.json")
	m["report_html"] = filepath.Join(a.cfg.StateDir, "report.html")
	m["log_file"] = filepath.Join(a.cfg.StateDir, "wizard.log")
	m["install_log"] = filepath.Join(a.cfg.StateDir, "install.log")
	return m
}

func (a *App) logsSince(seq int64) ([]LogLine, int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]LogLine, 0, len(a.logs))
	for _, line := range a.logs {
		if line.Seq >= seq {
			out = append(out, line)
		}
	}
	return out, a.nextLogID
}

func (a *App) saveReport(phase string) {
	a.mu.Lock()
	report := map[string]any{
		"phase":              phase,
		"mode":               a.mode,
		"started_at":         a.startedAt.Format(time.RFC3339),
		"install_started_at": formatTime(a.installStartedAt),
		"install_ended_at":   formatTime(a.installEndedAt),
		"attempts":           a.attempts,
		"client_connected":   a.clientConnected,
		"traffic":            a.finalTraffic,
		"network":            a.network,
		"error":              a.errorMsg,
		"message":            a.message,
		"logs":               append([]LogLine(nil), a.logs...),
	}
	a.mu.Unlock()
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(a.cfg.StateDir, 0o700)
	_ = os.WriteFile(filepath.Join(a.cfg.StateDir, "report.json"), data, 0o600)
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

func (a *App) writeFinalReportHTML(phase string) {
	a.mu.Lock()
	report := map[string]any{
		"phase":              phase,
		"mode":               a.mode,
		"started_at":         a.startedAt.Format(time.RFC3339),
		"install_started_at": formatTime(a.installStartedAt),
		"install_ended_at":   formatTime(a.installEndedAt),
		"attempts":           a.attempts,
		"traffic":            a.finalTraffic,
		"error":              a.errorMsg,
		"logs":               append([]LogLine(nil), a.logs...),
	}
	a.mu.Unlock()
	payload, _ := json.Marshal(report)
	encoded := base64.StdEncoding.EncodeToString(payload)
	html := `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>DST 安装报告</title>
<style>body{background:#0f172a;color:#e2e8f0;font:15px/1.6 system-ui,sans-serif;padding:24px;max-width:1100px;margin:auto}pre{background:#020617;padding:16px;border-radius:8px;overflow:auto;white-space:pre-wrap}.stat{display:inline-block;margin:8px 20px 8px 0;padding:10px 14px;background:#1e293b;border-radius:8px}</style>
<h1>饥荒服务器安装报告</h1><div id="summary"></div><h2>日志</h2><pre id="logs"></pre>
<script>const r=JSON.parse(atob("` + encoded + `"));document.getElementById('summary').innerHTML='<div class="stat">状态: '+r.phase+'</div><div class="stat">模式: '+r.mode+'</div><div class="stat">接收流量: '+((r.traffic&&r.traffic.rx_bytes)||0)+' bytes</div><div class="stat">发送流量: '+((r.traffic&&r.traffic.tx_bytes)||0)+' bytes</div><div class="stat">开始: '+(r.install_started_at||r.started_at)+'</div>';document.getElementById('logs').textContent=(r.logs||[]).map(x=>x.text).join('\n');</script></html>`
	_ = os.WriteFile(filepath.Join(a.cfg.StateDir, "report.html"), []byte(html), 0o600)
}
