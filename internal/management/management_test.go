package management_test

import (
	"strings"
	"testing"
	"unicode"

	"github.com/Alexandru-Arhip/lanvoy/internal/management"
)

func TestNewPasswordsFitTheInterfacesRules(t *testing.T) {
	for _, length := range []int{16, 20} {
		seen := map[string]bool{}
		for range 200 {
			p := management.NewPassword(length)
			if len(p) != length {
				t.Fatalf("%q has %d characters, not %d", p, len(p), length)
			}
			kinds := map[string]bool{}
			for _, r := range p {
				switch {
				case unicode.IsUpper(r):
					kinds["capital"] = true
				case unicode.IsLower(r):
					kinds["small"] = true
				case unicode.IsDigit(r):
					kinds["digit"] = true
				case strings.ContainsRune("-_.", r):
					kinds["mark"] = true
				default:
					t.Fatalf("%q holds %q", p, r)
				}
			}
			if len(kinds) != 4 {
				t.Fatalf("%q lacks a kind of character: %v", p, kinds)
			}
			if seen[p] {
				t.Fatalf("%q came twice", p)
			}
			seen[p] = true
		}
	}
}

func TestTheWorseHealthWins(t *testing.T) {
	for _, c := range []struct{ a, b, want management.Health }{
		{"", management.OK, management.OK},
		{management.OK, management.Warning, management.Warning},
		{management.Critical, management.Warning, management.Critical},
		{management.Warning, "", management.Warning},
	} {
		if got := management.Worse(c.a, c.b); got != c.want {
			t.Errorf("Worse(%q, %q) = %q, want %q", c.a, c.b, got, c.want)
		}
	}
}
