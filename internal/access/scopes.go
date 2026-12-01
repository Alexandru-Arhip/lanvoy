package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// The access changes on scopes, and on the machines that ask approval for
// every change, as design/concepts/access.md describes.
const (
	GiveScopeKind      = "give-scope"
	RemoveScopeKind    = "remove-scope"
	SetEveryChangeKind = "set-approval-for-every-change"
)

// ScopeLevel says how far a scope reaches, read downward along runs on.
type ScopeLevel string

const (
	// Whole: the machine itself, and everything that runs on it.
	Whole ScopeLevel = "whole"
	// Guests: its virtual machines and system containers, and their
	// workloads.
	Guests ScopeLevel = "guests"
	// Workloads: only the workloads on it.
	Workloads ScopeLevel = "workloads"
)

func (l ScopeLevel) valid() bool {
	return l == Whole || l == Guests || l == Workloads
}

// Scope is a machine a person may change, at a level.
type Scope struct {
	Machine  int64
	HostName string
	Level    ScopeLevel
	GivenAt  time.Time
}

// Scopes lists the scopes of person, by machine.
func (s *Service) Scopes(ctx context.Context, person int64) ([]Scope, error) {
	all, err := s.allScopes(ctx)
	return all[person], err
}

// allScopes lists everyone's scopes, by person.
func (s *Service) allScopes(ctx context.Context) (map[int64][]Scope, error) {
	rows, err := s.db.Query(ctx, `
		SELECT s.person_id, s.machine_id, m.host_name, s.level, s.given_at
		FROM accounts.scopes s JOIN live.machines m ON m.id = s.machine_id
		ORDER BY m.host_name, m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := map[int64][]Scope{}
	for rows.Next() {
		var person int64
		var sc Scope
		if err := rows.Scan(&person, &sc.Machine, &sc.HostName, &sc.Level, &sc.GivenAt); err != nil {
			return nil, err
		}
		all[person] = append(all[person], sc)
	}
	return all, rows.Err()
}

// machineTarget names a machine for the engine's locks, as the machines
// package does.
func machineTarget(id int64) string {
	return fmt.Sprintf("machine:%d", id)
}

// targetMachines returns the machines among a change's targets.
func targetMachines(targets []string) []int64 {
	var ids []int64
	for _, t := range targets {
		if rest, ok := strings.CutPrefix(t, "machine:"); ok {
			if id, err := strconv.ParseInt(rest, 10, 64); err == nil {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// reach is what scopes say about one machine a change reaches.
type reach struct {
	id          int64
	hostName    string
	covered     bool // By the person asked about: a whole scope on it.
	everyChange bool // The machine asks approval for every change.
	orphan      bool // No active admin's scopes cover it.
}

// reaches reads what scopes say about the machines among targets, for
// person.
func (s *Service) reaches(ctx context.Context, person int64, targets []string) ([]reach, error) {
	ids := targetMachines(targets)
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT m.id, m.host_name, m.approval_for_every_change,
		       EXISTS (SELECT FROM accounts.scopes s WHERE s.machine_id = m.id AND s.person_id = $2 AND s.level = 'whole'),
		       NOT EXISTS (SELECT FROM accounts.scopes s JOIN accounts.accounts a ON a.person_id = s.person_id
		                   WHERE s.machine_id = m.id AND s.level = 'whole' AND a.role = 'admin'
		                     AND a.disabled_at IS NULL AND a.password_hash IS NOT NULL)
		FROM live.machines m WHERE m.id = ANY($1) ORDER BY m.host_name, m.id`, ids, person)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (reach, error) {
		var r reach
		err := row.Scan(&r.id, &r.hostName, &r.everyChange, &r.covered, &r.orphan)
		return r, err
	})
}

// ScopeReasons says why a change on targets needs approval beyond its
// effects: it reaches outside its requester's scopes, or onto a machine that
// asks approval for every change.
func (s *Service) ScopeReasons(ctx context.Context, requester int64, targets []string) ([]string, error) {
	reached, err := s.reaches(ctx, requester, targets)
	if err != nil {
		return nil, err
	}
	var outside, every []string
	for _, r := range reached {
		if !r.covered {
			outside = append(outside, r.hostName)
		}
		if r.everyChange {
			every = append(every, r.hostName)
		}
	}
	var reasons []string
	if len(outside) > 0 {
		reasons = append(reasons, "it reaches outside its requester's scopes: "+strings.Join(outside, ", "))
	}
	for _, name := range every {
		reasons = append(reasons, name+" needs approval for every change")
	}
	return reasons, nil
}

// MayApprove reports whether person may approve a change on targets: an
// active admin whose scopes cover every machine it reaches. A machine no
// active admin covers may be approved by any, so it never becomes one no
// one can change.
func (s *Service) MayApprove(ctx context.Context, person int64, targets []string) (bool, error) {
	admin, err := s.IsActiveAdmin(ctx, person)
	if err != nil || !admin {
		return false, err
	}
	reached, err := s.reaches(ctx, person, targets)
	if err != nil {
		return false, err
	}
	for _, r := range reached {
		if !r.covered && !r.orphan {
			return false, nil
		}
	}
	return true, nil
}

