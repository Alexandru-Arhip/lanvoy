package machines

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"encoding/pem"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// ConnectKind is the action that connects a machine: an access change.
const ConnectKind = "connect-machine"

// ConnectParameters say which machine to connect, and with which given
// credentials, by their handle.
type ConnectParameters struct {
	Address     string `json:"address"`
	Credentials string `json:"credentials"`
	// RequestedBy is the person who asks, who gets the whole scope on the
	// machine, as design/concepts/access.md says.
	RequestedBy int64 `json:"requestedBy,omitempty"`
}

// accountTemplate creates an account, or repairs it, with the public keys it
// reads from its input and administrator rights through sudo. It writes
// everything to disk before it ends: a machine that loses power right after
// would otherwise come back with the keys and rights empty, as the lab showed
// for Lanvoy's own account. It holds no single quote, so it can run inside
// sh -c '...'; {user} and {comment} are constants of this package.
const accountTemplate = `set -eu
keys=$(cat)
if ! id {user} >/dev/null 2>&1; then useradd --create-home --shell /bin/bash --comment "{comment}" {user}; fi
usermod --password "*" {user}
home=$(getent passwd {user} | cut -d: -f6)
install -d -m 700 -o {user} -g {user} "$home/.ssh"
printf "%s\n" "$keys" > "$home/.ssh/authorized_keys"
chown {user}:{user} "$home/.ssh/authorized_keys"
chmod 600 "$home/.ssh/authorized_keys"
printf "{user} ALL=(ALL) NOPASSWD:ALL\n" > /etc/sudoers.d/{user}.new
chmod 440 /etc/sudoers.d/{user}.new
visudo -cqf /etc/sudoers.d/{user}.new
sync
mv /etc/sudoers.d/{user}.new /etc/sudoers.d/{user}
sync
`

// The two accounts Lanvoy creates on a machine.
var (
	lanvoyAccountScript    = strings.NewReplacer("{user}", AccountName, "{comment}", "Lanvoy").Replace(accountTemplate)
	emergencyAccountScript = strings.NewReplacer("{user}", EmergencyAccount, "{comment}", "Emergency access").Replace(accountTemplate)
)

// sudoCheck succeeds when the account may use sudo without a password.
const sudoCheck = "sudo -n true"

// asRoot runs script as root: directly for root, through sudo otherwise.
func asRoot(username, script string) string {
	if username == "root" {
		return "sh -c '" + script + "'"
	}
	return "sudo -n sh -c '" + script + "'"
}

func (s *Service) connectAction(raw json.RawMessage) (changes.Action, error) {
	var p ConnectParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Address == "" || p.Credentials == "" {
		return nil, errors.New("connecting a machine needs its address and the handle of the given credentials")
	}
	return &connect{s: s, p: p}, nil
}

type connect struct {
	s *Service
	p ConnectParameters
}

func (c *connect) Targets() []string {
	return []string{"address:" + c.p.Address}
}

func (c *connect) Access() bool {
	return true
}

// sight is what connecting finds at the address.
type sight struct {
	facts   Facts
	hostKey ssh.PublicKey
}

func (c *connect) Steps(ctx context.Context) ([]changes.Step, error) {
	seen, err := c.look(ctx)
	if err != nil {
		return nil, err
	}
	steps := []changes.Step{
		&recordStep{c: c, seen: seen},
		&accountStep{c: c, seen: seen},
	}
	if c.p.RequestedBy != 0 {
		var name string
		if err := c.s.db.QueryRow(ctx, "SELECT name FROM accounts.people WHERE id = $1", c.p.RequestedBy).Scan(&name); err != nil {
			return nil, fmt.Errorf("find who asks: %w", err)
		}
		steps = append(steps, &scopeStep{c: c, seen: seen, name: name})
	}
	return append(steps, &forgetStep{c: c}), nil
}

