package access

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// SetKeysKind is the change that sets a person's SSH keys: in their profile,
// and on every machine their scopes cover.
const SetKeysKind = "set-ssh-keys"

// minRSABits is the shortest RSA key a profile takes.
const minRSABits = 3072

// MachineAccounts keeps people's accounts on machines; the machines package
// provides it.
type MachineAccounts interface {
	AccountSteps(ctx context.Context, account machines.MachineAccount, machineIDs []int64) ([]changes.Step, error)
}

// UseMachines has the access changes keep people's accounts on machines.
// Set it before the service is used.
func (s *Service) UseMachines(m MachineAccounts) {
	s.machines = m
}

// Key is an SSH public key in a person's profile.
type Key struct {
	Fingerprint string
	Line        string // As authorized_keys holds it.
	Comment     string
	AddedAt     time.Time
}

// ParseKey checks an SSH public key, as a profile takes it: Ed25519, ECDSA,
// or RSA of at least 3072 bits. It returns the key as authorized_keys holds
// it, and its fingerprint.
func ParseKey(text string) (line, fingerprint string, err error) {
	key, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(text)))
	if err != nil {
		return "", "", errors.New("that is not an SSH public key, such as the line in ~/.ssh/id_ed25519.pub")
	}
	switch key.Type() {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
	case ssh.KeyAlgoRSA:
		crypto, ok := key.(ssh.CryptoPublicKey)
		if !ok {
			return "", "", errors.New("the RSA key cannot be read")
		}
		if public, ok := crypto.CryptoPublicKey().(*rsa.PublicKey); !ok || public.N.BitLen() < minRSABits {
			return "", "", fmt.Errorf("an RSA key needs at least %d bits; an Ed25519 key is shorter and stronger", minRSABits)
		}
	default:
		return "", "", fmt.Errorf("a %s key is not taken: use Ed25519, ECDSA or RSA", key.Type())
	}
	line = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	if comment = strings.Join(strings.Fields(comment), " "); comment != "" {
		line += " " + comment
	}
	return line, ssh.FingerprintSHA256(key), nil
}

// Keys lists the SSH keys in person's profile, oldest first.
func (s *Service) Keys(ctx context.Context, person int64) ([]Key, error) {
	rows, err := s.db.Query(ctx,
		"SELECT fingerprint, line, added_at FROM accounts.ssh_keys WHERE person_id = $1 ORDER BY added_at, fingerprint", person)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Key, error) {
		var k Key
		err := row.Scan(&k.Fingerprint, &k.Line, &k.AddedAt)
		if fields := strings.Fields(k.Line); len(fields) > 2 {
			k.Comment = strings.Join(fields[2:], " ")
		}
		return k, err
	})
}

func (s *Service) keyLines(ctx context.Context, person int64) ([]string, error) {
	keys, err := s.Keys(ctx, person)
	lines := make([]string, len(keys))
	for i, k := range keys {
		lines[i] = k.Line
	}
	return lines, err
}

// SetKeysParameters set a person's keys, and name the ones they had, which
// undoing gives back, and who asks: anyone but the person makes it an access
// change.
type SetKeysParameters struct {
	Person      int64    `json:"person"`
	Keys        []string `json:"keys"`
	Previous    []string `json:"previous"`
	RequestedBy int64    `json:"requestedBy"`
}

// AddKeyParameters adds a key to person's profile, at requester's asking.
func (s *Service) AddKeyParameters(ctx context.Context, person, requester int64, text string) (SetKeysParameters, error) {
	line, fingerprint, err := ParseKey(text)
	if err != nil {
		return SetKeysParameters{}, err
	}
	keys, err := s.Keys(ctx, person)
	if err != nil {
		return SetKeysParameters{}, err
	}
	p := SetKeysParameters{Person: person, Keys: []string{}, Previous: []string{}, RequestedBy: requester}
	for _, k := range keys {
		if k.Fingerprint == fingerprint {
			return SetKeysParameters{}, errors.New("the profile holds that key already")
		}
		p.Keys = append(p.Keys, k.Line)
		p.Previous = append(p.Previous, k.Line)
	}
	p.Keys = append(p.Keys, line)
	return p, nil
}

// RemoveKeyParameters removes a key from person's profile, at requester's
// asking.
func (s *Service) RemoveKeyParameters(ctx context.Context, person, requester int64, fingerprint string) (SetKeysParameters, error) {
	keys, err := s.Keys(ctx, person)
	if err != nil {
		return SetKeysParameters{}, err
	}
	p := SetKeysParameters{Person: person, Keys: []string{}, Previous: []string{}, RequestedBy: requester}
	found := false
	for _, k := range keys {
		p.Previous = append(p.Previous, k.Line)
		if k.Fingerprint == fingerprint {
			found = true
			continue
		}
		p.Keys = append(p.Keys, k.Line)
	}
	if !found {
		return SetKeysParameters{}, errors.New("the profile holds no such key")
	}
	return p, nil
}

// coveredMachines lists the machines person's scopes cover at the whole or
// guests level, where they have an account.
func (s *Service) coveredMachines(ctx context.Context, person int64) ([]int64, error) {
	return s.machineIDs(ctx, "SELECT machine_id FROM accounts.scopes WHERE person_id = $1 AND level IN ('whole', 'guests') ORDER BY machine_id", person)
}