// MayDecide reports whether person may decide about a machine without a
// change, as confirming its identity: they hold the whole scope on it, or
// may approve changes reaching it.
func (s *Service) MayDecide(ctx context.Context, person, machine int64) (bool, error) {
	targets := []string{fmt.Sprintf("machine:%d", machine)}
	reached, err := s.reaches(ctx, person, targets)
	if err != nil {
		return false, err
	}
	if len(reached) == 1 && reached[0].covered {
		return true, nil
	}
	return s.MayApprove(ctx, person, targets)
}

// GiveScopeParameters give a person a scope on a machine, and name the level
// they had there, if any, which undoing gives back.
type GiveScopeParameters struct {
	Person   int64      `json:"person"`
	Machine  int64      `json:"machine"`
	Level    ScopeLevel `json:"level"`
	Previous ScopeLevel `json:"previous,omitempty"`
}

// RemoveScopeParameters remove a person's scope on a machine, and name its
// level, which undoing gives back.
type RemoveScopeParameters struct {
	Person   int64      `json:"person"`
	Machine  int64      `json:"machine"`
	Previous ScopeLevel `json:"previous"`
}

// currentLevel returns person's level on machine, or nothing.
func (s *Service) currentLevel(ctx context.Context, person, machine int64) (ScopeLevel, error) {
	var level ScopeLevel
	err := s.db.QueryRow(ctx, "SELECT level FROM accounts.scopes WHERE person_id = $1 AND machine_id = $2", person, machine).Scan(&level)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return level, err
}

// GiveScopeParametersFor gives person a scope at level on machine.
func (s *Service) GiveScopeParametersFor(ctx context.Context, person, machine int64, level ScopeLevel) (GiveScopeParameters, error) {
	previous, err := s.currentLevel(ctx, person, machine)
	return GiveScopeParameters{Person: person, Machine: machine, Level: level, Previous: previous}, err
}

// RemoveScopeParametersFor removes person's scope on machine.
func (s *Service) RemoveScopeParametersFor(ctx context.Context, person, machine int64) (RemoveScopeParameters, error) {
	previous, err := s.currentLevel(ctx, person, machine)
	if err == nil && previous == "" {
		err = errors.New("the person holds no scope on that machine")
	}
	return RemoveScopeParameters{Person: person, Machine: machine, Previous: previous}, err
}

func (s *Service) machineName(ctx context.Context, id int64) (string, error) {
	var name string
	err := s.db.QueryRow(ctx, "SELECT host_name FROM live.machines WHERE id = $1", id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("no machine %d", id)
	}
	return name, err
}

func (s *Service) giveScopeAction(raw json.RawMessage) (changes.Action, error) {
	var p GiveScopeParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if !p.Level.valid() {
		return nil, fmt.Errorf("the level is %s, %s or %s", Whole, Guests, Workloads)
	}
	return s.newScopeChange(p.Person, p.Machine, p.Level, p.Previous)
}

func (s *Service) removeScopeAction(raw json.RawMessage) (changes.Action, error) {
	var p RemoveScopeParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return s.newScopeChange(p.Person, p.Machine, "", p.Previous)
}

// scopeChange gives a scope, or removes one when level is empty.
type scopeChange struct {
	s        *Service
	person   Person
	machine  int64
	hostName string
	level    ScopeLevel
	previous ScopeLevel
}

func (s *Service) newScopeChange(person, machine int64, level, previous ScopeLevel) (changes.Action, error) {
	p, err := s.Person(context.Background(), person)
	if err != nil {
		return nil, err
	}
	name, err := s.machineName(context.Background(), machine)
	if err != nil {
		return nil, err
	}
	return &scopeChange{s: s, person: p, machine: machine, hostName: name, level: level, previous: previous}, nil
}

func (a *scopeChange) Targets() []string {
	return []string{accountTarget(a.person.Username), machineTarget(a.machine)}
}

// Access: a change to scopes.
func (a *scopeChange) Access() bool { return true }

func (a *scopeChange) Steps(ctx context.Context) ([]changes.Step, error) {
	if a.level == a.previous {
		return nil, fmt.Errorf("%s holds that scope on %s already", a.person.Name, a.hostName)
	}
	steps := []changes.Step{&scopeStep{a: a}}
	// A person has an account on the machines their whole or guests scopes
	// cover: one comes with the scope, and goes, locked, with it.
	before, after := hasAccount(a.previous), hasAccount(a.level)
	if before == after {
		return steps, nil
	}
	more, err := a.s.accountSteps(ctx, a.person, after, nil, []int64{a.machine})
	return append(steps, more...), err
}

