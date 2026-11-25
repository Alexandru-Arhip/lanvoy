package certificate

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/tlscert"
)

func newService(t *testing.T) (*Service, *recordtest.DB) {
	t.Helper()
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, err := secrets.New(key)
	if err != nil {
		t.Fatalf("new box: %v", err)
	}
	return New(db.Core, box), db
}

func generate(t *testing.T, hosts ...string) *Pair {
	t.Helper()
	p, err := Generate(hosts, time.Now())
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	return p
}

// setUp serves p as the console's setup does.
func setUp(t *testing.T, s *Service, p *Pair) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), s.db, func(tx pgx.Tx) error {
		return p.SaveServed(t.Context(), tx, s.box, time.Now())
	}); err != nil {
		t.Fatalf("save the served certificate: %v", err)
	}
}

func serving(t *testing.T, s *Service) string {
	t.Helper()
	cert, err := s.GetCertificate(nil)
	if err != nil {
		t.Fatalf("get the certificate: %v", err)
	}
	return Fingerprint(cert.Certificate[0])
}

func TestACertificateIsCheckedBeforeItIsKept(t *testing.T) {
	t.Parallel()
	now := time.Now()
	certPEM, keyPEM, _ := tlscert.Generate([]string{"lanvoy.example.com"}, now)
	_, otherKey, _ := tlscert.Generate([]string{"lanvoy.example.com"}, now)

	if _, err := Parse(certPEM, otherKey, now); err == nil || !strings.Contains(err.Error(), "do not belong together") {
		t.Errorf("another certificate's key: %v, want a refusal", err)
	}
	if _, err := Parse(certPEM, keyPEM, now.Add(2*tlscert.Lifetime)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("an expired certificate: %v, want a refusal", err)
	}
	if _, err := Parse(certPEM, keyPEM, now.Add(-24*time.Hour)); err == nil || !strings.Contains(err.Error(), "valid only from") {
		t.Errorf("a certificate not yet valid: %v, want a refusal", err)
	}
	p, err := Parse(certPEM, keyPEM, now)
	if err != nil {
		t.Fatalf("a good certificate: %v", err)
	}
	if err := p.CheckHost("lanvoy.example.com"); err != nil {
		t.Errorf("the name it holds: %v", err)
	}
	if err := p.CheckHost("192.168.150.12"); err == nil || !strings.Contains(err.Error(), "does not name 192.168.150.12") {
		t.Errorf("an address it does not hold: %v, want a refusal", err)
	}
}

func TestTheServedCertificateComesFromTheRecord(t *testing.T) {
	t.Parallel()
	s, db := newService(t)
	if err := s.Load(t.Context()); !errors.Is(err, ErrNoCertificate) {
		t.Errorf("an empty record: %v, want ErrNoCertificate", err)
	}

	// A development build's own certificate, until the record holds one.
	files := generate(t, "localhost")
	s.UseUntilSet(files.cert)
	if err := s.Load(t.Context()); err != nil || serving(t, s) != files.Fingerprint() {
		t.Fatalf("the fallback: %v", err)
	}

	setup := generate(t, "lab-2", "192.168.150.12")
	setUp(t, s, setup)
	if err := s.Load(t.Context()); err != nil || serving(t, s) != setup.Fingerprint() {
		t.Errorf("after setup: %v; want setup's certificate served", err)
	}
	var stored []byte
	_ = db.Superuser.QueryRow(t.Context(), "SELECT private_key FROM facts.certificates").Scan(&stored)
	if bytes.Contains(stored, []byte("PRIVATE KEY")) || bytes.Contains(stored, setup.keyPEM[40:80]) {
		t.Error("the record holds the private key in the clear")
	}
}

func TestAReplacementIsAnAccessChangeThatCanBeUndone(t *testing.T) {
	t.Parallel()
	s, _ := newService(t)
	ctx := t.Context()
	setup := generate(t, "lab-2")
	setUp(t, s, setup)
	if err := s.Load(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}

	company := generate(t, "lanvoy.example.com")
	id, err := s.Add(ctx, company)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	params, err := s.ReplaceParametersFor(ctx, id)
	if err != nil {
		t.Fatalf("parameters: %v", err)
	}
	action := run(t, s, params)
	if !action.Access() {
		t.Error("the replacement is not an access change")
	}
	if got := serving(t, s); got != company.Fingerprint() {
		t.Errorf("serving %s after the replacement, want the company's %s", got, company.Fingerprint())
	}

	kind, undo := action.(changes.Undoer).Undo()
	if kind != ReplaceKind {
		t.Fatalf("the undo is a %s", kind)
	}
	run(t, s, undo)
	if got := serving(t, s); got != setup.Fingerprint() {
		t.Errorf("serving %s after the undo, want setup's %s", got, setup.Fingerprint())
	}
}

// run builds the action from its parameters as the engine does, and runs its
// steps.
func run(t *testing.T, s *Service, params any) changes.Action {
	t.Helper()
	raw, _ := json.Marshal(params)
	action, err := s.Kinds()[ReplaceKind](raw)
	if err != nil {
		t.Fatalf("build the action: %v", err)
	}
	steps, err := action.Steps(t.Context())
	if err != nil {
		t.Fatalf("steps: %v", err)
	}
	for _, step := range steps {
		if !strings.Contains(step.Name(), "Serve the certificate for ") || !step.Effects().Undoable {
			t.Errorf("the step reads %q, undoable %t", step.Name(), step.Effects().Undoable)
		}
		if err := step.Do(t.Context()); err != nil {
			t.Fatalf("do: %v", err)
		}
		if err := step.Check(t.Context()); err != nil {
			t.Fatalf("check: %v", err)
		}
	}
	return action
}

func TestACertificateNeverServedIsForgotten(t *testing.T) {
	t.Parallel()
	s, db := newService(t)
	setUp(t, s, generate(t, "lab-2"))
	if _, err := s.Add(t.Context(), generate(t, "lanvoy.example.com")); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := s.Sweep(t.Context()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	count := func() (n int) {
		_ = db.Superuser.QueryRow(t.Context(), "SELECT count(*) FROM facts.certificates").Scan(&n)
		return n
	}
	if n := count(); n != 2 {
		t.Errorf("a fresh sweep left %d certificates, want both", n)
	}
	s.now = func() time.Time { return time.Now().Add(NeverServedLifetime + time.Minute) }
	_ = s.Sweep(t.Context())
	if n := count(); n != 1 {
		t.Errorf("a sweep a day later left %d certificates, want the served one", n)
	}
}
