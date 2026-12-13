// Package terminal opens terminals on machines, signed in as the engineer's
// own account through Lanvoy's SSH certificate authority, as
// design/features/operating-systems.md and design/concepts/security.md
// describe: a throwaway key, a certificate valid for a minute naming the
// engineer and the session, and a session record without what is typed.
package terminal

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

const (
	// certificateBefore and certificateAfter bound a certificate around its
	// signing: a little before, for clocks that differ, and a minute after.
	certificateBefore = 30 * time.Second
	certificateAfter  = time.Minute

	// GrantLifetime is how long a grant to open a terminal lasts.
	GrantLifetime = 15 * time.Minute

	// authorityPlace binds the authority's encrypted private key.
	authorityPlace = "Lanvoy's terminal certificate authority"
)

// The kinds of sessions: a terminal, signed in as the engineer over SSH, and
// a machine's text console, through its management interface.
const (
	Terminal = "terminal"
	Console  = "console"
)

var (
	// ErrNotAllowed means the person may not open a terminal or a console
	// there.
	ErrNotAllowed = errors.New("no terminal may open there")
	// ErrNeedsGrant means the machine asks approval for every change: a
	// terminal or a console opens there with a grant.
	ErrNeedsGrant = errors.New("every change on this machine needs approval: ask for a terminal first")
)

// refusal is why a session of a kind may not open.
type refusal struct{ kind, reason string }

func (r refusal) Error() string        { return "no " + r.kind + " may open there: " + r.reason }
func (r refusal) Is(target error) bool { return target == ErrNotAllowed }

func refuse(kind, format string, args ...any) error {
	return refusal{kind: kind, reason: fmt.Sprintf(format, args...)}
}

// needsGrant is a machine that asks a grant for a session of a kind.
type needsGrant string

func (k needsGrant) Error() string {
	return "every change on this machine needs approval: ask for a " + string(k) + " first"
}
func (k needsGrant) Is(target error) bool { return target == ErrNeedsGrant }

// Machines reaches machines as people, their consoles, and their services'
// logs; the machines package provides it.
type Machines interface {
	Machine(ctx context.Context, id int64) (machines.Machine, error)
	DialPerson(ctx context.Context, machine int64, username string, auth sshconn.Auth) (sshconn.Machine, error)
	ConsoleOffered(ctx context.Context, id int64) (machines.Machine, error)
	OpenConsole(ctx context.Context, id int64) (machines.TextConsole, error)
	Logs(ctx context.Context, machine int64, w machines.Workload) (io.ReadCloser, error)
	PodOf(ctx context.Context, cluster int64, namespace, pod string) (machines.KubernetesCluster, kube.Pod, error)
	PodLogs(ctx context.Context, cluster int64, namespace, pod, container string, previous bool) (io.ReadCloser, error)
}

// People reads people; the access package provides it.
type People interface {
	Person(ctx context.Context, id int64) (access.Person, error)
}

// Service opens terminals and keeps the open ones, to close them when their
// person loses access.
type Service struct {
	db       *pgxpool.Pool
	box      *secrets.Box
	machines Machines
	people   People
	now      func() time.Time

	// coverageEvery is how often an open reading of logs checks that its
	// person's scopes still cover the machine; tests shorten it.
	coverageEvery time.Duration

	mu       sync.Mutex
	open     map[*Session]struct{}
	consoles map[int64]*Session // By machine: one console each.
}

// New returns a Service on the record in db, connected as the core's role.
func New(db *pgxpool.Pool, box *secrets.Box, m Machines, p People) *Service {
	return &Service{db: db, box: box, machines: m, people: p, now: time.Now, coverageEvery: coverageEvery,
		open: map[*Session]struct{}{}, consoles: map[int64]*Session{}}
}

