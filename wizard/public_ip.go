package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

//go:embed ca-certificates.crt
var embeddedCABundle []byte

var publicIPEndpoints = []string{
	"https://api.ipify.org",
	"https://ifconfig.me/ip",
	"https://ipinfo.io/ip",
	"https://checkip.amazonaws.com",
	"https://api.ip.sb/ip",
}

func isPublicIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return false
	}
	return true
}

func normalizePublicIP(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 64 {
		return ""
	}
	ip := net.ParseIP(s)
	if ip == nil || !isPublicIP(ip) {
		return ""
	}
	return ip.String()
}

func fetchPublicIP(ctx context.Context, client *http.Client, endpoint string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "dst-install-wizard/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil {
		return ""
	}
	return normalizePublicIP(string(body))
}

func detectPublicIP(parent context.Context) string {
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	roots.AppendCertsFromPEM(embeddedCABundle)
	client := &http.Client{
		Timeout: 4 * time.Second,
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			TLSHandshakeTimeout:   2 * time.Second,
			ResponseHeaderTimeout: 2 * time.Second,
			IdleConnTimeout:       2 * time.Second,
			TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		},
	}
	ch := make(chan string, len(publicIPEndpoints))
	for _, endpoint := range publicIPEndpoints {
		go func(u string) {
			ch <- fetchPublicIP(ctx, client, u)
		}(endpoint)
	}
	for range publicIPEndpoints {
		select {
		case ip := <-ch:
			if ip != "" {
				cancel()
				return ip
			}
		case <-ctx.Done():
			return ""
		}
	}
	return ""
}

func normalizeHostInput(h string) string {
	h = strings.TrimSpace(h)
	h = strings.TrimPrefix(h, "http://")
	h = strings.TrimPrefix(h, "https://")
	if idx := strings.LastIndex(h, "/"); idx >= 0 {
		h = h[:idx]
	}
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	return strings.Trim(h, "[]")
}

func (a *App) refreshPublicIP(ctx context.Context) string {
	a.mu.Lock()
	a.publicIPStatus = "detecting"
	a.mu.Unlock()

	ip := detectPublicIP(ctx)

	a.mu.Lock()
	old := a.publicIP
	if ip != "" {
		a.publicIP = ip
		a.publicIPStatus = "detected"
	} else if old != "" {
		a.publicIPStatus = "detected"
	} else {
		a.publicIPStatus = "failed"
	}
	a.mu.Unlock()

	if ip != "" {
		if ip != old {
			a.logf("已识别服务器公网 IP: %s", ip)
		}
	} else if old == "" {
		a.logf("未能自动识别公网 IP，可通过 DST_PUBLIC_HOST 手动指定")
	}
	return ip
}

func (a *App) clientConnectHost(fallback string) string {
	if h := normalizeHostInput(a.cfg.PublicHost); h != "" {
		return h
	}
	a.mu.Lock()
	ip := a.publicIP
	a.mu.Unlock()
	if ip != "" {
		return ip
	}
	return fallback
}
