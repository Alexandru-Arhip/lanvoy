//go:build !dev

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

const (
	// credentialsVariable names the folder where systemd hands a service the
	// credentials it unsealed for it.
	credentialsVariable = "CREDENTIALS_DIRECTORY"

	// keyCredential is the credential that holds the data key, sealed to the
	// Lanvoy machine's TPM, as design/concepts/security.md describes.
	keyCredential = "data-key"
)

// dataKey reads the data key that systemd unsealed from the TPM. A release
// build has no other source, so it never runs on a key kept in the clear.
func dataKey(getenv func(string) string, _ io.Writer) ([]byte, error) {
	dir := getenv(credentialsVariable)
	if dir == "" {
		return nil, errors.New("the data key is sealed to the TPM and only systemd unseals it: " +
			"run Lanvoy as its service, or a command through systemd-run as CONTRIBUTING.md shows")
	}
	return readCredential(filepath.Join(dir, keyCredential))
}

// readCredential reads a data key of exactly secrets.KeySize bytes.
func readCredential(path string) ([]byte, error) {
	key, err := os.ReadFile(path) //nolint:gosec // The folder is systemd's, the name a constant.
	if err != nil {
		return nil, fmt.Errorf("read the data key: %w", err)
	}
	if len(key) != secrets.KeySize {
		return nil, fmt.Errorf("the data key holds %d bytes, want %d", len(key), secrets.KeySize)
	}
	return key, nil
}
