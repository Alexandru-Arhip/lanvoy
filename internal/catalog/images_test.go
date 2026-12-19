package catalog

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

// publisher serves images, the checksums it signs and its signatures, as
// Debian's and Proxmox's servers do.
type publisher struct {
	mu       sync.Mutex
	files    map[string][]byte
	key      *openpgp.Entity
	requests int
	asked    []string // The paths requested.
	// held keeps a file's second half back until its channel closes, by
	// path.
	held map[string]chan struct{}
}

func newPublisher(t *testing.T) (*publisher, *httptest.Server) {
	t.Helper()
	key, err := openpgp.NewEntity("Test Publisher", "", "publisher@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	p := &publisher{files: map[string][]byte{}, key: key}
	server := httptest.NewServer(p)
	t.Cleanup(server.Close)
	return p, server
}

func (p *publisher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.requests++
	p.asked = append(p.asked, r.URL.Path)
	if half, ok := p.held[r.URL.Path]; ok {
		data := p.files[r.URL.Path]
		p.mu.Unlock()
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = w.Write(data[:len(data)/2])
		w.(http.Flusher).Flush()
		<-half
		_, _ = w.Write(data[len(data)/2:])
		return
	}
	defer p.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/") {
		var names []string
		for path := range p.files {
			if dir, name := filepath.Split(path); dir == r.URL.Path {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			_, _ = fmt.Fprintf(w, "<a href=\"./%s\">%s</a>\n", name, name)
		}
		return
	}
	data, ok := p.files[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(data)
}

func (p *publisher) put(path string, data []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.files[path] = data
}

func (p *publisher) sign(t *testing.T, data []byte, by *openpgp.Entity) []byte {
	t.Helper()
	var b bytes.Buffer
	// Signed when the key was made, so never after the fixture's clock,
	// which the store checks signatures against: a signature from a later
	// second than that clock counts as expired.
	config := &packet.Config{Time: func() time.Time { return by.PrimaryKey.CreationTime }}
	if err := openpgp.ArmoredDetachSign(&b, by, bytes.NewReader(data), config); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// debian publishes images with a signed list of their SHA-512 checksums.
func (p *publisher) debian(t *testing.T, images map[string][]byte) {
	t.Helper()
	var sums bytes.Buffer
	for name, data := range images {
		sum := sha512.Sum512(data)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), name)
		p.put("/debian/"+name, data)
	}
	p.put("/debian/SHA512SUMS", sums.Bytes())
	p.put("/debian/SHA512SUMS.sign", p.sign(t, sums.Bytes(), p.key))
}

// debianCloud publishes cloud images with a list of their SHA-512
// checksums that Debian does not sign.
func (p *publisher) debianCloud(images map[string][]byte) {
	var sums bytes.Buffer
	for name, data := range images {
		sum := sha512.Sum512(data)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), name)
		p.put("/cloud/"+name, data)
	}
	p.put("/cloud/SHA512SUMS", sums.Bytes())
}

// templates publishes LXC templates under system/, with Proxmox's signed
// index of them, which gives each one's place and SHA-512 checksum.
func (p *publisher) templates(t *testing.T, files map[string][]byte) {
	t.Helper()
	var index bytes.Buffer
	for _, name := range slices.Sorted(maps.Keys(files)) {
		sum := sha512.Sum512(files[name])
		fmt.Fprintf(&index, "Package: %s\nType: lxc\nLocation: system/%s\nsha512sum: %s\n\n", strings.SplitN(name, "_", 2)[0], name, hex.EncodeToString(sum[:]))
		p.put("/images/system/"+name, files[name])
	}
	p.put("/images/aplinfo-pve-9.dat", index.Bytes())
	p.put("/images/aplinfo-pve-9.dat.asc", p.sign(t, index.Bytes(), p.key))
}

// proxmox publishes an image with its own signature.
func (p *publisher) proxmox(t *testing.T, name string, data []byte) {
	t.Helper()
	p.put("/iso/"+name, data)
	p.put("/iso/"+name+".asc", p.sign(t, data, p.key))
}

