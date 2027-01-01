package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

func (a *App) setObservedHost(host string) {
	host = sanitizeHost(host)
	if host == "" {
		return
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	a.mu.Lock()
	a.observedHost = host
	a.mu.Unlock()
}

func (a *App) probeHost() string {
	if h := strings.TrimSpace(a.cfg.PublicHost); h != "" {
		h = strings.TrimPrefix(h, "http://")
		h = strings.TrimPrefix(h, "https://")
		if i := strings.IndexByte(h, '/'); i >= 0 {
			h = h[:i]
		}
		if hh, _, err := net.SplitHostPort(h); err == nil {
			h = hh
		}
		return strings.Trim(h, "[]")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.observedHost
}

func (a *App) clientConnectedNow() bool {
	a.mu.Lock()
	et := a.easytier
	a.mu.Unlock()
	if et != nil {
		return et.connected.Load()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.clientConnected
}

func (a *App) isShuttingDown() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.shutdown
}

func (a *App) selectMode(mode string) error {
	if mode != "direct" && mode != "client" {
		return errors.New("未知安装模式")
	}
	a.mu.Lock()
	if a.phase != phaseIdle {
		phase := a.phase
		a.mu.Unlock()
		return fmt.Errorf("当前状态为 %s，不能重复选择安装模式", phase)
	}
	a.snapshotPaths()
	a.mode = mode
	a.errorMsg = ""
	a.attempts = 0
	a.installStartedAt = time.Time{}
	a.installEndedAt = time.Time{}
	a.traffic = TrafficStats{}
	a.finalTraffic = TrafficStats{}
	a.clientConnected = false
	a.easytierReady = false
	a.network = NetworkConfig{}
	a.networkReady = false
	if mode == "direct" {
		a.phase = phaseInstalling
		a.message = "使用服务器网络直接下载安装"
		a.installStartedAt = time.Now()
		a.mu.Unlock()
		a.logf("已选择：使用服务器网络直接下载")
		go a.runDirectFlow()
		return nil
	}
	a.phase = phaseWaitingClient
	a.message = "正在初始化 EasyTier 服务端..."
	a.mu.Unlock()
	a.logf("已选择：使用客户端网络（EasyTier 出口节点下载）")
	go a.runClientFlow()
	return nil
}

func (a *App) triggerInstall() error {
	a.mu.Lock()
	phase := a.phase
	a.mu.Unlock()
	if phase == phaseIdle {
		return errors.New("请先选择网络模式")
	}
	if phase == phaseWaitingClient {
		if !a.clientConnectedNow() {
			a.mu.Lock()
			a.message = "出口客户端尚未连接，请先在客户端运行快速配置脚本"
			a.mu.Unlock()
			return errors.New("出口客户端尚未连接")
		}
		a.logf("收到手动继续触发请求")
		select {
		case a.triggerCh <- struct{}{}:
		default:
		}
		return nil
	}
	if phase == phaseRecovering {
		select {
		case a.triggerCh <- struct{}{}:
		default:
		}
		return nil
	}
	return nil
}

func (a *App) runDirectFlow() {
	a.runInstallAttempts(false)
}

func (a *App) runClientFlow() {
	et := &EasyTierManager{app: a}
	if err := et.start(); err != nil {
		a.startupFailed("初始化 EasyTier 失败: " + err.Error())
		return
	}
	bridge, err := startLocalProxy(a, et.socksAddr)
	if err != nil {
		et.stop()
		a.startupFailed("创建本地代理失败: " + err.Error())
		return
	}
	a.mu.Lock()
	a.easytier = et
	a.bridge = bridge
	a.network = et.network
	a.networkReady = true
	a.easytierReady = true
	a.message = "等待出口客户端连接"
	a.mu.Unlock()
	a.logf("客户端配置文件已生成，等待客户端连接 UDP %d 端口", a.cfg.Port)
	a.logf("客户端加入后将自动开始下载安装")

	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		if a.isShuttingDown() {
			return
		}
		if a.clientConnectedNow() {
			a.mu.Lock()
			if a.phase == phaseWaitingClient {
				a.phase = phaseInstalling
				if a.installStartedAt.IsZero() {
					a.installStartedAt = time.Now()
				}
				a.message = "出口客户端已就绪，开始下载安装"
			}
			a.mu.Unlock()
			a.logf("出口客户端已就绪，开始下载安装")
			a.runInstallAttempts(true)
			return
		}
		select {
		case <-a.triggerCh:
		case <-ticker.C:
		}
	}
}

func (a *App) startupFailed(reason string) {
	a.logf("启动失败: %s", reason)
	a.failAndRollback(reason)
}

func (a *App) setInstallingMessage(msg string) {
	a.mu.Lock()
	if a.phase != phaseSuccess {
		a.phase = phaseInstalling
		a.message = msg
	}
	a.mu.Unlock()
}

func (a *App) runInstallAttempts(useClient bool) {
	for {
		if a.isShuttingDown() {
			return
		}
		if useClient && !a.clientConnectedNow() {
			if !a.recoverClient() {
				return
			}
			continue
		}
		a.mu.Lock()
		if a.phase != phaseInstalling {
			a.phase = phaseInstalling
		}
		if a.installStartedAt.IsZero() {
			a.installStartedAt = time.Now()
		}
		a.mu.Unlock()
		a.logf("开始执行安装脚本: %s（当前连续错误次数 %d/%d）", a.cfg.InstallScript, a.attempts, a.maxAttempts)

		code, reason, canceled := a.runInstallOnce(useClient)
		if canceled || a.isShuttingDown() {
			return
		}
		if code == 0 && reason == "" {
			a.onInstallSuccess()
			return
		}
		if reason == "client_disconnected" {
			if !a.recoverClient() {
				return
			}
			continue
		}
		a.mu.Lock()
		a.attempts++
		attempts := a.attempts
		maxAttempts := a.maxAttempts
		a.phase = phaseRecovering
		a.message = fmt.Sprintf("安装脚本执行失败（退出码 %d），准备重试（%d/%d）", code, attempts, maxAttempts)
		a.errorMsg = fmt.Sprintf("安装脚本退出码 %d", code)
		a.mu.Unlock()
		a.logf("安装脚本执行失败（退出码 %d），连续错误次数 %d/%d", code, attempts, maxAttempts)
		if attempts >= maxAttempts {
			a.failAndRollback(fmt.Sprintf("安装连续失败 %d 次", attempts))
			return
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if a.isShuttingDown() {
				return
			}
			if useClient && !a.clientConnectedNow() {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func (a *App) recoverClient() bool {
	for {
		if a.isShuttingDown() {
			return false
		}
		if a.clientConnectedNow() {
			a.mu.Lock()
			a.attempts = 0
			a.phase = phaseInstalling
			a.errorMsg = ""
			a.message = "出口客户端恢复成功，继续安装"
			a.mu.Unlock()
			a.logf("恢复成功，重置连续错误次数为 0，继续安装")
			return true
		}
		a.mu.Lock()
		a.attempts++
		attempts := a.attempts
		maxAttempts := a.maxAttempts
		a.phase = phaseRecovering
		a.errorMsg = "出口客户端连接中断"
		a.message = fmt.Sprintf("出口客户端已断开，等待重新连接恢复（%d/%d）", attempts, maxAttempts)
		a.mu.Unlock()
		a.logf("出口客户端已断开，进入恢复等待（%d/%d），请重新运行客户端配置脚本", attempts, maxAttempts)
		if attempts >= maxAttempts {
			// Still give the final attempt its full recovery window before rollback.
		}
		timeout := a.cfg.RecoveryTimeout
		if timeout <= 0 {
			timeout = 45 * time.Second
		}
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if a.isShuttingDown() {
				return false
			}
			if a.clientConnectedNow() {
				a.mu.Lock()
				a.attempts = 0
				a.phase = phaseInstalling
				a.errorMsg = ""
				a.message = "出口客户端恢复成功，继续安装"
				a.mu.Unlock()
				a.logf("恢复成功，重置连续错误次数为 0，继续安装")
				return true
			}
			select {
			case <-a.triggerCh:
			case <-time.After(300 * time.Millisecond):
			}
		}
		if attempts >= maxAttempts {
			a.failAndRollback(fmt.Sprintf("出口客户端断开后连续 %d 次恢复失败", attempts))
			return false
		}
	}
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

func buildInstallEnv(useClient bool, proxyPort int) []string {
	env := os.Environ()
	if !useClient {
		env = append(env, "DST_WIZARD_CHILD=1")
		return env
	}
	proxy := fmt.Sprintf("http://127.0.0.1:%d", proxyPort)
	noProxy := "localhost,127.0.0.1,::1"
	filtered := make([]string, 0, len(env)+14)
	for _, kv := range env {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		switch key {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
			"http_proxy", "https_proxy", "all_proxy", "no_proxy", "DST_PROXY":
			continue
		}
		filtered = append(filtered, kv)
	}
	filtered = append(filtered,
		"HTTP_PROXY="+proxy, "HTTPS_PROXY="+proxy, "ALL_PROXY="+proxy,
		"http_proxy="+proxy, "https_proxy="+proxy, "all_proxy="+proxy,
		"DST_PROXY="+proxy,
		"NO_PROXY="+noProxy, "no_proxy="+noProxy,
		"DST_WIZARD_CHILD=1",
	)
	return filtered
}

func killProcessGroup(pid int, sig syscall.Signal) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, sig)
}

func (a *App) runInstallOnce(useClient bool) (int, string, bool) {
	port := 0
	if useClient {
		a.mu.Lock()
		br := a.bridge
		a.mu.Unlock()
		if br == nil {
			return 1, "client_disconnected", false
		}
		port = br.Port()
	}
	env := buildInstallEnv(useClient, port)

	logPath := filepath.Join(a.cfg.StateDir, "install.log")
	_ = os.MkdirAll(a.cfg.StateDir, 0o700)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		a.logf("无法打开安装日志文件: %v", err)
		return 1, "", false
	}
	_, _ = fmt.Fprintf(logFile, "\n===== %s install attempt =====\n", time.Now().Format(time.RFC3339))

	lw := &logWriter{app: a}
	mw := &syncWriter{w: io.MultiWriter(lw, logFile)}
	cmd := exec.Command("bash", a.cfg.InstallScript)
	cmd.Env = env
	if st, err := os.Stat(a.cfg.WorkDir); err == nil && st.IsDir() {
		cmd.Dir = a.cfg.WorkDir
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout = mw
	cmd.Stderr = mw
	if err := cmd.Start(); err != nil {
		lw.flush()
		_ = logFile.Close()
		a.logf("无法启动安装脚本: %v", err)
		return 127, "", false
	}
	pid := cmd.Process.Pid
	a.mu.Lock()
	a.installRunning = true
	a.installPID = pid
	a.installCancel = func() {
		killProcessGroup(pid, syscall.SIGTERM)
	}
	a.mu.Unlock()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	disconnected := false
	canceled := false
	var killAt time.Time
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-waitCh:
			lw.flush()
			_ = logFile.Close()
			a.mu.Lock()
			a.installRunning = false
			a.installPID = 0
			a.installCancel = nil
			a.mu.Unlock()
			code := 0
			if err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					code = ee.ExitCode()
				} else {
					code = -1
				}
			}
			if canceled {
				return code, "", true
			}
			if disconnected {
				return code, "client_disconnected", false
			}
			return code, "", false
		case <-ticker.C:
			if a.isShuttingDown() {
				if killAt.IsZero() {
					canceled = true
					killAt = time.Now()
					killProcessGroup(pid, syscall.SIGTERM)
				}
			} else if useClient && !disconnected && !a.clientConnectedNow() {
				disconnected = true
				killAt = time.Now()
				a.logf("检测到出口客户端断开，终止当前安装进程并进入恢复流程...")
				killProcessGroup(pid, syscall.SIGTERM)
			}
			if !killAt.IsZero() && time.Since(killAt) > 2*time.Second {
				killProcessGroup(pid, syscall.SIGKILL)
			}
		}
	}
}

