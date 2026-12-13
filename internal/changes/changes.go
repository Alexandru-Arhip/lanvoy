// Package changes runs changes as design/concepts/changes.md describes: one
// action per change, a preview of its steps and their effects, steps that
// check the state before acting and the result after, reports, locks and
// interruptions.
package changes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/names"
)

// Action is what an engineer asks for. Lanvoy expands it into steps.
type Action interface {
	// Targets names what the change acts on. Each is locked while the
	// change runs.
	Targets() []string

	// Access reports whether the action is an access change, such as
	// connecting a machine, which always needs approval.
	Access() bool

	// Steps expands the action into its steps, in order, from the
	// infrastructure as it is now.
	Steps(ctx context.Context) ([]Step, error)
}

// ScopedAction is an action approved by other targets than the ones it
// locks: disabling a person locks the machines it locks them out of, yet is
// approved as account management, by role.
type ScopedAction interface {
	// ScopeTargets names what the scopes judge the change by.
	ScopeTargets() []string
}

// scopeTargets returns what the scopes judge an action by.
func scopeTargets(a Action) []string {
	if s, ok := a.(ScopedAction); ok {
		return s.ScopeTargets()
	}
	return a.Targets()
}

// Step is one part of a change.
type Step interface {
	// Name says what the step does, for the preview and the report.
	Name() string

	// Effects says what the step does beyond its purpose.
	Effects() Effects

	// Done checks the state before acting. It reports true when the step's
	// work is already done, so running a step again does no harm.
	Done(ctx context.Context) (bool, error)

	// Do acts.
	Do(ctx context.Context) error

	// Check verifies the result after acting, before the next step starts.
	Check(ctx context.Context) error
}

// Effects is what a step does beyond its purpose.
type Effects struct {
	// Stops lists what stops.
	Stops []string

	// Destroys lists the data destroyed.
	Destroys []string

	// Undoable is false unless a step says otherwise, so one that forgets
	// errs on the side of caution.
	Undoable bool

	// Reverts marks a step that changes a machine's network: the machine
	// restores its previous settings on its own if Lanvoy cannot reach it
	// on the new ones in time, the one exception to nothing being undone
	// automatically.
	Reverts bool
}

// Kind builds an action from the parameters stored with its change.
type Kind func(parameters json.RawMessage) (Action, error)

// Engine previews changes, has them approved, runs them and reports on them.
type Engine struct {
	db        *pgxpool.Pool
	approvers Approvers
	kinds     map[string]Kind
	notified  func(changeID int64)

	// starting is held while a change begins and while Lanvoy is held for an
	// update, so no change slips in between the two.
	starting sync.Mutex
	held     bool
	gate     func(context.Context) error
}

// OnChange has the engine call f whenever a change is previewed, approved or
// makes progress, for live state. Set it before the engine is used.
func (e *Engine) OnChange(f func(changeID int64)) {
	e.notified = f
}

func (e *Engine) notify(changeID int64) {
	if e.notified != nil {
		e.notified(changeID)
	}
}

// ErrHeld means Lanvoy is updating, and no change starts until the update
// ends.
var ErrHeld = errors.New("Lanvoy is updating; start the change once the update is done") //nolint:staticcheck // Lanvoy is a name.

// ErrBusy means a change runs, or an update holds Lanvoy already, so
// Lanvoy cannot be held for another.
var ErrBusy = errors.New("a change or an update runs")

// SetGate has the engine ask gate before any change starts, as when an
// update outlives the core that began it. Set it before the engine is used.
func (e *Engine) SetGate(gate func(context.Context) error) {
	e.gate = gate
}

// Hold keeps any change from starting until release is called. It refuses
// with ErrBusy while a change runs.
func (e *Engine) Hold(ctx context.Context) (release func(), err error) {
	e.starting.Lock()
	defer e.starting.Unlock()
	var busy bool
	if err := e.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM engine.locks)").Scan(&busy); err != nil {
		return nil, err
	}
	if busy || e.held {
		return nil, ErrBusy
	}
	e.held = true
	return func() {
		e.starting.Lock()
		e.held = false
		e.starting.Unlock()
	}, nil
}

// New returns an Engine that keeps its record in db, connected as the core's
// role, asks approvers who may approve, and builds actions of the given kinds.
func New(db *pgxpool.Pool, approvers Approvers, kinds map[string]Kind) *Engine {
	return &Engine{db: db, approvers: approvers, kinds: maps.Clone(kinds)}
}

// Preview is what Lanvoy shows before a change runs.
type Preview struct {
	ChangeID int64
	Targets  []string
	Access   bool
	Steps    []PlannedStep

	// Undoes names the change this one undoes, or is zero.
	Undoes int64

	// ApprovalReasons says why the change needs approval; none means it
	// can start on its own.
	ApprovalReasons []string
}

// PlannedStep is a step as the preview shows it.
type PlannedStep struct {
	Position int
	Name     string
	Effects  Effects
}

// Preview expands an action of the given kind into its steps, and records it
// as a change that a person asked for. A preview that never runs locks and
// reserves nothing.
func (e *Engine) Preview(ctx context.Context, requestedBy int64, kind string, parameters any) (Preview, error) {
	return e.preview(ctx, requestedBy, kind, parameters, 0)
}

