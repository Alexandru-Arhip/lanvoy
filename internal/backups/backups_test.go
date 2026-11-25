package backups

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

// storage is S3-compatible storage in memory, over TLS, which can hand back
// altered bytes, as a failing disk would.
type storage struct {
	backend   *s3mem.Backend
	server    *httptest.Server
	authority string
	corrupt   atomic.Bool
}

func newStorage(t *testing.T) *storage {
	t.Helper()
	st := &storage{backend: s3mem.New()}
	if err := st.backend.CreateBucket("lanvoy"); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	fake := gofakes3.New(st.backend).Server()
	st.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, ".tar.age") && st.corrupt.Load() {
			rec := httptest.NewRecorder()
			fake.ServeHTTP(rec, r)
			body := rec.Body.Bytes()
			if len(body) > 100 {
				body[100] ^= 1
			}
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(body)
			return
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(st.server.Close)
	st.authority = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: st.server.Certificate().Raw}))
	return st
}

func (st *storage) destination() Destination {
	return Destination{
		Endpoint: st.server.URL, Bucket: "lanvoy", Prefix: "lanvoy/",
		AccessKey: "lanvoy", SecretKey: "correct horse battery", Authority: st.authority,
	}
}

func (st *storage) object(t *testing.T, name string) []byte {
	t.Helper()
	obj, err := st.backend.GetObject("lanvoy", name, nil)
	if err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	defer func() { _ = obj.Contents.Close() }()
	data, _ := io.ReadAll(obj.Contents)
	return data
}

type fixture struct {
	db       *recordtest.DB
	s        *Service
	flags    *flags.Service
	recovery *age.X25519Identity
	dump     []byte
	settings string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, _ := secrets.New(key)
	recovery, _ := age.GenerateX25519Identity()
	if _, err := db.Core.Exec(t.Context(),
		"INSERT INTO facts.recovery_key (recipient, data_key, created_at) VALUES ($1, '\\x00', now())", recovery.Recipient().String()); err != nil {
		t.Fatalf("save the recovery key: %v", err)
	}
	f := &fixture{db: db, flags: flags.New(db.Core), recovery: recovery, dump: bytes.Repeat([]byte("PGDMP record "), 200_000)}
	f.settings = filepath.Join(t.TempDir(), "lanvoy.env")
	_ = os.WriteFile(f.settings, []byte("LANVOY_LISTEN=:443\n"), 0o600)
	f.s = New(db.Core, box, f.flags, Options{
		Dump: func(_ context.Context, w io.Writer) error {
			_, err := w.Write(f.dump)
			return err
		},
		Settings: f.settings, Version: "0.1.0",
	})
	return f
}

// set sets d as the destination, as its approved change would.
func (f *fixture) set(t *testing.T, d Destination) changes.Action {
	t.Helper()
	id, err := f.s.Add(t.Context(), d)
	if err != nil {
		t.Fatalf("add the destination: %v", err)
	}
	params, err := f.s.SetDestinationParametersFor(t.Context(), id)
	if err != nil {
		t.Fatalf("parameters: %v", err)
	}
	return run(t, f.s, params)
}

func run(t *testing.T, s *Service, params any) changes.Action {
	t.Helper()
	raw, _ := json.Marshal(params)
	action, err := s.Kinds()[SetDestinationKind](raw)
	if err != nil {
		t.Fatalf("build the action: %v", err)
	}
	steps, err := action.Steps(t.Context())
	if err != nil {
		t.Fatalf("steps: %v", err)
	}
	for _, step := range steps {
		if err := step.Do(t.Context()); err != nil {
			t.Fatalf("do %q: %v", step.Name(), err)
		}
		if err := step.Check(t.Context()); err != nil {
			t.Fatalf("check: %v", err)
		}
	}
	return action
}

func (f *fixture) flag(t *testing.T) string {
	t.Helper()
	list, err := f.flags.List(t.Context())
	if err != nil {
		t.Fatalf("list the flags: %v", err)
	}
	for _, fl := range list {
		if fl.Subject == FlagSubject {
			return string(fl.Level) + ": " + fl.Message
		}
	}
	return ""
}

