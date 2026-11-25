//go:build dev

package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/api"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

func TestServeAnswersOverHTTPSAndStopsCleanly(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	dir := t.TempDir()
	keyFile := writeKey(t, testKey, 0o600)
	certFile, tlsKey := filepath.Join(dir, "tls", "cert.pem"), filepath.Join(dir, "tls", "key.pem")
	settings := map[string]string{
		databaseURLVariable: db.CoreURL,
		devKeyVariable:      keyFile,
		certVariable:        certFile,
		tlsKeyVariable:      tlsKey,
		listenVariable:      "127.0.0.1:0",
	}

	outReader, outWriter := io.Pipe()
	term := &terminal{in: bufio.NewReader(strings.NewReader("")), out: outWriter, warn: io.Discard}
	term.readHidden = term.readLine
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- serveCommand(ctx, func(name string) string { return settings[name] }, term)
		_ = outWriter.Close()
	}()

	var address string
	lines := bufio.NewScanner(outReader)
	for lines.Scan() {
		if after, ok := strings.CutPrefix(lines.Text(), "Lanvoy serves https://"); ok {
			address = after
			break
		}
	}
	go func() {
		for lines.Scan() {
		}
	}()
	if address == "" {
		t.Fatalf("serve stopped before serving: %v", <-done)
	}

	// The certificate it made is the one it serves.
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatalf("read the certificate: %v", err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(certPEM)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+address+api.BasePath+"/session", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("ask for the session: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("the session without signing in: %d, want 401", resp.StatusCode)
	}
	if info, err := os.Stat(tlsKey); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the certificate's key: %v, %v; want it readable by its owner only", info.Mode(), err)
	}

	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve stopped with %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not stop within 15 seconds")
	}
}
