package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type LocalProxy struct {
	app      *App
	upstream string
	ln       net.Listener
	port     int
	rx       atomic.Uint64
	tx       atomic.Uint64
	stopOnce sync.Once
	wg       sync.WaitGroup

	connsMu sync.Mutex
	conns   map[net.Conn]struct{}
}

func startLocalProxy(app *App, upstream string) (*LocalProxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &LocalProxy{
		app:      app,
		upstream: upstream,
		ln:       ln,
		port:     ln.Addr().(*net.TCPAddr).Port,
		conns:    make(map[net.Conn]struct{}),
	}
	go p.serve()
	return p, nil
}

func (p *LocalProxy) Port() int       { return p.port }
func (p *LocalProxy) RxBytes() uint64 { return p.rx.Load() }
func (p *LocalProxy) TxBytes() uint64 { return p.tx.Load() }

type countingWriter struct {
	w io.Writer
	c *atomic.Uint64
}

func (cw *countingWriter) Write(b []byte) (int, error) {
	n, err := cw.w.Write(b)
	if n > 0 {
		cw.c.Add(uint64(n))
	}
	return n, err
}

func (p *LocalProxy) serve() {
	for {
		conn, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.connsMu.Lock()
		p.conns[conn] = struct{}{}
		p.connsMu.Unlock()
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			defer func() {
				p.connsMu.Lock()
				delete(p.conns, conn)
				p.connsMu.Unlock()
				_ = conn.Close()
			}()
			p.handle(conn)
		}()
	}
}

func (p *LocalProxy) stop() {
	p.stopOnce.Do(func() {
		_ = p.ln.Close()
		p.connsMu.Lock()
		for c := range p.conns {
			_ = c.Close()
		}
		p.connsMu.Unlock()
		done := make(chan struct{})
		go func() {
			p.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	})
}

func (p *LocalProxy) handle(conn net.Conn) {
	br := bufio.NewReader(conn)
	reqLine, err := br.ReadString('\n')
	if err != nil {
		return
	}
	reqLine = strings.TrimRight(reqLine, "\r\n")
	parts := strings.SplitN(reqLine, " ", 3)
	if len(parts) < 2 {
		writeProxyError(conn, 400, "Bad Request")
		return
	}
	method := strings.ToUpper(parts[0])
	target := parts[1]
	var headers []string
	contentLength := int64(0)
	hostHeader := ""
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		headers = append(headers, line)
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "content-length:") {
			v := strings.TrimSpace(line[len("content-length:"):])
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				contentLength = n
			}
		} else if strings.HasPrefix(lower, "host:") {
			hostHeader = strings.TrimSpace(line[len("host:"):])
		}
	}
	if p.app != nil && !p.app.clientConnectedNow() {
		writeProxyError(conn, 502, "EasyTier exit client is not connected")
		return
	}
	if method == "CONNECT" {
		targetHost := target
		if !strings.Contains(targetHost, ":") {
			targetHost += ":443"
		}
		remote, err := dialViaSocks5(p.upstream, targetHost)
		if err != nil {
			writeProxyError(conn, 502, fmt.Sprintf("proxy dial failed: %v", err))
			return
		}
		defer remote.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\nProxy-Agent: dst-wizard\r\n\r\n")
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = io.Copy(&countingWriter{w: remote, c: &p.tx}, br)
			if tc, ok := remote.(*net.TCPConn); ok {
				_ = tc.CloseWrite()
			}
		}()
		_, _ = io.Copy(&countingWriter{w: conn, c: &p.rx}, remote)
		_ = conn.Close()
		_ = remote.Close()
		<-done
		return
	}
	// Plain HTTP proxy request: GET http://host/path HTTP/1.1
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		// Try to recover using Host header.
		host := hostHeader
		if host == "" {
			writeProxyError(conn, 400, "Bad Request")
			return
		}
		u = &url.URL{Scheme: "http", Host: host, Path: target}
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		if strings.EqualFold(u.Scheme, "https") {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	remote, err := dialViaSocks5(p.upstream, host)
	if err != nil {
		writeProxyError(conn, 502, fmt.Sprintf("proxy dial failed: %v", err))
		return
	}
	defer remote.Close()
	reqTarget := u.RequestURI()
	if reqTarget == "" {
		reqTarget = "/"
	}
	var sb strings.Builder
	sb.WriteString(method)
	sb.WriteString(" ")
	sb.WriteString(reqTarget)
	sb.WriteString(" HTTP/1.1\r\n")
	hasHost := false
	for _, h := range headers {
		if strings.HasPrefix(strings.ToLower(h), "proxy-connection:") || strings.HasPrefix(strings.ToLower(h), "proxy-authorization:") {
			continue
		}
		if strings.HasPrefix(strings.ToLower(h), "host:") {
			hasHost = true
		}
		sb.WriteString(h)
		sb.WriteString("\r\n")
	}
	if !hasHost && u.Host != "" {
		sb.WriteString("Host: ")
		sb.WriteString(u.Host)
		sb.WriteString("\r\n")
	}
	sb.WriteString("Connection: close\r\n\r\n")
	headerStr := sb.String()
	if _, err := io.WriteString(&countingWriter{w: remote, c: &p.tx}, headerStr); err != nil {
		return
	}
	if contentLength > 0 {
		_, _ = io.CopyN(&countingWriter{w: remote, c: &p.tx}, br, contentLength)
	}
	_, _ = io.Copy(&countingWriter{w: conn, c: &p.rx}, remote)
}

