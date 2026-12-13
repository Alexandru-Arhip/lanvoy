package export

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/backups"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/mail"
	"github.com/Alexandru-Arhip/lanvoy/internal/model"
	"github.com/Alexandru-Arhip/lanvoy/internal/notes"
	"github.com/Alexandru-Arhip/lanvoy/internal/plan"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// keeper keeps the secrets a test gives it.
type keeper []secrets.Kept

func (k keeper) KeptSecrets(context.Context) ([]secrets.Kept, error) { return k, nil }

type world struct {
	s     *Service
	db    *recordtest.DB
	notes *notes.Service
	flags *flags.Service
	mail  *mail.Service
	kept  *keeper
	lab1  int64
	clock time.Time
}

func newWorld(t *testing.T) *world {
	t.Helper()
	db := recordtest.New(t)
	ctx := t.Context()
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, err := secrets.New(key)
	if err != nil {
		t.Fatal(err)
	}
	fl := flags.New(db.Core)
	n := notes.New(db.Core)
	m := model.New(db.Core, machines.New(db.Core, box, sshconn.Client{}), plan.New(db.Core), inventory.New(db.Core), fl, n)
	w := &world{db: db, notes: n, flags: fl, mail: mail.New(db.Core, box, fl, mail.DefaultOptions), kept: &keeper{},
		clock: time.Date(2026, 12, 13, 1, 0, 0, 0, time.Local)}
	w.s = New(db.Core, box, m, fl, w.mail, w.kept)
	w.s.SetClock(func() time.Time { return w.clock })
	if err := db.Superuser.QueryRow(ctx, `INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name,
		distribution, version, kernel, started_at, time_zone, virtualization, network)
		VALUES (gen_random_uuid(), '192.168.150.11', 'adopted', now(), now(), 'lab-1', 'debian', '13', '6.12', now(), 'Etc/UTC', 'kvm',
		'{"tool": "netplan", "interfaces": [{"name": "eth0", "kind": "ethernet", "addresses": ["192.168.150.11/24"]}], "routes": [], "neighbors": []}')
		RETURNING id`).Scan(&w.lab1); err != nil {
		t.Fatal(err)
	}
	return w
}

// unzipped reads an archive's files, by name.
func unzipped(t *testing.T, data []byte) map[string]string {
	t.Helper()
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range r.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		out[f.Name] = string(b)
	}
	return out
}

func TestAnExportHoldsEveryPageAsHTMLAndAsMarkdown(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	if _, err := w.notes.Save(ctx, notes.Save{Thing: "machine:" + itoa(w.lab1), Name: "lab-1", Text: "Runs **the shop**."}); err != nil {
		t.Fatal(err)
	}
	bundle, markdown, err := w.s.Archives(ctx, w.clock)
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Name != "lanvoy-documentation-2026-12-13.zip" || markdown.Name != "lanvoy-documentation-2026-12-13-markdown.zip" {
		t.Errorf("the archives: %s, %s", bundle.Name, markdown.Name)
	}
	page := "machine-" + itoa(w.lab1)
	html := unzipped(t, bundle.Data)
	dir := "lanvoy-documentation-2026-12-13/"
	for _, name := range []string{"index.html", "print.html", "overview.html", "plan.html", "clusters.html", "locations.html", "flags.html", page + ".html"} {
		if _, ok := html[dir+name]; !ok {
			t.Errorf("the bundle lacks %s: %v", name, keys(html))
		}
	}
	if html[dir+"index.html"] != html[dir+"overview.html"] || !strings.Contains(html[dir+"index.html"], `href="`+page+`.html"`) {
		t.Errorf("the bundle's index does not link to the pages beside it")
	}
	if !strings.Contains(html[dir+page+".html"], "<strong>the shop</strong>") || strings.Contains(html[dir+page+".html"], "/documentation/") {
		t.Errorf("lab-1's page:\n%s", html[dir+page+".html"])
	}
	print := html[dir+"print.html"]
	if strings.Count(print, `<article id="`) != len(html)-2 || !strings.Contains(print, `href="#`+page+`"`) ||
		strings.Count(print, `<p class="stamp">Generated on 13 December 2026 at 01:00`) != 2 {
		t.Errorf("the printable document holds %d pages", strings.Count(print, `<article id="`))
	}
	md := unzipped(t, markdown.Data)
	mdir := "lanvoy-documentation-2026-12-13-markdown/"
	for _, name := range []string{"README.md", "overview.md", "plan.md", "plan-network.svg", page + ".md"} {
		if _, ok := md[mdir+name]; !ok {
			t.Errorf("the Markdown lacks %s: %v", name, keys(md))
		}
	}
	for _, want := range []string{"# lab-1\n", "> Generated on 13 December 2026 at 01:00", "Runs **the shop**.", "- **Address:** 192.168.150.11"} {
		if !strings.Contains(md[mdir+page+".md"], want) {
			t.Errorf("lab-1's Markdown lacks %q:\n%s", want, md[mdir+page+".md"])
		}
	}
	if !strings.Contains(md[mdir+"plan.md"], "![The network](plan-network.svg)") || !strings.Contains(md[mdir+"README.md"], "["+"lab-1]("+page+".md)") {
		t.Errorf("the Markdown's links:\n%s", md[mdir+"README.md"])
	}

	one, err := w.s.PageMarkdown(ctx, PlanPageForTest, w.clock)
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(unzipped(t, one)); !slices.Equal(got, []string{"plan/plan-network.svg", "plan/plan.md"}) {
		t.Errorf("the plan's own Markdown: %q", got)
	}
}