// hasAccount reports whether a scope at level gives an account on the
// machine.
func hasAccount(level ScopeLevel) bool {
	return level == Whole || level == Guests
}

// Undo gives back the scope as it was.
func (a *scopeChange) Undo() (string, any) {
	if a.previous == "" {
		return RemoveScopeKind, RemoveScopeParameters{Person: a.person.ID, Machine: a.machine, Previous: a.level}
	}
	return GiveScopeKind, GiveScopeParameters{Person: a.person.ID, Machine: a.machine, Level: a.previous, Previous: a.level}
}

type scopeStep struct{ a *scopeChange }

func (s *scopeStep) Name() string {
	a := s.a
	switch {
	case a.level == "":
		return fmt.Sprintf("Remove the %s scope of %s (%s) on %s", a.previous, a.person.Name, a.person.Username, a.hostName)
	case a.previous == "":
		return fmt.Sprintf("Give %s (%s) the %s scope on %s", a.person.Name, a.person.Username, a.level, a.hostName)
	}
	return fmt.Sprintf("Give %s (%s) the %s scope on %s, in place of the %s scope", a.person.Name, a.person.Username, a.level, a.hostName, a.previous)
}

// Effects: the scope as it was is kept to give back.
func (s *scopeStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (s *scopeStep) Done(ctx context.Context) (bool, error) {
	level, err := s.a.s.currentLevel(ctx, s.a.person.ID, s.a.machine)
	return level == s.a.level, err
}

func (s *scopeStep) Do(ctx context.Context) error {
	if hasAccount(s.a.previous) && !hasAccount(s.a.level) {
		defer s.a.s.lost(s.a.person.ID, s.a.machine)
	}
	if s.a.level == "" {
		_, err := s.a.s.db.Exec(ctx, "DELETE FROM accounts.scopes WHERE person_id = $1 AND machine_id = $2", s.a.person.ID, s.a.machine)
		return err
	}
	_, err := s.a.s.db.Exec(ctx, `
		INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (person_id, machine_id) DO UPDATE SET level = EXCLUDED.level, given_at = EXCLUDED.given_at`,
		s.a.person.ID, s.a.machine, s.a.level, s.a.s.now())
	return err
}

func (s *scopeStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the scope of %s on %s did not change", s.a.person.Name, s.a.hostName)
	}
	return err
}

// SetEveryChangeParameters mark a machine as needing approval for every
// change, or unmark it.
type SetEveryChangeParameters struct {
	Machine  int64 `json:"machine"`
	Required bool  `json:"required"`
}

func (s *Service) setEveryChangeAction(raw json.RawMessage) (changes.Action, error) {
	var p SetEveryChangeParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	name, err := s.machineName(context.Background(), p.Machine)
	if err != nil {
		return nil, err
	}
	return &everyChange{s: s, p: p, hostName: name}, nil
}

type everyChange struct {
	s        *Service
	p        SetEveryChangeParameters
	hostName string
}

func (a *everyChange) Targets() []string { return []string{machineTarget(a.p.Machine)} }

// Access: it changes who may change the machine without a second look.
func (a *everyChange) Access() bool { return true }

func (a *everyChange) Steps(ctx context.Context) ([]changes.Step, error) {
	var current bool
	if err := a.s.db.QueryRow(ctx, "SELECT approval_for_every_change FROM live.machines WHERE id = $1", a.p.Machine).Scan(&current); err != nil {
		return nil, err
	}
	if current == a.p.Required {
		return nil, fmt.Errorf("%s is marked so already", a.hostName)
	}
	return []changes.Step{&everyChangeStep{a: a}}, nil
}

// Undo marks the machine as it was.
func (a *everyChange) Undo() (string, any) {
	return SetEveryChangeKind, SetEveryChangeParameters{Machine: a.p.Machine, Required: !a.p.Required}
}

type everyChangeStep struct{ a *everyChange }

func (s *everyChangeStep) Name() string {
	if s.a.p.Required {
		return fmt.Sprintf("Make every change on %s need approval", s.a.hostName)
	}
	return fmt.Sprintf("Let changes on %s that are not risky run without approval", s.a.hostName)
}

// Effects: the mark as it was is given back by undoing.
func (s *everyChangeStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (s *everyChangeStep) Done(ctx context.Context) (bool, error) {
	var current bool
	err := s.a.s.db.QueryRow(ctx, "SELECT approval_for_every_change FROM live.machines WHERE id = $1", s.a.p.Machine).Scan(&current)
	return current == s.a.p.Required, err
}

func (s *everyChangeStep) Do(ctx context.Context) error {
	_, err := s.a.s.db.Exec(ctx, "UPDATE live.machines SET approval_for_every_change = $2 WHERE id = $1", s.a.p.Machine, s.a.p.Required)
	return err
}

func (s *everyChangeStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s is not marked as asked", s.a.hostName)
	}
	return err
}
