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

// sight is what connecting finds at the address, and the machine Lanvoy
// knows through its management interface alone that it is, if any.
type sight struct {
	facts   Facts
	hostKey ssh.PublicKey
	joins   *Machine
	match   identityMatch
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
		steps = append(steps, &scopeStep{s: c.s, person: c.p.RequestedBy, name: name, machine: seen.facts.HostName,
			find: func(ctx context.Context) (int64, error) {
				m, err := c.s.recorded(ctx, seen)
				if errors.Is(err, ErrNoMachine) {
					return 0, nil
				}
				return m.ID, err
			}})
	}
	return append(steps, &forgetStep{s: c.s, handle: c.p.Credentials, what: "the machine"}), nil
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
	seen := sight{facts: facts, hostKey: m.HostKey()}
	if Container(facts.Virtualization) {
		guest, err := c.s.containerGuest(ctx, facts)
		if err != nil {
			return sight{}, err
		}
		seen.joins, seen.match = &guest, byMAC
		return seen, nil
	}
	joins, match, found, err := c.s.matchMachine(ctx, facts.SystemUUID, facts.SerialNumber, true)
	if err != nil {
		return sight{}, err
	}
	if found {
		seen.joins, seen.match = &joins, match
	}
	return seen, nil
}

// recordStep records the machine, with a key of Lanvoy's own for it and the
// host key it showed. A machine Lanvoy knows through its management
// interface alone gains its operating system.
type recordStep struct {
	c    *connect
	seen sight
}

func (s *recordStep) Name() string {
	identity := ""
	if s.seen.facts.SystemUUID != "" {
		identity = " (" + s.seen.facts.SystemUUID + ")"
	}
	name := fmt.Sprintf("Record the machine %s%s at %s, host key %s",
		s.seen.facts.HostName, identity, s.c.p.Address, sshconn.Fingerprint(s.seen.hostKey))
	switch j := s.seen.joins; {
	case j != nil && j.Cluster != nil && j.Cluster.Guest != nil:
		name += fmt.Sprintf(", as the %s %s of the cluster %s: its %s matches", j.Cluster.Guest.KindName(), j.HostName, j.Cluster.Name, s.seen.match)
	case j != nil:
		name += fmt.Sprintf(", as %s, which Lanvoy knows through its management interface: its %s matches", j.HostName, s.seen.match)
	}
	return name
}

func (s *recordStep) Effects() changes.Effects {
	return changes.Effects{}
}

