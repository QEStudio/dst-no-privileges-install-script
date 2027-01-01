// fetch is a tiny static HTTPS downloader used to bootstrap the install script
// on minimal Debian containers where curl/wget and system CA certificates may
// not be installed.
package main

import (
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

//go:embed ca-certificates.crt
var caPEM []byte

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintf(os.Stderr, "usage: %s <url> <output-file>\n", os.Args[0])
		os.Exit(2)
	}
	url := os.Args[1]
	out := os.Args[2]

	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		fmt.Fprintln(os.Stderr, "fetch: failed to load embedded CA certificates")
		os.Exit(1)
	}

	client := &http.Client{
		Timeout: 30 * time.Minute,
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ResponseHeaderTimeout: 60 * time.Second,
			TLSHandshakeTimeout:   30 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		},
	}

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch: invalid url: %v\n", err)
		os.Exit(1)
	}
	req.Header.Set("User-Agent", "dst-no-privileges-install-script/1.0")

	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "fetch: %s: HTTP %s\n", url, resp.Status)
		os.Exit(1)
	}

	if dir := filepath.Dir(out); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "fetch: mkdir %s: %v\n", dir, err)
			os.Exit(1)
		}
	}

	tmp := out + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fetch: create %s: %v\n", tmp, err)
		os.Exit(1)
	}
	n, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		fmt.Fprintf(os.Stderr, "fetch: download %s: %v\n", url, copyErr)
		os.Exit(1)
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		fmt.Fprintf(os.Stderr, "fetch: write %s: %v\n", out, closeErr)
		os.Exit(1)
	}
	if err := os.Rename(tmp, out); err != nil {
		_ = os.Remove(tmp)
		fmt.Fprintf(os.Stderr, "fetch: rename %s: %v\n", out, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "fetched %d bytes: %s\n", n, url)
}
