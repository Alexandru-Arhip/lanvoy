// Package totp computes and checks the codes of authenticator apps, as RFC
// 6238 defines them, with the settings every app supports: HMAC-SHA1, six
// digits and a new code every 30 seconds.
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 apps require HMAC-SHA1, which collisions in SHA-1 do not weaken.
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"time"
)

const (
	// Digits is the length of a code.
	Digits = 6

	// Period is how long each code lasts.
	Period = 30 * time.Second

	// SecretSize is the length of a secret in bytes: 160 bits, as RFC 4226
	// recommends.
	SecretSize = 20
)

// NewSecret returns a new random secret.
func NewSecret() []byte {
	secret := make([]byte, SecretSize)
	_, _ = rand.Read(secret) // crypto/rand.Read never fails.
	return secret
}

// Step returns the number of the 30-second period that holds t.
func Step(t time.Time) int64 {
	return t.Unix() / int64(Period/time.Second)
}

// Code returns the code for secret during the given step.
func Code(secret []byte, step int64) string {
	return hotp(secret, uint64(step), Digits) //nolint:gosec // Steps are never negative.
}

// Verify reports whether code is the one for t's step, or for the step just
// before or after, which allows for clocks that drift. It returns the step
// the code belongs to, which the caller keeps so that a code works only once.
func Verify(secret []byte, code string, t time.Time) (step int64, ok bool) {
	now := Step(t)
	for _, s := range []int64{now - 1, now, now + 1} {
		if subtle.ConstantTimeCompare([]byte(Code(secret, s)), []byte(code)) == 1 {
			step, ok = s, true
		}
	}
	return step, ok
}

// Text returns secret as authenticator apps expect it typed in: base32,
// without padding, in groups of four.
func Text(secret []byte) string {
	encoded := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
	var text []byte
	for i, r := range []byte(encoded) {
		if i > 0 && i%4 == 0 {
			text = append(text, ' ')
		}
		text = append(text, r)
	}
	return string(text)
}

// URI returns the otpauth link that adds secret to an authenticator app,
// under issuer and the account's name.
func URI(secret []byte, issuer, account string) string {
	query := url.Values{
		"secret":    {base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)},
		"issuer":    {issuer},
		"algorithm": {"SHA1"},
		"digits":    {fmt.Sprint(Digits)},
		"period":    {fmt.Sprint(int(Period / time.Second))},
	}
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	return "otpauth://totp/" + label + "?" + query.Encode()
}

// hotp computes a code as RFC 4226 defines it.
func hotp(secret []byte, counter uint64, digits int) string {
	var message [8]byte
	binary.BigEndian.PutUint64(message[:], counter)
	mac := hmac.New(sha1.New, secret)
	mac.Write(message[:])
	sum := mac.Sum(nil)

	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	modulus := uint32(1)
	for range digits {
		modulus *= 10
	}
	return fmt.Sprintf("%0*d", digits, value%modulus)
}
