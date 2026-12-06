package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// PreviewInspect previews inspecting a machine through Lanvoy's boot image.
func (s *Server) PreviewInspect(ctx context.Context, req PreviewInspectRequestObject) (PreviewInspectResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the subnet"))
	}
	params, err := s.Machines.InspectParametersFor(ctx, req.Machine, req.Body.Subnet)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.InspectKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewInspect201JSONResponse{p}, nil
}

// PreviewInstall previews installing a system of the catalog on a machine.
func (s *Server) PreviewInstall(ctx context.Context, req PreviewInstallRequestObject) (PreviewInstallResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the release, the disk, the name and the subnet"))
	}
	b := req.Body
	repository := ""
	if b.Repository != nil {
		repository = string(*b.Repository)
	}
	params, err := s.Machines.InstallParametersFor(ctx, req.Machine, session(ctx).PersonID, b.Release, b.Disk, value(b.Mirror), b.Name, b.Subnet, repository)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.InstallKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewInstall201JSONResponse{p}, nil
}

// PreviewWipe previews wiping every disk of a machine.
func (s *Server) PreviewWipe(ctx context.Context, req PreviewWipeRequestObject) (PreviewWipeResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the subnet"))
	}
	params, err := s.Machines.WipeParametersFor(ctx, req.Machine, session(ctx).PersonID, req.Body.Subnet)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.WipeKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewWipe201JSONResponse{p}, nil
}

func inspection(i *machines.Inspection) *Inspection {
	if i == nil {
		return nil
	}
	r := i.Report
	cards := make([]InspectedCard, len(r.NetworkCards))
	for n, c := range r.NetworkCards {
		cards[n] = InspectedCard{Name: c.Name, Mac: c.MAC}
	}
	disks := make([]InspectedDisk, len(r.Disks))
	for n, d := range r.Disks {
		disks[n] = InspectedDisk{Name: d.Name, Model: d.Model, SerialNumber: d.SerialNumber, SizeBytes: d.SizeBytes,
			Kind: InspectedDiskKind(d.Kind), Transport: d.Transport, Empty: d.Empty}
	}
	return &Inspection{
		InspectedAt: i.At, Uuid: r.UUID, SerialNumber: r.SerialNumber, Manufacturer: r.Manufacturer, Model: r.Model,
		Reached: r.Reached, NetworkCards: cards, Disks: disks,
	}
}
