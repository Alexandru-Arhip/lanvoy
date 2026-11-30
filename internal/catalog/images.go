package catalog

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// The states of a release's image on the Lanvoy machine.
const (
	NotDownloaded = "not downloaded"
	Downloading   = "downloading"
	Checked       = "checked"
	Refused       = "refused"
)

// PruneEvery is how often Lanvoy removes the images of versions it no longer
// offers.
const PruneEvery = 24 * time.Hour

// spare is the room a download leaves free on the Lanvoy machine's disk.
const spare = 1 << 30

// Store keeps the catalog's images on the Lanvoy machine, each release's in
// a folder of its own: the image, and the publisher's signature with the
// signed checksums it was checked against, which each use checks again.
type Store struct {
	dir      string
	db       *pgxpool.Pool
	flags    *flags.Service
	releases []Release
	keys     func(name string) (openpgp.EntityList, error)
	now      func() time.Time
	// free returns the room left on the disk; tests change it.
	free    func(dir string) (int64, bool)
	changed func()

	// download is held while one image downloads: one at a time.
	download sync.Mutex
	mu       sync.Mutex
	busy     map[string]bool   // Releases whose image downloads.
	refused  map[string]string // Why an image was refused, by release.
}

// New returns a Store keeping its images in dir and its proxy in db.
func New(db *pgxpool.Pool, dir string) *Store {
	return &Store{
		dir: dir, db: db, releases: Releases, keys: shippedKey, now: time.Now, free: diskFree,
		busy: map[string]bool{}, refused: map[string]string{},
	}
}

// UseFlags has the store flag refused images. Set it before the store is
// used.
func (s *Store) UseFlags(fl *flags.Service) { s.flags = fl }

// OnChange has the store call f whenever an image's state changes. Set it
// before the store is used.
func (s *Store) OnChange(f func()) { s.changed = f }

// Releases returns the catalog's releases.
func (s *Store) Releases() []Release { return s.releases }

func (s *Store) notify() {
	if s.changed != nil {
		s.changed()
	}
}

// Image is a release's image, as the Lanvoy machine holds it.
type Image struct {
	Release Release
	State   string
	File    string
	Size    int64
	// CheckedAt is when it was downloaded and checked.
	CheckedAt time.Time
	// Reason says why it was refused.
	Reason string
}

func refusalFlag(id string) string { return "catalog image:" + id }

// Images returns each release's image.
func (s *Store) Images() []Image {
	s.mu.Lock()
	defer s.mu.Unlock()
	images := make([]Image, len(s.releases))
	for k, r := range s.releases {
		img := Image{Release: r, State: NotDownloaded}
		if name, info, ok := s.held(r); ok {
			img.State, img.File, img.Size, img.CheckedAt = Checked, name, info.Size(), info.ModTime()
		}
		if reason, ok := s.refused[r.ID]; ok {
			img.State, img.Reason = Refused, reason
		}
		if s.busy[r.ID] {
			img.State = Downloading
		}
		images[k] = img
	}
	return images
}

// held returns the image the Lanvoy machine holds of r, if any.
func (s *Store) held(r Release) (string, os.FileInfo, bool) {
	entries, err := os.ReadDir(filepath.Join(s.dir, r.ID))
	if err != nil {
		return "", nil, false
	}
	for _, e := range entries {
		if r.Image.File.MatchString(e.Name()) {
			if info, err := e.Info(); err == nil {
				return e.Name(), info, true
			}
		}
	}
	return "", nil, false
}

// Proxy returns the company's proxy, empty for none.
func (s *Store) Proxy(ctx context.Context) (string, error) {
	var proxy string
	err := s.db.QueryRow(ctx, "SELECT url FROM facts.catalog_proxy").Scan(&proxy)
	return proxy, err
}

// client reaches the publishers, through the company's proxy when there is
// one.
func (s *Store) client(ctx context.Context) (*http.Client, error) {
	proxy, err := s.Proxy(ctx)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.ResponseHeaderTimeout = 30 * time.Second
	if proxy != "" {
		u, err := url.Parse(proxy)
		if err != nil {
			return nil, fmt.Errorf("the proxy %q is no URL: %w", proxy, err)
		}
		transport.Proxy = http.ProxyURL(u)
	}
	return &http.Client{Transport: transport}, nil
}

