package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// ListFlags lists what someone should act on, each flag with what it is on
// and its acknowledgment.
func (s *Server) ListFlags(ctx context.Context, _ ListFlagsRequestObject) (ListFlagsResponseObject, error) {
	list, err := s.Flags.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make(ListFlags200JSONResponse, len(list))
	for i, f := range list {
		out[i] = Flag{Subject: f.Subject, Kind: f.Kind(), Level: FlagLevel(f.Level), Message: f.Message, RaisedAt: f.RaisedAt}
		if f.Thing.Kind != "" {
			thing := FlagThing{Kind: FlagThingKind(f.Thing.Kind), Name: f.Thing.Name}
			if f.Thing.ID != 0 {
				thing.Id = &f.Thing.ID
			}
			out[i].Thing = &thing
		}
		if a := f.Acknowledgment; a != nil {
			out[i].Acknowledgment = &Acknowledgment{Person: a.PersonID, Name: a.PersonName, At: a.At, Note: a.Note, Level: AcknowledgmentLevel(a.Level)}
		}
	}
	return out, nil
}

// flagError gives an error from acknowledging its status.
func flagError(err error) error {
	switch {
	case errors.Is(err, flags.ErrNoFlag):
		return fail(http.StatusNotFound, err)
	case errors.Is(err, flags.ErrAcknowledged), errors.Is(err, flags.ErrNotAcknowledged):
		return fail(http.StatusConflict, err)
	case errors.Is(err, flags.ErrNoNote), errors.Is(err, flags.ErrLongNote):
		return fail(http.StatusUnprocessableEntity, err)
	case errors.Is(err, flags.ErrNotYours):
		return fail(http.StatusForbidden, err)
	}
	return err
}

// AcknowledgeFlag records that the person signed in says a flag can wait.
func (s *Server) AcknowledgeFlag(ctx context.Context, req AcknowledgeFlagRequestObject) (AcknowledgeFlagResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the flag's subject and a note"))
	}
	if err := s.Flags.Acknowledge(ctx, req.Body.Subject, session(ctx).PersonID, req.Body.Note); err != nil {
		return nil, flagError(err)
	}
	return AcknowledgeFlag204Response{}, nil
}

// WithdrawAcknowledgment takes back a flag's acknowledgment, for whoever gave
// it or an admin.
func (s *Server) WithdrawAcknowledgment(ctx context.Context, req WithdrawAcknowledgmentRequestObject) (WithdrawAcknowledgmentResponseObject, error) {
	who := session(ctx)
	if err := s.Flags.Withdraw(ctx, req.Params.Subject, who.PersonID, who.Role == access.Admin); err != nil {
		return nil, flagError(err)
	}
	return WithdrawAcknowledgment204Response{}, nil
}
