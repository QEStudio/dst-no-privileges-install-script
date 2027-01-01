package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Port            int
	WorkDir         string
	StateDir        string
	InstallScript   string
	EasyTierDir     string
	EasyTierCore    string
	EasyTierCLI     string
	PublicHost      string
	MaxAttempts     int
	AutoExit        bool
	ClientZipURL    string
	GitHubMirror    string
	EasyTierZipURL  string
	EasyTierTag     string
	StateMode       string
	RecoveryTimeout time.Duration
}

func envInt(name string, def int) int {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func envBool(name string, def bool) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(name)))
	if v == "" {
		return def
	}
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return def
}

func trimSlash(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}

func loadWhitelistedConfig(work string) {
	cfgPath := strings.TrimSpace(os.Getenv("DST_INSTALL_CONFIG"))
	if cfgPath == "" {
		cfgPath = filepath.Join(work, "dst-install.conf")
	}
	f, err := os.Open(cfgPath)
	if err != nil {
		return
	}
	defer f.Close()
	allowed := map[string]bool{
		"SERVER_PORT": true, "DST_PUBLIC_HOST": true, "SERVER_IP": true, "PUBLIC_IP": true,
		"GITHUB_MIRROR": true, "EASYTIER_ZIP_URL": true, "EASYTIER_CLIENT_ZIP_URL": true,
		"EASYTIER_RELEASE_TAG": true, "EASYTIER_CORE_BIN": true, "EASYTIER_CLI_BIN": true,
		"DST_WORK_DIR": true, "DST_WIZARD_STATE_DIR": true, "DST_INSTALL_SCRIPT": true,
		"DST_EASYTIER_DIR": true, "DST_WIZARD_MAX_ATTEMPTS": true,
		"DST_WIZARD_AUTO_EXIT": true, "DST_WIZARD_RECOVERY_TIMEOUT": true,
		"HTTP_PROXY": true, "HTTPS_PROXY": true, "ALL_PROXY": true, "NO_PROXY": true,
		"http_proxy": true, "https_proxy": true, "all_proxy": true, "no_proxy": true,
		"DST_PROXY": true,
	}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimSuffix(sc.Text(), "\r"))
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		if !allowed[key] {
			continue
		}
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
}

func loadConfig() Config {
	work := strings.TrimSpace(os.Getenv("DST_WORK_DIR"))
	if work == "" {
		work = "/home/container"
	}
	loadWhitelistedConfig(work)
	if work == "" {
		work = "/home/container"
	}
	stateDir := strings.TrimSpace(os.Getenv("DST_WIZARD_STATE_DIR"))
	if stateDir == "" {
		stateDir = filepath.Join(work, ".dst-wizard")
	}
	etDir := strings.TrimSpace(os.Getenv("DST_EASYTIER_DIR"))
	if etDir == "" {
		etDir = filepath.Join(work, "easytier")
	}
	installScript := strings.TrimSpace(os.Getenv("DST_INSTALL_SCRIPT"))
	if installScript == "" {
		candidates := []string{
			filepath.Join(work, "dst-no-privileges-install-script", "install.sh"),
			"/home/container/install.sh",
		}
		if exe, err := os.Executable(); err == nil {
			dir := filepath.Dir(exe)
			candidates = append([]string{
				filepath.Join(dir, "..", "install.sh"),
				filepath.Join(dir, "install.sh"),
			}, candidates...)
		}
		for _, c := range candidates {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				installScript = c
				break
			}
		}
		if installScript == "" {
			installScript = filepath.Join(work, "dst-no-privileges-install-script", "install.sh")
		}
	}
	base := strings.TrimSpace(os.Getenv("EASYTIER_RELEASE_TAG"))
	if base == "" {
		base = "latest"
	}
	clientZip := strings.TrimSpace(os.Getenv("EASYTIER_CLIENT_ZIP_URL"))
	if clientZip == "" {
		clientZip = strings.TrimSpace(os.Getenv("EASYTIER_ZIP_URL"))
	}
	return Config{
		Port:            envInt("SERVER_PORT", 8080),
		WorkDir:         work,
		StateDir:        stateDir,
		InstallScript:   installScript,
		EasyTierDir:     etDir,
		EasyTierCore:    strings.TrimSpace(os.Getenv("EASYTIER_CORE_BIN")),
		EasyTierCLI:     strings.TrimSpace(os.Getenv("EASYTIER_CLI_BIN")),
		PublicHost:      strings.TrimSpace(firstNonEmpty(os.Getenv("DST_PUBLIC_HOST"), os.Getenv("SERVER_IP"), os.Getenv("PUBLIC_IP"))),
		MaxAttempts:     envInt("DST_WIZARD_MAX_ATTEMPTS", 3),
		AutoExit:        envBool("DST_WIZARD_AUTO_EXIT", false),
		ClientZipURL:    clientZip,
		GitHubMirror:    trimSlash(strings.TrimSpace(os.Getenv("GITHUB_MIRROR"))),
		EasyTierZipURL:  strings.TrimSpace(os.Getenv("EASYTIER_ZIP_URL")),
		EasyTierTag:     base,
		RecoveryTimeout: time.Duration(envInt("DST_WIZARD_RECOVERY_TIMEOUT", 45)) * time.Second,
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