func (s *recordStep) Done(ctx context.Context) (bool, error) {
	m, err := s.c.s.recorded(ctx, s.seen)
	if errors.Is(err, ErrNoMachine) {
		return false, nil
	}
	return err == nil && m.OSReached, err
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
	serial := ""
	if usableSerial(f.SerialNumber) {
		serial = f.SerialNumber
	}
	var id int64
	err = pgx.BeginFunc(ctx, s.c.s.db, func(tx pgx.Tx) error {
		if s.seen.joins != nil {
			// The machine keeps when Lanvoy first knew it; its system UUID
			// becomes the one its operating system reads, which every read
			// compares.
			id = s.seen.joins.ID
			if _, err := tx.Exec(ctx, `
				UPDATE live.machines
				SET system_uuid = coalesce(nullif($2::text, '')::uuid, system_uuid),
				    serial_number = CASE WHEN $3 <> '' THEN $3 ELSE serial_number END, address = $4, read_at = $5,
				    host_name = $6, distribution = $7, version = $8, kernel = $9, started_at = $10, time_zone = $11, boot_id = $12,
				    products = $13, local_users = $14, settings = $15, packages = $16, network = $17,
				    maker = CASE WHEN maker = '' THEN $18 ELSE maker END, model = CASE WHEN model = '' THEN $19 ELSE model END,
				    virtualization = $20, hardware = $21, services = $22, docker = $23, gone_at = NULL,
				    reachable = true, missed_reads = 0, read_error = ''
				WHERE id = $1`,
				id, f.SystemUUID, serial, s.c.p.Address, now,
				f.HostName, f.Distribution, f.Version, f.Kernel, f.StartedAt, f.TimeZone, f.BootID, f.Products, f.Users, f.Settings, f.Packages, f.Network,
				f.Maker, f.Model, f.Virtualization, f.Hardware, f.Services, f.Docker); err != nil {
				return err
			}
		} else if err := tx.QueryRow(ctx, `
			INSERT INTO live.machines (system_uuid, serial_number, address, state, connected_at, read_at, connected_by,
			                           host_name, distribution, version, kernel, started_at, time_zone, boot_id, products, local_users, settings, packages, network,
			                           maker, model, virtualization, hardware, services, docker)
			VALUES ($1, $2, $3, $4, $5, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24) RETURNING id`,
			f.SystemUUID, serial, s.c.p.Address, Observed, now, connectedBy,
			f.HostName, f.Distribution, f.Version, f.Kernel, f.StartedAt, f.TimeZone, f.BootID, f.Products, f.Users, f.Settings, f.Packages, f.Network,
			f.Maker, f.Model, f.Virtualization, f.Hardware, f.Services, f.Docker).Scan(&id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO live.machine_access (machine_id, username, private_key, host_key)
			VALUES ($1, $2, $3, $4)`,
			id, AccountName, s.c.s.box.Seal(pem.EncodeToMemory(block), keyPlace(id)),
			strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.seen.hostKey))))
		return err
	})
	if err != nil {
		return err
	}
	s.c.s.keepAssetOf(ctx, id)
	s.c.s.notify(id)
	return nil
}

func (s *recordStep) Check(ctx context.Context) error {
	_, err := s.c.s.recorded(ctx, s.seen)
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
	machine, err := s.c.s.recorded(ctx, s.seen)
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
	machine, err := s.c.s.recorded(ctx, s.seen)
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

// scopeStep gives the person who asked the whole scope on the machine a
// connection recorded, which find returns, or zero before it is recorded.
type scopeStep struct {
	s       *Service
	person  int64
	name    string
	machine string
	find    func(context.Context) (int64, error)
}

func (s *scopeStep) Name() string {
	return fmt.Sprintf("Give %s, who asked, the whole scope on %s", s.name, s.machine)
}

func (s *scopeStep) Effects() changes.Effects {
	return changes.Effects{}
}

func (s *scopeStep) Done(ctx context.Context) (bool, error) {
	id, err := s.find(ctx)
	if err != nil || id == 0 {
		return false, err
	}
	var given bool
	err = s.s.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM accounts.scopes WHERE machine_id = $1 AND person_id = $2 AND level = 'whole')`,
		id, s.person).Scan(&given)
	return given, err
}

func (s *scopeStep) Do(ctx context.Context) error {
	id, err := s.find(ctx)
	if err != nil {
		return err
	}
	if id == 0 {
		return fmt.Errorf("%s is not recorded", s.machine)
	}
	_, err = s.s.db.Exec(ctx, `
		INSERT INTO accounts.scopes (person_id, machine_id, level, given_at)
		VALUES ($2, $1, 'whole', $3)
		ON CONFLICT (person_id, machine_id) DO UPDATE SET level = 'whole', given_at = EXCLUDED.given_at`,
		id, s.person, s.s.now())
	return err
}

func (s *scopeStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s holds no whole scope on %s", s.name, s.machine)
	}
	return err
}

// forgetStep deletes the given credentials, once Lanvoy's own account works.
type forgetStep struct {
	s      *Service
	handle string
	// what the credentials were given to connect.
	what string
}

func (s *forgetStep) Name() string {
	return "Forget the credentials given to connect " + s.what
}

// Effects: forgotten credentials cannot be brought back.
func (s *forgetStep) Effects() changes.Effects {
	return changes.Effects{}
}

func (s *forgetStep) Done(ctx context.Context) (bool, error) {
	var kept bool
	err := s.s.db.QueryRow(ctx,
		"SELECT EXISTS (SELECT FROM engine.given_credentials WHERE handle = $1)", s.handle).Scan(&kept)
	return !kept, err
}

func (s *forgetStep) Do(ctx context.Context) error {
	return s.s.forget(ctx, s.handle)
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

// recorded returns the machine a connection records: the one it joins, or
// else the one with the system UUID it read.
func (s *Service) recorded(ctx context.Context, seen sight) (Machine, error) {
	if seen.joins != nil {
		return s.Machine(ctx, seen.joins.ID)
	}
	return s.machineByUUID(ctx, seen.facts.SystemUUID)
}

// containerGuest finds the container a read over SSH comes from, as
// design/concepts/model.md says: a container has no firmware of its own, so
// its cluster identifies it, by the MAC address it gave its card. A
// container no connected cluster holds is refused.
func (s *Service) containerGuest(ctx context.Context, facts Facts) (Machine, error) {
	if facts.Virtualization != "lxc" {
		return Machine{}, fmt.Errorf("%s runs in a %s container; Lanvoy connects a container only as an LXC guest of a Proxmox VE cluster it reads",
			facts.HostName, facts.Virtualization)
	}
	var macs []string
	if facts.Network != nil {
		for _, i := range facts.Network.Interfaces {
			if i.MAC != "" {
				macs = append(macs, strings.ToLower(i.MAC))
			}
		}
	}
	rows, err := s.db.Query(ctx, `
		SELECT id FROM live.machines
		WHERE guest_kind = 'lxc' AND gone_at IS NULL
		  AND EXISTS (SELECT FROM jsonb_array_elements(coalesce(guest->'cards', '[]')) c WHERE lower(c->>'mac') = ANY($1))
		ORDER BY id`, macs)
	if err != nil {
		return Machine{}, fmt.Errorf("find the container's cluster: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return Machine{}, fmt.Errorf("find the container's cluster: %w", err)
	}
	switch len(ids) {
	case 0:
		return Machine{}, fmt.Errorf("%s is an LXC container that no cluster Lanvoy reads holds; connect its cluster first", facts.HostName)
	case 1:
		return s.Machine(ctx, ids[0])
	}
	return Machine{}, fmt.Errorf("%s's MAC addresses are those of several containers Lanvoy reads, so it cannot tell which it is", facts.HostName)
}