// look signs in with the given credentials and reads the machine. Once they
// are forgotten, Lanvoy's own account works, so a retry signs in with it.
func (c *connect) look(ctx context.Context) (sight, error) {
	creds, ok, err := c.s.credentials(ctx, c.p.Credentials)
	if err != nil {
		return sight{}, err
	}
	var m sshconn.Machine
	if ok {
		m, err = c.s.dialer.Dial(ctx, c.p.Address, creds.Username, creds.auth(), nil)
	} else {
		known, lookupErr := c.s.machineAt(ctx, c.p.Address)
		if errors.Is(lookupErr, ErrNoMachine) {
			return sight{}, ErrCredentialsGone
		}
		if lookupErr != nil {
			return sight{}, lookupErr
		}
		m, err = c.s.dialAsLanvoy(ctx, known)
	}
	if err != nil {
		return sight{}, err
	}
	defer func() { _ = m.Close() }()
	facts, err := read(ctx, m)
	if err != nil {
		return sight{}, err
	}
	return sight{facts: facts, hostKey: m.HostKey()}, nil
}

// recordStep records the machine, with a key of Lanvoy's own for it and the
// host key it showed.
type recordStep struct {
	c    *connect
	seen sight
}

func (s *recordStep) Name() string {
	return fmt.Sprintf("Record the machine %s (%s) at %s, host key %s",
		s.seen.facts.HostName, s.seen.facts.SystemUUID, s.c.p.Address, sshconn.Fingerprint(s.seen.hostKey))
}

func (s *recordStep) Effects() changes.Effects {
	return changes.Effects{}
}

func (s *recordStep) Done(ctx context.Context) (bool, error) {
	_, err := s.c.s.machineByUUID(ctx, s.seen.facts.SystemUUID)
	if errors.Is(err, ErrNoMachine) {
		return false, nil
	}
	return err == nil, err
}

func (s *recordStep) Do(ctx context.Context) error {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	block, err := ssh.MarshalPrivateKey(private, "lanvoy")
	if err != nil {
		return err
	}
	f, now := s.seen.facts, s.c.s.now()
	var connectedBy *int64
	if id, ok := changes.ChangeID(ctx); ok {
		connectedBy = &id
	}
	return pgx.BeginFunc(ctx, s.c.s.db, func(tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, connected_by,
			                           host_name, distribution, version, kernel, started_at, time_zone, boot_id, products, local_users, settings, packages, network)
			VALUES ($1, $2, $3, $4, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17) RETURNING id`,
			f.SystemUUID, s.c.p.Address, Observed, now, connectedBy,
			f.HostName, f.Distribution, f.Version, f.Kernel, f.StartedAt, f.TimeZone, f.BootID, f.Products, f.Users, f.Settings, f.Packages, f.Network).Scan(&id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO live.machine_access (machine_id, username, private_key, host_key)
			VALUES ($1, $2, $3, $4)`,
			id, AccountName, s.c.s.box.Seal(pem.EncodeToMemory(block), keyPlace(id)),
			strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.seen.hostKey))))
		if err == nil {
			defer s.c.s.notify(id)
		}
		return err
	})
}

func (s *recordStep) Check(ctx context.Context) error {
	_, err := s.c.s.machineByUUID(ctx, s.seen.facts.SystemUUID)
	return err
}

// accountStep creates Lanvoy's own account on the machine, with the given
// credentials.
type accountStep struct {
	c    *connect
	seen sight
}

func (s *accountStep) Name() string {
	return fmt.Sprintf("Create Lanvoy's own account, %s, with administrator rights on %s", AccountName, s.seen.facts.HostName)
}

func (s *accountStep) Effects() changes.Effects {
	return changes.Effects{}
}

// Done reports whether Lanvoy can sign in with its own account and use sudo.
func (s *accountStep) Done(ctx context.Context) (bool, error) {
	machine, err := s.c.s.machineByUUID(ctx, s.seen.facts.SystemUUID)
	if err != nil {
		return false, err
	}
	m, err := s.c.s.dialAsLanvoy(ctx, machine)
	if errors.Is(err, sshconn.ErrAuthFailed) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = m.Close() }()
	_, err = m.Run(ctx, sudoCheck, nil)
	return err == nil, nil
}