// PlanPageForTest names the address plan's page.
const PlanPageForTest = model.PlanPage

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func itoa(n int64) string { return strings.TrimPrefix(model.Thing{Kind: "x", ID: n}.String(), "x:") }

// No export leaves holding a secret Lanvoy keeps, however it got into a
// page: the export is refused, naming the file and the kind of secret.
func TestAnExportHoldingASecretLanvoyKeepsIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	thing := "machine:" + itoa(w.lab1)
	if _, err := w.mail.Add(ctx, mail.Settings{Server: mail.Server{Host: "mail.lab", Port: 587, Security: mail.StartTLS,
		Username: "lanvoy", Password: "correct horse battery staple"}, Sender: "lanvoy@lab", Recipients: []string{"ops@lab"},
		Link: "https://lanvoy.lab"}); err != nil {
		t.Fatal(err)
	}
	*w.kept = keeper{{Kind: "test key", Value: []byte("-----BEGIN TEST KEY-----\nabc&def<ghi")}}
	for text, kind := range map[string]string{ //nolint:gosec // Fake secrets, which the check must catch.
		"The mail password is correct horse battery staple.": "mail server's password",
		"Pasted: -----BEGIN TEST KEY-----\nabc&def<ghi":      "test key",
	} {
		current, _ := w.notes.Note(ctx, thing)
		if _, err := w.notes.Save(ctx, notes.Save{Thing: thing, Name: "lab-1", Text: text, From: current.Version, Confirmed: true}); err != nil {
			t.Fatal(err)
		}
		_, _, err := w.s.Archives(ctx, w.clock)
		var refused SecretError
		if !errors.As(err, &refused) || refused.Kind != kind || !strings.HasPrefix(refused.File, "machine-"+itoa(w.lab1)) ||
			strings.Contains(err.Error(), "horse") {
			t.Errorf("an export holding a %s: %v", kind, err)
		}
		if _, err := w.s.PageHTML(ctx, "machine-"+itoa(w.lab1), w.clock); !errors.As(err, &refused) {
			t.Errorf("lab-1's page alone, holding a %s: %v", kind, err)
		}
	}
	// A value too short to tell from a word refuses nothing.
	*w.kept = keeper{{Kind: "short", Value: []byte("lab-1")}}
	current, _ := w.notes.Note(ctx, thing)
	if _, err := w.notes.Save(ctx, notes.Save{Thing: thing, Name: "lab-1", Text: "Nothing secret.", From: current.Version}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.s.Archives(ctx, w.clock); err != nil {
		t.Errorf("an export without a secret: %v", err)
	}
}

// fileServer is an SFTP server in memory, which can refuse writes.
type fileServer struct {
	address string
	hostKey ssh.PublicKey
	refuse  atomic.Bool
	files   sftp.Handlers
}

type refusing struct {
	sftp.FileWriter
	refuse *atomic.Bool
}

func (r refusing) Filewrite(req *sftp.Request) (io.WriterAt, error) {
	if r.refuse.Load() {
		return nil, errors.New("permission denied")
	}
	return r.FileWriter.Filewrite(req)
}

func newFileServer(t *testing.T, authorized string) *fileServer {
	t.Helper()
	_, private, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	allowed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(authorized))
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(key.Marshal(), allowed.Marshal()) {
			return nil, errors.New("not this key")
		}
		return &ssh.Permissions{}, nil
	}}
	config.AddHostKey(signer)
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	fs := &fileServer{address: l.Addr().String(), hostKey: signer.PublicKey(), files: sftp.InMemHandler()}
	fs.files.FilePut = refusing{FileWriter: fs.files.FilePut, refuse: &fs.refuse}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go fs.serve(conn, config)
		}
	}()
	return fs
}

