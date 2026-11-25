//go:build dev

package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

// devKeyVariable names the file that holds the data key of a development
// build.
const devKeyVariable = "LANVOY_DEV_KEY_FILE"

// dataKey reads the data key from a file. Only builds with the dev tag can,
// during step 1; release builds keep the key in the TPM.
func dataKey(getenv func(string) string, warn io.Writer) ([]byte, error) {
	path := getenv(devKeyVariable)
	if path == "" {
		return nil, fmt.Errorf("%s is not set", devKeyVariable)
	}
	_, _ = fmt.Fprintf(warn, "lanvoy: development build: the data key comes from %s\n", path)
	return readKeyFile(path)
}

// readKeyFile reads a data key written in hexadecimal, from a file only its
// owner can read.
func readKeyFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read the data key: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s can be read by others; only its owner may read it (chmod 600)", path)
	}
	data, err := os.ReadFile(path) //nolint:gosec // The path is the operator's own setting.
	if err != nil {
		return nil, fmt.Errorf("read the data key: %w", err)
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(key) != secrets.KeySize {
		return nil, errors.New("the data key file must hold 32 bytes written in hexadecimal")
	}
	return key, nil
}
