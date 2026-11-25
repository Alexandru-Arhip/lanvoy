//go:build dev

package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/tlscert"
)

// certificate loads the certificate Lanvoy serves. When both files are
// missing, a development build makes a self-signed one for this computer;
// step 2's setup does the same on the Lanvoy machine.
func certificate(certFile, keyFile string, warn io.Writer) (tls.Certificate, error) {
	if certFile == "" || keyFile == "" {
		return tls.Certificate{}, fmt.Errorf("%s and %s must both be set", certVariable, tlsKeyVariable)
	}
	_, certErr := os.Stat(certFile)
	_, keyErr := os.Stat(keyFile)
	if errors.Is(certErr, fs.ErrNotExist) && errors.Is(keyErr, fs.ErrNotExist) {
		certPEM, keyPEM, err := tlscert.Generate([]string{"localhost", "127.0.0.1", "::1"}, time.Now())
		if err != nil {
			return tls.Certificate{}, err
		}
		if err := os.MkdirAll(filepath.Dir(certFile), 0o700); err != nil {
			return tls.Certificate{}, err
		}
		if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
			return tls.Certificate{}, err
		}
		if err := os.WriteFile(certFile, certPEM, 0o644); err != nil { //nolint:gosec // A certificate is public.
			return tls.Certificate{}, err
		}
		_, _ = fmt.Fprintf(warn, "lanvoy: development build: made a self-signed certificate in %s; the browser asks once to trust it\n", certFile)
	}
	return tls.LoadX509KeyPair(certFile, keyFile)
}
