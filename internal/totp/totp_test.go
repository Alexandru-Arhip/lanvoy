package totp

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// rfcSecret is the SHA-1 secret of RFC 6238's test vectors.
var rfcSecret = []byte("12345678901234567890")

func TestHOTPMatchesRFC6238(t *testing.T) {
	t.Parallel()
	// RFC 6238, appendix B: eight-digit codes for SHA-1.
	for unix, want := range map[int64]string{
		59:          "94287082",
		1111111109:  "07081804",
		1111111111:  "14050471",
		1234567890:  "89005924",
		2000000000:  "69279037",
		20000000000: "65353130",
	} {
		step := Step(time.Unix(unix, 0))
		if got := hotp(rfcSecret, uint64(step), 8); got != want { //nolint:gosec // The steps here are positive.
			t.Errorf("code at %d is %s, want %s", unix, got, want)
		}
		// A six-digit code is the last six digits of the eight-digit one.
		if got := Code(rfcSecret, step); got != want[2:] {
			t.Errorf("six-digit code at %d is %s, want %s", unix, got, want[2:])
		}
	}
}

func TestVerifyAllowsOneStepOfDrift(t *testing.T) {
	t.Parallel()
	now := time.Unix(1234567890, 0)
	current := Step(now)

	for offset, wantOK := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		step, ok := Verify(rfcSecret, Code(rfcSecret, current+offset), now)
		if ok != wantOK {
			t.Errorf("a code %d steps away: accepted %t, want %t", offset, ok, wantOK)
		}
		if ok && step != current+offset {
			t.Errorf("a code %d steps away belongs to step %d, want %d", offset, step, current+offset)
		}
	}
}

func TestVerifyRefusesOtherCodes(t *testing.T) {
	t.Parallel()
	now := time.Unix(1234567890, 0)
	for _, code := range []string{"", "000000", "89005924", "05924", "abcdef"} {
		if _, ok := Verify(rfcSecret, code, now); ok {
			t.Errorf("accepted %q", code)
		}
	}
}

func TestNewSecretsDiffer(t *testing.T) {
	t.Parallel()
	a, b := NewSecret(), NewSecret()
	if len(a) != SecretSize || string(a) == string(b) {
		t.Errorf("two secrets: %x and %x, want %d random bytes each", a, b, SecretSize)
	}
}

func TestTextGroupsTheSecret(t *testing.T) {
	t.Parallel()
	if got, want := Text(rfcSecret), "GEZD GNBV GY3T QOJQ GEZD GNBV GY3T QOJQ"; got != want {
		t.Errorf("text is %q, want %q", got, want)
	}
}

func TestURI(t *testing.T) {
	t.Parallel()
	uri, err := url.Parse(URI(rfcSecret, "Lanvoy", "grace"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if uri.Scheme != "otpauth" || uri.Host != "totp" || uri.Path != "/Lanvoy:grace" {
		t.Errorf("link starts %s://%s%s, want otpauth://totp/Lanvoy:grace", uri.Scheme, uri.Host, uri.Path)
	}
	query := uri.Query()
	for key, want := range map[string]string{
		"secret":    strings.ReplaceAll(Text(rfcSecret), " ", ""),
		"issuer":    "Lanvoy",
		"algorithm": "SHA1",
		"digits":    "6",
		"period":    "30",
	} {
		if got := query.Get(key); got != want {
			t.Errorf("%s is %q, want %q", key, got, want)
		}
	}
}
