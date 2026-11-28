package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
)

// GetCatalog shows the versions the catalog offers, their support and their
// images on the Lanvoy machine.
func (s *Server) GetCatalog(ctx context.Context, _ GetCatalogRequestObject) (GetCatalogResponseObject, error) {
	proxy, err := s.Catalog.Proxy(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	images := s.Catalog.Images()
	out := GetCatalog200JSONResponse{Proxy: proxy, Releases: make([]CatalogRelease, len(images))}
	for k, img := range images {
		r := CatalogRelease{
			Id: img.Release.ID, Name: img.Release.Name, Until: openapi_types.Date{Time: img.Release.Until},
			Offered: img.Release.Offered(now), State: img.State, File: img.File, Size: img.Size, Reason: img.Reason,
		}
		if !img.CheckedAt.IsZero() {
			at := img.CheckedAt
			r.CheckedAt = &at
		}
		out.Releases[k] = r
	}
	return out, nil
}

// DownloadImage downloads a release's image ahead of time, in the
// background.
func (s *Server) DownloadImage(_ context.Context, req DownloadImageRequestObject) (DownloadImageResponseObject, error) {
	r, ok := catalog.Find(s.Catalog.Releases(), req.Release)
	if !ok {
		return nil, fail(http.StatusNotFound, fmt.Errorf("the catalog has no release %q", req.Release))
	}
	if !r.Offered(time.Now()) {
		return nil, fail(http.StatusUnprocessableEntity, fmt.Errorf("%s left the catalog when its support ended", r.Name))
	}
	s.running.Go(func() {
		// A refusal is flagged, and the catalog shows it.
		_ = s.Catalog.Download(s.Background, r.ID)
	})
	return DownloadImage202Response{}, nil
}

// PreviewCatalogProxy previews setting the company's HTTPS proxy; only
// admins may.
func (s *Server) PreviewCatalogProxy(ctx context.Context, req PreviewCatalogProxyRequestObject) (PreviewCatalogProxyResponseObject, error) {
	if session(ctx).Role != access.Admin {
		return nil, fail(http.StatusForbidden, errors.New("only admins set the catalog's proxy"))
	}
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the proxy, empty for none"))
	}
	params, err := s.Catalog.ProxyParametersFor(ctx, req.Body.Proxy)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	p, err := s.preview(ctx, catalog.ProxyKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewCatalogProxy201JSONResponse{p}, nil
}
