package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// packages shows the packages installed by choice on a machine.
func packages(p *machines.Packages) *Packages {
	if p == nil {
		return nil
	}
	chosen := make([]ChosenPackage, len(p.Chosen))
	for i, c := range p.Chosen {
		chosen[i] = ChosenPackage{Name: c.Name, Origin: ChosenPackageOrigin(c.Origin)}
	}
	proxmox := p.Proxmox
	if proxmox == nil {
		proxmox = []string{}
	}
	return &Packages{Chosen: chosen, Proxmox: proxmox}
}

// PreviewInstallPackages previews installing packages on machines.
func (s *Server) PreviewInstallPackages(ctx context.Context, req PreviewInstallPackagesRequestObject) (PreviewInstallPackagesResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the packages and machines"))
	}
	params, err := s.Machines.InstallPackagesParametersFor(ctx, req.Body.Machines, req.Body.Packages)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.PackagesKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewInstallPackages201JSONResponse{p}, nil
}

// PreviewRemovePackages previews removing packages from machines.
func (s *Server) PreviewRemovePackages(ctx context.Context, req PreviewRemovePackagesRequestObject) (PreviewRemovePackagesResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the packages and machines"))
	}
	params, err := s.Machines.RemovePackagesParametersFor(ctx, req.Body.Machines, req.Body.Packages)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.PackagesKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewRemovePackages201JSONResponse{p}, nil
}