// preview records a change, which undoes another when undoes is not zero.
func (e *Engine) preview(ctx context.Context, requestedBy int64, kind string, parameters any, undoes int64) (Preview, error) {
	encoded, err := json.Marshal(parameters)
	if err != nil {
		return Preview{}, fmt.Errorf("encode the parameters: %w", err)
	}
	action, steps, err := e.expand(ctx, kind, encoded)
	if err != nil {
		return Preview{}, err
	}
	planned := describe(steps)

	preview := Preview{Targets: action.Targets(), Access: action.Access(), Steps: planned, Undoes: undoes}
	scope, err := e.scopeReasons(ctx, requestedBy, scopeTargets(action))
	if err != nil {
		return Preview{}, err
	}
	preview.ApprovalReasons = append(approvalReasons(preview.Access, preview.Targets, planned), scope...)
	err = pgx.BeginFunc(ctx, e.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO history.changes (requested_by, action, parameters, targets, access, undoes, scope_reasons)
			VALUES ($1, $2, $3, $4, $5, NULLIF($6, 0), $7) RETURNING id`,
			requestedBy, kind, encoded, preview.Targets, preview.Access, undoes, nonNil(scope)).Scan(&preview.ChangeID); err != nil {
			return err
		}
		for _, s := range planned {
			if _, err := tx.Exec(ctx, `
				INSERT INTO history.change_steps (change_id, position, name, stops, destroys, undoable, reverts)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				preview.ChangeID, s.Position, s.Name, nonNil(s.Effects.Stops), nonNil(s.Effects.Destroys), s.Effects.Undoable, s.Effects.Reverts); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Preview{}, fmt.Errorf("record the change: %w", err)
	}
	e.notify(preview.ChangeID)
	// The record keeps people named by number; who reads the preview sees
	// them named.
	return preview, fillPreview(ctx, e.db, &preview)
}

// fillPreview fills in the people a preview names by number.
func fillPreview(ctx context.Context, q names.Querier, p *Preview) error {
	var texts []*string
	for i := range p.Steps {
		texts = append(texts, stepTexts(&p.Steps[i])...)
	}
	for i := range p.ApprovalReasons {
		texts = append(texts, &p.ApprovalReasons[i])
	}
	return names.Fill(ctx, q, texts...)
}

func stepTexts(s *PlannedStep) []*string {
	texts := []*string{&s.Name}
	for i := range s.Effects.Stops {
		texts = append(texts, &s.Effects.Stops[i])
	}
	for i := range s.Effects.Destroys {
		texts = append(texts, &s.Effects.Destroys[i])
	}
	return texts
}

// scopeReasons asks the approvers why a change on targets needs approval
// beyond its effects; an engine without approvers knows of none.
func (e *Engine) scopeReasons(ctx context.Context, requester int64, targets []string) ([]string, error) {
	if e.approvers == nil {
		return nil, nil
	}
	reasons, err := e.approvers.ScopeReasons(ctx, requester, targets)
	if err != nil {
		return nil, fmt.Errorf("read the scopes: %w", err)
	}
	return reasons, nil
}

// describe returns steps as a preview shows them.
func describe(steps []Step) []PlannedStep {
	planned := make([]PlannedStep, len(steps))
	for i, s := range steps {
		planned[i] = PlannedStep{Position: i + 1, Name: s.Name(), Effects: s.Effects()}
	}
	return planned
}

// expand builds an action and its steps, which must not be empty.
func (e *Engine) expand(ctx context.Context, kind string, parameters json.RawMessage) (Action, []Step, error) {
	build, ok := e.kinds[kind]
	if !ok {
		return nil, nil, fmt.Errorf("no action of kind %q", kind)
	}
	action, err := build(parameters)
	if err != nil {
		return nil, nil, fmt.Errorf("build the action: %w", err)
	}
	if len(action.Targets()) == 0 {
		return nil, nil, errors.New("an action acts on at least one target")
	}
	steps, err := action.Steps(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("expand the action into steps: %w", err)
	}
	if len(steps) == 0 {
		return nil, nil, errors.New("an action has at least one step")
	}
	return action, steps, nil
}

// samePreview reports whether a fresh expansion shows what the preview did.
func samePreview(previewed Preview, action Action, planned []PlannedStep) bool {
	if !slices.Equal(previewed.Targets, action.Targets()) || previewed.Access != action.Access() ||
		len(previewed.Steps) != len(planned) {
		return false
	}
	for i, p := range previewed.Steps {
		q := planned[i]
		if p.Name != q.Name || p.Effects.Undoable != q.Effects.Undoable || p.Effects.Reverts != q.Effects.Reverts ||
			!slices.Equal(nonNil(p.Effects.Stops), nonNil(q.Effects.Stops)) ||
			!slices.Equal(nonNil(p.Effects.Destroys), nonNil(q.Effects.Destroys)) {
			return false
		}
	}
	return true
}

// nonNil stores an empty list rather than a missing one.
func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}
