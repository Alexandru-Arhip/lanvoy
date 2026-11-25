package access

import (
	"strings"
	"testing"
)

func TestAPasswordMatchesOnlyItsHash(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hash, err := hashPassword(ctx, testPassword)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if want := "$argon2id$v=19$m=65536,t=3,p=4$"; !strings.HasPrefix(hash, want) {
		t.Errorf("hash %q does not start with %q", hash, want)
	}

	for password, want := range map[string]bool{testPassword: true, testPassword + " ": false, "": false} {
		ok, err := checkPassword(ctx, hash, password)
		if err != nil {
			t.Fatalf("check %q: %v", password, err)
		}
		if ok != want {
			t.Errorf("password %q matches: %t, want %t", password, ok, want)
		}
	}
}

func TestTheSamePasswordHashesDifferently(t *testing.T) {
	t.Parallel()
	a, _ := hashPassword(t.Context(), testPassword)
	b, _ := hashPassword(t.Context(), testPassword)
	if a == b {
		t.Error("two hashes of one password are equal, want a different salt each time")
	}
}

func TestPasswordRules(t *testing.T) {
	t.Parallel()
	for password, wantOK := range map[string]bool{
		strings.Repeat("a", MinPasswordLength-1): false,
		strings.Repeat("a", MinPasswordLength):   true,
		strings.Repeat("é", MinPasswordLength):   true,
		strings.Repeat("a", MaxPasswordLength):   true,
		strings.Repeat("a", MaxPasswordLength+1): false,
	} {
		if err := checkPasswordRules(password); (err == nil) != wantOK {
			t.Errorf("a password of %d characters: accepted %t, want %t", len([]rune(password)), err == nil, wantOK)
		}
	}
}
