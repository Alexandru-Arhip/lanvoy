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
	out := GetCatalog200JSONResponse{Proxy: proxy, Releases: []CatalogRelease{}}
	at := map[string]int{} // Each release's place in the listing.
	for _, img := range s.Catalog.Images() {
		var checked *time.Time
		if !img.CheckedAt.IsZero() {
			t := img.CheckedAt
			checked = &t
		}
		received, total := downloaded(img)
		if img.Kind == catalog.Installer {
			at[img.Release.ID] = len(out.Releases)
			out.Releases = append(out.Releases, CatalogRelease{
				Id: img.Release.ID, Name: img.Release.Name, Until: openapi_types.Date{Time: img.Release.Until},
				Offered: img.Release.Offered(now), State: img.State, File: img.File, Size: img.Size, Reason: img.Reason, CheckedAt: checked,
				Received: received, Total: total,
			})
			continue
		}
		k, ok := at[img.Release.ID]
		if !ok {
			continue
		}
		guest := &CatalogImage{Id: img.ID, State: img.State, File: img.File, Size: img.Size, Reason: img.Reason, CheckedAt: checked,
			Received: received, Total: total}
		if img.Kind == catalog.Cloud {
			out.Releases[k].Cloud = guest
		} else {
			out.Releases[k].Template = guest
		}
	}
	return out, nil
}

// downloaded tells how far an image's download has come, while it
// downloads: the bytes in, and its size once its publisher says it.
func downloaded(img catalog.Image) (received, total *int64) {
	if img.State != catalog.Downloading {
		return nil, nil
	}
	r := img.Received
	if img.Total > 0 {
		t := img.Total
		total = &t
	}
	return &r, total
}

// DownloadImage downloads one of a release's images ahead of time, in the
// background.
func (s *Server) DownloadImage(_ context.Context, req DownloadImageRequestObject) (DownloadImageResponseObject, error) {
	var found *catalog.Image
	for _, img := range s.Catalog.Images() {
		if img.ID == req.Image {
			found = &img
		}
	}
	if found == nil {
		return nil, fail(http.StatusNotFound, fmt.Errorf("the catalog has no image %q", req.Image))
	}
	if !found.Release.Offered(time.Now()) {
		return nil, fail(http.StatusUnprocessableEntity, fmt.Errorf("%s left the catalog when its support ended", found.Release.Name))
	}
	s.running.Go(func() {
		// A refusal is flagged, and the catalog shows it.
		_ = s.Catalog.Download(s.Background, found.ID)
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
