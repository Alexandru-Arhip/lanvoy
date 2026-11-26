package main

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"

	"github.com/Alexandru-Arhip/lanvoy/internal/backups"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/recovery"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

// backedUp sets a machine up, backs it up to storage in memory over TLS, and
// returns the storage, its certificate and the machine's recovery key.
func backedUp(t *testing.T) (*httptest.Server, string, string) {
	t.Helper()
	db, key := recordtest.New(t), newDataKey()
	secret := setUpMachine(t, db, key)
	backend := s3mem.New()
	_ = backend.CreateBucket("lanvoy")
	storage := httptest.NewTLSServer(gofakes3.New(backend).Server())
	t.Cleanup(storage.Close)
	authority := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: storage.Certificate().Raw}))

	box, _ := secrets.New(key)
	b := backups.New(db.Core, box, flags.New(db.Core), backups.Options{Dump: func(_ context.Context, w io.Writer) error {
		_, err := io.WriteString(w, "PGDMP the record")
		return err
	}})
	id, err := b.Add(t.Context(), backups.Destination{Endpoint: storage.URL, Bucket: "lanvoy", Prefix: "lanvoy/",
		AccessKey: "lanvoy", SecretKey: "correct horse battery", Authority: authority})
	if err != nil {
		t.Fatalf("add the destination: %v", err)
	}
	params, _ := b.SetDestinationParametersFor(t.Context(), id)
	raw, _ := json.Marshal(params)
	action, _ := b.Kinds()[backups.SetDestinationKind](raw)
	steps, _ := action.Steps(t.Context())
	if err := steps[0].Do(t.Context()); err != nil {
		t.Fatalf("set the destination: %v", err)
	}
	if _, err := b.BackUp(t.Context(), 0); err != nil {
		t.Fatalf("back up: %v", err)
	}
	return storage, authority, secret
}

// fakeHelper stands in for the root helper: it checks what the console
// hands it, and replies as the helper does.
func fakeHelper(t *testing.T, socket string, requests chan<- setupRequest) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		line, _ := bufio.NewReader(conn).ReadString('\n')
		var req setupRequest
		_ = json.Unmarshal([]byte(line), &req)
		requests <- req
		for _, r := range []setupReply{{Step: "Restoring the record"}, {Done: true}} {
			out, _ := json.Marshal(r)
			_, _ = conn.Write(append(out, '\n'))
		}
	}()
}

func TestTheConsoleRestoresAFreshMachineFromABackup(t *testing.T) {
	t.Parallel()
	storage, _, secret := backedUp(t)
	db, key, dir := recordtest.New(t), newDataKey(), t.TempDir()
	requests := make(chan setupRequest, 1)
	fakeHelper(t, filepath.Join(dir, "setup.sock"), requests)
	s := newScreen(t, db, key, dir)

	// A wrong recovery key is refused before the helper is asked.
	other, _ := recovery.NewKey(key)
	s.waitFor("Choose 1, 2 or 3: ")
	s.typeIn("2", storage.URL, "lanvoy", "lanvoy/", "lanvoy", "correct horse battery")
	shown := s.waitFor("Type yes to trust this certificate for the restore: ")
	if !strings.Contains(shown, "No authority this machine knows signed the storage's certificate") {
		t.Errorf("the console did not explain the certificate:\n%s", shown)
	}
	s.typeIn("yes")
	s.waitFor("1. lanvoy/lanvoy-")
	s.typeIn("1", other.Secret())
	s.waitFor("That stopped: the recovery key does not open this backup")

	// The right one goes to the helper, with the backup downloaded.
	s.waitFor("Choose 1, 2 or 3: ")
	s.typeIn("2", storage.URL, "lanvoy", "lanvoy/", "lanvoy", "correct horse battery", "yes", "1", strings.ToLower(secret))
	s.waitFor("Restoring the record.")
	s.waitFor("This Lanvoy machine is restored")
	s.close()

	select {
	case req := <-requests:
		if req.Action != restoreAction || req.RecoveryKey != secret || req.Backup != filepath.Join(dir, "restore", "backup.tar.age") {
			t.Errorf("the helper was asked to restore %s with another key", req.Backup)
		}
		f, err := os.Open(req.Backup)
		if err != nil {
			t.Fatalf("open the download: %v", err)
		}
		defer func() { _ = f.Close() }()
		identity, _ := age.ParseX25519Identity(secret)
		if _, err := backups.Open(f, identity); err != nil {
			t.Errorf("the download does not open with the recovery key: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the helper was never asked")
	}
}

// askSetupHelper hands paths' helper one request, as the console does.
func askSetupHelper(t *testing.T, paths setupPaths, req setupRequest) error {
	t.Helper()
	line, _ := json.Marshal(req)
	_, err := paths.handle(t.Context(), bufio.NewReader(strings.NewReader(string(line)+"\n")), func(string) {})
	return err
}

func TestTheRestoreHelperChecksBeforeItTouchesAnything(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	paths := setupPaths{setUp: filepath.Join(dir, "set-up"), backups: filepath.Join(dir, "restore")}
	ask := func(req setupRequest) error {
		req.Action = restoreAction
		return askSetupHelper(t, paths, req)
	}
	key, _ := recovery.NewKey(newDataKey())

	if err := ask(setupRequest{Backup: "/etc/shadow", RecoveryKey: key.Secret()}); err == nil || !strings.Contains(err.Error(), "the backup to restore is in") {
		t.Errorf("a backup outside the download folder: %v, want a refusal", err)
	}
	if err := ask(setupRequest{Backup: filepath.Join(paths.backups, "backup.tar.age"), RecoveryKey: "AGE-SECRET-KEY-1WRONG"}); err == nil ||
		!strings.Contains(err.Error(), "not a recovery key") {
		t.Errorf("a mistyped recovery key: %v, want a refusal", err)
	}
	if err := askSetupHelper(t, paths, setupRequest{Action: "format"}); err == nil || !strings.Contains(err.Error(), "no such action") {
		t.Errorf("an unknown action: %v, want a refusal", err)
	}
	_ = os.WriteFile(paths.setUp, nil, 0o600)
	if err := ask(setupRequest{Backup: filepath.Join(paths.backups, "backup.tar.age"), RecoveryKey: key.Secret()}); err == nil ||
		!strings.Contains(err.Error(), "set up already") {
		t.Errorf("a machine already set up: %v, want a refusal", err)
	}
}