func (fs *fileServer) serve(conn net.Conn, config *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for ch := range chans {
		channel, requests, err := ch.Accept()
		if err != nil {
			return
		}
		go func() {
			for req := range requests {
				ok := req.Type == "subsystem" && string(req.Payload[4:]) == "sftp"
				_ = req.Reply(ok, nil)
				if ok {
					server := sftp.NewRequestServer(channel, fs.files)
					_ = server.Serve()
					_ = server.Close()
				}
			}
		}()
	}
}

func (fs *fileServer) names(t *testing.T, w *world) []string {
	t.Helper()
	set, err := w.s.settings(t.Context(), mustCurrent(t, w).ID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := w.s.open(t.Context(), set)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.close() }()
	names, err := p.list(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	return names
}

func mustCurrent(t *testing.T, w *world) Info {
	t.Helper()
	i, err := w.s.Current(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return i
}

// setCurrent keeps settings and makes them the current ones, as a change
// does.
func setCurrent(t *testing.T, w *world, set Settings) {
	t.Helper()
	id, err := w.s.Add(t.Context(), set)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Superuser.Exec(t.Context(), `INSERT INTO facts.current_export_settings (settings_id) VALUES ($1)
		ON CONFLICT (only_one) DO UPDATE SET settings_id = EXCLUDED.settings_id`, id); err != nil {
		t.Fatal(err)
	}
}

func flagged(t *testing.T, w *world) string {
	t.Helper()
	list, err := w.flags.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range list {
		if f.Subject == FlagSubject {
			return string(f.Level) + ": " + f.Message
		}
	}
	return ""
}

// The daily export goes over SFTP to a pinned host, at its time, keeping 14
// days and nothing else of Lanvoy's; a failure is flagged and tried again an
// hour later, and the flag clears once an export is written.
func TestTheDailyExportGoesOverSFTPAndIsFlaggedWhenItFails(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	public, err := w.s.Key(ctx)
	if err != nil || !strings.HasPrefix(public, "ssh-ed25519 ") {
		t.Fatalf("Lanvoy's key: %q %v", public, err)
	}
	fs := newFileServer(t, public)
	host, port, _ := net.SplitHostPort(fs.address)
	portNumber := 0
	for _, c := range port {
		portNumber = portNumber*10 + int(c-'0')
	}
	line, fingerprint, err := HostKey(ctx, host, portNumber)
	if err != nil || fingerprint != ssh.FingerprintSHA256(fs.hostKey) {
		t.Fatalf("the host key: %s %s %v", line, fingerprint, err)
	}
	set := Settings{Enabled: true, At: "02:30", Kind: SFTP, Host: host, Port: portNumber, Username: "lanvoy", HostKey: line}
	if err := w.s.Check(ctx, set); err != nil {
		t.Fatalf("checking the file server: %v", err)
	}
	// Another host key is refused.
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	otherSigner, _ := ssh.NewSignerFromKey(other)
	wrong := set
	wrong.HostKey = string(ssh.MarshalAuthorizedKey(otherSigner.PublicKey()))
	if err := w.s.Check(ctx, wrong); err == nil {
		t.Error("a file server with another host key is accepted")
	}
	setCurrent(t, w, set)

	// Before 02:30, nothing goes.
	if err := w.s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := w.s.State(ctx); !st.AttemptedAt.IsZero() {
		t.Errorf("an export before its time: %+v", st)
	}
	// An old export of Lanvoy's, and someone else's file, wait there.
	p, err := w.s.open(ctx, set)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"lanvoy-documentation-2026-11-01.zip", "lanvoy-documentation-2026-11-29-markdown.zip",
		"lanvoy-documentation-2026-12-01.zip", "someone-elses.zip"} {
		if err := p.put(ctx, name, []byte("old")); err != nil {
			t.Fatal(err)
		}
	}
	_ = p.close()

	// At 02:30, it goes, and keeps 14 days.
	w.clock = time.Date(2026, 12, 13, 2, 31, 0, 0, time.Local)
	if err := w.s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"lanvoy-documentation-2026-12-01.zip", "lanvoy-documentation-2026-12-13-markdown.zip", "lanvoy-documentation-2026-12-13.zip",
		"someone-elses.zip"}
	// 30 November is the oldest day of the 14 kept.
	if got := fs.names(t, w); !slices.Equal(got, want) {
		t.Errorf("the folder holds %q, want %q", got, want)
	}
	if st, _ := w.s.State(ctx); st.Written != "lanvoy-documentation-2026-12-13.zip" || st.Error != "" {
		t.Errorf("the state: %+v", st)
	}
	// Written today, it does not go again.
	w.clock = w.clock.Add(3 * time.Hour)
	before, _ := w.s.State(ctx)
	if err := w.s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if after, _ := w.s.State(ctx); !after.AttemptedAt.Equal(before.AttemptedAt) {
		t.Errorf("a second export the same day: %+v", after)
	}

	// The next day, the folder refuses it: flagged, and tried again an hour
	// later, not before.
	fs.refuse.Store(true)
	w.clock = time.Date(2026, 12, 14, 2, 30, 0, 0, time.Local)
	if err := w.s.Tick(ctx); err == nil {
		t.Error("a refused export is not reported")
	}
	if got := flagged(t, w); !strings.HasPrefix(got, "attention: The documentation export to sftp://lanvoy@"+host) ||
		!strings.Contains(got, "permission denied") || !strings.Contains(got, "The last one written is from 13 December 2026.") {
		t.Errorf("the flag: %q", got)
	}
	attempted, _ := w.s.State(ctx)
	w.clock = w.clock.Add(30 * time.Minute)
	_ = w.s.Tick(ctx)
	if st, _ := w.s.State(ctx); !st.AttemptedAt.Equal(attempted.AttemptedAt) {
		t.Errorf("tried again within the hour: %+v", st)
	}
	fs.refuse.Store(false)
	w.clock = w.clock.Add(31 * time.Minute)
	if err := w.s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := flagged(t, w); got != "" {
		t.Errorf("the flag stays once an export is written: %q", got)
	}
	// Replacing a name writes a fresh export and removes every earlier one
	// of Lanvoy's, leaving the rest.
	if place, enabled, err := w.s.Enabled(ctx); err != nil || !enabled || !strings.HasPrefix(place, "sftp://lanvoy@"+host) {
		t.Errorf("the export is set to %q, %v, %v", place, enabled, err)
	}
	if err := w.s.ExportFresh(ctx); err != nil {
		t.Fatal(err)
	}
	want = []string{"lanvoy-documentation-2026-12-14-markdown.zip", "lanvoy-documentation-2026-12-14.zip", "someone-elses.zip"}
	if got := fs.names(t, w); !slices.Equal(got, want) {
		t.Errorf("after a fresh export the folder holds %q, want %q", got, want)
	}
	// Turned off, nothing goes, and no flag stays.
	off := set
	off.Enabled = false
	setCurrent(t, w, off)
	fs.refuse.Store(true)
	w.clock = time.Date(2026, 12, 15, 3, 0, 0, 0, time.Local)
	if err := w.s.Tick(ctx); err != nil || flagged(t, w) != "" {
		t.Errorf("an export turned off: %v, %q", err, flagged(t, w))
	}
	if _, enabled, err := w.s.Enabled(ctx); enabled || err != nil {
		t.Errorf("an export turned off counts as set: %v", err)
	}
}