func (a *App) onInstallSuccess() {
	a.mu.Lock()
	et := a.easytier
	a.mu.Unlock()
	if et != nil {
		if tr, ok := et.queryTraffic(); ok {
			a.setEasyTierTraffic(tr)
		}
	}
	a.mu.Lock()
	a.phase = phaseSuccess
	a.installEndedAt = time.Now()
	a.errorMsg = ""
	a.message = "安装完成"
	final := a.currentTrafficLocked()
	a.finalTraffic = final
	a.traffic = final
	br := a.bridge
	a.mu.Unlock()

	a.logf("安装完成，正在生成最终流量统计与日志报告...")
	a.logf("流量统计: 接收 %d bytes，发送 %d bytes；EasyTier rx=%d tx=%d；代理桥接 rx=%d tx=%d",
		final.RxBytes, final.TxBytes, final.EasyTierRx, final.EasyTierTx, final.BridgeRxBytes, final.BridgeTxBytes)

	if br != nil {
		br.stop()
	}
	if et != nil {
		et.stop()
	}
	a.mu.Lock()
	a.easytier = nil
	a.bridge = nil
	a.clientConnected = false
	a.easytierReady = false
	a.mu.Unlock()

	a.saveReport(phaseSuccess)
	a.writeFinalReportHTML(phaseSuccess)
	reportPath := filepath.Join(a.cfg.StateDir, "report.html")
	logPath := filepath.Join(a.cfg.StateDir, "wizard.log")
	a.logf("最终报告已生成: %s", reportPath)
	a.logf("完整日志: %s", logPath)
	a.logText("==>dmp@@ 安装完成 @@dmp<==", false)
	if a.shouldAutoExit() {
		go func() {
			time.Sleep(1200 * time.Millisecond)
			a.pushDone()
		}()
	} else {
		a.logf("向导保持运行，可在浏览器查看最终页面；按 Ctrl+C 退出")
	}
}

