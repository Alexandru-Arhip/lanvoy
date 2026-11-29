package catalog

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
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
	defer p.mu.Unlock()
	p.requests++
	p.asked = append(p.asked, r.URL.Path)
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
		if img.Release.ID == id {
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
		if _, err := shippedKey(r.Image.Key); err != nil {
			t.Errorf("%s's key: %v", r.Name, err)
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
	if got := newest(Release{Image: Source{File: pve}}, []string{"proxmox-ve_9.2-1.iso", "proxmox-ve_9.10-1.iso", "proxmox-ve_9.3-2.iso", "proxmox-ve_8.4-1.iso"}); got != "proxmox-ve_9.10-1.iso" {
		t.Errorf("the newest Proxmox VE 9 is %q", got)
	}
}
