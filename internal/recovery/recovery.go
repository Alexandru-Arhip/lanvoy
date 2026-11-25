// Package recovery holds the recovery key, as design/concepts/security.md
// describes. The company keeps its private half offline. The Lanvoy machine
// keeps the public half and a copy of the data key encrypted to it, so the
// recovery key restores access at the console and, with the backups, the
// secrets on a fresh machine.
package recovery

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"filippo.io/age"
	"github.com/jackc/pgx/v5"
)

var (
	// ErrMistyped means the text is not a recovery key at all, as when a
	// character was mistyped; the key's checksum catches it.
	ErrMistyped = errors.New("that is not a recovery key; check it for a mistyped character")

	// ErrWrongKey means a well-formed recovery key that does not belong to
	// this Lanvoy machine.
	ErrWrongKey = errors.New("that is not this Lanvoy machine's recovery key")

	// ErrNoKey means the machine was never set up with a recovery key.
	ErrNoKey = errors.New("this Lanvoy machine has no recovery key")
)

// Key is a new recovery key, between setup showing its private half and
// saving its public half.
type Key struct {
	identity    *age.X25519Identity
	dataKeyCopy []byte
}

// NewKey makes a recovery key, and encrypts a copy of dataKey to it.
func NewKey(dataKey []byte) (*Key, error) {
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		return nil, fmt.Errorf("make the recovery key: %w", err)
	}
	var sealed bytes.Buffer
	w, err := age.Encrypt(&sealed, identity.Recipient())
	if err != nil {
		return nil, fmt.Errorf("encrypt the data key to the recovery key: %w", err)
	}
	if _, err := w.Write(dataKey); err != nil {
		return nil, fmt.Errorf("encrypt the data key to the recovery key: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("encrypt the data key to the recovery key: %w", err)
	}
	return &Key{identity: identity, dataKeyCopy: sealed.Bytes()}, nil
}

// Secret returns the private half, to be shown once and kept offline.
func (k *Key) Secret() string {
	return k.identity.String()
}

// Save keeps the public half and the data key's copy, within tx, which also
// creates the first admin: setup ends when both are saved together.
func (k *Key) Save(ctx context.Context, tx pgx.Tx, now time.Time) error {
	_, err := tx.Exec(ctx,
		"INSERT INTO facts.recovery_key (recipient, data_key, created_at) VALUES ($1, $2, $3)",
		k.identity.Recipient().String(), k.dataKeyCopy, now)
	if err != nil {
		return fmt.Errorf("save the recovery key: %w", err)
	}
	return nil
}

// Proof shows that someone gave this machine's recovery key; only Check
// makes one, so only the recovery key recovers access.
type Proof struct {
	checked bool
}

// Valid reports whether Check made the proof.
func (p Proof) Valid() bool {
	return p.checked
}

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Check returns a Proof when secret is this machine's recovery key: it opens
// the copy of dataKey kept at setup.
func Check(ctx context.Context, db queryRower, dataKey []byte, secret string) (Proof, error) {
	identity, err := age.ParseX25519Identity(Normalize(secret))
	if err != nil {
		return Proof{}, ErrMistyped
	}
	var sealed []byte
	err = db.QueryRow(ctx, "SELECT data_key FROM facts.recovery_key").Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return Proof{}, ErrNoKey
	}
	if err != nil {
		return Proof{}, fmt.Errorf("read the recovery key: %w", err)
	}
	r, err := age.Decrypt(bytes.NewReader(sealed), identity)
	if err != nil {
		return Proof{}, ErrWrongKey
	}
	opened, err := io.ReadAll(r)
	if err != nil || subtle.ConstantTimeCompare(opened, dataKey) != 1 {
		return Proof{}, ErrWrongKey
	}
	return Proof{checked: true}, nil
}

// Normalize undoes how a person copies a key: spaces, line breaks and
// lowercase letters.
func Normalize(secret string) string {
	return strings.ToUpper(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, secret))
}

// prefix starts every recovery key.
const prefix = "AGE-SECRET-KEY-1"

// Format lays a recovery key out to be copied by hand: its prefix, then the
// rest in groups of four characters, eight groups to a line.
func Format(secret string) string {
	rest := strings.TrimPrefix(secret, prefix)
	var b strings.Builder
	b.WriteString(prefix)
	for i := 0; i < len(rest); i += 4 {
		if i%32 == 0 {
			b.WriteString("\n")
		} else {
			b.WriteString(" ")
		}
		b.WriteString(rest[i:min(i+4, len(rest))])
	}
	return b.String()
}
