//go:build dev

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

func writeKey(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data.key")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write the key: %v", err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("set the key's mode: %v", err)
	}
	return path
}

func TestTheDevelopmentKeyIsReadFromItsFile(t *testing.T) {
	t.Parallel()
	path := writeKey(t, testKey+"\n", 0o600)
	var warning bytes.Buffer
	getenv := func(name string) string {
		if name == devKeyVariable {
			return path
		}
		return ""
	}

	key, err := dataKey(getenv, &warning)
	if err != nil {
		t.Fatalf("read the key: %v", err)
	}
	if len(key) != 32 || key[0] != 0x00 || key[31] != 0x1f {
		t.Errorf("read %x, want the key in the file", key)
	}
	if !strings.Contains(warning.String(), "development build") {
		t.Errorf("warned %q, want it to say this is a development build", warning.String())
	}
}

func TestABadDevelopmentKeyIsRefused(t *testing.T) {
	t.Parallel()
	for name, path := range map[string]string{
		"readable by others": writeKey(t, testKey, 0o644),
		"too short":          writeKey(t, testKey[:62], 0o600),
		"not hexadecimal":    writeKey(t, strings.Repeat("z", 64), 0o600),
		"missing":            filepath.Join(t.TempDir(), "absent.key"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := readKeyFile(path); err == nil {
				t.Error("accepted")
			}
		})
	}
	if _, err := dataKey(func(string) string { return "" }, io.Discard); err == nil {
		t.Error("accepted a missing setting")
	}
}