func testReleases(base string) []Release {
	return []Release{
		{ID: "debian-13", Name: "Debian 13", Distribution: "debian", Version: "13", Until: date(2028, 8, 9), Image: Source{
			Directory: base + "/debian/", File: regexp.MustCompile(`^debian-13\.(\d+)\.(\d+)-amd64-netinst\.iso$`),
			Sums: "SHA512SUMS", Signature: "SHA512SUMS.sign", Key: "debian",
		}, Cloud: &Source{
			Directory: base + "/cloud/", File: regexp.MustCompile(`^debian-13-genericcloud-amd64\.qcow2$`), Sums: "SHA512SUMS",
		}, Template: &Source{
			Directory: base + "/images/", File: regexp.MustCompile(`^debian-13-standard_13\.(\d+)-(\d+)_amd64\.tar\.zst$`),
			Sums: "aplinfo-pve-9.dat", Index: true, Signature: "aplinfo-pve-9.dat.asc", Key: "proxmox",
		}},
		{ID: "proxmox-ve-9", Name: "Proxmox VE 9", Product: "Proxmox VE", Major: "9", Until: date(2028, 8, 9), Image: Source{
			Directory: base + "/iso/", File: regexp.MustCompile(`^proxmox-ve_9\.(\d+)-(\d+)\.iso$`), Signature: "%s.asc", Key: "proxmox",
		}},
		{ID: "ubuntu-22.04", Name: "Ubuntu 22.04 LTS", Distribution: "ubuntu", Version: "22.04", Until: date(2027, 6, 1), Image: Source{
			Directory: base + "/ubuntu/", File: regexp.MustCompile(`^ubuntu-22\.04(?:\.(\d+))?-live-server-amd64\.iso$`),
			Sums: "SHA256SUMS", Signature: "SHA256SUMS.gpg", Key: "debian",
		}},
	}
}

type fixture struct {
	db    *recordtest.DB
	store *Store
	pub   *publisher
	now   time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pub, server := newPublisher(t)
	db := recordtest.New(t)
	// Signatures are checked at now, which must not come before the test
	// key was made.
	f := &fixture{db: db, pub: pub, now: time.Now()}
	f.store = New(db.Core, t.TempDir())
	f.store.releases = testReleases(server.URL)
	f.store.keys = func(string) (openpgp.EntityList, error) { return openpgp.EntityList{pub.key}, nil }
	f.store.now = func() time.Time { return f.now }
	f.store.UseFlags(flags.New(db.Core))
	return f
}

func (f *fixture) image(t *testing.T, id string) Image {
	t.Helper()
	for _, img := range f.store.Images() {
		if img.ID == id {
			return img
		}
	}
	t.Fatalf("no image of %s", id)
	return Image{}
}

func (f *fixture) flagged(t *testing.T) []string {
	t.Helper()
	list, err := flags.New(f.db.Core).List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var messages []string
	for _, fl := range list {
		messages = append(messages, fl.Message)
	}
	return messages
}

