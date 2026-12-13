package terminal

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// fakeShell echoes what is typed, until closed.
type fakeShell struct {
	in     *io.PipeWriter
	out    *io.PipeReader
	closed chan struct{}
	once   sync.Once
}

func newFakeShell() *fakeShell {
	r, w := io.Pipe()
	return &fakeShell{in: w, out: r, closed: make(chan struct{})}
}

func (s *fakeShell) Input() io.WriteCloser { return s.in }
func (s *fakeShell) Output() io.Reader     { return s.out }
func (s *fakeShell) Resize(int, int) error { return nil }
func (s *fakeShell) Wait() error {
	<-s.closed
	return nil
}

func (s *fakeShell) Close() error {
	s.once.Do(func() { close(s.closed) })
	_ = s.in.Close()
	return s.out.Close()
}

type fakeConn struct{ shell *fakeShell }

func (c *fakeConn) Run(context.Context, string, []byte) ([]byte, error)       { return nil, nil }
func (c *fakeConn) Stream(context.Context, string, io.Reader) ([]byte, error) { return nil, nil }
func (c *fakeConn) HostKey() ssh.PublicKey                                    { return nil }
func (c *fakeConn) Shell(context.Context, int, int) (sshconn.Shell, error) {
	return c.shell, nil
}
func (c *fakeConn) Follow(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("nothing to follow")
}
func (c *fakeConn) Close() error { return nil }

// fakeConsole echoes what is typed, until closed.
type fakeConsole struct {
	*io.PipeReader
	w    *io.PipeWriter
	done chan struct{}
	once sync.Once
}

func newFakeConsole() *fakeConsole {
	r, w := io.Pipe()
	return &fakeConsole{PipeReader: r, w: w, done: make(chan struct{})}
}

func (k *fakeConsole) Write(p []byte) (int, error) { return k.w.Write(p) }
func (k *fakeConsole) Done() <-chan struct{}       { return k.done }
func (k *fakeConsole) Close() error {
	k.once.Do(func() { close(k.done) })
	_ = k.w.Close()
	return k.PipeReader.Close()
}

// fakeMachines keeps one machine, and the certificates people signed in
// with, and the consoles opened; noConsole is why it offers none.
type fakeMachines struct {
	machine   machines.Machine
	signed    []*ssh.Certificate
	shells    []*fakeShell
	consoles  []*fakeConsole
	noConsole error
	// pods are the pods of the Kubernetes cluster, in the namespace shop.
	pods []kube.Pod
	// logs are the readings of workloads' logs opened, each echoing what is
	// written to it.
	logs []*fakeConsole
}