func (s *accountStep) Do(ctx context.Context) error {
	creds, ok, err := s.c.s.credentials(ctx, s.c.p.Credentials)
	if err != nil {
		return err
	}
	if !ok {
		return ErrCredentialsGone
	}
	machine, err := s.c.s.machineByUUID(ctx, s.seen.facts.SystemUUID)
	if err != nil {
		return err
	}
	publicKey, err := s.c.s.publicKey(ctx, machine.ID)
	if err != nil {
		return err
	}
	m, err := s.c.s.dialer.Dial(ctx, s.c.p.Address, creds.Username, creds.auth(), s.seen.hostKey)
	if err != nil {
		return err
	}
	defer func() { _ = m.Close() }()
	if _, err := m.Run(ctx, asRoot(creds.Username, lanvoyAccountScript), publicKey); err != nil {
		return fmt.Errorf("create the account: %w", err)
	}
	return nil
}

func (s *accountStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err != nil {
		return err
	}
	if !done {
		return errors.New("signing in with Lanvoy's own account and using sudo does not work yet")
	}
	return nil
}

// scopeStep gives the person who asked the whole scope on the machine.
type scopeStep struct {
	c    *connect
	seen sight
	name string
}

func (s *scopeStep) Name() string {
	return fmt.Sprintf("Give %s, who asked, the whole scope on %s", s.name, s.seen.facts.HostName)
}

func (s *scopeStep) Effects() changes.Effects {
	return changes.Effects{}
}

func (s *scopeStep) Done(ctx context.Context) (bool, error) {
	var given bool
	err := s.c.s.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM accounts.scopes sc JOIN live.machines m ON m.id = sc.machine_id
		               WHERE m.system_uuid = $1 AND sc.person_id = $2 AND sc.level = 'whole')`,
		s.seen.facts.SystemUUID, s.c.p.RequestedBy).Scan(&given)
	return given, err
}

func (s *scopeStep) Do(ctx context.Context) error {
	_, err := s.c.s.db.Exec(ctx, `
		INSERT INTO accounts.scopes (person_id, machine_id, level, given_at)
		SELECT $2, id, 'whole', $3 FROM live.machines WHERE system_uuid = $1
		ON CONFLICT (person_id, machine_id) DO UPDATE SET level = 'whole', given_at = EXCLUDED.given_at`,
		s.seen.facts.SystemUUID, s.c.p.RequestedBy, s.c.s.now())
	return err
}

func (s *scopeStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s holds no whole scope on %s", s.name, s.seen.facts.HostName)
	}
	return err
}

// forgetStep deletes the given credentials, once Lanvoy's own account works.
type forgetStep struct {
	c *connect
}

func (s *forgetStep) Name() string {
	return "Forget the credentials given to connect the machine"
}

// Effects: forgotten credentials cannot be brought back.
func (s *forgetStep) Effects() changes.Effects {
	return changes.Effects{}
}

func (s *forgetStep) Done(ctx context.Context) (bool, error) {
	var kept bool
	err := s.c.s.db.QueryRow(ctx,
		"SELECT EXISTS (SELECT FROM engine.given_credentials WHERE handle = $1)", s.c.p.Credentials).Scan(&kept)
	return !kept, err
}

func (s *forgetStep) Do(ctx context.Context) error {
	return s.c.s.forget(ctx, s.c.p.Credentials)
}

func (s *forgetStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("the given credentials are still kept")
	}
	return err
}

// publicKey returns the public half of Lanvoy's key for a machine, as an
// authorized_keys line.
func (s *Service) publicKey(ctx context.Context, machineID int64) ([]byte, error) {
	var sealed []byte
	if err := s.db.QueryRow(ctx,
		"SELECT private_key FROM live.machine_access WHERE machine_id = $1", machineID).Scan(&sealed); err != nil {
		return nil, fmt.Errorf("read Lanvoy's key for machine %d: %w", machineID, err)
	}
	key, err := s.box.Open(sealed, keyPlace(machineID))
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return nil, err
	}
	return ssh.MarshalAuthorizedKey(signer.PublicKey()), nil
}