func TestAnImageIsDownloadedCheckedAgainstItsSignedChecksumAndReplacedByTheNextPointRelease(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.pub.debian(t, map[string][]byte{"debian-13.7.0-amd64-netinst.iso": []byte("Debian 13.7"), "debian-13.10.0-amd64-netinst.iso": []byte("Debian 13.10")})
	if img := f.image(t, "debian-13"); img.State != NotDownloaded {
		t.Errorf("before downloading, the image is %s", img.State)
	}
	if err := f.store.Download(ctx, "debian-13"); err != nil {
		t.Fatalf("download: %v", err)
	}
	if img := f.image(t, "debian-13"); img.State != Checked || img.File != "debian-13.10.0-amd64-netinst.iso" || img.Size != int64(len("Debian 13.10")) {
		t.Errorf("the image is %+v, want 13.10, the newest point release, checked", img)
	}
	path, err := f.store.Path(ctx, "debian-13")
	if err != nil || filepath.Base(path) != "debian-13.10.0-amd64-netinst.iso" {
		t.Fatalf("the image's path: %q, %v", path, err)
	}
	// Downloading again fetches nothing new.
	f.pub.mu.Lock()
	before := f.pub.requests
	f.pub.mu.Unlock()
	if err := f.store.Download(ctx, "debian-13"); err != nil {
		t.Fatal(err)
	}
	f.pub.mu.Lock()
	if n := f.pub.requests - before; n != 2 {
		t.Errorf("downloading what the Lanvoy machine holds took %d requests, want the checksums and their signature alone", n)
	}
	f.pub.mu.Unlock()

	// A new point release replaces it.
	f.pub.debian(t, map[string][]byte{"debian-13.11.0-amd64-netinst.iso": []byte("Debian 13.11")})
	if err := f.store.Download(ctx, "debian-13"); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(f.store.dir, "debian-13"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"SHA512SUMS", "SHA512SUMS.sign", "debian-13.11.0-amd64-netinst.iso"}) {
		t.Errorf("the folder holds %q, want the new point release alone, with what checked it", names)
	}
}

func TestAnImageThatDoesNotMatchItsSignatureIsRefusedAndFlagged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		publish func(t *testing.T, p *publisher)
		id      string
		reason  string
	}{
		{"an image altered after its checksum was signed", func(t *testing.T, p *publisher) {
			p.debian(t, map[string][]byte{"debian-13.8.0-amd64-netinst.iso": []byte("Debian 13.8")})
			p.put("/debian/debian-13.8.0-amd64-netinst.iso", []byte("Debian 13.8, altered"))
		}, "debian-13", "its checksum is"},
		{"a list of checksums altered after it was signed", func(t *testing.T, p *publisher) {
			p.debian(t, map[string][]byte{"debian-13.8.0-amd64-netinst.iso": []byte("Debian 13.8")})
			p.put("/debian/SHA512SUMS", []byte("0000  debian-13.8.0-amd64-netinst.iso\n"))
		}, "debian-13", "the signature on SHA512SUMS does not match"},
		{"checksums signed with another key", func(t *testing.T, p *publisher) {
			p.debian(t, map[string][]byte{"debian-13.8.0-amd64-netinst.iso": []byte("Debian 13.8")})
			other, _ := openpgp.NewEntity("Someone Else", "", "else@example.com", nil)
			p.put("/debian/SHA512SUMS.sign", p.sign(t, p.files["/debian/SHA512SUMS"], other))
		}, "debian-13", "the signature on SHA512SUMS does not match"},
		{"an image altered after it was signed", func(t *testing.T, p *publisher) {
			p.proxmox(t, "proxmox-ve_9.3-1.iso", []byte("Proxmox VE 9.3"))
			p.put("/iso/proxmox-ve_9.3-1.iso", []byte("Proxmox VE 9.3, altered"))
		}, "proxmox-ve-9", "its signature does not match"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			c.publish(t, f.pub)
			err := f.store.Download(ctx, c.id)
			if err == nil || !strings.Contains(err.Error(), c.reason) {
				t.Fatalf("the download returned %v, want it refused because %s", err, c.reason)
			}
			if img := f.image(t, c.id); img.State != Refused || !strings.Contains(img.Reason, c.reason) {
				t.Errorf("the image is %+v", img)
			}
			if got := f.flagged(t); len(got) != 1 || !strings.Contains(got[0], "Lanvoy refused the image of") || !strings.Contains(got[0], "Nothing is installed from it") {
				t.Errorf("the flags are %q", got)
			}
			entries, _ := os.ReadDir(filepath.Join(f.store.dir, c.id))
			if len(entries) != 0 {
				t.Errorf("a refused image left %d files", len(entries))
			}
			// An image named by checksums whose signature fails is never
			// downloaded.
			f.pub.mu.Lock()
			asked := slices.Clone(f.pub.asked)
			f.pub.mu.Unlock()
			if strings.Contains(c.reason, "SHA512SUMS") && slices.Contains(asked, "/debian/debian-13.8.0-amd64-netinst.iso") {
				t.Errorf("the image was downloaded, named by checksums whose signature fails: %q", asked)
			}
		})
	}
}

