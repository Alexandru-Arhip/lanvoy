package main

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/tlscert"
)

// certificate loads the certificate Lanvoy serves. When both files are
// missing, it makes a self-signed one, until the Lanvoy machine's setup at its
// console makes the certificate or takes the company's own.
func certificate(certFile, keyFile string, warn io.Writer) (tls.Certificate, error) {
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

// fingerprint returns the SHA-256 fingerprint of the certificate in certFile,
// written as browsers show it: pairs of hexadecimal digits, with colons.
func fingerprint(certFile string) (string, error) {
	data, err := os.ReadFile(certFile) //nolint:gosec // The path is the operator's own setting.
	if err != nil {
		return "", fmt.Errorf("read the certificate: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return "", fmt.Errorf("%s holds no certificate", certFile)
	}
	sum := sha256.Sum256(block.Bytes)
	pairs := make([]string, len(sum))
	for i, b := range sum {
		pairs[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(pairs, ":"), nil
}
