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
	"path"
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

// The states of a release's image on the Lanvoy machine. A download is
// waiting while another runs, then downloading, then checking.
const (
	NotDownloaded = "not downloaded"
	Waiting       = "waiting"
	Downloading   = "downloading"
	Checking      = "checking"
	Checked       = "checked"
	Refused       = "refused"
)

// tellEvery is how often, at most, a download tells how far it has come.
const tellEvery = time.Second

// PruneEvery is how often Lanvoy removes the images of versions it no longer
// offers.
const PruneEvery = 24 * time.Hour

// spare is the room a download leaves free on the Lanvoy machine's disk.
const spare = 1 << 30

// Store keeps the catalog's images on the Lanvoy machine, each in a folder
// of its own, named by its ID: the image, and the publisher's signature with
// the signed checksums it was checked against, which each use checks again.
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
	busy     map[string]*progress // Images asked for, by ID.
	refused  map[string]string    // Why an image was refused, by ID.
}

// progress is where an image's download stands.
type progress struct {
	state string // Waiting, Downloading or Checking.
	// received is how much of the image has come; total, its size, 0 while
	// its publisher has not said.
	received, total int64
	// asks counts the downloads of the image asked for and not ended, as
	// when an installation needs the image an engineer downloads.
	asks int
}

// New returns a Store keeping its images in dir and its proxy in db.
func New(db *pgxpool.Pool, dir string) *Store {
	return &Store{
		dir: dir, db: db, releases: Releases, keys: shippedKey, now: time.Now, free: diskFree,
		busy: map[string]*progress{}, refused: map[string]string{},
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

// Image is one of a release's images, as the Lanvoy machine holds it.
type Image struct {
	ID      string
	Kind    string
	Release Release
	State   string
	File    string
	Size    int64
	// CheckedAt is when it was downloaded and checked.
	CheckedAt time.Time
	// Reason says why it was refused.
	Reason string
	// Received and Total tell how far a download has come, while State is
	// Downloading: the bytes in, and the image's size, 0 while its
	// publisher has not said.
	Received, Total int64
}

func refusalFlag(id string) string { return "catalog image:" + id }

// entry is one image of a release's: its ID, kind and source.
type entry struct {
	id      string
	kind    string
	release Release
	src     Source
}

// label is how people call the image.
func (e entry) label() string {
	switch e.kind {
	case Cloud:
		return e.release.Name + "'s cloud image"
	case Template:
		return e.release.Name + "'s template"
	}
	return "the image of " + e.release.Name
}

// entries lists every image of every release: its installer, then its cloud
// image and its template where it has them.
func (s *Store) entries() []entry {
	var list []entry
	for _, r := range s.releases {
		for _, kind := range []string{Installer, Cloud, Template} {
			if src, ok := r.Source(kind); ok {
				list = append(list, entry{id: ImageID(r.ID, kind), kind: kind, release: r, src: src})
			}
		}
	}
	return list
}

// entry returns the image named id.
func (s *Store) entry(id string) (entry, bool) {
	for _, e := range s.entries() {
		if e.id == id {
			return e, true
		}
	}
	return entry{}, false
}

// Images returns each release's images.
func (s *Store) Images() []Image {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := s.entries()
	images := make([]Image, len(entries))
	for k, e := range entries {
		img := Image{ID: e.id, Kind: e.kind, Release: e.release, State: NotDownloaded}
		if name, info, ok := s.held(e); ok {
			img.State, img.File, img.Size, img.CheckedAt = Checked, name, info.Size(), info.ModTime()
		}
		if reason, ok := s.refused[e.id]; ok {
			img.State, img.Reason = Refused, reason
		}
		if p, ok := s.busy[e.id]; ok {
			img.State = p.state
			if p.state == Downloading {
				img.Received, img.Total = p.received, p.total
			}
		}
		images[k] = img
	}
	return images
}

// held returns the image the Lanvoy machine holds of e, if any.
func (s *Store) held(e entry) (string, os.FileInfo, bool) {
	entries, err := os.ReadDir(filepath.Join(s.dir, e.id))
	if err != nil {
		return "", nil, false
	}
	for _, f := range entries {
		if e.src.File.MatchString(f.Name()) {
			if info, err := f.Info(); err == nil {
				return f.Name(), info, true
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

// listed reads a list of checksums: each line a checksum and a name, the
// name marked binary with an asterisk or not.
func listed(text []byte) map[string]string {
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

// index reads Proxmox's index of appliance templates: stanzas of fields,
// each template's with its place, under the index's folder, and its SHA-512
// checksum. It returns the checksums, and the places, by file name.
func index(text []byte) (checksums, places map[string]string) {
	checksums, places = map[string]string{}, map[string]string{}
	var location, sum string
	flush := func() {
		if location != "" && sum != "" {
			name := path.Base(location)
			checksums[name], places[name] = strings.ToLower(sum), location
		}
		location, sum = "", ""
	}
	lines := bufio.NewScanner(bytes.NewReader(text))
	for lines.Scan() {
		line := lines.Text()
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "location":
			location = strings.TrimSpace(value)
		case "sha512sum":
			sum = strings.TrimSpace(value)
		}
	}
	flush()
	return checksums, places
}

// Algorithm returns the hash a source's checksums use, as Proxmox VE names
// it: sha512 or sha256, as the list's name says; Proxmox's index gives
// SHA-512.
func (src Source) Algorithm() string {
	if src.Index || strings.Contains(src.Sums, "512") {
		return "sha512"
	}
	return "sha256"
}

// hashFor returns the hash a source's checksums use.
func hashFor(src Source) func() hash.Hash {
	if src.Algorithm() == "sha512" {
		return sha512.New
	}
	return sha256.New
}

var href = regexp.MustCompile(`href="(?:\./)?([^"/?]+)"`)

// newest returns the newest image name among names that src's image
// matches.
func newest(src Source, names []string) string {
	best := ""
	for _, name := range names {
		if src.File.MatchString(name) && (best == "" || newer(src.File, name, best)) {
			best = name
		}
	}
	return best
}

// latest is the newest of an image as its publisher offers it, with what
// checks it: the checksums and their signature, or the image's own
// signature.
type latest struct {
	name      string
	place     string // Where it is, under its source's folder.
	checksum  string // Hex; empty when the signature covers the image.
	sums      []byte
	signature []byte // Empty for checksums the publisher does not sign.
}

// checksums reads a source's list of checksums, by file name, with each
// file's place under the source's folder.
func checksums(src Source, list []byte) (sums, places map[string]string) {
	if src.Index {
		return index(list)
	}
	sums = listed(list)
	places = make(map[string]string, len(sums))
	for name := range sums {
		places[name] = name
	}
	return sums, places
}

// find asks the publisher for e's newest image, and checks the signature on
// its checksums where it signs them.
func (s *Store) find(ctx context.Context, c *http.Client, e entry) (latest, error) {
	src := e.src
	if src.Sums != "" {
		list, err := get(ctx, c, src.Directory+src.Sums)
		if err != nil {
			return latest{}, err
		}
		var signature []byte
		if src.Signature != "" {
			keys, err := s.keys(src.Key)
			if err != nil {
				return latest{}, err
			}
			if signature, err = get(ctx, c, src.Directory+src.Signature); err != nil {
				return latest{}, err
			}
			if err := checkSignature(keys, bytes.NewReader(list), signature, s.now()); err != nil {
				return latest{}, s.refuse(e, fmt.Sprintf("the signature on %s does not match its publisher's key: %v", src.Sums, err))
			}
		}
		sums, places := checksums(src, list)
		names := make([]string, 0, len(sums))
		for name := range sums {
			names = append(names, name)
		}
		name := newest(src, names)
		if name == "" {
			return latest{}, fmt.Errorf("%s lists no file of %s", src.Directory+src.Sums, e.label())
		}
		return latest{name: name, place: places[name], checksum: sums[name], sums: list, signature: signature}, nil
	}
	listing, err := get(ctx, c, src.Directory)
	if err != nil {
		return latest{}, err
	}
	var names []string
	for _, m := range href.FindAllStringSubmatch(string(listing), -1) {
		names = append(names, m[1])
	}
	name := newest(src, names)
	if name == "" {
		return latest{}, fmt.Errorf("%s offers no file of %s", src.Directory, e.label())
	}
	signature, err := get(ctx, c, src.Directory+fmt.Sprintf(src.Signature, name))
	if err != nil {
		return latest{}, err
	}
	return latest{name: name, place: name, signature: signature}, nil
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
// against what its publisher signed, or against the checksum its publisher
// lists without signing it.
func (s *Store) check(e entry, file string, l latest) error {
	f, err := s.open(file)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if l.checksum == "" {
		keys, err := s.keys(e.src.Key)
		if err != nil {
			return err
		}
		if err := checkSignature(keys, f, l.signature, s.now()); err != nil {
			return fmt.Errorf("its signature does not match its publisher's key: %w", err)
		}
		return nil
	}
	if e.src.Signature != "" {
		keys, err := s.keys(e.src.Key)
		if err != nil {
			return err
		}
		if err := checkSignature(keys, bytes.NewReader(l.sums), l.signature, s.now()); err != nil {
			return fmt.Errorf("the signature on %s does not match its publisher's key: %w", e.src.Sums, err)
		}
	}
	h := hashFor(e.src)()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != l.checksum {
		return fmt.Errorf("its checksum is %s, and %s lists %s", got, e.src.Sums, l.checksum)
	}
	return nil
}

// kept returns what the image of e was checked against when downloaded.
func (s *Store) kept(e entry, name string) (latest, error) {
	l := latest{name: name}
	var err error
	if e.src.Sums == "" {
		l.signature, err = s.readFile(filepath.Join(e.id, fmt.Sprintf(e.src.Signature, name)))
		return l, err
	}
	if l.sums, err = s.readFile(filepath.Join(e.id, e.src.Sums)); err != nil {
		return l, err
	}
	if e.src.Signature != "" {
		if l.signature, err = s.readFile(filepath.Join(e.id, e.src.Signature)); err != nil {
			return l, err
		}
	}
	sums, places := checksums(e.src, l.sums)
	l.checksum, l.place = sums[name], places[name]
	if l.checksum == "" {
		return l, fmt.Errorf("%s, kept beside it, lists no %s", e.src.Sums, name)
	}
	return l, nil
}

// refuse records that e's image was refused, flags it, and returns why.
func (s *Store) refuse(e entry, reason string) error {
	s.mu.Lock()
	s.refused[e.id] = reason
	s.mu.Unlock()
	nothing := "Nothing is installed from it."
	if e.kind != Installer {
		nothing = "No guest is created from it."
	}
	if s.flags != nil {
		_ = s.flags.Raise(context.Background(), refusalFlag(e.id), flags.ActNow, fmt.Sprintf(
			"Lanvoy refused %s: %s. %s", e.label(), reason, nothing))
	}
	s.notify()
	return errors.New("Lanvoy refused " + e.label() + ": " + reason)
}

// clear forgets that e's image was refused.
func (s *Store) clear(e entry) {
	s.mu.Lock()
	delete(s.refused, e.id)
	s.mu.Unlock()
	if s.flags != nil {
		_ = s.flags.Clear(context.Background(), refusalFlag(e.id))
	}
}

// offered returns the image named id, while its release is offered.
func (s *Store) offered(id string) (entry, error) {
	e, ok := s.entry(id)
	if !ok {
		return entry{}, fmt.Errorf("the catalog has no image %q", id)
	}
	if !e.release.Offered(s.now()) {
		return entry{}, fmt.Errorf("%s left the catalog when its support ended on %s", e.release.Name, e.release.Until.Format(time.DateOnly))
	}
	return e, nil
}

// Download downloads the newest of the image named id and checks it,
// unless the Lanvoy machine holds it already; one download runs at a time.
func (s *Store) Download(ctx context.Context, id string) error {
	e, err := s.offered(id)
	if err != nil {
		return err
	}
	p := s.ask(e.id)
	s.download.Lock()
	defer s.download.Unlock()
	defer s.done(e.id, p)
	s.stage(p, Downloading, 0)
	c, err := s.client(ctx)
	if err != nil {
		return err
	}
	l, err := s.find(ctx, c, e)
	if err != nil {
		return err
	}
	folder := filepath.Join(s.dir, e.id)
	// A cloud image keeps its name from one build to the next, so the
	// checksum tells a new one.
	if name, _, ok := s.held(e); ok && name == l.name {
		if kept, err := s.kept(e, name); err == nil && kept.checksum == l.checksum {
			s.stage(p, Checking, 0)
			if s.check(e, filepath.Join(e.id, name), kept) == nil {
				s.clear(e)
				return nil
			}
			s.stage(p, Downloading, 0)
		}
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	part := filepath.Join(folder, "."+l.name+".part")
	defer func() { _ = os.Remove(part) }()
	if err := s.fetch(ctx, c, e.src.Directory+l.place, filepath.Join(e.id, "."+l.name+".part"), p); err != nil {
		return err
	}
	s.stage(p, Checking, 0)
	if err := s.check(e, filepath.Join(e.id, "."+l.name+".part"), l); err != nil {
		return s.refuse(e, err.Error())
	}
	// What checked it stays beside it, so each use checks it again.
	write := func(name string, data []byte) error {
		return os.WriteFile(filepath.Join(folder, name), data, 0o600)
	}
	keep := map[string]bool{l.name: true}
	if e.src.Sums == "" {
		keep[fmt.Sprintf(e.src.Signature, l.name)] = true
		if err := write(fmt.Sprintf(e.src.Signature, l.name), l.signature); err != nil {
			return err
		}
	} else {
		keep[e.src.Sums] = true
		if err := write(e.src.Sums, l.sums); err != nil {
			return err
		}
		if e.src.Signature != "" {
			keep[e.src.Signature] = true
			if err := write(e.src.Signature, l.signature); err != nil {
				return err
			}
		}
	}
	if err := os.Rename(part, filepath.Join(folder, l.name)); err != nil {
		return err
	}
	// The older point release goes, with what checked it.
	files, _ := os.ReadDir(folder)
	for _, f := range files {
		if !keep[f.Name()] {
			_ = os.Remove(filepath.Join(folder, f.Name()))
		}
	}
	s.clear(e)
	return nil
}

// ask has the catalog show that the image named id is asked for, waiting
// while another downloads, and returns where its download stands.
func (s *Store) ask(id string) *progress {
	s.mu.Lock()
	p := s.busy[id]
	if p == nil {
		p = &progress{state: Waiting}
		s.busy[id] = p
	}
	p.asks++
	s.mu.Unlock()
	s.notify()
	return p
}

// done ends one download of the image named id, asked for as p: the image
// waits again while another download of it is asked for.
func (s *Store) done(id string, p *progress) {
	s.mu.Lock()
	if p.asks--; p.asks == 0 {
		delete(s.busy, id)
	} else {
		p.state, p.received, p.total = Waiting, 0, 0
	}
	s.mu.Unlock()
	s.notify()
}

// stage has a download, p, reach state, with total the image's size where
// its publisher says it.
func (s *Store) stage(p *progress, state string, total int64) {
	s.mu.Lock()
	p.state, p.received, p.total = state, 0, max(total, 0)
	s.mu.Unlock()
	s.notify()
}

// counter tells a download how much of its image has come, and has the
// catalog show it at most every tellEvery.
type counter struct {
	s    *Store
	p    *progress
	told time.Time
}

func (c *counter) Write(b []byte) (int, error) {
	c.s.mu.Lock()
	c.p.received += int64(len(b))
	c.s.mu.Unlock()
	if now := c.s.now(); now.Sub(c.told) >= tellEvery {
		c.told = now
		c.s.notify()
	}
	return len(b), nil
}

// fetch downloads a publisher's image into file, within the store's folder,
// refusing it when the disk lacks room, and tells p how much has come.
func (s *Store) fetch(ctx context.Context, c *http.Client, address, file string, p *progress) error {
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
			path.Base(address), size(resp.ContentLength), size(max(free-spare, 0)), size(spare))
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	s.stage(p, Downloading, resp.ContentLength)
	if _, err := io.Copy(io.MultiWriter(f, &counter{s: s, p: p, told: s.now()}), resp.Body); err != nil {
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

// Ready is an image as a use takes it: its file, checked again, and the
// checksum its publisher lists for it, with that checksum's hash as Proxmox
// VE names it; both empty for an image whose signature covers it.
type Ready struct {
	Path      string
	Name      string
	Algorithm string
	Checksum  string
}

// Path returns the image named id, checked again against what its
// publisher signed, downloading it first if the Lanvoy machine does not
// hold it. An image that fails its check is refused and removed.
func (s *Store) Path(ctx context.Context, id string) (string, error) {
	c, err := s.Ready(ctx, id)
	return c.Path, err
}

// Ready returns the image named id as Path does, with its checksum.
func (s *Store) Ready(ctx context.Context, id string) (Ready, error) {
	e, ok := s.entry(id)
	if !ok {
		return Ready{}, fmt.Errorf("the catalog has no image %q", id)
	}
	name, _, ok := s.held(e)
	if !ok {
		if err := s.Download(ctx, id); err != nil {
			return Ready{}, err
		}
		if name, _, ok = s.held(e); !ok {
			return Ready{}, fmt.Errorf("%s did not stay on the Lanvoy machine", e.label())
		}
	}
	l, err := s.kept(e, name)
	if err == nil {
		err = s.check(e, filepath.Join(e.id, name), l)
	}
	if err != nil {
		_ = os.RemoveAll(filepath.Join(s.dir, e.id))
		return Ready{}, s.refuse(e, err.Error())
	}
	c := Ready{Path: filepath.Join(s.dir, e.id, name), Name: name}
	if l.checksum != "" {
		c.Algorithm, c.Checksum = e.src.Algorithm(), l.checksum
	}
	return c, nil
}

// Size returns the size of the image kept under id, unchecked, as a preview
// tells it; it fails while none is kept.
func (s *Store) Size(_ context.Context, id string) (int64, error) {
	e, ok := s.entry(id)
	if !ok {
		return 0, fmt.Errorf("the catalog has no image %q", id)
	}
	_, info, ok := s.held(e)
	if !ok {
		return 0, fmt.Errorf("no copy of %s is kept yet", e.label())
	}
	return info.Size(), nil
}

// Prune removes the images of releases the catalog no longer offers, and
// downloads that stopped half way.
func (s *Store) Prune() error {
	folders, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	removed := false
	for _, f := range folders {
		e, ok := s.entry(f.Name())
		if !ok || !e.release.Offered(s.now()) {
			if err := os.RemoveAll(filepath.Join(s.dir, f.Name())); err != nil {
				return err
			}
			removed = true
			continue
		}
		parts, _ := filepath.Glob(filepath.Join(s.dir, f.Name(), ".*.part"))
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
