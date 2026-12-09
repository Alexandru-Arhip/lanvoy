package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/terminal"
)

// terminalSize bounds what a browser may ask for.
func terminalSize(text string, fallback, most int) int {
	n, err := strconv.Atoi(text)
	if err != nil || n < 1 {
		return fallback
	}
	return min(n, most)
}

// terminalSocket upgrades to a WebSocket carrying a terminal on a machine.
func (s *Server) terminalSocket(w http.ResponseWriter, r *http.Request) {
	s.sessionSocket(w, r, terminal.Terminal)
}

// consoleSocket upgrades to a WebSocket carrying a machine's text console.
func (s *Server) consoleSocket(w http.ResponseWriter, r *http.Request) {
	s.sessionSocket(w, r, terminal.Console)
}

// sessionSocket upgrades to a WebSocket carrying a terminal on a machine, or
// its console, once the person may open one there. It closes when either end
// does, when the session ends, or when the person loses access.
func (s *Server) sessionSocket(w http.ResponseWriter, r *http.Request, kind string) {
	who, _ := r.Context().Value(sessionKey).(access.Session)
	machine, err := strconv.ParseInt(r.PathValue("machine"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "no such machine")
		return
	}
	workload := machines.Workload{Kind: machines.WorkloadService, Name: r.PathValue("unit")}
	if name := r.PathValue("container"); name != "" {
		workload = machines.Workload{Kind: machines.WorkloadContainer, Name: name}
	}
	allowed := s.Terminal.Allowed
	switch kind {
	case terminal.Console:
		allowed = s.Terminal.AllowedConsole
	case terminal.Logs:
		allowed = func(ctx context.Context, person, machine int64) (access.Person, int64, error) {
			return access.Person{}, 0, s.Terminal.AllowedLogs(ctx, person, machine, workload)
		}
	}
	open := func(ctx context.Context) (*terminal.Session, error) {
		switch kind {
		case terminal.Console:
			return s.Terminal.OpenConsole(ctx, who.PersonID, machine)
		case terminal.Logs:
			return s.Terminal.OpenLogs(ctx, who.PersonID, machine, workload)
		}
		cols := terminalSize(r.URL.Query().Get("cols"), 80, 500)
		rows := terminalSize(r.URL.Query().Get("rows"), 24, 200)
		return s.Terminal.Open(ctx, who.PersonID, machine, cols, rows)
	}
	s.serveSession(w, r, kind, func(ctx context.Context) error {
		_, _, err := allowed(ctx, who.PersonID, machine)
		return err
	}, open)
}

// podLogsSocket upgrades to a WebSocket carrying a pod's container's logs.
func (s *Server) podLogsSocket(w http.ResponseWriter, r *http.Request) {
	who, _ := r.Context().Value(sessionKey).(access.Session)
	cluster, err := strconv.ParseInt(r.PathValue("kubernetesCluster"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "no such Kubernetes cluster")
		return
	}
	l := terminal.PodLogs{Cluster: cluster, Namespace: r.PathValue("namespace"), Pod: r.PathValue("pod"),
		Container: r.URL.Query().Get("container"), Previous: r.URL.Query().Get("previous") == "true"}
	s.serveSession(w, r, terminal.Logs, func(ctx context.Context) error {
		_, err := s.Terminal.AllowedPodLogs(ctx, who.PersonID, l)
		return err
	}, func(ctx context.Context) (*terminal.Session, error) {
		return s.Terminal.OpenPodLogs(ctx, who.PersonID, l)
	})
}