func TestADestinationIsCheckedBeforeItIsSet(t *testing.T) {
	t.Parallel()
	st := newStorage(t)
	good := st.destination()
	for name, change := range map[string]func(*Destination){
		"over plain HTTP":         func(d *Destination) { d.Endpoint = strings.Replace(d.Endpoint, "https", "http", 1) },
		"with a path":             func(d *Destination) { d.Endpoint += "/backups" },
		"a bucket in capitals":    func(d *Destination) { d.Bucket = "Lanvoy" },
		"a prefix with a slash":   func(d *Destination) { d.Prefix = "/lanvoy" },
		"without a secret":        func(d *Destination) { d.SecretKey = "" },
		"an authority not in PEM": func(d *Destination) { d.Authority = "not a certificate" },
	} {
		t.Run(name, func(t *testing.T) {
			d := good
			change(&d)
			if err := d.Validate(); err == nil {
				t.Errorf("%+v was accepted", d)
			}
		})
	}

	if err := Check(t.Context(), good, time.Now()); err != nil {
		t.Errorf("a destination that works: %v", err)
	}
	untrusted := good
	untrusted.Authority = ""
	if err := Check(t.Context(), untrusted, time.Now()); err == nil {
		t.Error("storage whose certificate no trusted authority signed was accepted")
	}
	missing := good
	missing.Bucket = "absent"
	if err := Check(t.Context(), missing, time.Now()); err == nil || !strings.Contains(err.Error(), "writing to the bucket absent") {
		t.Errorf("a bucket that does not exist: %v, want the write refused", err)
	}
}

func TestABackupIsEncryptedToTheRecoveryKeyAndChecked(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	st := newStorage(t)
	if err := f.s.CheckFlag(t.Context()); err != nil {
		t.Fatalf("check the flag: %v", err)
	}
	if got := f.flag(t); !strings.Contains(got, "act now: Lanvoy is not backed up") {
		t.Errorf("the flag before a destination is %q, want Lanvoy not backed up", got)
	}
	f.set(t, st.destination())
	if got := f.flag(t); got != "act now: No backup has succeeded yet." {
		t.Errorf("the flag once a destination is set is %q", got)
	}

	e, err := f.s.BackUp(t.Context(), 0)
	if err != nil {
		t.Fatalf("back up: %v", err)
	}
	if !e.Succeeded || !strings.HasPrefix(e.Object, "lanvoy/lanvoy-") || !strings.HasSuffix(e.Object, ".tar.age") {
		t.Errorf("the backup is %+v", e)
	}
	stored := st.object(t, e.Object)
	sum := sha256.Sum256(stored)
	if hex.EncodeToString(sum[:]) != e.SHA256 || int64(len(stored)) != e.Size {
		t.Errorf("the object holds %d bytes with SHA-256 %x; the history says %d and %s", len(stored), sum, e.Size, e.SHA256)
	}
	if bytes.Contains(stored, []byte("PGDMP")) || bytes.Contains(stored, []byte("LANVOY_LISTEN")) {
		t.Error("the object holds the record or the settings in the clear")
	}

	// Only the recovery key opens it: a tar archive of the meta, the
	// settings and the dump.
	r, err := age.Decrypt(bytes.NewReader(stored), f.recovery)
	if err != nil {
		t.Fatalf("decrypt with the recovery key: %v", err)
	}
	files := map[string][]byte{}
	var names []string
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read the archive: %v", err)
		}
		data, _ := io.ReadAll(tr)
		files[h.Name] = data
		names = append(names, h.Name)
	}
	if strings.Join(names, " ") != "backup.json lanvoy.env record.dump" {
		t.Errorf("the archive holds %v", names)
	}
	var meta Meta
	_ = json.Unmarshal(files["backup.json"], &meta)
	if meta.Format != 1 || meta.Lanvoy != "0.1.0" || !bytes.Equal(files["record.dump"], f.dump) || string(files["lanvoy.env"]) != "LANVOY_LISTEN=:443\n" {
		t.Errorf("the archive holds meta %+v, %d bytes of dump, settings %q", meta, len(files["record.dump"]), files["lanvoy.env"])
	}
	if got := f.flag(t); got != "" {
		t.Errorf("the flag after a backup that succeeded is %q, want none", got)
	}
	if entries, _ := f.s.Recent(t.Context(), 5); len(entries) != 1 || entries[0].Object != e.Object {
		t.Errorf("the history lists %+v", entries)
	}
}

