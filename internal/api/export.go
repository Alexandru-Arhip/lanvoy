package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/backups"
	"github.com/Alexandru-Arhip/lanvoy/internal/export"
	"github.com/Alexandru-Arhip/lanvoy/internal/model"
)

// exportError answers an export refused for a secret, or a page missing.
func exportError(err error) error {
	var refused export.SecretError
	switch {
	case errors.As(err, &refused):
		return fail(http.StatusUnprocessableEntity, err)
	case errors.Is(err, model.ErrNoPage):
		return fail(http.StatusNotFound, err)
	}
	return err
}

// DownloadDocumentation returns the whole documentation, generated now, as
// the HTML bundle or the Markdown.
func (s *Server) DownloadDocumentation(ctx context.Context, req DownloadDocumentationRequestObject) (DownloadDocumentationResponseObject, error) {
	bundle, markdown, err := s.Export.Archives(ctx, time.Now())
	if err != nil {
		return nil, exportError(err)
	}
	a := bundle
	if req.Format == DownloadDocumentationParamsFormatMarkdown {
		a = markdown
	}
	body, length, disposition := spreadsheet(a.Name, a.Data)
	return DownloadDocumentation200ApplicationzipResponse{Body: body, ContentLength: length,
		Headers: DownloadDocumentation200ResponseHeaders{ContentDisposition: disposition}}, nil
}

// DownloadDocumentationPage returns one page, generated now, as its HTML
// file or as an archive of its Markdown.
func (s *Server) DownloadDocumentationPage(ctx context.Context, req DownloadDocumentationPageRequestObject) (DownloadDocumentationPageResponseObject, error) {
	if req.Format == DownloadDocumentationPageParamsFormatMarkdown {
		data, err := s.Export.PageMarkdown(ctx, req.Page, time.Now())
		if err != nil {
			return nil, exportError(err)
		}
		body, length, disposition := spreadsheet(req.Page+"-markdown.zip", data)
		return DownloadDocumentationPage200ApplicationzipResponse{Body: body, ContentLength: length,
			Headers: DownloadDocumentationPage200ResponseHeaders{ContentDisposition: disposition}}, nil
	}
	data, err := s.Export.PageHTML(ctx, req.Page, time.Now())
	if err != nil {
		return nil, exportError(err)
	}
	body, length, disposition := spreadsheet(req.Page+".html", data)
	return DownloadDocumentationPage200TexthtmlResponse{Body: body, ContentLength: length,
		Headers: DownloadDocumentationPage200ResponseHeaders{ContentDisposition: disposition}}, nil
}

func exportStateOut(st export.State) ExportState {
	out := ExportState{Error: optionalText(st.Error), Written: optionalText(st.Written)}
	if !st.AttemptedAt.IsZero() {
		out.AttemptedAt = &st.AttemptedAt
	}
	if !st.WrittenAt.IsZero() {
		out.WrittenAt = &st.WrittenAt
	}
	return out
}

// GetDocumentationExport returns the daily export's settings, how it went,
// and the key to install on a file server.
func (s *Server) GetDocumentationExport(ctx context.Context, _ GetDocumentationExportRequestObject) (GetDocumentationExportResponseObject, error) {
	key, err := s.Export.Key(ctx)
	if err != nil {
		return nil, err
	}
	st, err := s.Export.State(ctx)
	if err != nil {
		return nil, err
	}
	out := GetDocumentationExport200JSONResponse{PublicKey: key, KeepDays: export.KeepDays, State: exportStateOut(st)}
	switch i, err := s.Export.Current(ctx); {
	case err == nil:
		set := &ExportSettings{Enabled: i.Enabled, At: i.At, Kind: ExportSettingsKind(i.Kind), Place: i.Place()}
		if i.Kind == export.SFTP {
			set.Host, set.Port, set.Username, set.Folder = &i.Host, &i.Port, &i.Username, &i.Folder
			set.HostKeyFingerprint = &i.HostKeyFingerprint
		} else {
			set.Endpoint, set.Bucket, set.Prefix, set.AccessKey = &i.S3.Endpoint, &i.S3.Bucket, &i.S3.Prefix, &i.S3.AccessKey
		}
		out.Settings = set
	case !errors.Is(err, export.ErrNoSettings):
		return nil, err
	}
	return out, nil
}

// PreviewDocumentationExport checks that Lanvoy can write to a place, then
// previews the change that sets the daily export there.
func (s *Server) PreviewDocumentationExport(ctx context.Context, req PreviewDocumentationExportRequestObject) (PreviewDocumentationExportResponseObject, error) {
	if session(ctx).Role != access.Admin {
		return nil, fail(http.StatusForbidden, errors.New("only admins set up the daily export"))
	}
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the export's settings"))
	}
	b := req.Body
	text := func(v *string) string { return strings.TrimSpace(value(v)) }
	set := export.Settings{Enabled: b.Enabled, At: strings.TrimSpace(b.At), Kind: string(b.Kind),
		Host: text(b.Host), Port: value(b.Port), Username: text(b.Username), Folder: text(b.Folder), HostKey: text(b.HostKey),
		S3: backups.Destination{Endpoint: text(b.Endpoint), Bucket: text(b.Bucket), Prefix: text(b.Prefix), AccessKey: text(b.AccessKey),
			SecretKey: value(b.SecretKey), Authority: value(b.Authority)}}
	if set.Kind == export.SFTP && set.Port == 0 {
		set.Port = 22
	}
	// Turned off without a place, it keeps the current one.
	if !set.Enabled && set.Host == "" && set.S3.Endpoint == "" {
		off, err := s.Export.Off(ctx, set.At)
		if errors.Is(err, export.ErrNoSettings) {
			return nil, fail(http.StatusUnprocessableEntity, errors.New("the daily export is not set up, so there is nothing to turn off"))
		}
		if err != nil {
			return nil, err
		}
		set = off
	}
	if err := set.Validate(); err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	if set.Enabled {
		if err := s.Export.Check(ctx, set); err != nil {
			return nil, fail(http.StatusUnprocessableEntity, err)
		}
	}
	id, err := s.Export.Add(ctx, set)
	if err != nil {
		return nil, err
	}
	params, err := s.Export.SetParametersFor(ctx, id)
	if err != nil {
		return nil, err
	}
	p, err := s.preview(ctx, export.SetKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewDocumentationExport201JSONResponse{p}, nil
}

// ReadExportHostKey reads a file server's host key, for an admin to confirm.
func (s *Server) ReadExportHostKey(ctx context.Context, req ReadExportHostKeyRequestObject) (ReadExportHostKeyResponseObject, error) {
	if session(ctx).Role != access.Admin {
		return nil, fail(http.StatusForbidden, errors.New("only admins set up the daily export"))
	}
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the file server's host and port"))
	}
	line, fingerprint, err := export.HostKey(ctx, strings.TrimSpace(req.Body.Host), req.Body.Port)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	return ReadExportHostKey200JSONResponse{HostKey: line, Fingerprint: fingerprint}, nil
}

// RunDocumentationExport writes the documentation now to the daily
// export's place.
func (s *Server) RunDocumentationExport(ctx context.Context, _ RunDocumentationExportRequestObject) (RunDocumentationExportResponseObject, error) {
	if session(ctx).Role != access.Admin {
		return nil, fail(http.StatusForbidden, errors.New("only admins export the documentation to its place"))
	}
	switch err := s.Export.ExportNow(ctx); {
	case errors.Is(err, export.ErrNoSettings):
		return nil, fail(http.StatusConflict, errors.New("set up the daily export first"))
	case err != nil:
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	return RunDocumentationExport204Response{}, nil
}
