package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

func setTerminalWide() {
	_ = os.Setenv("COLUMNS", "2048")
	outInfo, err := os.Stdout.Stat()
	if err != nil || outInfo.Mode()&os.ModeCharDevice == 0 {
		return
	}
	cmd := exec.Command("stty", "cols", "2048")
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if tty, ttyErr := os.OpenFile("/dev/tty", os.O_RDWR, 0); ttyErr == nil {
			cmd2 := exec.Command("stty", "-F", "/dev/tty", "cols", "2048")
			cmd2.Stdin = tty
			cmd2.Stdout = tty
			cmd2.Stderr = tty
			_ = cmd2.Run()
			_ = tty.Close()
		}
	}
}

func main() {
	setTerminalWide()
	cfg := loadConfig()
	app, err := newApp(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "初始化向导失败: %v\n", err)
		os.Exit(1)
	}
	defer app.close()

	if err := app.startHTTP(); err != nil {
		app.logf("启动临时 HTTP 服务失败: %v", err)
		os.Exit(1)
	}

	app.logf("饥荒服务器图形化安装向导已启动")
	app.logf("已尝试将终端宽度设置为宽屏模式 (COLUMNS=2048)")
	app.logf("临时页面监听 TCP :%d，EasyTier 使用 UDP :%d", cfg.Port, cfg.Port)
	app.logf("安装脚本: %s", cfg.InstallScript)
	app.logf("正在识别服务器公网 IP ...")
	app.refreshPublicIP(context.Background())
	app.printAccessLink()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		app.logf("收到退出信号，正在停止向导与子进程...")
		app.shutdownAll()
		app.pushDone()
	}()

	<-app.done
	app.shutdownAll()
	app.stopHTTP()
	app.logf("向导已退出")
}
