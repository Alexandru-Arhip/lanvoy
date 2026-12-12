package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/docs"
	"github.com/Alexandru-Arhip/lanvoy/internal/model"
)

// documentationPolicy lets a page of the documentation style itself, inline,
// and draw its diagrams, and nothing more: no script, no other request, and
// no frame but Lanvoy's own pages.
const documentationPolicy = "default-src 'none'; style-src 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'self'; base-uri 'none'; form-action 'none'"

// GetDocumentationIndex lists the documentation's pages, grouped.
func (s *Server) GetDocumentationIndex(ctx context.Context, _ GetDocumentationIndexRequestObject) (GetDocumentationIndexResponseObject, error) {
	groups, err := s.Model.Index(ctx)
	if err != nil {
		return nil, err
	}
	out := make(GetDocumentationIndex200JSONResponse, len(groups))
	for i, g := range groups {
		out[i] = DocumentationGroup{Name: g.Name, Pages: make([]DocumentationPageRef, len(g.Pages))}
		for j, p := range g.Pages {
			out[i].Pages[j] = DocumentationPageRef{Page: p.Page, Title: p.Title, Kind: optionalText(p.Kind)}
		}
	}
	return out, nil
}

// GetDocumentationPage generates one page of the documentation, now.
func (s *Server) GetDocumentationPage(ctx context.Context, req GetDocumentationPageRequestObject) (GetDocumentationPageResponseObject, error) {
	p, err := s.Model.Page(ctx, req.Page, time.Now())
	if errors.Is(err, model.ErrNoPage) {
		return nil, fail(http.StatusNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	o := docs.Options{Links: docs.InLanvoy}
	if req.Params.Theme != nil {
		o.Theme = string(*req.Params.Theme)
	}
	page, err := docs.HTML(p, o)
	if err != nil {
		return nil, err
	}
	policy := documentationPolicy
	return GetDocumentationPage200TexthtmlResponse{Body: bytes.NewReader(page), ContentLength: int64(len(page)),
		Headers: GetDocumentationPage200ResponseHeaders{ContentSecurityPolicy: &policy}}, nil
}