// get returns a small file of a publisher's.
func get(ctx context.Context, c *http.Client, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", address, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %s", address, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}

// checkSignature checks a detached signature, armored or not, over signed,
// with a publisher's key.
func checkSignature(keys openpgp.EntityList, signed io.Reader, signature []byte, now time.Time) error {
	config := &packet.Config{Time: func() time.Time { return now }}
	var err error
	if bytes.HasPrefix(bytes.TrimSpace(signature), []byte("-----BEGIN PGP")) {
		_, err = openpgp.CheckArmoredDetachedSignature(keys, signed, bytes.NewReader(signature), config)
	} else {
		_, err = openpgp.CheckDetachedSignature(keys, signed, bytes.NewReader(signature), config)
	}
	return err
}

// sums reads a list of checksums: each line a checksum and a name, the name
// marked binary with an asterisk or not.
func sums(text []byte) map[string]string {
	list := map[string]string{}
	lines := bufio.NewScanner(bytes.NewReader(text))
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) == 2 {
			list[strings.TrimPrefix(fields[1], "*")] = strings.ToLower(fields[0])
		}
	}
	return list
}

// hashFor returns the hash a list of checksums names.
func hashFor(name string) func() hash.Hash {
	if strings.Contains(name, "512") {
		return sha512.New
	}
	return sha256.New
}

var href = regexp.MustCompile(`href="(?:\./)?([^"/?]+)"`)

// newest returns the newest image name among names that r's image matches.
func newest(r Release, names []string) string {
	best := ""
	for _, name := range names {
		if r.Image.File.MatchString(name) && (best == "" || newer(r.Image.File, name, best)) {
			best = name
		}
	}
	return best
}

// latest is the newest image of a release as its publisher offers it, with
// what checks it: the signed checksums and their signature, or the image's
// own signature.
type latest struct {
	name      string
	checksum  string // Hex; empty when the signature covers the image.
	sums      []byte
	signature []byte
}

// find asks the publisher for r's newest image, and checks the signature on
// its checksums where it signs them.
func (s *Store) find(ctx context.Context, c *http.Client, r Release) (latest, error) {
	keys, err := s.keys(r.Image.Key)
	if err != nil {
		return latest{}, err
	}
	if r.Image.Sums != "" {
		list, err := get(ctx, c, r.Image.Directory+r.Image.Sums)
		if err != nil {
			return latest{}, err
		}
		signature, err := get(ctx, c, r.Image.Directory+r.Image.Signature)
		if err != nil {
			return latest{}, err
		}
		if err := checkSignature(keys, bytes.NewReader(list), signature, s.now()); err != nil {
			return latest{}, s.refuse(r, fmt.Sprintf("the signature on %s does not match %s's key: %v", r.Image.Sums, r.Name, err))
		}
		checksums := sums(list)
		names := make([]string, 0, len(checksums))
		for name := range checksums {
			names = append(names, name)
		}
		name := newest(r, names)
		if name == "" {
			return latest{}, fmt.Errorf("%s lists no image of %s", r.Image.Directory+r.Image.Sums, r.Name)
		}
		return latest{name: name, checksum: checksums[name], sums: list, signature: signature}, nil
	}
	listing, err := get(ctx, c, r.Image.Directory)
	if err != nil {
		return latest{}, err
	}
	var names []string
	for _, m := range href.FindAllStringSubmatch(string(listing), -1) {
		names = append(names, m[1])
	}
	name := newest(r, names)
	if name == "" {
		return latest{}, fmt.Errorf("%s offers no image of %s", r.Image.Directory, r.Name)
	}
	signature, err := get(ctx, c, r.Image.Directory+fmt.Sprintf(r.Image.Signature, name))
	if err != nil {
		return latest{}, err
	}
	return latest{name: name, signature: signature}, nil
}

// open opens a file of the store's, by its path within the store's folder,
// which no path leaves.
func (s *Store) open(path string) (*os.File, error) {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.Open(path)
}

// readFile reads a small file of the store's, by its path within the
// store's folder.
func (s *Store) readFile(path string) ([]byte, error) {
	f, err := s.open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, 16<<20))
}