func writeProxyError(conn net.Conn, code int, msg string) {
	body := msg + "\n"
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", code, httpStatusText(code), len(body), body)
}

func httpStatusText(code int) string {
	switch code {
	case 400:
		return "Bad Request"
	case 502:
		return "Bad Gateway"
	default:
		return "Error"
	}
}

func dialViaSocks5(proxyAddr, target string) (net.Conn, error) {
	return dialViaSocks5Timeout(proxyAddr, target, 5*time.Second)
}

func dialViaSocks5Timeout(proxyAddr, target string, timeout time.Duration) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	portNum, err := strconv.Atoi(portStr)
	if err != nil || portNum < 1 || portNum > 65535 {
		return nil, fmt.Errorf("invalid target port %q", portStr)
	}
	conn, err := net.DialTimeout("tcp", proxyAddr, timeout)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = conn.Close()
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err := conn.Write([]byte{5, 1, 0}); err != nil {
		return nil, err
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return nil, err
	}
	if resp[0] != 5 || resp[1] != 0 {
		return nil, errors.New("SOCKS5 authentication rejected")
	}
	req := []byte{5, 1, 0}
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			req = append(req, 1)
			req = append(req, ip4...)
		} else {
			req = append(req, 4)
			req = append(req, ip.To16()...)
		}
	} else {
		if len(host) > 255 {
			return nil, errors.New("target hostname too long")
		}
		req = append(req, 3, byte(len(host)))
		req = append(req, []byte(host)...)
	}
	var pbuf [2]byte
	binary.BigEndian.PutUint16(pbuf[:], uint16(portNum))
	req = append(req, pbuf[:]...)
	if _, err := conn.Write(req); err != nil {
		return nil, err
	}
	head := make([]byte, 4)
	if _, err := io.ReadFull(conn, head); err != nil {
		return nil, err
	}
	if head[0] != 5 {
		return nil, errors.New("invalid SOCKS5 reply")
	}
	if head[1] != 0 {
		return nil, fmt.Errorf("SOCKS5 connect failed (code %d)", head[1])
	}
	var addrLen int
	switch head[3] {
	case 1:
		addrLen = 4
	case 3:
		one := make([]byte, 1)
		if _, err := io.ReadFull(conn, one); err != nil {
			return nil, err
		}
		addrLen = int(one[0])
	case 4:
		addrLen = 16
	default:
		return nil, errors.New("unsupported SOCKS5 address type")
	}
	if _, err := io.ReadFull(conn, make([]byte, addrLen+2)); err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	ok = true
	return conn, nil
}
