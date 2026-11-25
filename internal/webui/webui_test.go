package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

var built = fstest.MapFS{
	"index.html":           {Data: []byte("<!doctype html><title>Lanvoy</title>")},
	"assets/index-abc.js":  {Data: []byte("console.log('lanvoy')")},
	"assets/index-abc.css": {Data: []byte("body{}")},
}

func get(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, nil))
	return w
}

func TestEveryRouteOfTheInterfaceGetsItsPage(t *testing.T) {
	t.Parallel()
	h := Handler(built)
	for _, path := range []string{"/", "/machines/3", "/changes/12", "/history"} {
		w := get(t, h, http.MethodGet, path)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<title>Lanvoy</title>") || w.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d %q, cache %q; want the page, never cached stale", path, w.Code, w.Body.String(), w.Header().Get("Cache-Control"))
		}
	}
}

func TestAssetsAreServedAndKept(t *testing.T) {
	t.Parallel()
	w := get(t, Handler(built), http.MethodGet, "/assets/index-abc.js")
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "javascript") ||
		!strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("an asset: %d, %q, cache %q; want JavaScript, kept for a year", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
	}
	if w := get(t, Handler(built), http.MethodGet, "/assets/missing.js"); w.Code != http.StatusNotFound {
		t.Errorf("a missing asset: %d, want 404 rather than the page", w.Code)
	}
}

func TestTheInterfaceIsOnlyRead(t *testing.T) {
	t.Parallel()
	w := get(t, Handler(built), http.MethodPost, "/")
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /: %d, want 405", w.Code)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("the content security policy is %q", csp)
	}
}

func TestABinaryWithoutTheInterfaceSaysHowToBuildIt(t *testing.T) {
	t.Parallel()
	w := get(t, Handler(nil), http.MethodGet, "/machines/3")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "make build") {
		t.Errorf("without the interface: %d %q, want a note on building it", w.Code, w.Body.String())
	}
}
