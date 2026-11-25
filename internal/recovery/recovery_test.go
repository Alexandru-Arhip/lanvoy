package recovery

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

// saved makes a recovery key for dataKey and saves it, as setup does.
func saved(t *testing.T, db *recordtest.DB, dataKey []byte) *Key {
	t.Helper()
	key, err := NewKey(dataKey)
	if err != nil {
		t.Fatalf("new key: %v", err)
	}
	if err := pgx.BeginFunc(t.Context(), db.Core, func(tx pgx.Tx) error {
		return key.Save(t.Context(), tx, time.Now())
	}); err != nil {
		t.Fatalf("save: %v", err)
	}
	return key
}

func TestOnlyTheRecoveryKeyOpensTheDataKeysCopy(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	dataKey := bytes.Repeat([]byte{9}, 32)
	key := saved(t, db, dataKey)

	if proof, err := Check(t.Context(), db.Core, dataKey, key.Secret()); err != nil || !proof.Valid() {
		t.Errorf("the recovery key: %v, valid %t; want a valid proof", err, proof.Valid())
	}
	// Copied by hand: in groups, across lines, in lowercase.
	if _, err := Check(t.Context(), db.Core, dataKey, strings.ToLower(Format(key.Secret()))); err != nil {
		t.Errorf("the recovery key as copied by hand: %v", err)
	}

	other, _ := NewKey(dataKey)
	if proof, err := Check(t.Context(), db.Core, dataKey, other.Secret()); !errors.Is(err, ErrWrongKey) || proof.Valid() {
		t.Errorf("another recovery key: %v, valid %t; want ErrWrongKey", err, proof.Valid())
	}
	mistyped := []byte(key.Secret())
	mistyped[30] ^= 1
	if _, err := Check(t.Context(), db.Core, dataKey, string(mistyped)); !errors.Is(err, ErrMistyped) {
		t.Errorf("a mistyped recovery key: %v, want ErrMistyped", err)
	}
	// A copy that opens to another data key belongs to another machine.
	if _, err := Check(t.Context(), db.Core, bytes.Repeat([]byte{8}, 32), key.Secret()); !errors.Is(err, ErrWrongKey) {
		t.Errorf("a machine with another data key: %v, want ErrWrongKey", err)
	}
}

func TestAMachineHasOneRecoveryKey(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	dataKey := bytes.Repeat([]byte{9}, 32)
	if _, err := Check(t.Context(), db.Core, dataKey, saved(t, db, dataKey).Secret()); err != nil {
		t.Fatalf("check: %v", err)
	}
	second, _ := NewKey(dataKey)
	err := pgx.BeginFunc(t.Context(), db.Core, func(tx pgx.Tx) error { return second.Save(t.Context(), tx, time.Now()) })
	if err == nil {
		t.Error("a second recovery key was saved")
	}

	empty := recordtest.New(t)
	if _, err := Check(t.Context(), empty.Core, dataKey, second.Secret()); !errors.Is(err, ErrNoKey) {
		t.Errorf("a machine without a recovery key: %v, want ErrNoKey", err)
	}
}

func TestTheKeyIsLaidOutToBeCopied(t *testing.T) {
	t.Parallel()
	key, _ := NewKey(make([]byte, 32))
	lines := strings.Split(Format(key.Secret()), "\n")
	if lines[0] != prefix || len(lines) != 3 || len(strings.Fields(lines[1])) != 8 {
		t.Errorf("laid out as %q, want the prefix, then lines of eight groups", lines)
	}
	if Normalize(Format(key.Secret())) != key.Secret() {
		t.Error("the layout does not undo to the key")
	}
}
