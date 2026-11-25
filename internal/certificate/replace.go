package certificate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// ReplaceKind is the access change that makes Lanvoy serve another
// certificate: whoever holds a certificate's key can read every sign-in, so
// it is approved like one, with a fresh code.
const ReplaceKind = "replace-certificate"

// ReplaceParameters name the certificate to serve, and the one served when
// the change was asked for, which undoing it serves again.
type ReplaceParameters struct {
	Certificate int64 `json:"certificate"`
	Previous    int64 `json:"previous,omitempty"`
}

// Kinds returns the actions this package adds to the change engine.
func (s *Service) Kinds() map[string]changes.Kind {
	return map[string]changes.Kind{ReplaceKind: s.replaceAction}
}

// ReplaceParametersFor names the certificate id for a replacement of the one
// served now.
func (s *Service) ReplaceParametersFor(ctx context.Context, id int64) (ReplaceParameters, error) {
	p := ReplaceParameters{Certificate: id}
	switch served, err := s.Served(ctx); {
	case err == nil:
		p.Previous = served.ID
	case !errors.Is(err, ErrNoCertificate):
		return ReplaceParameters{}, err
	}
	return p, nil
}

func (s *Service) replaceAction(raw json.RawMessage) (changes.Action, error) {
	var p ReplaceParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &replace{s: s, p: p}, nil
}

type replace struct {
	s *Service
	p ReplaceParameters
}

func (a *replace) Targets() []string {
	return []string{"Lanvoy's certificate"}
}

// Access: the certificate's key can read every sign-in.
func (a *replace) Access() bool {
	return true
}

func (a *replace) Steps(ctx context.Context) ([]changes.Step, error) {
	next, err := a.s.info(ctx, a.p.Certificate)
	if err != nil {
		return nil, err
	}
	step := &serveStep{a: a, next: next}
	if a.p.Previous != 0 {
		previous, err := a.s.info(ctx, a.p.Previous)
		if err != nil {
			return nil, err
		}
		step.previous = &previous
	}
	return []changes.Step{step}, nil
}

// Undo serves the previous certificate again.
func (a *replace) Undo() (string, any) {
	return ReplaceKind, ReplaceParameters{Certificate: a.p.Previous, Previous: a.p.Certificate}
}

type serveStep struct {
	a        *replace
	next     Info
	previous *Info
}

func (s *serveStep) Name() string {
	name := fmt.Sprintf("Serve the certificate for %s, valid until %s, fingerprint %s",
		strings.Join(s.next.Names, ", "), s.next.NotAfter.UTC().Format(time.DateOnly), s.next.Fingerprint)
	if s.previous != nil {
		name += ", in place of " + s.previous.Fingerprint
	}
	return name
}

// Effects: nothing stops, and the previous certificate is kept to serve again.
func (s *serveStep) Effects() changes.Effects {
	return changes.Effects{Undoable: s.previous != nil}
}

func (s *serveStep) Done(ctx context.Context) (bool, error) {
	served, err := s.a.s.Served(ctx)
	if errors.Is(err, ErrNoCertificate) {
		return false, nil
	}
	return err == nil && served.ID == s.next.ID, err
}

func (s *serveStep) Do(ctx context.Context) error {
	if time.Now().After(s.next.NotAfter) {
		return fmt.Errorf("the certificate expired on %s", s.next.NotAfter.UTC().Format(time.DateOnly))
	}
	return s.a.s.serve(ctx, s.next.ID)
}

func (s *serveStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("the certificate served is not the one given")
	}
	return err
}
