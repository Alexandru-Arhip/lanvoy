package sshkey

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func keyLine(t *testing.T, public any, comment string) string {
	t.Helper()
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " " + comment
}

func TestOnlyStrongSSHKeysAreTaken(t *testing.T) {
	t.Parallel()
	edPublic, _, _ := ed25519.GenerateKey(rand.Reader)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	weak, _ := rsa.GenerateKey(rand.Reader, 2048)
	strong, _ := rsa.GenerateKey(rand.Reader, 3072)
	for _, c := range []struct {
		name, text string
		ok         bool
	}{
		{"Ed25519", keyLine(t, edPublic, "ada@laptop"), true},
		{"ECDSA", keyLine(t, &ec.PublicKey, "ada@phone"), true},
		{"RSA of 3072 bits", keyLine(t, &strong.PublicKey, "ada@old"), true},
		{"RSA of 2048 bits", keyLine(t, &weak.PublicKey, "ada@older"), false},
		{"not a key", "hello", false},
	} {
		line, fingerprint, err := Parse("  " + c.text + "  ")
		if (err == nil) != c.ok {
			t.Errorf("%s: %v, want accepted %t", c.name, err, c.ok)
		}
		if c.ok && (!strings.HasPrefix(fingerprint, "SHA256:") || line != c.text) {
			t.Errorf("%s: %q, %q", c.name, line, fingerprint)
		}
	}
}