// serveSession upgrades to a WebSocket carrying a session of kind, once
// allowed says it may open, and opens it. It closes when either end does,
// when the session ends, or when the person's session with Lanvoy does.
func (s *Server) serveSession(w http.ResponseWriter, r *http.Request, kind string, allowed func(context.Context) error,
	open func(context.Context) (*terminal.Session, error)) {
	token, _ := r.Context().Value(tokenKey).(string)
	// Checked before the upgrade, so the page can tell why.
	if err := allowed(r.Context()); err != nil {
		switch {
		case errors.Is(err, terminal.ErrNeedsGrant):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, terminal.ErrNotAllowed):
			writeError(w, http.StatusForbidden, err.Error())
		default:
			writeError(w, http.StatusNotFound, err.Error())
		}
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept has answered.
	}
	defer func() { _ = conn.CloseNow() }()
	ctx, stop := context.WithCancel(context.WithoutCancel(r.Context()))
	defer stop()
	go func() {
		<-s.Background.Done()
		stop()
	}()

	session, err := open(ctx)
	if err != nil {
		_ = conn.Close(websocket.StatusPolicyViolation, truncate(err.Error()))
		return
	}
	defer session.Close()

	// What the session shows goes to the page.
	go func() {
		defer stop()
		buf := make([]byte, 32*1024)
		for {
			n, err := session.Output().Read(buf)
			if n > 0 {
				writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				werr := conn.Write(writeCtx, websocket.MessageBinary, buf[:n])
				cancel()
				if werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	// What is typed goes to the session; a text message resizes a terminal.
	go func() {
		defer stop()
		for {
			kind, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if kind == websocket.MessageText {
				var size struct{ Cols, Rows int }
				if json.Unmarshal(data, &size) == nil && size.Cols > 0 && size.Rows > 0 {
					_ = session.Resize(min(size.Cols, 500), min(size.Rows, 200))
				}
				continue
			}
			if _, err := session.Input().Write(data); err != nil {
				return
			}
		}
	}()

	check := time.NewTicker(sessionCheck)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = conn.Close(websocket.StatusNormalClosure, "the "+kind+" closed")
			return
		case <-session.Closed():
			_ = conn.Close(websocket.StatusNormalClosure, "the "+kind+" closed")
			return
		case <-check.C:
			if lasts, err := s.Access.SessionLasts(ctx, token); err != nil || !lasts {
				_ = conn.Close(websocket.StatusPolicyViolation, "the session has ended; sign in again")
				return
			}
		}
	}
}

// truncate keeps a close reason within what a WebSocket close frame holds.
func truncate(reason string) string {
	if len(reason) > 120 {
		return reason[:120]
	}
	return reason
}

// PreviewTerminalGrant previews a grant to open one terminal on a machine
// where every change needs approval.
func (s *Server) PreviewTerminalGrant(ctx context.Context, req PreviewTerminalGrantRequestObject) (PreviewTerminalGrantResponseObject, error) {
	p, err := s.preview(ctx, terminal.GrantKind, terminal.GrantParameters{Person: session(ctx).PersonID, Machine: req.Machine})
	if err != nil {
		return nil, err
	}
	return PreviewTerminalGrant201JSONResponse{p}, nil
}

// CheckTerminal says whether the signed-in person may open a terminal on a
// machine now, needs a grant first, or may not, and why.
func (s *Server) CheckTerminal(ctx context.Context, req CheckTerminalRequestObject) (CheckTerminalResponseObject, error) {
	check, err := checkOf(s.Terminal.Allowed(ctx, session(ctx).PersonID, req.Machine))
	if err != nil {
		return nil, err
	}
	return CheckTerminal200JSONResponse(check), nil
}

// CheckConsole says whether the signed-in person may open a machine's
// console now, needs a grant first, or may not, and why.
func (s *Server) CheckConsole(ctx context.Context, req CheckConsoleRequestObject) (CheckConsoleResponseObject, error) {
	check, err := checkOf(s.Terminal.AllowedConsole(ctx, session(ctx).PersonID, req.Machine))
	if err != nil {
		return nil, err
	}
	return CheckConsole200JSONResponse(check), nil
}

func checkOf(_ access.Person, _ int64, err error) (TerminalCheck, error) {
	switch {
	case err == nil:
		return TerminalCheck{State: Allowed, Reason: ""}, nil
	case errors.Is(err, terminal.ErrNeedsGrant):
		return TerminalCheck{State: NeedsGrant, Reason: err.Error()}, nil
	case errors.Is(err, terminal.ErrNotAllowed):
		return TerminalCheck{State: NotAllowed, Reason: err.Error()}, nil
	}
	return TerminalCheck{}, fail(http.StatusNotFound, err)
}

// PreviewConsoleGrant previews a grant to open the console of a machine
// where every change needs approval, once.
func (s *Server) PreviewConsoleGrant(ctx context.Context, req PreviewConsoleGrantRequestObject) (PreviewConsoleGrantResponseObject, error) {
	p, err := s.preview(ctx, terminal.GrantKind, terminal.GrantParameters{Person: session(ctx).PersonID, Machine: req.Machine, Kind: terminal.Console})
	if err != nil {
		return nil, err
	}
	return PreviewConsoleGrant201JSONResponse{p}, nil
}
