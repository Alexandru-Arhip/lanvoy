package machines

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

const (
	// EmergencyKeysKind is the access change that registers the company's
	// emergency keys, as design/concepts/security.md describes.
	EmergencyKeysKind = "set-emergency-keys"

	// EmergencyAccount holds the company's emergency keys on every machine
	// Lanvoy adopts, installs or creates.
	EmergencyAccount = "emergency"
)

// EmergencyKeysParameters list the company's emergency SSH public keys, one
// authorized_keys line each. They replace the keys registered before.
type EmergencyKeysParameters struct {
	Keys []string `json:"keys"`
}

// EmergencyKeys returns the company's registered emergency keys.
func (s *Service) EmergencyKeys(ctx context.Context) ([]string, error) {
	rows, err := s.db.Query(ctx, "SELECT public_key FROM facts.emergency_keys ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("read the emergency keys: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Service) emergencyKeysAction(raw json.RawMessage) (changes.Action, error) {
	var p EmergencyKeysParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if len(p.Keys) == 0 {
		return nil, errors.New("the company registers at least one emergency key")
	}
	keys := make([]string, 0, len(p.Keys))
	for _, line := range p.Keys {
		line = strings.TrimSpace(line)
		if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line)); err != nil {
			return nil, fmt.Errorf("read the emergency key %q: %w", line, err)
		}
		if !slices.Contains(keys, line) {
			keys = append(keys, line)
		}
	}
	return &emergencyKeys{s: s, keys: keys}, nil
}

type emergencyKeys struct {
	s    *Service
	keys []string
}

func (a *emergencyKeys) Targets() []string {
	return []string{"emergency keys"}
}

// Access: the keys open every machine Lanvoy operates.
func (a *emergencyKeys) Access() bool {
	return true
}

func (a *emergencyKeys) Steps(context.Context) ([]changes.Step, error) {
	return []changes.Step{&registerKeysStep{a: a}}, nil
}

type registerKeysStep struct {
	a *emergencyKeys
}

func (s *registerKeysStep) Name() string {
	fingerprints := make([]string, len(s.a.keys))
	for i, line := range s.a.keys {
		key, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(line))
		fingerprints[i] = ssh.FingerprintSHA256(key)
	}
	return "Register the company's emergency keys: " + strings.Join(fingerprints, ", ")
}

func (s *registerKeysStep) Effects() changes.Effects {
	return changes.Effects{}
}

func (s *registerKeysStep) Done(ctx context.Context) (bool, error) {
	current, err := s.a.s.EmergencyKeys(ctx)
	if err != nil {
		return false, err
	}
	return sameKeys(current, s.a.keys), nil
}

func (s *registerKeysStep) Do(ctx context.Context) error {
	now := s.a.s.now()
	return pgx.BeginFunc(ctx, s.a.s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM facts.emergency_keys"); err != nil {
			return err
		}
		for _, line := range s.a.keys {
			if _, err := tx.Exec(ctx,
				"INSERT INTO facts.emergency_keys (public_key, added_at) VALUES ($1, $2)", line, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *registerKeysStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("the registered emergency keys differ from the ones given")
	}
	return err
}

// sameKeys reports whether two lists hold the same public keys, whatever
// their order and comments.
func sameKeys(a, b []string) bool {
	set := func(lines []string) [][]byte {
		var keys [][]byte
		for _, line := range lines {
			if key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line)); err == nil {
				keys = append(keys, key.Marshal())
			}
		}
		slices.SortFunc(keys, bytes.Compare)
		return slices.CompactFunc(keys, bytes.Equal)
	}
	return slices.EqualFunc(set(a), set(b), bytes.Equal)
}
