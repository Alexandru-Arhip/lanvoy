package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/certificate"
)

// GetCertificate describes the certificate Lanvoy serves.
func (s *Server) GetCertificate(ctx context.Context, _ GetCertificateRequestObject) (GetCertificateResponseObject, error) {
	info, err := s.Certificates.Served(ctx)
	if errors.Is(err, certificate.ErrNoCertificate) {
		return nil, fail(http.StatusNotFound, errors.New("the record holds no certificate; this development build serves its own"))
	}
	if err != nil {
		return nil, err
	}
	return GetCertificate200JSONResponse{
		Fingerprint: info.Fingerprint, Names: info.Names, Issuer: info.Issuer,
		NotBefore: info.NotBefore, NotAfter: info.NotAfter,
	}, nil
}

// PreviewCertificate checks a certificate an admin gives, keeps its key
// encrypted, and previews the access change that serves it.
func (s *Server) PreviewCertificate(ctx context.Context, req PreviewCertificateRequestObject) (PreviewCertificateResponseObject, error) {
	if session(ctx).Role != access.Admin {
		return nil, fail(http.StatusForbidden, errors.New("only admins replace Lanvoy's certificate"))
	}
	if req.Body == nil || req.Body.Certificate == "" || req.Body.Key == "" {
		return nil, fail(http.StatusBadRequest, errors.New("send the certificate and its key"))
	}
	pair, err := certificate.Parse([]byte(req.Body.Certificate), []byte(req.Body.Key), time.Now())
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	if err := pair.CheckHost(requestHost(ctx)); err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	id, err := s.Certificates.Add(ctx, pair)
	if err != nil {
		return nil, err
	}
	params, err := s.Certificates.ReplaceParametersFor(ctx, id)
	if err != nil {
		return nil, err
	}
	p, err := s.preview(ctx, certificate.ReplaceKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewCertificate201JSONResponse{p}, nil
}

// requestHost is the host the client opened Lanvoy at, without the port.
func requestHost(ctx context.Context) string {
	host, _ := ctx.Value(hostKey).(string)
	return host
}

// hostOf returns a request's host without its port or brackets.
func hostOf(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	return strings.Trim(host, "[]")
}
