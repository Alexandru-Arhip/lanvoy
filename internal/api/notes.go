package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/model"
	"github.com/Alexandru-Arhip/lanvoy/internal/notes"
)

// noteOut writes a note out, with the thing it is on.
func noteOut(n notes.Note, on model.Box) Note {
	out := Note{Thing: on.Thing, Name: on.Name, Kind: on.Kind, Text: n.Text, Version: n.Version}
	if n.Version > 0 {
		who := n.EditedByName
		if who == "" {
			who = "Lanvoy"
		}
		out.EditedBy, out.EditedAt = &who, &n.EditedAt
	}
	return out
}

// noted finds the thing a note is on, refusing a malformed name and one the
// model no longer holds.
func (s *Server) noted(ctx context.Context, thing string) (model.Box, error) {
	t, err := model.ParseThing(thing)
	if err != nil {
		return model.Box{}, fail(http.StatusBadRequest, err)
	}
	on, err := s.Model.Describe(ctx, t.String())
	if errors.Is(err, model.ErrNoThing) {
		return model.Box{}, fail(http.StatusNotFound, err)
	}
	return on, err
}

// ListNotes lists every note, with the thing it is on.
func (s *Server) ListNotes(ctx context.Context, _ ListNotesRequestObject) (ListNotesResponseObject, error) {
	list, err := s.Model.Notes(ctx)
	if err != nil {
		return nil, err
	}
	out := make(ListNotes200JSONResponse, len(list))
	for i, n := range list {
		note := noteOut(n.Note, n.On)
		out[i] = NoteListing{Thing: note.Thing, Name: note.Name, Kind: note.Kind, Text: note.Text, Version: note.Version,
			EditedBy: note.EditedBy, EditedAt: note.EditedAt, Level: ThingLevel(n.On.Level)}
	}
	return out, nil
}

// GetNote returns a thing's note.
func (s *Server) GetNote(ctx context.Context, req GetNoteRequestObject) (GetNoteResponseObject, error) {
	on, err := s.noted(ctx, req.Params.Thing)
	if err != nil {
		return nil, err
	}
	n, err := s.Notes.Note(ctx, on.Thing)
	if err != nil {
		return nil, err
	}
	return GetNote200JSONResponse(noteOut(n, on)), nil
}

// SaveNote saves a thing's note, from the version the person read.
func (s *Server) SaveNote(ctx context.Context, req SaveNoteRequestObject) (SaveNoteResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the note's text and the version it starts from"))
	}
	on, err := s.noted(ctx, req.Params.Thing)
	if err != nil {
		return nil, err
	}
	n, err := s.Notes.Save(ctx, notes.Save{Thing: on.Thing, Name: on.Name, Text: req.Body.Text, From: req.Body.From,
		Person: session(ctx).PersonID, Confirmed: req.Body.Confirmed != nil && *req.Body.Confirmed})
	var stale notes.StaleError
	var secret notes.SecretError
	var invalid notes.InvalidError
	switch {
	case errors.As(err, &stale):
		return SaveNote409JSONResponse{Message: stale.Error(), Current: noteOut(stale.Current, on)}, nil
	case errors.As(err, &secret):
		findings := make([]NoteFinding, len(secret.Findings))
		for i, f := range secret.Findings {
			findings[i] = NoteFinding{Line: f.Line, What: f.What}
		}
		return SaveNote422JSONResponse{Message: secret.Error(), Findings: findings}, nil
	case errors.As(err, &invalid):
		return nil, fail(http.StatusBadRequest, err)
	case err != nil:
		return nil, err
	}
	return SaveNote200JSONResponse(noteOut(n, on)), nil
}

// GetNoteVersion returns one version of a note, as the history keeps it.
func (s *Server) GetNoteVersion(ctx context.Context, req GetNoteVersionRequestObject) (GetNoteVersionResponseObject, error) {
	v, err := s.Notes.Version(ctx, req.Version)
	if errors.Is(err, notes.ErrNoVersion) {
		return nil, fail(http.StatusNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	who := v.PersonName
	if who == "" {
		who = "Lanvoy"
	}
	return GetNoteVersion200JSONResponse{Id: v.ID, Thing: v.Thing, ThingName: v.ThingName, Text: v.Text, Previous: v.Previous,
		Version: v.Version, Who: who, At: v.At, Warned: v.Warned}, nil
}
