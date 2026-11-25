package secrets

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func newKey() []byte {
	key := make([]byte, KeySize)
	_, _ = rand.Read(key)
	return key
}

func newBox(t *testing.T) *Box {
	t.Helper()
	box, err := New(newKey())
	if err != nil {
		t.Fatalf("new box: %v", err)
	}
	return box
}

func TestOpenReturnsWhatSealWasGiven(t *testing.T) {
	t.Parallel()
	box := newBox(t)
	secret := []byte("an authenticator secret")

	sealed := box.Seal(secret, "authenticator of account 7")
	if bytes.Contains(sealed, secret) {
		t.Error("the sealed secret holds the secret in plain text")
	}
	opened, err := box.Open(sealed, "authenticator of account 7")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if !bytes.Equal(opened, secret) {
		t.Errorf("opened %q, want %q", opened, secret)
	}
}

func TestSealingTwiceGivesDifferentResults(t *testing.T) {
	t.Parallel()
	box := newBox(t)
	a := box.Seal([]byte("same"), "place")
	b := box.Seal([]byte("same"), "place")
	if bytes.Equal(a, b) {
		t.Error("the same secret sealed twice looks the same, want a fresh nonce each time")
	}
}

func TestOpenRefusesASecretFromElsewhere(t *testing.T) {
	t.Parallel()
	box := newBox(t)
	sealed := box.Seal([]byte("secret"), "authenticator of account 7")

	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1
	other := newBox(t)

	for name, open := range map[string]func() ([]byte, error){
		"another place": func() ([]byte, error) { return box.Open(sealed, "authenticator of account 8") },
		"changed":       func() ([]byte, error) { return box.Open(tampered, "authenticator of account 7") },
		"another key":   func() ([]byte, error) { return other.Open(sealed, "authenticator of account 7") },
		"cut short":     func() ([]byte, error) { return box.Open(sealed[:5], "authenticator of account 7") },
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := open(); !errors.Is(err, ErrUnreadable) {
				t.Errorf("open returned %v, want ErrUnreadable", err)
			}
		})
	}
}

func TestNewRefusesAKeyOfTheWrongSize(t *testing.T) {
	t.Parallel()
	for _, size := range []int{0, 16, 31, 33} {
		if _, err := New(make([]byte, size)); err == nil {
			t.Errorf("accepted a %d-byte key", size)
		}
	}
}
