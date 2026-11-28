package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// value returns what a pointer holds, or the zero value.
func value[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// PreviewNetworkChange previews setting up bonds, bridges and VLAN
// interfaces on a machine, or changing those Lanvoy set up.
func (s *Server) PreviewNetworkChange(ctx context.Context, req PreviewNetworkChangeRequestObject) (PreviewNetworkChangeResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the interfaces to set up"))
	}
	specs := make([]machines.InterfaceSpec, len(req.Body.Interfaces))
	for i, x := range req.Body.Interfaces {
		specs[i] = machines.InterfaceSpec{
			Kind: x.Kind, Name: x.Name, Cards: value(x.Cards), Mode: value(x.Mode), Port: value(x.Port),
			Parent: value(x.Parent), VLAN: value(x.Vlan), Subnet: value(x.Subnet), Address: value(x.Address),
		}
	}
	params, err := s.Machines.ConfigureNetworkParametersFor(ctx, req.Machine, session(ctx).PersonID, specs)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.ConfigureNetworkKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewNetworkChange201JSONResponse{p}, nil
}

// PreviewNetworkRemoval previews removing bonds, bridges and VLAN
// interfaces Lanvoy set up on a machine.
func (s *Server) PreviewNetworkRemoval(ctx context.Context, req PreviewNetworkRemovalRequestObject) (PreviewNetworkRemovalResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the interfaces to remove"))
	}
	params, err := s.Machines.NetworkRemovalParametersFor(ctx, req.Machine, session(ctx).PersonID, req.Body.Names)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.RemoveNetworkKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewNetworkRemoval201JSONResponse{p}, nil
}
