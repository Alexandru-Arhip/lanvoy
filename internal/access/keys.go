package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/names"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshkey"
)

// SetKeysKind is the change that sets a person's SSH keys: in their profile,
// and on every machine their scopes cover.
const SetKeysKind = "set-ssh-keys"

// MachineAccounts keeps people's accounts on machines; the machines package
// provides it.
type MachineAccounts interface {
	AccountSteps(ctx context.Context, account machines.MachineAccount, machineIDs []int64) ([]changes.Step, error)
	RenameSteps(ctx context.Context, person int64, username string, machineIDs []int64) ([]changes.Step, error)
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
// change. Keys are named by fingerprint: their lines, whose comments often
// carry the person's name, stay in the key lines a replacement clears.
type SetKeysParameters struct {
	Person      int64    `json:"person"`
	Keys        []string `json:"keys"`
	Previous    []string `json:"previous"`
	RequestedBy int64    `json:"requestedBy"`
}

// AddKeyParameters adds a key to person's profile, at requester's asking.
func (s *Service) AddKeyParameters(ctx context.Context, person, requester int64, text string) (SetKeysParameters, error) {
	line, fingerprint, err := sshkey.Parse(text)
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
		p.Keys = append(p.Keys, k.Fingerprint)
		p.Previous = append(p.Previous, k.Fingerprint)
	}
	if _, err := s.db.Exec(ctx, `
		INSERT INTO accounts.key_lines (person_id, fingerprint, line) VALUES ($1, $2, $3)
		ON CONFLICT (person_id, fingerprint) DO UPDATE SET line = EXCLUDED.line`, person, fingerprint, line); err != nil {
		return SetKeysParameters{}, err
	}
	p.Keys = append(p.Keys, fingerprint)
	return p, nil
}

// lines returns the lines of person's keys, by fingerprint, in order.
func (s *Service) lines(ctx context.Context, person int64, fingerprints []string) ([]string, error) {
	rows, err := s.db.Query(ctx, "SELECT fingerprint, line FROM accounts.key_lines WHERE person_id = $1 AND fingerprint = ANY($2)", person, fingerprints)
	if err != nil {
		return nil, err
	}
	known := map[string]string{}
	for rows.Next() {
		var fingerprint, line string
		if err := rows.Scan(&fingerprint, &line); err != nil {
			rows.Close()
			return nil, err
		}
		known[fingerprint] = line
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	lines := make([]string, 0, len(fingerprints))
	for _, fingerprint := range fingerprints {
		line, ok := known[fingerprint]
		if !ok {
			return nil, fmt.Errorf("the key %s is no longer held", fingerprint)
		}
		lines = append(lines, line)
	}
	return lines, nil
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
		p.Previous = append(p.Previous, k.Fingerprint)
		if k.Fingerprint == fingerprint {
			found = true
			continue
		}
		p.Keys = append(p.Keys, k.Fingerprint)
	}
	if !found {
		return SetKeysParameters{}, errors.New("the profile holds no such key")
	}
	return p, nil
}

// coveredMachines lists the machines person's scopes cover at the whole or
// guests level, where they have an account.
func (s *Service) coveredMachines(ctx context.Context, person int64) ([]int64, error) {
	return s.machineIDs(ctx, "SELECT DISTINCT machine_id FROM accounts.coverage WHERE person_id = $1 AND level IN ('whole', 'guests') ORDER BY machine_id", person)
}

// accountMachines lists the machines where the record keeps an active
// account for person.
func (s *Service) accountMachines(ctx context.Context, person int64) ([]int64, error) {
	return s.machineIDs(ctx, "SELECT machine_id FROM live.machine_accounts WHERE person_id = $1 AND active ORDER BY machine_id", person)
}

func (s *Service) machineIDs(ctx context.Context, query string, args ...any) ([]int64, error) {
	rows, err := s.db.Query(ctx, query, args...)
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
		Person: person.ID, Username: person.Username,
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
	return append([]string{accountTarget(a.person.ID)}, machineTargets(a.covered)...)
}

// ScopeTargets: a person's keys are judged by role, as account management.
func (a *setKeys) ScopeTargets() []string { return []string{accountTarget(a.person.ID)} }

// Access: anyone but the person changing their keys changes access.
func (a *setKeys) Access() bool { return a.p.RequestedBy != a.p.Person }

func (a *setKeys) Steps(ctx context.Context) ([]changes.Step, error) {
	lines, err := a.s.lines(ctx, a.p.Person, nonNil(a.p.Keys))
	if err != nil {
		return nil, err
	}
	steps := []changes.Step{&keysStep{a: a}}
	more, err := a.s.accountSteps(ctx, a.person, true, lines, a.covered)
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
	fingerprints := s.a.p.Keys
	if len(fingerprints) == 0 {
		return fmt.Sprintf("Remove every SSH key from the profile of %s (%s)", names.Person(s.a.person.ID), names.User(s.a.person.ID))
	}
	return fmt.Sprintf("Keep %s in the profile of %s (%s): %s", keyCount(len(fingerprints)), names.Person(s.a.person.ID), names.User(s.a.person.ID), strings.Join(fingerprints, ", "))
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
	keys, err := s.a.s.Keys(ctx, s.a.p.Person)
	if err != nil {
		return false, err
	}
	held := make([]string, len(keys))
	for i, k := range keys {
		held[i] = k.Fingerprint
	}
	want := slices.Clone(nonNil(s.a.p.Keys))
	slices.Sort(held)
	slices.Sort(want)
	return slices.Equal(held, want), nil
}

// Do puts the keys asked for in the profile, from the lines Lanvoy holds,
// and removes the others.
func (s *keysStep) Do(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.a.s.db, func(tx pgx.Tx) error {
		keep := nonNil(s.a.p.Keys)
		for _, fingerprint := range keep {
			if _, err := tx.Exec(ctx, `
				INSERT INTO accounts.ssh_keys (person_id, fingerprint, line, added_at)
				SELECT person_id, fingerprint, line, $3 FROM accounts.key_lines WHERE person_id = $1 AND fingerprint = $2
				ON CONFLICT (person_id, fingerprint) DO NOTHING`, s.a.p.Person, fingerprint, s.a.s.now()); err != nil {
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
		err = fmt.Errorf("the profile of %s does not hold the keys asked for", names.Person(s.a.person.ID))
	}
	return err
}
