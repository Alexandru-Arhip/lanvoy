//go:build dev

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/certificate"
	"github.com/Alexandru-Arhip/lanvoy/internal/tlscert"
)

// loadCertificate serves the certificate in the record or, while it holds
// none, a development build's own, from its files.
func loadCertificate(ctx context.Context, certs *certificate.Service, getenv func(string) string, warn io.Writer) error {
	err := certs.Load(ctx)
	if !errors.Is(err, certificate.ErrNoCertificate) {
		return err
	}
	cert, err := certificateFiles(getenv(certVariable), getenv(tlsKeyVariable), warn)
	if err != nil {
		return err
	}
	certs.UseUntilSet(cert)
	return certs.Load(ctx)
}

// certificateFiles loads a development build's certificate. When both files
// are missing, it makes a self-signed one for this computer.
func certificateFiles(certFile, keyFile string, warn io.Writer) (tls.Certificate, error) {
	if certFile == "" || keyFile == "" {
		return tls.Certificate{}, fmt.Errorf("%s and %s must both be set", certVariable, tlsKeyVariable)
	}
	_, certErr := os.Stat(certFile)
	_, keyErr := os.Stat(keyFile)
	if errors.Is(certErr, fs.ErrNotExist) && errors.Is(keyErr, fs.ErrNotExist) {
		if err := makeCertificate(certFile, keyFile, []string{"localhost", "127.0.0.1", "::1"}); err != nil {
			return tls.Certificate{}, err
		}
		_, _ = fmt.Fprintf(warn, "lanvoy: made a self-signed certificate in %s; the browser asks once to trust it\n", certFile)
	}
	return tls.LoadX509KeyPair(certFile, keyFile)
}

// makeCertificate writes a new self-signed certificate for hosts, its key
// readable by its owner only.
func makeCertificate(certFile, keyFile string, hosts []string) error {
	certPEM, keyPEM, err := tlscert.Generate(hosts, time.Now())
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(certFile), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		return err
	}
	return os.WriteFile(certFile, certPEM, 0o644) //nolint:gosec // A certificate is public.
}