// The daily export goes to S3-compatible storage too.
func TestTheDailyExportGoesToS3(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	backend := s3mem.New()
	if err := backend.CreateBucket("docs"); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(gofakes3.New(backend).Server())
	t.Cleanup(server.Close)
	authority := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	set := Settings{Enabled: true, At: "02:30", Kind: S3, S3: backups.Destination{Endpoint: server.URL, Bucket: "docs", Prefix: "lanvoy/",
		AccessKey: "access", SecretKey: "a secret key of the storage", Authority: authority}}
	if err := w.s.Check(ctx, set); err != nil {
		t.Fatal(err)
	}
	setCurrent(t, w, set)
	if err := w.s.ExportNow(ctx); err != nil {
		t.Fatal(err)
	}
	objects, err := backend.ListBucket("docs", &gofakes3.Prefix{}, gofakes3.ListBucketPage{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, o := range objects.Contents {
		names = append(names, o.Key)
	}
	if !slices.Equal(names, []string{"lanvoy/lanvoy-documentation-2026-12-13-markdown.zip", "lanvoy/lanvoy-documentation-2026-12-13.zip"}) {
		t.Errorf("the bucket holds %q", names)
	}
	// The storage's secret key is one of the secrets every export is
	// checked against.
	kept, err := w.s.KeptSecrets(ctx)
	if err != nil || !slices.ContainsFunc(kept, func(k secrets.Kept) bool { return string(k.Value) == "a secret key of the storage" }) {
		t.Errorf("the export's own secrets: %v", err)
	}
	_ = http.StatusOK
}
