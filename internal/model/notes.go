package model

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/Alexandru-Arhip/lanvoy/internal/notes"
)

// Describe returns a thing of the model as its trace shows it, for a note
// on it; ErrNoThing when the model no longer holds it.
func (s *Service) Describe(ctx context.Context, name string) (Box, error) {
	t, err := ParseThing(name)
	if err != nil {
		return Box{}, err
	}
	sn, err := s.snapshot(ctx)
	if err != nil {
		return Box{}, err
	}
	return sn.describe(t)
}

func (sn *snapshot) describe(t Thing) (Box, error) {
	if t.Kind == CompanyKind {
		return Box{Thing: CompanyKind, Name: "the company", Kind: "company", Level: OK, Noted: sn.noted[CompanyKind]}, nil
	}
	tr, err := sn.trace(t)
	if err != nil {
		return Box{}, err
	}
	for _, tier := range tr.Tiers {
		if tier.This {
			return tier.Boxes[0], nil
		}
	}
	return Box{}, ErrNoThing
}

// Noted is a note with the thing it is on.
type Noted struct {
	notes.Note
	On Box
}

// Notes returns every note that holds text on a thing the model holds, the
// company's first, then the latest saved first.
func (s *Service) Notes(ctx context.Context) ([]Noted, error) {
	list, err := s.notes.Notes(ctx)
	if err != nil {
		return nil, err
	}
	sn, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	var out []Noted
	for _, n := range list {
		t, err := ParseThing(n.Thing)
		if err != nil {
			continue
		}
		b, err := sn.describe(t)
		if err != nil {
			continue
		}
		if t.Kind == CompanyKind {
			out = append([]Noted{{Note: n, On: b}}, out...)
		} else {
			out = append(out, Noted{Note: n, On: b})
		}
	}
	return out, nil
}

// searchNotes adds the notes whose text holds q to the search's Notes
// group, each with the line that holds it.
func (s *Service) searchNotes(ctx context.Context, sn *snapshot, r *results, q string) error {
	list, err := s.notes.Matching(ctx, q)
	if err != nil {
		return err
	}
	for _, n := range list {
		t, err := ParseThing(n.Thing)
		if err != nil {
			continue
		}
		b, err := sn.describe(t)
		if err != nil {
			continue
		}
		r.add("Notes", Result{Thing: b.Thing, Name: b.Name, Kind: "note on " + strings.TrimPrefix(b.Kind, "the "), Detail: lineHolding(n.Text, q)})
	}
	return nil
}

// lineHolding is the line of text that holds q, shortened around it.
func lineHolding(text, q string) string {
	for line := range strings.SplitSeq(text, "\n") {
		i := strings.Index(strings.ToLower(line), strings.ToLower(q))
		if i < 0 {
			continue
		}
		line = strings.TrimSpace(line)
		if utf8.RuneCountInString(line) <= 100 {
			return line
		}
		runes := []rune(line)
		at := utf8.RuneCountInString(line[:min(i, len(line))])
		start := max(0, at-40)
		end := min(len(runes), start+100)
		out := string(runes[start:end])
		if start > 0 {
			out = "…" + out
		}
		if end < len(runes) {
			out += "…"
		}
		return out
	}
	return ""
}
