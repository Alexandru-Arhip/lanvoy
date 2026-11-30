// Package media serves the copies of images Lanvoy makes for one use to the
// management interface that fetches them as virtual media, as
// design/features/bare-metal.md describes: over HTTPS, at an address with a
// random token, to that interface's own address alone, from the moment the
// copy is offered until it is removed.
package media

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Path is where the copies are served.
const Path = "/media/"

// Copy is one copy of an image, made for one use.
type Copy struct {
	// Token names the copy in its address: 32 random bytes in hexadecimal.
	Token string
	// File is where the copy is written.
	File string
	// Name is the file name in its address.
	Name string
}

type offer struct {
	file string
	name string
	to   netip.Addr
	// refused holds the addresses refused it, in the order seen.
	refused []string
}

// Server keeps the copies in a directory of its own and serves them.
type Server struct {
	dir  string
	port int

	mu     sync.Mutex
	offers map[string]*offer
}

// New returns a Server that keeps copies in dir, which it empties of any
// copy an earlier run left, and that Lanvoy serves on port.
func New(dir string, port int) (*Server, error) {
	if err := os.RemoveAll(dir); err != nil {
		return nil, fmt.Errorf("remove the copies an earlier run left: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Server{dir: dir, port: port, offers: map[string]*offer{}}, nil
}

// Dir returns where the copies are kept.
func (s *Server) Dir() string { return s.dir }

// NewCopy names a copy of an image, called name, which the caller writes to
// its File.
func (s *Server) NewCopy(name string) (Copy, error) {
	if name == "" || strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
		return Copy{}, fmt.Errorf("%q is no file name", name)
	}
	var b [32]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails.
	token := hex.EncodeToString(b[:])
	dir := filepath.Join(s.dir, token)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return Copy{}, err
	}
	return Copy{Token: token, File: filepath.Join(dir, name), Name: name}, nil
}

// Offer serves the copy to the address to alone, and returns the address
// the interface fetches it from: Lanvoy's own address on the route to to.
func (s *Server) Offer(c Copy, to netip.Addr) (string, error) {
	if _, err := os.Stat(c.File); err != nil {
		return "", fmt.Errorf("the copy to offer: %w", err)
	}
	local, err := LocalAddress(to)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.offers[c.Token] = &offer{file: c.File, name: c.Name, to: to.Unmap()}
	s.mu.Unlock()
	return "https://" + net.JoinHostPort(local.String(), strconv.Itoa(s.port)) + Path + c.Token + "/" + c.Name, nil
}

// Refused returns the addresses that asked for the copy and were refused.
func (s *Server) Refused(c Copy) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o, ok := s.offers[c.Token]; ok {
		return slices.Clone(o.refused)
	}
	return nil
}

// Remove stops serving the copy and deletes it.
func (s *Server) Remove(c Copy) error {
	s.mu.Lock()
	delete(s.offers, c.Token)
	s.mu.Unlock()
	if c.Token == "" {
		return nil
	}
	if err := os.RemoveAll(filepath.Join(s.dir, c.Token)); err != nil {
		return fmt.Errorf("delete the copy: %w", err)
	}
	return nil
}

// ServeHTTP serves an offered copy, with range requests, since virtual
// media reads it in pieces while the machine runs from it.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, Path), "/")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the copy is only read", http.StatusMethodNotAllowed)
		return
	}
	from, err := remote(r)
	s.mu.Lock()
	o, ok := s.offers[token]
	if ok && o.name != name {
		ok = false
	}
	allowed := ok && err == nil && from == o.to
	if ok && !allowed {
		o.refused = append(o.refused, r.RemoteAddr)
	}
	s.mu.Unlock()
	switch {
	case !ok:
		http.NotFound(w, r)
		return
	case !allowed:
		slog.Warn("refused a copy to an address it is not offered to", "from", r.RemoteAddr, "offered to", o.to.String())
		http.Error(w, "this copy is offered to another address", http.StatusForbidden)
		return
	}
	f, err := os.Open(o.file)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		http.Error(w, "the copy cannot be read", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, o.name, info.ModTime(), f)
}

// remote returns the address a request came from.
func remote(r *http.Request) (netip.Addr, error) {
	addrPort, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, err
	}
	return addrPort.Addr().Unmap(), nil
}

// LocalAddress returns Lanvoy's own address on the route to an address, as
// the machine's routing table chooses it. Nothing is sent.
func LocalAddress(to netip.Addr) (netip.Addr, error) {
	if !to.IsValid() {
		return netip.Addr{}, errors.New("no address to route to")
	}
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "udp", net.JoinHostPort(to.Unmap().String(), "9"))
	if err != nil {
		return netip.Addr{}, fmt.Errorf("find Lanvoy's address on the route to %s: %w", to, err)
	}
	defer func() { _ = conn.Close() }()
	local, err := netip.ParseAddrPort(conn.LocalAddr().String())
	if err != nil {
		return netip.Addr{}, err
	}
	return local.Addr().Unmap(), nil
}
