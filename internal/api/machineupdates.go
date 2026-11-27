package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// machineUpdates shows what the record holds of a machine's updates.
func machineUpdates(u *machines.Updates) *MachineUpdates {
	if u == nil {
		return nil
	}
	pending := make([]PendingUpdate, len(u.Pending))
	for i, p := range u.Pending {
		pending[i] = PendingUpdate{Name: p.Name, From: p.From, To: p.To, Security: p.Security, Official: p.Official}
	}
	out := &MachineUpdates{
		Pending: pending, SecurityCount: u.SecurityCount(), RestartNeeded: u.RestartNeeded, UpdatesItself: u.UpdatesItself,
		WorkedOut: u.Pending != nil, Error: u.Error,
	}
	if !u.WorkedOutAt.IsZero() {
		out.WorkedOutAt = &u.WorkedOutAt
	}
	return out
}

// PreviewApplyUpdates previews applying updates on machines.
func (s *Server) PreviewApplyUpdates(ctx context.Context, req PreviewApplyUpdatesRequestObject) (PreviewApplyUpdatesResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the machines, and which updates"))
	}
	params, err := s.Machines.UpdatesParametersFor(ctx, req.Body.Machines, req.Body.SecurityOnly, req.Body.Restart)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.UpdatesKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewApplyUpdates201JSONResponse{p}, nil
}

// PreviewRestart previews restarting machines, one at a time.
func (s *Server) PreviewRestart(ctx context.Context, req PreviewRestartRequestObject) (PreviewRestartResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the machines"))
	}
	p, err := s.preview(ctx, machines.RestartKind, machines.RestartParameters{Machines: req.Body.Machines})
	if err != nil {
		return nil, err
	}
	return PreviewRestart201JSONResponse{p}, nil
}