type rollbackTarget struct {
	path    string
	existed bool
}

func (a *App) failAndRollback(reason string) {
	a.logf("安装失败: %s，开始回滚并重置程序状态...", reason)
	a.mu.Lock()
	a.phase = phaseRecovering
	a.message = "安装失败，正在回滚..."
	a.errorMsg = reason
	et := a.easytier
	br := a.bridge
	cancel := a.installCancel
	pristine := make([]rollbackTarget, 0, len(a.preexisting))
	for p, existed := range a.preexisting {
		pristine = append(pristine, rollbackTarget{path: filepath.Join(a.cfg.WorkDir, p), existed: existed})
	}
	a.mu.Unlock()

	if cancel != nil {
		cancel()
		a.mu.Lock()
		killProcessGroup(a.installPID, syscall.SIGKILL)
		a.mu.Unlock()
	}
	if br != nil {
		br.stop()
	}
	if et != nil {
		et.stop()
	}
	// Wait briefly for the killed install process to be reaped.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		running := a.installRunning
		a.mu.Unlock()
		if !running {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	for _, t := range pristine {
		if !t.existed {
			_ = os.RemoveAll(t.path)
		}
	}
	a.mu.Lock()
	if a.logFile != nil {
		_ = a.logFile.Close()
		a.logFile = nil
	}
	stateDir := a.cfg.StateDir
	a.mu.Unlock()
	_ = os.RemoveAll(stateDir)

	a.mu.Lock()
	a.easytier = nil
	a.bridge = nil
	a.phase = phaseIdle
	a.mode = ""
	a.attempts = 0
	a.installStartedAt = time.Time{}
	a.installEndedAt = time.Time{}
	a.clientConnected = false
	a.easytierReady = false
	a.network = NetworkConfig{}
	a.networkReady = false
	a.traffic = TrafficStats{}
	a.finalTraffic = TrafficStats{}
	a.logs = nil
	a.nextLogID = 0
	a.preexisting = nil
	a.snapshotTaken = false
	a.installRunning = false
	a.installPID = 0
	a.installCancel = nil
	a.errorMsg = ""
	a.message = "上次安装失败，已回滚并重置程序状态"
	a.mu.Unlock()

	_ = os.MkdirAll(stateDir, 0o700)
	f, err := os.OpenFile(filepath.Join(stateDir, "wizard.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		a.mu.Lock()
		a.logFile = f
		a.mu.Unlock()
	}
	a.logText("==>dmp@@ 安装失败 @@dmp<==", false)
	a.logf("失败原因: %s", reason)
	a.logf("已回滚安装过程中创建的临时文件并重置程序状态，可重新选择安装模式")
	a.printAccessLink()
	if a.shouldAutoExit() {
		go func() {
			time.Sleep(500 * time.Millisecond)
			a.pushDone()
		}()
	}
}

func (a *App) shutdownAll() {
	a.mu.Lock()
	if a.shutdown {
		a.mu.Unlock()
		return
	}
	a.shutdown = true
	et := a.easytier
	br := a.bridge
	cancel := a.installCancel
	pid := a.installPID
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if pid > 0 {
		killProcessGroup(pid, syscall.SIGTERM)
		time.Sleep(200 * time.Millisecond)
		killProcessGroup(pid, syscall.SIGKILL)
	}
	if br != nil {
		br.stop()
	}
	if et != nil {
		et.stop()
	}
}

func detectLocalIP() string {
	conn, err := net.DialTimeout("udp", "8.8.8.8:80", 2*time.Second)
	if err != nil {
		return "127.0.0.1"
	}
	defer conn.Close()
	if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok && addr.IP != nil {
		return addr.IP.String()
	}
	return "127.0.0.1"
}

func (a *App) publicURLHost() string {
	host := a.cfg.PublicHost
	if host == "" {
		host = detectLocalIP()
	}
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
	return host
}

func (a *App) printAccessLink() {
	a.mu.Lock()
	token := a.token
	a.mu.Unlock()
	link := fmt.Sprintf("http://%s:%d/__dst/%s/", a.publicURLHost(), a.cfg.Port, token)
	a.logf("临时访问地址（隐藏 token，请勿分享）: %s", link)
	a.logf("未授权访问或错误路径仅显示安装状态页")
}
