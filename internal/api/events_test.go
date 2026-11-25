package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func (f *fixture) eventsURL() string {
	return "wss" + strings.TrimPrefix(f.https.URL, "https") + BasePath + "/events"
}

func TestEventsNameWhatChanged(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	conn, resp, err := websocket.Dial(ctx, f.eventsURL(), &websocket.DialOptions{HTTPClient: f.client})
	closeBody(resp)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	created, body := f.do(t, http.MethodPost, "/emergency-keys", fmt.Sprintf(`{"keys": [%q]}`, emergencyKey(t)))
	if created.StatusCode != http.StatusCreated {
		t.Fatalf("preview: %d %s", created.StatusCode, body)
	}
	change := decode[Preview](t, body).Change

	var e Event
	if err := wsjson.Read(ctx, conn, &e); err != nil {
		t.Fatalf("read an event: %v", err)
	}
	if e.Kind != EventKindChange || e.Id != change {
		t.Errorf("the event is %+v, want change %d", e, change)
	}
}

func TestEventsNeedASessionAndLanvoysOwnPages(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	stranger := &http.Client{Transport: f.https.Client().Transport} // No cookie jar, so no session.
	_, resp, err := websocket.Dial(ctx, f.eventsURL(), &websocket.DialOptions{HTTPClient: stranger})
	closeBody(resp)
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("connecting without a session: %v, want 401", err)
	}

	_, resp, err = websocket.Dial(ctx, f.eventsURL(), &websocket.DialOptions{
		HTTPClient: f.client,
		HTTPHeader: http.Header{"Origin": {"https://evil.example"}},
	})
	closeBody(resp)
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("connecting from another origin: %v, want 403", err)
	}
}

func closeBody(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
}