func TestAnImageWithItsOwnSignatureIsCheckedAndCheckedAgainBeforeEachUse(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.pub.proxmox(t, "proxmox-ve_9.2-1.iso", []byte("Proxmox VE 9.2"))
	f.pub.proxmox(t, "proxmox-ve_9.3-1.iso", []byte("Proxmox VE 9.3"))
	path, err := f.store.Path(ctx, "proxmox-ve-9")
	if err != nil || filepath.Base(path) != "proxmox-ve_9.3-1.iso" {
		t.Fatalf("the image's path: %q, %v", path, err)
	}
	// Altered on the Lanvoy machine's disk, it is refused and removed.
	if err := os.WriteFile(path, []byte("Proxmox VE 9.3, altered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Path(ctx, "proxmox-ve-9"); err == nil || !strings.Contains(err.Error(), "its signature does not match") {
		t.Errorf("an image altered on disk: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("an image altered on disk stays")
	}
	if got := f.flagged(t); len(got) != 1 {
		t.Errorf("the flags are %q", got)
	}
	// Downloaded again, it is checked, and the flag clears.
	if err := f.store.Download(ctx, "proxmox-ve-9"); err != nil {
		t.Fatal(err)
	}
	if got := f.flagged(t); len(got) != 0 {
		t.Errorf("the flag stays once the image is checked: %q", got)
	}
}

func TestADownloadTheDiskHasNoRoomForIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.store.free = func(string) (int64, bool) { return spare + 4, true }
	f.pub.debian(t, map[string][]byte{"debian-13.8.0-amd64-netinst.iso": []byte("Debian 13.8")})
	err := f.store.Download(t.Context(), "debian-13")
	if err == nil || !strings.Contains(err.Error(), "the image debian-13.8.0-amd64-netinst.iso needs 0 MiB, and the Lanvoy machine has 0 MiB free beside the 1.0 GiB it keeps spare") {
		t.Errorf("a download without room: %v", err)
	}
	if img := f.image(t, "debian-13"); img.State != NotDownloaded {
		t.Errorf("the image is %+v", img)
	}
}

// waitFor waits until the image named id is what ok wants, as want says.
func (f *fixture) waitFor(t *testing.T, id, want string, ok func(Image) bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for img := f.image(t, id); !ok(img); img = f.image(t, id) {
		if time.Now().After(deadline) {
			t.Fatalf("the image of %s is %+v, want it %s", id, img, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTheCatalogShowsHowFarADownloadHasComeAndWhatWaitsForIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	const name = "debian-13.8.0-amd64-netinst.iso"
	iso := bytes.Repeat([]byte("Debian 13.8 "), 1<<13)
	f.pub.debian(t, map[string][]byte{name: iso})
	f.pub.proxmox(t, "proxmox-ve_9.1-1.iso", []byte("Proxmox VE 9.1"))
	half := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(half) }) })
	f.pub.mu.Lock()
	f.pub.held = map[string]chan struct{}{"/debian/" + name: half}
	f.pub.mu.Unlock()
	// Each reading of the clock is a second later, so the download tells
	// the catalog of every write.
	var ticks atomic.Int64
	f.store.now = func() time.Time { return f.now.Add(time.Duration(ticks.Add(1)) * time.Second) }
	var mu sync.Mutex
	var told int64 // The most the catalog was told had come.
	f.store.OnChange(func() {
		for _, img := range f.store.Images() {
			if img.ID == "debian-13" && img.State == Downloading {
				mu.Lock()
				told = max(told, img.Received)
				mu.Unlock()
			}
		}
	})

	errs := make(chan error, 3)
	go func() { errs <- f.store.Download(ctx, "debian-13") }()
	f.waitFor(t, "debian-13", "downloading, half of it in", func(img Image) bool {
		return img.State == Downloading && img.Received == int64(len(iso)/2)
	})
	if img := f.image(t, "debian-13"); img.Total != int64(len(iso)) {
		t.Errorf("the download's total is %d, want the image's size, %d", img.Total, len(iso))
	}
	// Another image waits for it, as does the same one asked for again.
	go func() { errs <- f.store.Download(ctx, "proxmox-ve-9") }()
	f.waitFor(t, "proxmox-ve-9", "waiting", func(img Image) bool { return img.State == Waiting })
	go func() { errs <- f.store.Download(ctx, "debian-13") }()
	release.Do(func() { close(half) })
	for range 3 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	for _, id := range []string{"debian-13", "proxmox-ve-9"} {
		if img := f.image(t, id); img.State != Checked || img.Received != 0 || img.Total != 0 {
			t.Errorf("once downloaded, the image of %s is %+v, want it checked", id, img)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if told == 0 {
		t.Error("the catalog was never told how much of the image had come")
	}
}

func TestImagesOfVersionsNoLongerOfferedAreRemoved(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.pub.debian(t, map[string][]byte{"debian-13.8.0-amd64-netinst.iso": []byte("Debian 13.8")})
	if err := f.store.Download(ctx, "debian-13"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.store.dir, "ubuntu-22.04"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.store.dir, "debian-12"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.store.dir, "debian-13", ".debian-13.9.0-amd64-netinst.iso.part"), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.now = date(2027, 6, 1) // Ubuntu 22.04's support ends.
	if err := f.store.Prune(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(f.store.dir)
	if len(entries) != 1 || entries[0].Name() != "debian-13" {
		t.Errorf("the store holds %v, want Debian 13's folder alone", entries)
	}
	if parts, _ := filepath.Glob(filepath.Join(f.store.dir, "debian-13", ".*.part")); len(parts) != 0 {
		t.Errorf("a download that stopped half way stays: %q", parts)
	}
	if err := f.store.Download(ctx, "ubuntu-22.04"); err == nil || !strings.Contains(err.Error(), "left the catalog") {
		t.Errorf("downloading a version no longer offered: %v", err)
	}
}

// approvers approve every change and give no scope reasons.
type approvers struct{}

func (approvers) MayApprove(context.Context, int64, []string) (bool, error)       { return true, nil }
func (approvers) ScopeReasons(context.Context, int64, []string) ([]string, error) { return nil, nil }
func (approvers) ConfirmSecondFactor(context.Context, int64, string) error        { return nil }

func TestDownloadsGoThroughTheCompanysProxy(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	var mu sync.Mutex
	proxied := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		proxied++
		mu.Unlock()
		out, _ := http.NewRequestWithContext(r.Context(), r.Method, r.URL.String(), nil) //nolint:gosec // The test's proxy forwards to the test's publisher.
		resp, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(proxy.Close)
	for _, bad := range []string{"proxy.example.com", "ftp://proxy.example.com", "http://user:secret@proxy.example.com:3128", "http://proxy.example.com/path"} {
		if _, err := f.store.ProxyParametersFor(ctx, bad); err == nil {
			t.Errorf("the proxy %q was taken", bad)
		}
	}
	params, err := f.store.ProxyParametersFor(ctx, proxy.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	var grace int64
	if err := f.db.Superuser.QueryRow(ctx, "INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id").Scan(&grace); err != nil {
		t.Fatal(err)
	}
	engine := changes.New(f.db.Core, approvers{}, f.store.Kinds())
	p, err := engine.Preview(ctx, grace, ProxyKind, params)
	if err != nil || p.Steps[0].Name != "Download the catalog's images through "+proxy.URL+", in place of directly" || len(p.ApprovalReasons) != 0 {
		t.Fatalf("the proxy's preview: %+v, %q, %v", p.Steps, p.ApprovalReasons, err)
	}
	if report, err := engine.Start(ctx, p.ChangeID, grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("set the proxy: %s, %v", report.State, err)
	}
	f.pub.debian(t, map[string][]byte{"debian-13.8.0-amd64-netinst.iso": []byte("Debian 13.8")})
	if err := f.store.Download(ctx, "debian-13"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if proxied != 3 {
		t.Errorf("%d requests went through the proxy, want the checksums, their signature and the image", proxied)
	}
	mu.Unlock()
	if _, err := f.store.ProxyParametersFor(ctx, proxy.URL); err == nil || !strings.Contains(err.Error(), "set already") {
		t.Errorf("setting the same proxy again: %v", err)
	}
}

func TestTheKeysLanvoyShipsAreThePublishersAndEachReleaseHasOne(t *testing.T) {
	t.Parallel()
	for _, r := range Releases {
		for _, kind := range []string{Installer, Cloud, Template} {
			src, ok := r.Source(kind)
			switch {
			case !ok:
				continue
			case src.Signature == "" && !strings.HasPrefix(src.Directory, "https://"):
				t.Errorf("%s's %s image, whose checksums its publisher does not sign, is not read over HTTPS: %s", r.Name, kind, src.Directory)
			case src.Signature == "":
				continue
			}
			if _, err := shippedKey(src.Key); err != nil {
				t.Errorf("%s's %s image's key: %v", r.Name, kind, err)
			}
		}
	}
	if _, err := pinnedKey("debian-cd.asc", fingerprints["ubuntu-cd.asc"]); err == nil || !strings.Contains(err.Error(), "not the one its publisher names") {
		t.Errorf("a key that is not the one pinned: %v", err)
	}
	if _, err := shippedKey("none.asc"); err == nil {
		t.Error("a key Lanvoy does not ship was read")
	}
}

func TestTheNewestPointReleaseWins(t *testing.T) {
	t.Parallel()
	debian := Releases[0].Image.File
	if !newer(debian, "debian-13.10.0-amd64-netinst.iso", "debian-13.9.1-amd64-netinst.iso") {
		t.Error("13.10.0 is not newer than 13.9.1")
	}
	ubuntu := ubuntu("26.04").File
	if !newer(ubuntu, "ubuntu-26.04.1-live-server-amd64.iso", "ubuntu-26.04-live-server-amd64.iso") {
		t.Error("26.04.1 is not newer than 26.04")
	}
	pve := proxmox("proxmox-ve", "9").File
	if got := newest(Source{File: pve}, []string{"proxmox-ve_9.2-1.iso", "proxmox-ve_9.10-1.iso", "proxmox-ve_9.3-2.iso", "proxmox-ve_8.4-1.iso"}); got != "proxmox-ve_9.10-1.iso" {
		t.Errorf("the newest Proxmox VE 9 is %q", got)
	}
}

func TestACloudImageIsCheckedAgainstTheChecksumsItsPublisherListsAndANewBuildReplacesIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.pub.debianCloud(map[string][]byte{"debian-13-genericcloud-amd64.qcow2": []byte("Debian 13 cloud, build 1")})
	ready, err := f.store.Ready(ctx, "debian-13-cloud")
	if err != nil {
		t.Fatalf("the cloud image: %v", err)
	}
	sum := sha512.Sum512([]byte("Debian 13 cloud, build 1"))
	if ready.Name != "debian-13-genericcloud-amd64.qcow2" || ready.Algorithm != "sha512" || ready.Checksum != hex.EncodeToString(sum[:]) {
		t.Errorf("the cloud image is %+v", ready)
	}
	if img := f.image(t, "debian-13-cloud"); img.Kind != Cloud || img.State != Checked || img.Release.ID != "debian-13" {
		t.Errorf("the catalog shows %+v", img)
	}
	// A new build keeps its name; its checksum tells it apart.
	f.pub.debianCloud(map[string][]byte{"debian-13-genericcloud-amd64.qcow2": []byte("Debian 13 cloud, build 2")})
	if err := f.store.Download(ctx, "debian-13-cloud"); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(ready.Path); err != nil || string(data) != "Debian 13 cloud, build 2" {
		t.Errorf("after a new build, the Lanvoy machine holds %q, %v", data, err)
	}
	// An image that does not match the checksum listed is refused.
	f.pub.debianCloud(map[string][]byte{"debian-13-genericcloud-amd64.qcow2": []byte("Debian 13 cloud, build 3")})
	f.pub.put("/cloud/debian-13-genericcloud-amd64.qcow2", []byte("Debian 13 cloud, altered"))
	if err := f.store.Download(ctx, "debian-13-cloud"); err == nil || !strings.Contains(err.Error(), "its checksum is") {
		t.Errorf("an altered cloud image: %v", err)
	}
	if got := f.flagged(t); len(got) != 1 || !strings.Contains(got[0], "Lanvoy refused Debian 13's cloud image") || !strings.Contains(got[0], "No guest is created from it") {
		t.Errorf("the flags are %q", got)
	}
}

func TestATemplateComesFromProxmoxsSignedIndex(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.pub.templates(t, map[string][]byte{
		"debian-13-standard_13.5-1_amd64.tar.zst":  []byte("Debian 13.5 template"),
		"debian-13-standard_13.6-1_amd64.tar.zst":  []byte("Debian 13.6 template"),
		"debian-12-standard_12.12-1_amd64.tar.zst": []byte("Debian 12 template"),
	})
	ready, err := f.store.Ready(ctx, "debian-13-template")
	if err != nil {
		t.Fatalf("the template: %v", err)
	}
	sum := sha512.Sum512([]byte("Debian 13.6 template"))
	if ready.Name != "debian-13-standard_13.6-1_amd64.tar.zst" || ready.Algorithm != "sha512" || ready.Checksum != hex.EncodeToString(sum[:]) {
		t.Errorf("the template is %+v, want 13.6, the newest, with the checksum the index gives", ready)
	}
	f.pub.mu.Lock()
	asked := slices.Clone(f.pub.asked)
	f.pub.mu.Unlock()
	if !slices.Contains(asked, "/images/system/debian-13-standard_13.6-1_amd64.tar.zst") {
		t.Errorf("the template was not fetched from the place the index gives: %q", asked)
	}

	// An index whose signature fails names nothing to download.
	g := newFixture(t)
	g.pub.templates(t, map[string][]byte{"debian-13-standard_13.6-1_amd64.tar.zst": []byte("Debian 13.6 template")})
	g.pub.put("/images/aplinfo-pve-9.dat", []byte("Location: system/debian-13-standard_13.7-1_amd64.tar.zst\nsha512sum: 00\n"))
	if err := g.store.Download(ctx, "debian-13-template"); err == nil || !strings.Contains(err.Error(), "the signature on aplinfo-pve-9.dat does not match") {
		t.Errorf("an index altered after it was signed: %v", err)
	}
	g.pub.mu.Lock()
	asked = slices.Clone(g.pub.asked)
	g.pub.mu.Unlock()
	if slices.ContainsFunc(asked, func(a string) bool { return strings.HasPrefix(a, "/images/system/") }) {
		t.Errorf("a template was downloaded, named by an index whose signature fails: %q", asked)
	}
}

func TestEachReleaseListsItsInstallerCloudImageAndTemplate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var ids []string
	for _, img := range f.store.Images() {
		ids = append(ids, img.ID+" "+img.Kind)
	}
	want := []string{"debian-13 installer", "debian-13-cloud cloud", "debian-13-template template", "proxmox-ve-9 installer", "ubuntu-22.04 installer"}
	if !slices.Equal(ids, want) {
		t.Errorf("the catalog lists %q, want %q", ids, want)
	}
	// Every system in the catalog has a cloud image; Proxmox VE 9 has a
	// template for each but Ubuntu 22.04.
	for _, r := range Releases {
		if r.Distribution == "" {
			continue
		}
		if r.Cloud == nil {
			t.Errorf("%s has no cloud image", r.Name)
		}
		if (r.Template == nil) != (r.ID == "ubuntu-22.04") {
			t.Errorf("%s's template: %v", r.Name, r.Template)
		}
	}
}
