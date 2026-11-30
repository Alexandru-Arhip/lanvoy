package media

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func serve(t *testing.T) (*Server, Copy, string, []byte) {
	t.Helper()
	s, err := New(filepath.Join(t.TempDir(), "media"), 8443)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.NewCopy("debian-13.iso")
	if err != nil {
		t.Fatal(err)
	}
	content := bytes.Repeat([]byte("0123456789"), 1000)
	if err := os.WriteFile(c.File, content, 0o600); err != nil {
		t.Fatal(err)
	}
	address, err := s.Offer(c, netip.MustParseAddr("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	return s, c, address, content
}

// get asks s for the path of address, from the address from.
func get(s *Server, address, from string, header http.Header) *httptest.ResponseRecorder {
	u, _ := url.Parse(address)
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, u.Path, nil)
	r.RemoteAddr = from
	for k, v := range header {
		r.Header[k] = v
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestACopyIsServedAtItsTokenToItsInterfaceInPieces(t *testing.T) {
	s, c, address, content := serve(t)
	if want := "https://127.0.0.1:8443/media/" + c.Token + "/debian-13.iso"; address != want {
		t.Errorf("offered at %s, want %s", address, want)
	}
	if len(c.Token) != 64 {
		t.Errorf("the token %q is not 32 bytes", c.Token)
	}
	w := get(s, address, "127.0.0.1:50123", nil)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), content) {
		t.Fatalf("whole copy: %d, %d bytes", w.Code, w.Body.Len())
	}
	w = get(s, address, "127.0.0.1:50124", http.Header{"Range": {"bytes=100-109"}})
	if w.Code != http.StatusPartialContent || w.Body.String() != "0123456789" {
		t.Errorf("a piece: %d %q", w.Code, w.Body.String())
	}
}

func TestACopyIsRefusedToAnyOtherAddress(t *testing.T) {
	s, c, address, _ := serve(t)
	if w := get(s, address, "192.0.2.7:40000", nil); w.Code != http.StatusForbidden {
		t.Errorf("another address gets %d", w.Code)
	}
	if refused := s.Refused(c); len(refused) != 1 || refused[0] != "192.0.2.7:40000" {
		t.Errorf("refused %v", refused)
	}
	// Another token, or another name, is nothing.
	other := strings.Replace(address, c.Token, strings.Repeat("0", 64), 1)
	if w := get(s, other, "127.0.0.1:40001", nil); w.Code != http.StatusNotFound {
		t.Errorf("another token gets %d", w.Code)
	}
	if w := get(s, strings.TrimSuffix(address, "debian-13.iso")+"other.iso", "127.0.0.1:40002", nil); w.Code != http.StatusNotFound {
		t.Errorf("another name gets %d", w.Code)
	}
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/media/"+c.Token+"/debian-13.iso", strings.NewReader("x"))
	r.RemoteAddr = "127.0.0.1:40003"
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("writing gets %d", w.Code)
	}
}

func TestARemovedCopyIsGone(t *testing.T) {
	s, c, address, _ := serve(t)
	if err := s.Remove(c); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(c.File)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy's folder is still there: %v", err)
	}
	if w := get(s, address, "127.0.0.1:40000", nil); w.Code != http.StatusNotFound {
		t.Errorf("a removed copy gets %d", w.Code)
	}
}

func TestAStartRemovesTheCopiesAnEarlierRunLeft(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "media")
	s, err := New(dir, 443)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.NewCopy("ubuntu.iso")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.File, []byte("left"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dir, 443); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("the start left %d copies", len(entries))
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the folder: %v, %v", info, err)
	}
}

func TestACopyNeedsAPlainFileName(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "media"), 443)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "..", "a/b.iso", `a\b.iso`} {
		if _, err := s.NewCopy(name); err == nil {
			t.Errorf("%q taken", name)
		}
	}
	c, _ := s.NewCopy("x.iso")
	if _, err := s.Offer(c, netip.MustParseAddr("127.0.0.1")); err == nil {
		t.Error("a copy never written is offered")
	}
}