func (m *fakeMachines) Logs(ctx context.Context, id int64, w machines.Workload) (io.ReadCloser, error) {
	mm, err := m.Machine(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := w.Find(mm); err != nil {
		return nil, err
	}
	k := newFakeConsole()
	m.logs = append(m.logs, k)
	return k, nil
}

func (m *fakeMachines) PodOf(_ context.Context, cluster int64, namespace, pod string) (machines.KubernetesCluster, kube.Pod, error) {
	for _, p := range m.pods {
		if p.Name == pod && namespace == "shop" {
			return machines.KubernetesCluster{ID: cluster, Name: "lab"}, p, nil
		}
	}
	return machines.KubernetesCluster{}, kube.Pod{}, fmt.Errorf("%w: the Kubernetes cluster lab has no pod %s/%s among those Lanvoy read last",
		machines.ErrNoPod, namespace, pod)
}

func (m *fakeMachines) PodLogs(ctx context.Context, cluster int64, namespace, pod, _ string, _ bool) (io.ReadCloser, error) {
	if _, _, err := m.PodOf(ctx, cluster, namespace, pod); err != nil {
		return nil, err
	}
	k := newFakeConsole()
	m.logs = append(m.logs, k)
	return k, nil
}

func (m *fakeMachines) ConsoleOffered(ctx context.Context, id int64) (machines.Machine, error) {
	if m.noConsole != nil {
		return machines.Machine{}, m.noConsole
	}
	return m.Machine(ctx, id)
}

func (m *fakeMachines) OpenConsole(ctx context.Context, id int64) (machines.TextConsole, error) {
	if _, err := m.ConsoleOffered(ctx, id); err != nil {
		return nil, err
	}
	k := newFakeConsole()
	m.consoles = append(m.consoles, k)
	return k, nil
}

func (m *fakeMachines) Machine(_ context.Context, id int64) (machines.Machine, error) {
	if id != m.machine.ID {
		return machines.Machine{}, machines.ErrNoMachine
	}
	return m.machine, nil
}

func (m *fakeMachines) DialPerson(_ context.Context, _ int64, _ string, auth sshconn.Auth) (sshconn.Machine, error) {
	m.signed = append(m.signed, auth.Certificate)
	shell := newFakeShell()
	m.shells = append(m.shells, shell)
	return &fakeConn{shell: shell}, nil
}

type fakePeople map[int64]access.Person

func (p fakePeople) Person(_ context.Context, id int64) (access.Person, error) {
	if person, ok := p[id]; ok {
		return person, nil
	}
	return access.Person{}, access.ErrNoPerson
}

// noScopes approves every change and gives no scope reasons.
type noScopes struct{}

func (noScopes) MayApprove(context.Context, int64, []string) (bool, error)       { return true, nil }
func (noScopes) ScopeReasons(context.Context, int64, []string) ([]string, error) { return nil, nil }
func (noScopes) ConfirmSecondFactor(context.Context, int64, string) error        { return nil }

type fixture struct {
	db       *recordtest.DB
	s        *Service
	machines *fakeMachines
	ada      int64
	machine  int64
	engine   *changes.Engine
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, _ := secrets.New(key)
	f := &fixture{db: db}
	if err := db.Superuser.QueryRow(t.Context(), "INSERT INTO accounts.people (name) VALUES ('Ada Example') RETURNING id").Scan(&f.ada); err != nil {
		t.Fatalf("add Ada: %v", err)
	}
	if err := db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name, distribution, version, kernel, started_at, time_zone)
		VALUES (gen_random_uuid(), '192.168.150.11', 'adopted', now(), now(), 'lab-1', 'debian', '13', '6.12', now(), 'Etc/UTC') RETURNING id`).Scan(&f.machine); err != nil {
		t.Fatalf("add lab-1: %v", err)
	}
	f.machines = &fakeMachines{machine: machines.Machine{ID: f.machine, HostName: "lab-1", State: machines.Adopted, Reachable: true}}
	f.s = New(db.Core, box, f.machines, fakePeople{f.ada: {ID: f.ada, Name: "Ada Example", Username: "ada", State: access.Active}})
	f.engine = changes.New(db.Core, noScopes{}, f.s.Kinds())
	return f
}

// cover gives Ada the whole of lab-1, with her account in place there.
func (f *fixture) cover(t *testing.T) {
	t.Helper()
	for _, sql := range []string{
		"INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, 'whole', now())",
		"INSERT INTO live.machine_accounts (person_id, machine_id, username, active, keys) VALUES ($1, $2, 'ada', true, '{}')",
	} {
		if _, err := f.db.Superuser.Exec(t.Context(), sql, f.ada, f.machine); err != nil {
			t.Fatalf("cover Ada: %v", err)
		}
	}
}

func TestATerminalSignsInWithAOneMinuteCertificateForItsSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.cover(t)
	session, err := f.s.Open(t.Context(), f.ada, f.machine, 80, 24)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer session.Close()

	cert := f.machines.signed[0]
	authority, _ := f.s.AuthorityKey(t.Context())
	caKey, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(authority))
	checker := &ssh.CertChecker{IsUserAuthority: func(k ssh.PublicKey) bool { return string(k.Marshal()) == string(caKey.Marshal()) }}
	if err := checker.CheckCert("ada", cert); err != nil {
		t.Errorf("the certificate does not pass for ada: %v", err)
	}
	if err := checker.CheckCert("root", cert); err == nil {
		t.Error("the certificate passes for root")
	}
	// The ID sshd logs names the person by number, never by name.
	if !strings.Contains(cert.KeyId, "session") || !strings.HasSuffix(cert.KeyId, fmt.Sprintf(" for person %d", f.ada)) || strings.Contains(cert.KeyId, "Ada") ||
		cert.Serial != uint64(session.ID) { //nolint:gosec // A test's session.
		t.Errorf("the certificate names %q, serial %d", cert.KeyId, cert.Serial)
	}
	if life := time.Duration(cert.ValidBefore-cert.ValidAfter) * time.Second; life != certificateBefore+certificateAfter { //nolint:gosec // Seconds.
		t.Errorf("the certificate lasts %s", life)
	}
	if len(cert.Extensions) != 1 || len(cert.CriticalOptions) != 0 {
		t.Errorf("the certificate allows %v, %v; want a terminal alone", cert.Extensions, cert.CriticalOptions)
	}
	if again, _ := f.s.AuthorityKey(t.Context()); again != authority {
		t.Error("the authority changed between two uses")
	}
}

func TestATerminalOpensOnlyWhereAllowed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if _, _, err := f.s.Allowed(t.Context(), f.ada, f.machine); !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "scopes do not cover") {
		t.Errorf("without a scope: %v", err)
	}
	if _, err := f.db.Superuser.Exec(t.Context(), "INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, 'whole', now())", f.ada, f.machine); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.Allowed(t.Context(), f.ada, f.machine); !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "not in place") {
		t.Errorf("without her account in place: %v", err)
	}
	if _, err := f.db.Superuser.Exec(t.Context(), "INSERT INTO live.machine_accounts (person_id, machine_id, username, active, keys) VALUES ($1, $2, 'ada', true, '{}')", f.ada, f.machine); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.Allowed(t.Context(), f.ada, f.machine); err != nil {
		t.Errorf("covered, with her account: %v", err)
	}
	f.machines.machine.Reachable = false
	if _, _, err := f.s.Allowed(t.Context(), f.ada, f.machine); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("on a machine that does not answer: %v", err)
	}
	f.machines.machine.Reachable, f.machines.machine.State = true, machines.Observed
	if _, _, err := f.s.Allowed(t.Context(), f.ada, f.machine); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("on a machine only observed: %v", err)
	}
}

func TestAMarkedMachineOpensOneTerminalPerGrant(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.cover(t)
	if _, err := f.engine.Preview(t.Context(), f.ada, GrantKind, GrantParameters{Person: f.ada, Machine: f.machine}); err == nil {
		t.Error("a grant was previewed for a machine that needs none")
	}
	f.machines.machine.ApprovalForEveryChange = true
	if _, err := f.s.Open(t.Context(), f.ada, f.machine, 80, 24); !errors.Is(err, ErrNeedsGrant) {
		t.Fatalf("without a grant: %v", err)
	}
	p, err := f.engine.Preview(t.Context(), f.ada, GrantKind, GrantParameters{Person: f.ada, Machine: f.machine})
	if err != nil || p.Steps[0].Name != "Let Ada Example open one terminal on lab-1 within 15 minutes" {
		t.Fatalf("the grant's preview: %+v, %v", p.Steps, err)
	}
	if report, err := f.engine.Start(t.Context(), p.ChangeID, f.ada); err != nil || report.State != changes.Succeeded {
		t.Fatalf("grant: %s, %v", report.State, err)
	}
	session, err := f.s.Open(t.Context(), f.ada, f.machine, 80, 24)
	if err != nil {
		t.Fatalf("open with the grant: %v", err)
	}
	session.Close()
	if _, err := f.s.Open(t.Context(), f.ada, f.machine, 80, 24); !errors.Is(err, ErrNeedsGrant) {
		t.Errorf("a second terminal on one grant: %v, want ErrNeedsGrant", err)
	}
	var grant *int64
	if err := f.db.Superuser.QueryRow(t.Context(), "SELECT grant_change FROM history.terminal_sessions WHERE id = $1", session.ID).Scan(&grant); err != nil || grant == nil || *grant != p.ChangeID {
		t.Errorf("the session records the grant %v, %v; want change %d", grant, err, p.ChangeID)
	}
}

func TestLosingAccessClosesTheTerminalAndRecordsIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.cover(t)
	session, err := f.s.Open(t.Context(), f.ada, f.machine, 80, 24)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	f.s.CloseFor(f.ada, 0)
	select {
	case <-session.Closed():
	case <-time.After(5 * time.Second):
		t.Fatal("the terminal stays open after its person lost access")
	}
	var ended int
	_ = f.db.Superuser.QueryRow(t.Context(), "SELECT count(*) FROM history.terminal_session_ends WHERE session_id = $1", session.ID).Scan(&ended)
	if ended != 1 {
		t.Errorf("the history records %d ends of the session, want 1", ended)
	}
}
