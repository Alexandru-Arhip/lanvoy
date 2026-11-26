package access

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Password limits, after NIST SP 800-63B: length matters, kinds of
// characters do not.
const (
	MinPasswordLength = 12
	MaxPasswordLength = 256
)

// argon2id parameters: the second recommended option of RFC 9106. They are
// stored with each hash, so they can rise later without breaking old ones.
const (
	argonTime    = 3
	argonMemory  = 64 * 1024 // KiB
	argonThreads = 4
	argonKeySize = 32
	argonSalt    = 16
)

// hashing allows two passwords to be hashed at a time, so a burst of
// sign-ins cannot exhaust the machine's memory.
var hashing = make(chan struct{}, 2)

// PasswordError says which rule a password breaks.
type PasswordError struct{ rule string }

func (e *PasswordError) Error() string { return e.rule }

// checkPasswordRules returns a PasswordError when password is too short or
// too long.
func checkPasswordRules(password string) error {
	switch n := utf8.RuneCountInString(password); {
	case n < MinPasswordLength:
		return &PasswordError{fmt.Sprintf("a password needs at least %d characters", MinPasswordLength)}
	case n > MaxPasswordLength:
		return &PasswordError{fmt.Sprintf("a password has at most %d characters", MaxPasswordLength)}
	}
	return nil
}

// hashPassword returns password's argon2id hash in the PHC string format.
func hashPassword(ctx context.Context, password string) (string, error) {
	salt := make([]byte, argonSalt)
	_, _ = rand.Read(salt) // crypto/rand.Read never fails.
	key, err := argonKey(ctx, password, salt, argonTime, argonMemory, argonThreads)
	if err != nil {
		return "", err
	}
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// checkPassword reports whether password matches hash, made by hashPassword.
func checkPassword(ctx context.Context, hash, password string) (bool, error) {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return false, errors.New("unknown password hash format")
	}
	var memory, time uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &time, &threads); err != nil {
		return false, fmt.Errorf("read password hash parameters: %w", err)
	}
	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return false, fmt.Errorf("read password hash salt: %w", err)
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil {
		return false, fmt.Errorf("read password hash: %w", err)
	}
	got, err := argonKey(ctx, password, salt, time, memory, threads)
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

func argonKey(ctx context.Context, password string, salt []byte, time, memory uint32, threads uint8) ([]byte, error) {
	select {
	case hashing <- struct{}{}:
		defer func() { <-hashing }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return argon2.IDKey([]byte(password), salt, time, memory, threads, argonKeySize), nil
}

// decoyHash is checked when a user name is unknown, so that the answer takes
// as long as for a real account.
var decoyHash = sync.OnceValue(func() string {
	hash, err := hashPassword(context.Background(), rand.Text())
	if err != nil {
		panic(err) // Only a canceled context fails, and this one never is.
	}
	return hash
})
