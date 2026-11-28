package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// settings shows what Lanvoy read of a machine's time servers and console.
func settings(s *machines.Settings) *Settings {
	if s == nil {
		return nil
	}
	servers, lanvoy := s.TimeServers, s.LanvoyTimeServers
	if servers == nil {
		servers = []string{}
	}
	if lanvoy == nil {
		lanvoy = []string{}
	}
	resolvers, lanvoyResolvers := s.Resolvers, s.LanvoyResolvers
	if resolvers == nil {
		resolvers = []string{}
	}
	if lanvoyResolvers == nil {
		lanvoyResolvers = []string{}
	}
	return &Settings{
		TimeDaemon: SettingsTimeDaemon(s.TimeDaemon), TimeServers: servers, LanvoyTimeServers: lanvoy,
		Console: s.ConsoleText(), ConsoleOn: s.Console.On(), ConsoleByLanvoy: s.Console.Lanvoy, ConsoleBoot: s.Console.Boot,
		Resolvers: resolvers, LanvoyResolvers: lanvoyResolvers,
	}
}

// PreviewRename previews giving a machine a new host name.
func (s *Server) PreviewRename(ctx context.Context, req PreviewRenameRequestObject) (PreviewRenameResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the name"))
	}
	params, err := s.Machines.RenameParametersFor(ctx, req.Machine, req.Body.Name)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.RenameKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewRename201JSONResponse{p}, nil
}

// PreviewTimeServers previews setting the time servers of machines.
func (s *Server) PreviewTimeServers(ctx context.Context, req PreviewTimeServersRequestObject) (PreviewTimeServersResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the servers and machines"))
	}
	params, err := s.Machines.TimeServersParametersFor(ctx, req.Body.Machines, req.Body.Servers)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.TimeServersKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewTimeServers201JSONResponse{p}, nil
}

// PreviewConsole previews sending the console of machines to serial, or
// taking off what Lanvoy added for it.
func (s *Server) PreviewConsole(ctx context.Context, req PreviewConsoleRequestObject) (PreviewConsoleResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send whether the console goes to serial, and the machines"))
	}
	p, err := s.preview(ctx, machines.ConsoleKind, machines.ConsoleParameters{Machines: req.Body.Machines, On: req.Body.On})
	if err != nil {
		return nil, err
	}
	return PreviewConsole201JSONResponse{p}, nil
}

// PreviewResolvers previews giving machines their subnet's DNS servers, or
// giving them back their own.
func (s *Server) PreviewResolvers(ctx context.Context, req PreviewResolversRequestObject) (PreviewResolversResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send whether the machines take their subnet's DNS servers, and the machines"))
	}
	params, err := s.Machines.ResolversParametersFor(ctx, req.Body.Machines, req.Body.On)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.ResolversKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewResolvers201JSONResponse{p}, nil
}