// check checks an image file, by its path within the store's folder,
// against what its publisher signed.
func (s *Store) check(r Release, path string, l latest) error {
	keys, err := s.keys(r.Image.Key)
	if err != nil {
		return err
	}
	f, err := s.open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if l.checksum == "" {
		if err := checkSignature(keys, f, l.signature, s.now()); err != nil {
			return fmt.Errorf("its signature does not match %s's key: %w", r.Name, err)
		}
		return nil
	}
	if err := checkSignature(keys, bytes.NewReader(l.sums), l.signature, s.now()); err != nil {
		return fmt.Errorf("the signature on %s does not match %s's key: %w", r.Image.Sums, r.Name, err)
	}
	h := hashFor(r.Image.Sums)()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != l.checksum {
		return fmt.Errorf("its checksum is %s, and %s signs %s", got, r.Image.Sums, l.checksum)
	}
	return nil
}

// kept returns what the image of r was checked against when downloaded.
func (s *Store) kept(r Release, name string) (latest, error) {
	l := latest{name: name}
	var err error
	if r.Image.Sums == "" {
		l.signature, err = s.readFile(filepath.Join(r.ID, fmt.Sprintf(r.Image.Signature, name)))
		return l, err
	}
	if l.sums, err = s.readFile(filepath.Join(r.ID, r.Image.Sums)); err != nil {
		return l, err
	}
	if l.signature, err = s.readFile(filepath.Join(r.ID, r.Image.Signature)); err != nil {
		return l, err
	}
	l.checksum = sums(l.sums)[name]
	return l, nil
}

// refuse records that r's image was refused, flags it, and returns why.
func (s *Store) refuse(r Release, reason string) error {
	s.mu.Lock()
	s.refused[r.ID] = reason
	s.mu.Unlock()
	if s.flags != nil {
		_ = s.flags.Raise(context.Background(), refusalFlag(r.ID), flags.ActNow, fmt.Sprintf(
			"Lanvoy refused the image of %s: %s. Nothing is installed from it.", r.Name, reason))
	}
	s.notify()
	return errors.New("Lanvoy refused the image of " + r.Name + ": " + reason)
}

// clear forgets that r's image was refused.
func (s *Store) clear(r Release) {
	s.mu.Lock()
	delete(s.refused, r.ID)
	s.mu.Unlock()
	if s.flags != nil {
		_ = s.flags.Clear(context.Background(), refusalFlag(r.ID))
	}
}

// Download downloads the newest image of the release named id and checks
// it, unless the Lanvoy machine holds it already; one download runs at a
// time.
func (s *Store) Download(ctx context.Context, id string) error {
	r, ok := Find(s.releases, id)
	if !ok {
		return fmt.Errorf("the catalog has no release %q", id)
	}
	if !r.Offered(s.now()) {
		return fmt.Errorf("%s left the catalog when its support ended on %s", r.Name, r.Until.Format(time.DateOnly))
	}
	s.download.Lock()
	defer s.download.Unlock()
	s.mu.Lock()
	s.busy[r.ID] = true
	s.mu.Unlock()
	s.notify()
	defer func() {
		s.mu.Lock()
		delete(s.busy, r.ID)
		s.mu.Unlock()
		s.notify()
	}()
	c, err := s.client(ctx)
	if err != nil {
		return err
	}
	l, err := s.find(ctx, c, r)
	if err != nil {
		return err
	}
	folder := filepath.Join(s.dir, r.ID)
	if name, _, ok := s.held(r); ok && name == l.name {
		if kept, err := s.kept(r, name); err == nil && s.check(r, filepath.Join(r.ID, name), kept) == nil {
			s.clear(r)
			return nil
		}
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	part := filepath.Join(folder, "."+l.name+".part")
	defer func() { _ = os.Remove(part) }()
	if err := s.fetch(ctx, c, r.Image.Directory+l.name, filepath.Join(r.ID, "."+l.name+".part")); err != nil {
		return err
	}
	if err := s.check(r, filepath.Join(r.ID, "."+l.name+".part"), l); err != nil {
		return s.refuse(r, err.Error())
	}
	// What checked it stays beside it, so each use checks it again.
	write := func(name string, data []byte) error {
		return os.WriteFile(filepath.Join(folder, name), data, 0o600)
	}
	if r.Image.Sums != "" {
		if err := write(r.Image.Sums, l.sums); err != nil {
			return err
		}
		if err := write(r.Image.Signature, l.signature); err != nil {
			return err
		}
	} else if err := write(fmt.Sprintf(r.Image.Signature, l.name), l.signature); err != nil {
		return err
	}
	if err := os.Rename(part, filepath.Join(folder, l.name)); err != nil {
		return err
	}
	// The older point release goes, with what checked it.
	keep := map[string]bool{l.name: true, r.Image.Sums: true, r.Image.Signature: true, fmt.Sprintf(r.Image.Signature, l.name): true}
	entries, _ := os.ReadDir(folder)
	for _, e := range entries {
		if !keep[e.Name()] {
			_ = os.Remove(filepath.Join(folder, e.Name()))
		}
	}
	s.clear(r)
	return nil
}

// fetch downloads a publisher's image into path, within the store's folder,
// refusing it when the disk lacks room.
func (s *Store) fetch(ctx context.Context, c *http.Client, address, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", address, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", address, resp.Status)
	}
	if free, ok := s.free(s.dir); ok && resp.ContentLength > 0 && resp.ContentLength+spare > free {
		return fmt.Errorf("the image %s needs %s, and the Lanvoy machine has %s free beside the %s it keeps spare",
			filepath.Base(address), size(resp.ContentLength), size(max(free-spare, 0)), size(spare))
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		return fmt.Errorf("download %s: %w", address, err)
	}
	return f.Close()
}

