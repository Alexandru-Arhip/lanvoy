package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/names"
)

// The changes on terminals and consoles: a grant to open one on a machine
// that asks approval for every change, and its withdrawal, which undoes it.
const (
	GrantKind    = "grant-terminal"
	WithdrawKind = "withdraw-terminal-grant"
)

// GrantParameters let a person open one terminal on a machine, or its
// console: Kind says which, a terminal when empty.
type GrantParameters struct {
	Person  int64  `json:"person"`
	Machine int64  `json:"machine"`
	Kind    string `json:"kind,omitempty"`
}

// WithdrawParameters withdraw the grant a change made.
type WithdrawParameters struct {
	Change  int64 `json:"change"`
	Machine int64 `json:"machine"`
}

// Kinds returns the changes this package adds to the change engine.
func (s *Service) Kinds() map[string]changes.Kind {
	return map[string]changes.Kind{GrantKind: s.grantAction, WithdrawKind: s.withdrawAction}
}

func machineTarget(id int64) string { return fmt.Sprintf("machine:%d", id) }

func (s *Service) grantAction(raw json.RawMessage) (changes.Action, error) {
	var p GrantParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	switch p.Kind {
	case "":
		p.Kind = Terminal
	case Terminal, Console:
	default:
		return nil, fmt.Errorf("a grant opens a terminal or a console, not %q", p.Kind)
	}
	return &grant{s: s, p: p}, nil
}

type grant struct {
	s *Service
	p GrantParameters
}

func (a *grant) Targets() []string { return []string{machineTarget(a.p.Machine)} }

// Access: a terminal or a console is no change to accounts or scopes.
func (a *grant) Access() bool { return false }

func (a *grant) Steps(ctx context.Context) ([]changes.Step, error) {
	_, _, err := a.s.allowed(ctx, a.p.Kind, a.p.Person, a.p.Machine)
	switch {
	case err == nil:
		return nil, fmt.Errorf("a %s opens there without a grant", a.p.Kind)
	case !errors.Is(err, ErrNeedsGrant):
		return nil, err
	}
	p, err := a.s.people.Person(ctx, a.p.Person)
	if err != nil {
		return nil, err
	}
	m, err := a.s.machines.Machine(ctx, a.p.Machine)
	if err != nil {
		return nil, err
	}
	return []changes.Step{&grantStep{a: a, name: names.Person(p.ID), hostName: m.HostName}}, nil
}

// Undo withdraws the grant, if it is unused.
func (a *grant) Undo() (string, any) {
	return WithdrawKind, WithdrawParameters{Machine: a.p.Machine}
}

type grantStep struct {
	a        *grant
	name     string
	hostName string
}

func (s *grantStep) Name() string {
	what := "one terminal on " + s.hostName
	if s.a.p.Kind == Console {
		what = s.hostName + "'s console once"
	}
	return fmt.Sprintf("Let %s open %s within %d minutes", s.name, what, int(GrantLifetime.Minutes()))
}

// Effects: withdrawing an unused grant undoes it.
func (s *grantStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (s *grantStep) Done(ctx context.Context) (bool, error) {
	id, ok := changes.ChangeID(ctx)
	if !ok {
		return false, nil
	}
	var exists bool
	err := s.a.s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM live.terminal_grants WHERE change_id = $1)", id).Scan(&exists)
	return exists, err
}

func (s *grantStep) Do(ctx context.Context) error {
	id, ok := changes.ChangeID(ctx)
	if !ok {
		return errors.New("a grant is made by a change")
	}
	_, err := s.a.s.db.Exec(ctx, `
		INSERT INTO live.terminal_grants (change_id, person_id, machine_id, expires_at, kind) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (change_id) DO NOTHING`, id, s.a.p.Person, s.a.p.Machine, s.a.s.now().Add(GrantLifetime), s.a.p.Kind)
	return err
}

func (s *grantStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("the grant is not recorded")
	}
	return err
}

func (s *Service) withdrawAction(raw json.RawMessage) (changes.Action, error) {
	var p WithdrawParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &withdraw{s: s, p: p}, nil
}

type withdraw struct {
	s *Service
	p WithdrawParameters
}

func (a *withdraw) Targets() []string { return []string{machineTarget(a.p.Machine)} }
func (a *withdraw) Access() bool      { return false }

func (a *withdraw) Steps(context.Context) ([]changes.Step, error) {
	return []changes.Step{&withdrawStep{a: a}}, nil
}

type withdrawStep struct{ a *withdraw }

func (s *withdrawStep) Name() string {
	return "Withdraw the terminal grants on this machine that are still unused"
}

func (s *withdrawStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (s *withdrawStep) Done(ctx context.Context) (bool, error) {
	var left bool
	err := s.a.s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM live.terminal_grants WHERE machine_id = $1 AND NOT used AND expires_at > $2)",
		s.a.p.Machine, s.a.s.now()).Scan(&left)
	return !left, err
}

func (s *withdrawStep) Do(ctx context.Context) error {
	_, err := s.a.s.db.Exec(ctx, "UPDATE live.terminal_grants SET used = true WHERE machine_id = $1 AND NOT used", s.a.p.Machine)
	return err
}

func (s *withdrawStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("a grant is still unused")
	}
	return err
}