func TestAFailedBackupIsFlagged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	st := newStorage(t)
	f.set(t, st.destination())

	// Storage that hands back altered bytes fails the check.
	st.corrupt.Store(true)
	e, err := f.s.BackUp(t.Context(), 0)
	if err == nil || e.Succeeded || !strings.Contains(e.Reason, "read back holds") {
		t.Errorf("a backup read back altered: %+v, %v; want it failed by its check", e, err)
	}
	if got := f.flag(t); !strings.Contains(got, "act now: The last backup") || !strings.Contains(got, "failed") {
		t.Errorf("the flag is %q, want the failure", got)
	}
	st.corrupt.Store(false)

	// A dump that fails leaves a failed backup too.
	f.s.opts.Dump = func(context.Context, io.Writer) error { return errors.New("pg_dump: connection refused") }
	if e, _ := f.s.BackUp(t.Context(), 0); e.Succeeded || !strings.Contains(e.Reason, "connection refused") {
		t.Errorf("a backup whose dump failed: %+v", e)
	}

	// The next that succeeds clears the flag; a day without one raises it.
	f.s.opts.Dump = func(_ context.Context, w io.Writer) error { _, err := w.Write(f.dump); return err }
	if _, err := f.s.BackUp(t.Context(), 0); err != nil {
		t.Fatalf("back up: %v", err)
	}
	if got := f.flag(t); got != "" {
		t.Errorf("the flag after a backup that succeeded is %q", got)
	}
	f.s.now = func() time.Time { return time.Now().Add(Stale + time.Hour) }
	_ = f.s.CheckFlag(t.Context())
	if got := f.flag(t); !strings.Contains(got, "act now: No backup has succeeded since") {
		t.Errorf("the flag a day later is %q", got)
	}
}

func TestSettingTheDestinationIsAnAccessChangeThatCanBeUndone(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first, second := newStorage(t), newStorage(t)
	f.set(t, first.destination())
	action := f.set(t, second.destination())
	if !action.Access() {
		t.Error("setting the destination is not an access change")
	}
	steps, _ := action.Steps(t.Context())
	if !strings.Contains(steps[0].Name(), "in place of") || !steps[0].Effects().Undoable {
		t.Errorf("the step reads %q, undoable %t", steps[0].Name(), steps[0].Effects().Undoable)
	}
	current, _ := f.s.Current(t.Context())
	if current.Endpoint != second.server.URL {
		t.Errorf("backups go to %s, want the second storage", current.Endpoint)
	}
	_, undo := action.(changes.Undoer).Undo()
	run(t, f.s, undo)
	if current, _ := f.s.Current(t.Context()); current.Endpoint != first.server.URL {
		t.Errorf("after the undo backups go to %s, want the first storage", current.Endpoint)
	}
}

func TestADestinationNeverSetIsForgotten(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	st := newStorage(t)
	f.set(t, st.destination())
	if _, err := f.s.Add(t.Context(), st.destination()); err != nil {
		t.Fatalf("add: %v", err)
	}
	count := func() (n int) {
		_ = f.db.Superuser.QueryRow(t.Context(), "SELECT count(*) FROM facts.backup_destinations").Scan(&n)
		return n
	}
	_ = f.s.Sweep(t.Context())
	if n := count(); n != 2 {
		t.Errorf("a fresh sweep left %d destinations, want both", n)
	}
	f.s.now = func() time.Time { return time.Now().Add(UnusedLifetime + time.Minute) }
	_ = f.s.Sweep(t.Context())
	if n := count(); n != 1 {
		t.Errorf("a sweep a day later left %d destinations, want the one set", n)
	}
	var stored []byte
	_ = f.db.Superuser.QueryRow(t.Context(), "SELECT secret_key FROM facts.backup_destinations").Scan(&stored)
	if bytes.Contains(stored, []byte("correct horse battery")) {
		t.Error("the record holds the destination's secret in the clear")
	}
}

func TestTheDailyBackupRunsAtTwo(t *testing.T) {
	t.Parallel()
	for now, want := range map[string]string{
		"2026-11-26T01:00:00Z": "2026-11-26T02:00:00Z",
		"2026-11-26T02:00:00Z": "2026-11-27T02:00:00Z",
		"2026-11-26T23:30:00Z": "2026-11-27T02:00:00Z",
	} {
		at, _ := time.Parse(time.RFC3339, now)
		if got := nextDaily(at).Format(time.RFC3339); got != want {
			t.Errorf("after %s the next backup is at %s, want %s", now, got, want)
		}
	}
}
