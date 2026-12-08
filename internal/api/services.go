package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/terminal"
)

// services shows what the last read found of a machine's system services.
func services(s *machines.SystemServices) *MachineServices {
	if s == nil {
		return nil
	}
	out := &MachineServices{State: s.State, Units: make([]SystemService, len(s.Units))}
	for i, u := range s.Units {
		out.Units[i] = SystemService{
			Unit: u.Unit, Description: u.Description, State: SystemServiceState(u.State()), AtBoot: u.AtBoot(),
			Daemon: u.Daemon(), Restartable: u.Restartable(), Result: u.Result,
		}
	}
	return out
}

// PreviewRestartService previews restarting a system service, or running a
// failed job again.
func (s *Server) PreviewRestartService(ctx context.Context, req PreviewRestartServiceRequestObject) (PreviewRestartServiceResponseObject, error) {
	params, err := s.Machines.RestartServiceParametersFor(ctx, req.Machine, req.Unit)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.RestartServiceKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewRestartService201JSONResponse{p}, nil
}

// CheckServiceLogs says whether the signed-in person may read a service's
// logs now, or may not, and why.
func (s *Server) CheckServiceLogs(ctx context.Context, req CheckServiceLogsRequestObject) (CheckServiceLogsResponseObject, error) {
	err := s.Terminal.AllowedLogs(ctx, session(ctx).PersonID, req.Machine, machines.Workload{Kind: machines.WorkloadService, Name: req.Unit})
	switch {
	case err == nil:
		return CheckServiceLogs200JSONResponse{State: Allowed, Reason: ""}, nil
	case errors.Is(err, terminal.ErrNotAllowed):
		return CheckServiceLogs200JSONResponse{State: NotAllowed, Reason: err.Error()}, nil
	}
	return nil, fail(http.StatusNotFound, err)
}

// logsSocket upgrades to a WebSocket carrying a service's logs.
func (s *Server) logsSocket(w http.ResponseWriter, r *http.Request) {
	s.sessionSocket(w, r, terminal.Logs)
}