// accountMachines lists the machines where the record keeps an active
// account for person.
func (s *Service) accountMachines(ctx context.Context, person int64) ([]int64, error) {
	return s.machineIDs(ctx, "SELECT machine_id FROM live.machine_accounts WHERE person_id = $1 AND active ORDER BY machine_id", person)
}

func (s *Service) machineIDs(ctx context.Context, query string, person int64) ([]int64, error) {
	rows, err := s.db.Query(ctx, query, person)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func machineTargets(ids []int64) []string {
	targets := make([]string, len(ids))
	for i, id := range ids {
		targets[i] = machineTarget(id)
	}
	return targets
}

// accountSteps returns the steps that bring person's account in line on
// machineIDs: active with keys, unless the person is disabled or active is
// false. Without the machines package, there are none.
func (s *Service) accountSteps(ctx context.Context, person Person, active bool, keys []string, machineIDs []int64) ([]changes.Step, error) {
	if s.machines == nil || len(machineIDs) == 0 {
		return nil, nil
	}
	if keys == nil {
		var err error
		if keys, err = s.keyLines(ctx, person.ID); err != nil {
			return nil, err
		}
	}
	return s.machines.AccountSteps(ctx, machines.MachineAccount{
		Person: person.ID, Username: person.Username, Name: person.Name,
		Active: active && person.State != Disabled, Keys: keys,
	}, machineIDs)
}

func (s *Service) setKeysAction(raw json.RawMessage) (changes.Action, error) {
	var p SetKeysParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	person, err := s.Person(context.Background(), p.Person)
	if err != nil {
		return nil, err
	}
	covered, err := s.coveredMachines(context.Background(), p.Person)
	if err != nil {
		return nil, err
	}
	return &setKeys{s: s, p: p, person: person, covered: covered}, nil
}

type setKeys struct {
	s       *Service
	p       SetKeysParameters
	person  Person
	covered []int64
}

// Targets: the account, and the machines it holds the keys on.
func (a *setKeys) Targets() []string {
	return append([]string{accountTarget(a.person.Username)}, machineTargets(a.covered)...)
}

// ScopeTargets: a person's keys are judged by role, as account management.
func (a *setKeys) ScopeTargets() []string { return []string{accountTarget(a.person.Username)} }

// Access: anyone but the person changing their keys changes access.
func (a *setKeys) Access() bool { return a.p.RequestedBy != a.p.Person }

func (a *setKeys) Steps(ctx context.Context) ([]changes.Step, error) {
	steps := []changes.Step{&keysStep{a: a}}
	more, err := a.s.accountSteps(ctx, a.person, true, nonNil(a.p.Keys), a.covered)
	return append(steps, more...), err
}

// Undo gives back the keys there were.
func (a *setKeys) Undo() (string, any) {
	return SetKeysKind, SetKeysParameters{Person: a.p.Person, Keys: a.p.Previous, Previous: a.p.Keys, RequestedBy: a.p.RequestedBy}
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

type keysStep struct{ a *setKeys }

func (s *keysStep) Name() string {
	fingerprints := make([]string, 0, len(s.a.p.Keys))
	for _, line := range s.a.p.Keys {
		if _, fp, err := ParseKey(line); err == nil {
			fingerprints = append(fingerprints, fp)
		}
	}
	if len(fingerprints) == 0 {
		return fmt.Sprintf("Remove every SSH key from the profile of %s (%s)", s.a.person.Name, s.a.person.Username)
	}
	return fmt.Sprintf("Keep %s in the profile of %s (%s): %s", keyCount(len(fingerprints)), s.a.person.Name, s.a.person.Username, strings.Join(fingerprints, ", "))
}

func keyCount(n int) string {
	if n == 1 {
		return "1 SSH key"
	}
	return fmt.Sprintf("%d SSH keys", n)
}

// Effects: the keys there were are kept to give back.
func (s *keysStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (s *keysStep) Done(ctx context.Context) (bool, error) {
	lines, err := s.a.s.keyLines(ctx, s.a.p.Person)
	if err != nil {
		return false, err
	}
	want := slices.Clone(nonNil(s.a.p.Keys))
	slices.Sort(lines)
	slices.Sort(want)
	return slices.Equal(lines, want), nil
}

func (s *keysStep) Do(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.a.s.db, func(tx pgx.Tx) error {
		keep := []string{}
		for _, line := range s.a.p.Keys {
			parsed, fingerprint, err := ParseKey(line)
			if err != nil {
				return err
			}
			keep = append(keep, fingerprint)
			if _, err := tx.Exec(ctx, `
				INSERT INTO accounts.ssh_keys (person_id, fingerprint, line, added_at) VALUES ($1, $2, $3, $4)
				ON CONFLICT (person_id, fingerprint) DO NOTHING`, s.a.p.Person, fingerprint, parsed, s.a.s.now()); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, "DELETE FROM accounts.ssh_keys WHERE person_id = $1 AND NOT (fingerprint = ANY($2))", s.a.p.Person, keep)
		return err
	})
}

func (s *keysStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the profile of %s does not hold the keys asked for", s.a.person.Name)
	}
	return err
}