// diskFree returns the room left on the disk holding dir.
func diskFree(dir string) (int64, bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return 0, false
	}
	return int64(st.Bavail) * st.Bsize, true //nolint:gosec // A disk's free blocks fit in an int64.
}

func size(n int64) string {
	const gib = 1 << 30
	if n >= gib {
		return fmt.Sprintf("%.1f GiB", float64(n)/gib)
	}
	return fmt.Sprintf("%d MiB", n>>20)
}

// Path returns the image of the release named id, checked again against
// what its publisher signed, downloading it first if the Lanvoy machine
// does not hold it. An image that fails its check is refused and removed.
func (s *Store) Path(ctx context.Context, id string) (string, error) {
	r, ok := Find(s.releases, id)
	if !ok {
		return "", fmt.Errorf("the catalog has no release %q", id)
	}
	name, _, ok := s.held(r)
	if !ok {
		if err := s.Download(ctx, id); err != nil {
			return "", err
		}
		if name, _, ok = s.held(r); !ok {
			return "", fmt.Errorf("the image of %s did not stay on the Lanvoy machine", r.Name)
		}
	}
	path := filepath.Join(s.dir, r.ID, name)
	l, err := s.kept(r, name)
	if err == nil {
		err = s.check(r, filepath.Join(r.ID, name), l)
	}
	if err != nil {
		_ = os.RemoveAll(filepath.Join(s.dir, r.ID))
		return "", s.refuse(r, err.Error())
	}
	return path, nil
}

// Size returns the size of the image kept of a release, unchecked, as a
// preview tells it; it fails while none is kept.
func (s *Store) Size(_ context.Context, id string) (int64, error) {
	r, ok := Find(s.releases, id)
	if !ok {
		return 0, fmt.Errorf("the catalog has no release %q", id)
	}
	_, info, ok := s.held(r)
	if !ok {
		return 0, fmt.Errorf("no image of %s is kept yet", r.Name)
	}
	return info.Size(), nil
}

// Prune removes the images of releases the catalog no longer offers, and
// downloads that stopped half way.
func (s *Store) Prune() error {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	removed := false
	for _, e := range entries {
		r, ok := Find(s.releases, e.Name())
		if !ok || !r.Offered(s.now()) {
			if err := os.RemoveAll(filepath.Join(s.dir, e.Name())); err != nil {
				return err
			}
			removed = true
			continue
		}
		parts, _ := filepath.Glob(filepath.Join(s.dir, e.Name(), ".*.part"))
		for _, p := range parts {
			_ = os.Remove(p)
		}
	}
	if removed {
		s.notify()
	}
	return nil
}

// Run removes the images the catalog no longer offers now and every
// PruneEvery, until ctx ends.
func (s *Store) Run(ctx context.Context) {
	ticker := time.NewTicker(PruneEvery)
	defer ticker.Stop()
	for {
		s.download.Lock()
		_ = s.Prune()
		s.download.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
