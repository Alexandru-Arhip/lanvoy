package api

import (
	"context"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// sessionCheck is how often an open WebSocket checks that its session lasts.
const sessionCheck = time.Minute

// events upgrades to a WebSocket that sends an Event whenever something
// changes. It accepts only Lanvoy's own pages, as the library checks by
// default, and closes when the session ends, which waiting does not prolong.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept has answered.
	}
	defer func() { _ = conn.CloseNow() }()
	token, _ := r.Context().Value(tokenKey).(string)
	ctx := conn.CloseRead(context.WithoutCancel(r.Context()))
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		<-s.Background.Done()
		stop()
	}()

	published, end := s.Events.Subscribe()
	defer end()
	check := time.NewTicker(sessionCheck)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = conn.Close(websocket.StatusGoingAway, "Lanvoy stopped or the page left")
			return
		case <-check.C:
			if lasts, err := s.Access.SessionLasts(ctx, token); err != nil || !lasts {
				_ = conn.Close(websocket.StatusPolicyViolation, "the session has ended; sign in again")
				return
			}
		case e, open := <-published:
			if !open {
				_ = conn.Close(websocket.StatusTryAgainLater, "fell behind; connect again and fetch anew")
				return
			}
			writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := wsjson.Write(writeCtx, conn, Event{Kind: EventKind(e.Kind), Id: e.ID})
			cancel()
			if err != nil {
				return
			}
		}
	}
}
