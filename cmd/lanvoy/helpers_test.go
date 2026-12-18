package main

import (
	"crypto/rand"
	"encoding/base32"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

func atoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatalf("read %q as a number: %v", s, err)
	}
	return n
}

func newService(t *testing.T) (*access.Service, *recordtest.DB) {
	t.Helper()
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, err := secrets.New(key)
	if err != nil {
		t.Fatalf("new box: %v", err)
	}
	return access.New(db.Core, box), db
}

// wrongCodeFromLink returns a code the app's secret gives hours from now,
// which no check takes now.
func wrongCodeFromLink(t *testing.T, link string) string {
	t.Helper()
	uri, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse the link: %v", err)
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(uri.Query().Get("secret"))
	if err != nil {
		t.Fatalf("decode the secret: %v", err)
	}
	return totp.Code(secret, totp.Step(time.Now().Add(8*time.Hour)))
}

// totpCodeFromLink returns the current code for the secret in an otpauth link.
func totpCodeFromLink(t *testing.T, link string) string {
	t.Helper()
	uri, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse the link: %v", err)
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(uri.Query().Get("secret"))
	if err != nil {
		t.Fatalf("decode the secret: %v", err)
	}
	return totp.Code(secret, totp.Step(time.Now()))
}
