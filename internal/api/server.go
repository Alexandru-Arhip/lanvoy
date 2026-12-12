// Package api serves Lanvoy's HTTP API as api/openapi.yaml describes it. The
// types and the typed server in api.gen.go are generated from that file by
// make generate.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/backups"
	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
	"github.com/Alexandru-Arhip/lanvoy/internal/certificate"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/events"
	"github.com/Alexandru-Arhip/lanvoy/internal/export"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/mail"
	"github.com/Alexandru-Arhip/lanvoy/internal/model"
	"github.com/Alexandru-Arhip/lanvoy/internal/notes"
	"github.com/Alexandru-Arhip/lanvoy/internal/plan"
	"github.com/Alexandru-Arhip/lanvoy/internal/terminal"
	"github.com/Alexandru-Arhip/lanvoy/internal/updates"
)

const (
	// BasePath is where the API is served.
	BasePath = "/api/v1"

	// cookieName carries the session, as the description's security scheme
	// names it.
	cookieName = "lanvoy_session"

	// maxBody bounds a request body.
	maxBody = 1 << 20
	// maxImportBody bounds an import's, which carries a spreadsheet of up
	// to inventory.MaxImportBytes, each character possibly escaped.
	maxImportBody = 3 * inventory.MaxImportBytes
)

// Options are the core's services the API serves.
type Options struct {
	DB       *pgxpool.Pool // Connected as the core's role.
	Access   *access.Service
	Machines *machines.Service
	Engine   *changes.Engine

	// Certificates serves Lanvoy's certificate and replaces it.
	Certificates *certificate.Service

	// Backups backs Lanvoy up; Flags tells what to act on, and Mail emails
	// act-now flags.
	Backups *backups.Service
	Flags   *flags.Service
	Mail    *mail.Service

	// Updates keeps the Lanvoy machine up to date.
	Updates *updates.Service

	// Terminal opens terminals on machines.
	Terminal *terminal.Service
	// Plan keeps the address plan.
	Plan *plan.Service
	// Catalog keeps the catalog's images.
	Catalog *catalog.Store
	// Inventory keeps the places and the assets.
	Inventory *inventory.Service
	// Model shows the layers, traces things and searches the model.
	Model *model.Service
	// Notes keeps engineers' notes on things.
	Notes *notes.Service
	// Export writes the documentation out of Lanvoy.
	Export *export.Service
	Events *events.Broker

	// Background bounds the changes the API starts: they run past the
	// request that started them, until Lanvoy stops.
	Background context.Context
}

// Server implements the API on the core's services.
type Server struct {
	Options
	signIns *limiter
	running sync.WaitGroup
}

// New returns a Server on the core's services.
func New(o Options) *Server {
	return &Server{Options: o, signIns: newLimiter(signInsPerMinute, time.Minute)}
}

// Wait waits for the changes the API started to end, as they do once
// Background ends.
func (s *Server) Wait() {
	s.running.Wait()
}

// Handler returns the API: the routes of api/openapi.yaml, behind the session
// and request checks.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	strict := NewStrictHandlerWithOptions(s, nil, StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  badRequest,
		ResponseErrorHandlerFunc: respondError,
	})
	HandlerWithOptions(strict, StdHTTPServerOptions{BaseURL: BasePath, BaseRouter: mux, ErrorHandlerFunc: badRequest})
	mux.HandleFunc("GET "+BasePath+"/events", s.events)
	mux.HandleFunc("GET "+BasePath+"/machines/{machine}/terminal", s.terminalSocket)
	mux.HandleFunc("GET "+BasePath+"/machines/{machine}/console", s.consoleSocket)
	mux.HandleFunc("GET "+BasePath+"/machines/{machine}/services/{unit}/logs", s.logsSocket)
	mux.HandleFunc("GET "+BasePath+"/machines/{machine}/containers/{container}/logs", s.logsSocket)
	mux.HandleFunc("GET "+BasePath+"/kubernetes-clusters/{kubernetesCluster}/pods/{namespace}/{pod}/logs", s.podLogsSocket)
	return guard(s.withSession(mux))
}

type contextKey int

const (
	sessionKey contextKey = iota
	tokenKey
	addressKey
	hostKey
	originKey
)

// public lists the operations that need no session: signing in, and a new
// person's setup from a setup code.
func public(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	switch r.URL.Path {
	case BasePath + "/session", BasePath + "/setup/start", BasePath + "/setup/finish":
		return true
	}
	return false
}

// withSession finds the request's session, refuses requests without one
// except to public operations, and hands handlers the session, its token,
// the client's address and the host it opened Lanvoy at.
func (s *Server) withSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), addressKey, clientAddress(r))
		ctx = context.WithValue(ctx, hostKey, hostOf(r))
		ctx = context.WithValue(ctx, originKey, "https://"+r.Host)
		if !public(r) {
			cookie, err := r.Cookie(cookieName)
			if err != nil {
				writeError(w, http.StatusUnauthorized, "sign in first")
				return
			}
			session, err := s.Access.Session(ctx, cookie.Value)
			if errors.Is(err, access.ErrNoSession) {
				writeError(w, http.StatusUnauthorized, "the session has ended; sign in again")
				return
			}
			if err != nil {
				internalError(w, r, err)
				return
			}
			ctx = context.WithValue(ctx, sessionKey, session)
			ctx = context.WithValue(ctx, tokenKey, cookie.Value)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// guard sets the security headers on every response, bounds request bodies,
// and refuses requests that change something unless they send JSON from the
// same origin, so another site cannot make a signed-in browser act.
func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Strict-Transport-Security", "max-age=31536000")
		h.Set("Cache-Control", "no-store")

		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
				writeError(w, http.StatusForbidden, "requests that change something must come from Lanvoy's own pages")
				return
			}
			if origin := r.Header.Get("Origin"); origin != "" && origin != "https://"+r.Host {
				writeError(w, http.StatusForbidden, "requests that change something must come from Lanvoy's own pages")
				return
			}
			if r.ContentLength != 0 && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				writeError(w, http.StatusUnsupportedMediaType, "send JSON")
				return
			}
		}
		limit := int64(maxBody)
		if r.Method == http.MethodPost && r.URL.Path == BasePath+"/inventory/imports" {
			limit = maxImportBody
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}

func clientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Error{Message: message})
}

func badRequest(w http.ResponseWriter, _ *http.Request, err error) {
	writeError(w, http.StatusBadRequest, err.Error())
}

// internalError logs what went wrong and tells the client nothing more. A
// client that left, as a page does when it no longer needs an answer, is no
// error of Lanvoy's.
func internalError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return
	}
	slog.Error("serving a request", "method", r.Method, "path", r.URL.Path, "error", err)
	writeError(w, http.StatusInternalServerError, "something went wrong in Lanvoy; the log says what")
}
