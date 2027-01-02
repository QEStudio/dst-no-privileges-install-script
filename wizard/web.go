package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (a *App) startHTTP() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/", a.handleHTTP)
	addr := fmt.Sprintf("0.0.0.0:%d", a.cfg.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("无法监听 TCP %s: %w", addr, err)
	}
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	a.mu.Lock()
	a.httpServer = srv
	a.mu.Unlock()
	go func() {
		err := srv.Serve(ln)
		if err != nil && err != http.ErrServerClosed {
			a.logf("HTTP 临时服务退出: %v", err)
		}
	}()
	return nil
}

func (a *App) stopHTTP() {
	a.mu.Lock()
	srv := a.httpServer
	a.mu.Unlock()
	if srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func (a *App) handleHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/__public/status" {
		a.handlePublicStatus(w, r)
		return
	}
	if strings.HasPrefix(path, "/__dst/") {
		rest := strings.TrimPrefix(path, "/__dst/")
		seg := rest
		sub := ""
		hasSlash := false
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			seg = rest[:i]
			sub = rest[i+1:]
			hasSlash = true
		}
		a.mu.Lock()
		token := a.token
		a.mu.Unlock()
		if subtle.ConstantTimeCompare([]byte(seg), []byte(token)) == 1 {
			if !hasSlash {
				http.Redirect(w, r, "/__dst/"+seg+"/", http.StatusTemporaryRedirect)
				return
			}
			a.handleAuthed(w, r, sub)
			return
		}
	}
	a.serveBlocked(w, r)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *App) handlePublicStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, a.publicState())
}

func (a *App) serveBlocked(w http.ResponseWriter, r *http.Request) {
	data, err := embeddedAssets.ReadFile("web/blocked.html")
	if err != nil {
		http.Error(w, "饥荒服务器正在安装", http.StatusOK)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (a *App) serveEmbeddedFile(w http.ResponseWriter, path, contentType string) {
	data, err := embeddedAssets.ReadFile(path)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.Header().Set("Cache-Control", "no-store")
	if strings.HasSuffix(path, ".sh") || strings.HasSuffix(path, ".ps1") {
		w.Header().Set("Content-Disposition", "inline; filename=\""+strings.TrimPrefix(path, "client/")+"\"")
	}
	_, _ = w.Write(data)
}

func (a *App) handleAuthed(w http.ResponseWriter, r *http.Request, sub string) {
	switch sub {
	case "", "index.html":
		a.serveEmbeddedFile(w, "web/index.html", "text/html; charset=utf-8")
	case "app.js":
		a.serveEmbeddedFile(w, "web/app.js", "application/javascript; charset=utf-8")
	case "style.css":
		a.serveEmbeddedFile(w, "web/style.css", "text/css; charset=utf-8")
	case "vue.global.prod.js":
		a.serveEmbeddedFile(w, "web/vue.global.prod.js", "application/javascript; charset=utf-8")
	case "api/state":
		writeJSON(w, http.StatusOK, a.fullState())
	case "api/logs":
		seq := int64(0)
		if s := r.URL.Query().Get("since"); s != "" {
			if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 0 {
				seq = n
			}
		}
		lines, next := a.logsSince(seq)
		writeJSON(w, http.StatusOK, map[string]any{"lines": lines, "next": next})
	case "api/logs/download":
		lines, _ := a.logsSince(0)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=\"dst-install-wizard.log\"")
		w.Header().Set("Cache-Control", "no-store")
		for _, line := range lines {
			_, _ = fmt.Fprintln(w, line.Text)
		}
	case "api/select":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		var req struct {
			Mode string `json:"mode"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "无效请求"})
			return
		}
		if err := a.selectMode(req.Mode); err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "state": a.fullState()})
			return
		}
		writeJSON(w, http.StatusOK, a.fullState())
	case "api/trigger":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		if err := a.triggerInstall(); err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "state": a.fullState()})
			return
		}
		writeJSON(w, http.StatusOK, a.fullState())
	case "api/refresh-public-ip":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		a.refreshPublicIP(r.Context())
		writeJSON(w, http.StatusOK, a.fullState())
	case "client/easytier-client.toml", "api/client-config":
		a.mu.Lock()
		et := a.easytier
		a.mu.Unlock()
		if et == nil {
			http.Error(w, "EasyTier 尚未初始化", http.StatusServiceUnavailable)
			return
		}
		host := a.clientConnectHost(r.Host)
		a.setObservedHost(host)
		toml := et.clientConfigTOML(host)
		w.Header().Set("Content-Type", "application/toml; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Disposition", "inline; filename=\"easytier-client.toml\"")
		_, _ = w.Write([]byte(toml))
	case "client/setup-client.sh":
		a.serveEmbeddedFile(w, "client/setup-client.sh", "text/x-shellscript; charset=utf-8")
	case "client/setup-client.ps1":
		a.serveEmbeddedFile(w, "client/setup-client.ps1", "text/plain; charset=utf-8")
	default:
		http.NotFound(w, r)
	}
}
