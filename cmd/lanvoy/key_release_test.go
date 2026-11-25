//go:build !dev

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheDataKeyComesFromSystemdsCredential(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	want := bytes.Repeat([]byte{7}, 32)
	if err := os.WriteFile(filepath.Join(dir, keyCredential), want, 0o400); err != nil {
		t.Fatalf("write the credential: %v", err)
	}
	getenv := func(name string) string {
		if name == credentialsVariable {
			return dir
		}
		return ""
	}
	key, err := dataKey(getenv, io.Discard)
	if err != nil || !bytes.Equal(key, want) {
		t.Errorf("read %x, %v; want the credential's key", key, err)
	}
}

func TestWithoutSystemdsCredentialThereIsNoKey(t *testing.T) {
	t.Parallel()
	_, err := dataKey(func(string) string { return "" }, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "sealed to the TPM") {
		t.Errorf("returned %v, want a refusal that says the key is sealed to the TPM", err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, keyCredential), []byte("short"), 0o400); err != nil {
		t.Fatalf("write the credential: %v", err)
	}
	if _, err := readCredential(filepath.Join(dir, keyCredential)); err == nil {
		t.Error("a key of 5 bytes was accepted")
	}
	if _, err := readCredential(filepath.Join(dir, "absent")); err == nil {
		t.Error("a missing credential was accepted")
	}
}
