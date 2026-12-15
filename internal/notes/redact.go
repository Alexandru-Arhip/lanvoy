package notes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/names"
)

// RedactKind is the change that redacts a note's earlier version that holds
// a secret, as design/features/documentation.md describes under "Notes": its
// text gives way to a line naming the change, while its author and time
// stay. It cannot be undone.
const RedactKind = "redact-note-version"

var (
	// ErrRedacted means the version is redacted already.
	ErrRedacted = errors.New("the version is redacted already")
	// ErrCurrentVersion means the version is the note as it stands, which an
	// ordinary edit replaces first.
	ErrCurrentVersion = errors.New("the version is the note's current one; save the note without the secret first")
)

// Copies reach the copies of a redacted version's text beyond the record's
// rows: the database's files and log, the update snapshots, the backups and
// the export. The core provides them.
type Copies interface {
	NoteCopySteps(ctx context.Context, edit, by int64) ([]changes.Step, error)
}

// UseCopies has the redaction reach the copies of a version's text. Set it
// before the service is used.
func (s *Service) UseCopies(c Copies) {
	s.copies = c
}

// Kinds returns the change this package adds to the change engine.
func (s *Service) Kinds() map[string]changes.Kind {
	return map[string]changes.Kind{RedactKind: s.redactAction}
}

// RedactParameters name the version to redact, by its history entry's
// number, and the admin who asks.
type RedactParameters struct {
	Version int64 `json:"version"`
	By      int64 `json:"by"`
}

// RedactParametersFor checks that a version can be redacted: it exists, is
// not redacted yet, and is not the note as it stands. A retry of the change
// checks only the last again.
func (s *Service) RedactParametersFor(ctx context.Context, version, by int64) (RedactParameters, error) {
	v, err := s.Version(ctx, version)
	if err != nil {
		return RedactParameters{}, err
	}
	if v.Redacted != 0 {
		return RedactParameters{}, ErrRedacted
	}
	if err := s.notCurrent(ctx, v); err != nil {
		return RedactParameters{}, err
	}
	return RedactParameters{Version: version, By: by}, nil
}

// notCurrent refuses the version the note stands at.
func (s *Service) notCurrent(ctx context.Context, v Version) error {
	current, err := s.Note(ctx, v.Thing)
	if err == nil && current.Version == v.Version {
		err = ErrCurrentVersion
	}
	return err
}

func (s *Service) redactAction(raw json.RawMessage) (changes.Action, error) {
	var p RedactParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &redact{s: s, p: p}, nil
}

// redact redacts one version of a note, then reaches the copies.
type redact struct {
	s *Service
	p RedactParameters
}

// Targets: the version, so two redactions of it do not run at once.
func (a *redact) Targets() []string { return []string{fmt.Sprintf("note version:%d", a.p.Version)} }

// Access: approved like an access change, as an exception to the history.
func (a *redact) Access() bool { return true }

// Steps are the same however far a run got, so a retry finds them again.
func (a *redact) Steps(ctx context.Context) ([]changes.Step, error) {
	v, err := a.s.Version(ctx, a.p.Version)
	if err != nil {
		return nil, err
	}
	if err := a.s.notCurrent(ctx, v); err != nil {
		return nil, err
	}
	steps := []changes.Step{&redactStep{a: a, v: v}}
	if a.s.copies != nil {
		more, err := a.s.copies.NoteCopySteps(ctx, a.p.Version, a.p.By)
		if err != nil {
			return nil, err
		}
		steps = append(steps, more...)
	}
	return steps, nil
}

type redactStep struct {
	a *redact
	v Version
}

// what names the version, as the step and its effect say.
func (s *redactStep) what() string {
	who := "Lanvoy"
	if s.v.Person != 0 {
		who = names.Person(s.v.Person)
	}
	return fmt.Sprintf("version %d of the note on %s, saved by %s on %s", s.v.Version, s.v.ThingName, who, s.v.At.UTC().Format("2 January 2006 at 15:04 UTC"))
}

func (s *redactStep) Name() string {
	return "Redact " + s.what() + ": its text gives way to a line naming this change, and can no longer be read or restored. " +
		"The secret it holds must still be changed wherever it is used, since everyone could read it"
}

// Effects: the text goes for good.
func (s *redactStep) Effects() changes.Effects {
	return changes.Effects{Destroys: []string{"the text of " + s.what()}}
}

func (s *redactStep) Done(ctx context.Context) (bool, error) {
	var done bool
	err := s.a.s.db.QueryRow(ctx, "SELECT redacted_by IS NOT NULL FROM history.note_edits WHERE id = $1", s.a.p.Version).Scan(&done)
	return done, err
}

// Do redacts the version through the one function that may change the
// history, naming the change that runs it.
func (s *redactStep) Do(ctx context.Context) error {
	change, ok := changes.ChangeID(ctx)
	if !ok {
		return errors.New("a redaction runs only as a change")
	}
	if _, err := s.a.s.db.Exec(ctx, "SELECT history.redact_note_edit($1, $2)", s.a.p.Version, change); err != nil {
		return err
	}
	for _, f := range s.a.s.onChange {
		f()
	}
	return nil
}

func (s *redactStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the history still holds the text of version %d", s.v.Version)
	}
	return err
}