// authority returns the certificate authority's signer and public key, made
// on first use.
func (s *Service) authority(ctx context.Context) (ssh.Signer, string, error) {
	var public string
	var sealed []byte
	err := s.db.QueryRow(ctx, "SELECT public_key, private_key FROM facts.terminal_authority").Scan(&public, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		_, private, _ := ed25519.GenerateKey(rand.Reader)
		block, err := ssh.MarshalPrivateKey(private, authorityPlace)
		if err != nil {
			return nil, "", err
		}
		signer, err := ssh.NewSignerFromKey(private)
		if err != nil {
			return nil, "", err
		}
		line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " lanvoy-terminal-authority"
		if _, err := s.db.Exec(ctx, `
			INSERT INTO facts.terminal_authority (public_key, private_key, created_at) VALUES ($1, $2, $3)
			ON CONFLICT (only_one) DO NOTHING`, line, s.box.Seal(pem.EncodeToMemory(block), authorityPlace), s.now()); err != nil {
			return nil, "", err
		}
		return s.authority(ctx)
	}
	if err != nil {
		return nil, "", err
	}
	private, err := s.box.Open(sealed, authorityPlace)
	if err != nil {
		return nil, "", fmt.Errorf("the terminal authority's key: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(private)
	return signer, public, err
}

// AuthorityKey returns the authority's public key, as authorized_keys holds
// it, for machines to trust.
func (s *Service) AuthorityKey(ctx context.Context) (string, error) {
	_, public, err := s.authority(ctx)
	return public, err
}

// certificate signs key for one session of person: their account its only
// principal, the session and the person in its ID, a terminal and nothing
// else allowed.
func (s *Service) certificate(ctx context.Context, session int64, p access.Person, key ssh.PublicKey) (*ssh.Certificate, error) {
	ca, _, err := s.authority(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	cert := &ssh.Certificate{
		Key:      key,
		Serial:   uint64(session), //nolint:gosec // Session numbers are positive.
		CertType: ssh.UserCert,
		// The ID sshd logs names the person by number alone.
		KeyId:           fmt.Sprintf("lanvoy terminal session %d for person %d", session, p.ID),
		ValidPrincipals: []string{p.Username},
		ValidAfter:      uint64(now.Add(-certificateBefore).Unix()), //nolint:gosec // After 1970.
		ValidBefore:     uint64(now.Add(certificateAfter).Unix()),   //nolint:gosec // After 1970.
		Permissions:     ssh.Permissions{Extensions: map[string]string{"permit-pty": ""}},
	}
	if err := cert.SignCert(rand.Reader, ca); err != nil {
		return nil, err
	}
	return cert, nil
}

// Allowed checks that person may open a terminal on machine, and returns
// the grant it would use there, if the machine asks one.
func (s *Service) Allowed(ctx context.Context, person, machine int64) (access.Person, int64, error) {
	return s.allowed(ctx, Terminal, person, machine)
}

// AllowedConsole checks that person may open machine's text console, and
// returns the grant it would use there, if the machine asks one. The
// console follows the terminal's rules, but reaches the machine through its
// management interface: an observed machine, or one whose operating system
// Lanvoy does not reach, qualifies, and no account of the person's is
// needed. One console opens per machine.
func (s *Service) AllowedConsole(ctx context.Context, person, machine int64) (access.Person, int64, error) {
	return s.allowed(ctx, Console, person, machine)
}

func (s *Service) allowed(ctx context.Context, kind string, person, machine int64) (access.Person, int64, error) {
	p, err := s.people.Person(ctx, person)
	if err != nil {
		return access.Person{}, 0, err
	}
	if p.State != access.Active {
		return access.Person{}, 0, refuse(kind, "your account is %s", p.State)
	}
	m, err := s.machines.Machine(ctx, machine)
	if err != nil {
		return access.Person{}, 0, err
	}
	if kind == Console {
		if _, err := s.machines.ConsoleOffered(ctx, machine); err != nil {
			return access.Person{}, 0, refuse(kind, "%s", err)
		}
		if err := s.consoleHolder(ctx, machine, m.HostName); err != nil {
			return access.Person{}, 0, err
		}
	} else {
		switch {
		case m.State == machines.Observed:
			return access.Person{}, 0, refuse(kind, "%s is only observed; adopt it first", m.HostName)
		case !m.Reachable:
			return access.Person{}, 0, refuse(kind, "%s does not answer", m.HostName)
		}
	}
	var covered, inPlace bool
	if err := s.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM accounts.coverage WHERE person_id = $1 AND machine_id = $2 AND level IN ('whole', 'guests')),
		       EXISTS (SELECT FROM live.machine_accounts WHERE person_id = $1 AND machine_id = $2 AND active AND owed_since IS NULL)`,
		person, machine).Scan(&covered, &inPlace); err != nil {
		return access.Person{}, 0, err
	}
	switch {
	case !covered:
		return access.Person{}, 0, refuse(kind, "your scopes do not cover the whole of %s or its guests", m.HostName)
	case kind == Terminal && !inPlace:
		return access.Person{}, 0, refuse(kind, "your account on %s is not in place yet", m.HostName)
	case !m.ApprovalForEveryChange:
		return p, 0, nil
	}
	var grant int64
	err = s.db.QueryRow(ctx, `
		SELECT change_id FROM live.terminal_grants
		WHERE person_id = $1 AND machine_id = $2 AND kind = $3 AND NOT used AND expires_at > $4
		ORDER BY expires_at LIMIT 1`, person, machine, kind, s.now()).Scan(&grant)
	if errors.Is(err, pgx.ErrNoRows) {
		return access.Person{}, 0, needsGrant(kind)
	}
	return p, grant, err
}

// consoleHolder refuses a machine whose console someone has open in Lanvoy,
// naming them.
func (s *Service) consoleHolder(ctx context.Context, machine int64, hostName string) error {
	s.mu.Lock()
	held, ok := s.consoles[machine]
	s.mu.Unlock()
	if !ok {
		return nil
	}
	who := "someone"
	if p, err := s.people.Person(ctx, held.Person); err == nil {
		who = p.Name
	}
	return refuse(Console, "%s has had %s's console open since %s", who, hostName, held.Opened.UTC().Format("15:04 UTC"))
}

// Session is an open terminal, console or reading of a service's logs.
type Session struct {
	ID      int64
	Kind    string
	Person  int64
	Machine int64
	Opened  time.Time
	input   io.Writer
	output  io.Reader
	resize  func(cols, rows int) error
	end     func()
	// recordEnd records when the session ended.
	recordEnd func()
	s         *Service
	once      sync.Once
	closed    chan struct{}
}

// Input is what is typed in the session; a reading of logs takes nothing.
func (t *Session) Input() io.Writer {
	if t.input == nil {
		return io.Discard
	}
	return t.input
}

// Output is what the session shows.
func (t *Session) Output() io.Reader { return t.output }

// Resize resizes a terminal; a console has no size, and keeps none.
func (t *Session) Resize(cols, rows int) error {
	if t.resize == nil {
		return nil
	}
	return t.resize(cols, rows)
}

// Closed closes once the session ends.
func (t *Session) Closed() <-chan struct{} { return t.closed }

// Close ends the session and records when.
func (t *Session) Close() {
	t.once.Do(func() {
		t.end()
		t.s.mu.Lock()
		delete(t.s.open, t)
		if t.s.consoles[t.Machine] == t {
			delete(t.s.consoles, t.Machine)
		}
		t.s.mu.Unlock()
		// Its end is recorded before anyone hears it closed.
		t.recordEnd()
		close(t.closed)
	})
}

// record records a session of kind for person on machine, spending the
// grant it uses, and returns its ID and a function that records its end.
func (s *Service) record(ctx context.Context, kind string, person, machine, grant int64) (int64, func(), error) {
	var id int64
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if grant != 0 {
			tag, err := tx.Exec(ctx, "UPDATE live.terminal_grants SET used = true WHERE change_id = $1 AND NOT used", grant)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return needsGrant(kind)
			}
		}
		var grantChange *int64
		if grant != 0 {
			grantChange = &grant
		}
		return tx.QueryRow(ctx, "INSERT INTO history.terminal_sessions (person_id, machine_id, grant_change, kind) VALUES ($1, $2, $3, $4) RETURNING id",
			person, machine, grantChange, kind).Scan(&id)
	})
	end := func() {
		_, _ = s.db.Exec(context.Background(), "INSERT INTO history.terminal_session_ends (session_id) VALUES ($1) ON CONFLICT DO NOTHING", id)
	}
	return id, end, err
}

// Open opens a terminal of cols by rows for person on machine, signed in as
// their own account, and records the session. A grant it uses is spent.
func (s *Service) Open(ctx context.Context, person, machine int64, cols, rows int) (*Session, error) {
	p, grant, err := s.Allowed(ctx, person, machine)
	if err != nil {
		return nil, err
	}
	id, end, err := s.record(ctx, Terminal, person, machine, grant)
	if err != nil {
		return nil, err
	}
	public, private, _ := ed25519.GenerateKey(rand.Reader)
	key, _ := ssh.NewPublicKey(public)
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		end()
		return nil, err
	}
	cert, err := s.certificate(ctx, id, p, key)
	if err != nil {
		end()
		return nil, err
	}
	conn, err := s.machines.DialPerson(ctx, machine, p.Username, sshconn.Auth{PrivateKey: pem.EncodeToMemory(block), Certificate: cert})
	if err != nil {
		end()
		return nil, fmt.Errorf("sign in as %s: %w", p.Username, err)
	}
	shell, err := conn.Shell(context.WithoutCancel(ctx), cols, rows)
	if err != nil {
		_ = conn.Close()
		end()
		return nil, err
	}
	t := &Session{ID: id, Kind: Terminal, Person: person, Machine: machine, Opened: s.now(),
		input: shell.Input(), output: shell.Output(), resize: shell.Resize,
		end: func() { _ = shell.Close(); _ = conn.Close() }, recordEnd: end, s: s, closed: make(chan struct{})}
	s.mu.Lock()
	s.open[t] = struct{}{}
	s.mu.Unlock()
	// A shell that ends, as when its person types exit, ends the session.
	go func() {
		_ = shell.Wait()
		t.Close()
	}()
	return t, nil
}

// OpenConsole opens machine's text console for person, and records the
// session. A grant it uses is spent. The console is held from the check on,
// so two people opening it at once do not both pass.
func (s *Service) OpenConsole(ctx context.Context, person, machine int64) (*Session, error) {
	_, grant, err := s.AllowedConsole(ctx, person, machine)
	if err != nil {
		return nil, err
	}
	t := &Session{Kind: Console, Person: person, Machine: machine, Opened: s.now(), s: s, closed: make(chan struct{})}
	s.mu.Lock()
	if _, held := s.consoles[machine]; held {
		s.mu.Unlock()
		m, err := s.machines.Machine(ctx, machine)
		if err != nil {
			return nil, err
		}
		return nil, s.consoleHolder(ctx, machine, m.HostName)
	}
	s.consoles[machine] = t
	s.mu.Unlock()
	release := func() {
		s.mu.Lock()
		if s.consoles[machine] == t {
			delete(s.consoles, machine)
		}
		s.mu.Unlock()
	}
	id, end, err := s.record(ctx, Console, person, machine, grant)
	if err != nil {
		release()
		return nil, err
	}
	console, err := s.machines.OpenConsole(context.WithoutCancel(ctx), machine)
	if err != nil {
		release()
		end()
		return nil, err
	}
	t.ID, t.input, t.output = id, console, console
	t.end, t.recordEnd = func() { _ = console.Close() }, end
	s.mu.Lock()
	s.open[t] = struct{}{}
	s.mu.Unlock()
	// A console the interface ends ends the session.
	go func() {
		<-console.Done()
		t.Close()
	}()
	return t, nil
}

// CloseFor closes person's open sessions: on machine, or on every machine
// when machine is zero, as when they lose a scope or are disabled.
func (s *Service) CloseFor(person, machine int64) {
	s.mu.Lock()
	var closing []*Session
	for t := range s.open {
		if t.Person == person && (machine == 0 || t.Machine == machine) {
			closing = append(closing, t)
		}
	}
	s.mu.Unlock()
	for _, t := range closing {
		t.Close()
	}
}

// CloseAll closes every open terminal, as when Lanvoy stops.
func (s *Service) CloseAll() {
	s.mu.Lock()
	all := make([]*Session, 0, len(s.open))
	for t := range s.open {
		all = append(all, t)
	}
	s.mu.Unlock()
	for _, t := range all {
		t.Close()
	}
}
