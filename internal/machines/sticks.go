package machines

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/boot"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/media"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// StickLifetime is how long a USB stick stays valid: from its making until
// an installation's run begins.
const StickLifetime = 24 * time.Hour

var (
	// ErrNoStick means Lanvoy knows no such USB stick.
	ErrNoStick = errors.New("no such USB stick")
	// ErrNotYourStick means someone other than the stick's maker asked for
	// its image, which carries its keys.
	ErrNotYourStick = errors.New("only the person who made a USB stick downloads it")
)

// stickServing is how a stick's boot image reaches Lanvoy: at Lanvoy's
// port, trusting the public key of its certificate. The reaches the
// image's call starts run in background.
type stickServing struct {
	background  context.Context
	port        int
	certificate func() (*x509.Certificate, error)
}

// UseSticks has the service make USB sticks whose image tells Lanvoy that it
// has started, at port, trusting the public key of certificate; the reaches
// that follow run in background. Set it before the service is used.
func (s *Service) UseSticks(background context.Context, port int, certificate func() (*x509.Certificate, error)) {
	s.sticks = &stickServing{background: background, port: port, certificate: certificate}
}

// Stick is a USB stick's copy of Lanvoy's boot image, made for one
// installation, as design/features/bare-metal.md describes.
type Stick struct {
	ID         int64
	MadeBy     int64
	MadeByName string
	MadeAt     time.Time
	ExpiresAt  time.Time
	Subnet     int64
	Address    netip.Addr
	// Machine is the machine it last started on, at StartedAt; zero until
	// then.
	Machine     int64
	MachineName string
	StartedAt   time.Time
	// UsedAt is when an installation's run began writing over it; EndedAt,
	// when it ended, used or past its time.
	UsedAt  time.Time
	EndedAt time.Time
}

// Waiting reports whether the stick may still start, and serve an
// installation.
func (k Stick) Waiting(now time.Time) bool {
	return k.EndedAt.IsZero() && k.UsedAt.IsZero() && now.Before(k.ExpiresAt)
}

// stickHolder names a stick as the plan holds its address.
func stickHolder(id int64) string { return fmt.Sprintf("USB stick %d", id) }

func stickPlace(id int64, what string) string { return fmt.Sprintf("the %s of USB stick %d", what, id) }

// when writes a time as the history and the images say it.
func when(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

const stickColumns = `id, made_by, (SELECT p.name FROM accounts.people p WHERE p.id = made_by), made_at, expires_at, subnet_id, address,
	coalesce(machine_id, 0), coalesce((SELECT m.host_name FROM live.machines m WHERE m.id = machine_id), ''),
	coalesce(started_at, 'epoch'), coalesce(used_at, 'epoch'), coalesce(ended_at, 'epoch')`

func scanStick(row pgx.Row) (Stick, error) {
	var k Stick
	err := row.Scan(&k.ID, &k.MadeBy, &k.MadeByName, &k.MadeAt, &k.ExpiresAt, &k.Subnet, &k.Address, &k.Machine, &k.MachineName,
		&k.StartedAt, &k.UsedAt, &k.EndedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Stick{}, ErrNoStick
	}
	for _, t := range []*time.Time{&k.StartedAt, &k.UsedAt, &k.EndedAt} {
		if t.Equal(time.Unix(0, 0)) {
			*t = time.Time{}
		}
	}
	return k, err
}

// Stick returns the stick with the given id.
func (s *Service) Stick(ctx context.Context, id int64) (Stick, error) {
	return scanStick(s.db.QueryRow(ctx, "SELECT "+stickColumns+" FROM live.sticks WHERE id = $1", id))
}

// Sticks returns the sticks still waiting, the newest first.
func (s *Service) Sticks(ctx context.Context) ([]Stick, error) {
	rows, err := s.db.Query(ctx, "SELECT "+stickColumns+` FROM live.sticks
		WHERE ended_at IS NULL AND used_at IS NULL AND expires_at > $1 ORDER BY id DESC`, s.now())
	if err != nil {
		return nil, fmt.Errorf("list the USB sticks: %w", err)
	}
	defer rows.Close()
	var sticks []Stick
	for rows.Next() {
		k, err := scanStick(rows)
		if err != nil {
			return nil, err
		}
		sticks = append(sticks, k)
	}
	return sticks, rows.Err()
}

// waitingStick returns the stick waiting on a machine, the last one that
// started there, if any.
func (s *Service) waitingStick(ctx context.Context, machine int64) (*Stick, error) {
	k, err := scanStick(s.db.QueryRow(ctx, "SELECT "+stickColumns+` FROM live.sticks
		WHERE machine_id = $1 AND ended_at IS NULL AND used_at IS NULL AND expires_at > $2 ORDER BY started_at DESC LIMIT 1`,
		machine, s.now()))
	if errors.Is(err, ErrNoStick) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &k, nil
}

// networkIn checks that address is one of subnet's that Lanvoy's boot image
// can take, and that the image reaches Lanvoy from there.
func (s *Service) networkIn(ctx context.Context, subnet int64, address netip.Addr) (bootNetwork, error) {
	if s.addresses == nil {
		return bootNetwork{}, errors.New("this Lanvoy keeps no address plan")
	}
	facts, err := s.addresses.SubnetFor(ctx, subnet)
	if err != nil {
		return bootNetwork{}, err
	}
	if !facts.Network.Contains(address) {
		return bootNetwork{}, fmt.Errorf("%s lies outside %s", address, facts.Network)
	}
	if facts.VLAN != 0 {
		return bootNetwork{}, fmt.Errorf("%s is VLAN %d's; Lanvoy's boot image takes untagged addresses alone", facts.Network, facts.VLAN)
	}
	lanvoy, err := media.LocalAddress(address)
	if err != nil {
		return bootNetwork{}, err
	}
	if !facts.Gateway.IsValid() && !facts.Network.Contains(lanvoy) {
		return bootNetwork{}, fmt.Errorf("%s has no gateway in the plan, and Lanvoy, at %s, is outside it", facts.Network, lanvoy)
	}
	return bootNetwork{Address: netip.PrefixFrom(address, facts.Network.Bits()), Gateway: facts.Gateway, Lanvoy: lanvoy, Subnet: facts}, nil
}

// MakeStick makes a USB stick for person at the next free address of
// subnet, which the plan holds for it until it ends.
func (s *Service) MakeStick(ctx context.Context, person, subnet int64) (Stick, error) {
	if s.sticks == nil {
		return Stick{}, errors.New("this Lanvoy makes no USB sticks")
	}
	if s.addresses == nil {
		return Stick{}, errors.New("this Lanvoy keeps no address plan")
	}
	address, err := s.addresses.Offer(ctx, subnet)
	if err != nil {
		return Stick{}, err
	}
	if _, err := s.networkIn(ctx, subnet, address); err != nil {
		return Stick{}, err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return Stick{}, err
	}
	token := hex.EncodeToString(secret)
	hash := sha256.Sum256([]byte(token))
	hostKey, err := boot.NewHostKey()
	if err != nil {
		return Stick{}, err
	}
	_, lanvoyKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return Stick{}, err
	}
	now := s.now()
	k := Stick{MadeBy: person, MadeAt: now, ExpiresAt: now.Add(s.stickLifetime), Subnet: subnet, Address: address}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO live.sticks (made_by, made_at, expires_at, subnet_id, address, token_hash)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
			person, k.MadeAt, k.ExpiresAt, subnet, address, hash[:]).Scan(&k.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE live.sticks SET token = $2, host_key = $3, lanvoy_key = $4 WHERE id = $1", k.ID,
			s.box.Seal([]byte(token), stickPlace(k.ID, "token")),
			s.box.Seal(pem.EncodeToMemory(mustBlock(hostKey)), stickPlace(k.ID, "host key")),
			s.box.Seal(pem.EncodeToMemory(mustBlock(lanvoyKey)), stickPlace(k.ID, "key for Lanvoy"))); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return Stick{}, fmt.Errorf("make the USB stick: %w", err)
	}
	// The plan holds the address once the stick is recorded, outside its
	// transaction, since the plan locks the subnet the stick names.
	if err := s.addresses.Hold(ctx, person, address, stickHolder(k.ID), "until "+when(k.ExpiresAt)); err != nil {
		_, _ = s.db.Exec(context.WithoutCancel(ctx), "DELETE FROM live.sticks WHERE id = $1", k.ID)
		return Stick{}, err
	}
	if err := s.stickEvent(ctx, s.db, k, 0, "made", fmt.Sprintf("at %s, valid until %s", address, when(k.ExpiresAt))); err != nil {
		return Stick{}, err
	}
	return k, nil
}

// stickKeys returns what a stick carries: its token, its host key, and
// Lanvoy's key into it.
func (s *Service) stickKeys(ctx context.Context, id int64) (token string, hostKey, lanvoyKey ed25519.PrivateKey, err error) {
	var sealed [3][]byte
	if err := s.db.QueryRow(ctx, "SELECT token, host_key, lanvoy_key FROM live.sticks WHERE id = $1", id).Scan(
		&sealed[0], &sealed[1], &sealed[2]); err != nil {
		return "", nil, nil, fmt.Errorf("read the USB stick's keys: %w", err)
	}
	if sealed[0] == nil {
		return "", nil, nil, fmt.Errorf("USB stick %d has ended, and its keys with it", id)
	}
	opened := [3][]byte{}
	for i, what := range []string{"token", "host key", "key for Lanvoy"} {
		if opened[i], err = s.box.Open(sealed[i], stickPlace(id, what)); err != nil {
			return "", nil, nil, fmt.Errorf("open the %s of USB stick %d: %w", what, id, err)
		}
	}
	keys := [2]ed25519.PrivateKey{}
	for i, block := range opened[1:] {
		raw, err := ssh.ParseRawPrivateKey(block)
		if err != nil {
			return "", nil, nil, err
		}
		key, ok := raw.(*ed25519.PrivateKey)
		if !ok {
			return "", nil, nil, errors.New("a USB stick's key is no Ed25519 key")
		}
		keys[i] = *key
	}
	return string(opened[0]), keys[0], keys[1], nil
}

// StickImage writes the image of a stick still waiting, for person, who made
// it, to a file of its own, and returns its path; remove returns the file.
func (s *Service) StickImage(ctx context.Context, person, id int64) (path string, remove func(), err error) {
	k, err := s.Stick(ctx, id)
	if err != nil {
		return "", nil, err
	}
	switch {
	case k.MadeBy != person:
		return "", nil, ErrNotYourStick
	case !k.Waiting(s.now()):
		return "", nil, fmt.Errorf("USB stick %d has ended; make another", id)
	case s.sticks == nil:
		return "", nil, errors.New("this Lanvoy makes no USB sticks")
	}
	token, hostKey, lanvoyKey, err := s.stickKeys(ctx, id)
	if err != nil {
		return "", nil, err
	}
	n, err := s.networkIn(ctx, k.Subnet, k.Address)
	if err != nil {
		return "", nil, err
	}
	cert, err := s.sticks.certificate()
	if err != nil {
		return "", nil, fmt.Errorf("read Lanvoy's certificate: %w", err)
	}
	lanvoyPublic, err := ssh.NewPublicKey(lanvoyKey.Public())
	if err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp("", "lanvoy-stick-*")
	if err != nil {
		return "", nil, err
	}
	remove = func() { _ = os.RemoveAll(dir) }
	path = filepath.Join(dir, fmt.Sprintf("lanvoy-stick-%d.img", id))
	if err := boot.Write(s.bootImage, path, boot.Settings{
		Address: n.Address, Gateway: n.Gateway, Lanvoy: n.Lanvoy, HostKey: hostKey, AuthorizedKey: lanvoyPublic,
		Token: token, Port: s.sticks.port, Pin: boot.PinOf(cert),
	}); err != nil {
		remove()
		return "", nil, err
	}
	if err := s.stickEvent(ctx, s.db, k, 0, "downloaded", ""); err != nil {
		remove()
		return "", nil, err
	}
	return path, remove, nil
}

// Announce answers a stick's boot image, which tells Lanvoy it has started
// with token: a stick still waiting is accepted, and Lanvoy reaches its
// image in the background; any other is refused, with the reason the image
// shows.
func (s *Service) Announce(ctx context.Context, token string) (refusal string, err error) {
	if s.sticks == nil {
		return "", errors.New("this Lanvoy makes no USB sticks")
	}
	hash := sha256.Sum256([]byte(token))
	k, err := scanStick(s.db.QueryRow(ctx, "SELECT "+stickColumns+" FROM live.sticks WHERE token_hash = $1", hash[:]))
	if errors.Is(err, ErrNoStick) {
		return "Lanvoy knows no such USB stick; download another from Lanvoy", nil
	}
	if err != nil {
		return "", err
	}
	switch {
	case !k.UsedAt.IsZero():
		refusal = "this USB stick was used already, on " + when(k.UsedAt) + "; download another from Lanvoy"
	case !k.Waiting(s.now()):
		refusal = "this USB stick expired on " + when(k.ExpiresAt) + "; download another from Lanvoy"
	}
	if refusal != "" {
		return refusal, s.stickEvent(ctx, s.db, k, k.Machine, "refused", fmt.Sprintf("at %s: %s", k.Address, refusal))
	}
	if _, busy := s.stickReaches.LoadOrStore(k.ID, true); !busy {
		go func() {
			defer s.stickReaches.Delete(k.ID)
			s.reachStick(s.sticks.background, k)
		}()
	}
	return "", nil
}

// dialStick signs in to a stick's boot image, trusting its host key alone.
func (s *Service) dialStick(ctx context.Context, k Stick) (sshconn.Machine, error) {
	_, hostKey, lanvoyKey, err := s.stickKeys(ctx, k.ID)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		return nil, err
	}
	m, err := s.dialer.Dial(ctx, k.Address.String(), "root", sshconn.Auth{PrivateKey: pem.EncodeToMemory(mustBlock(lanvoyKey))}, signer.PublicKey())
	if errors.Is(err, sshconn.ErrHostKeyChanged) {
		return nil, fmt.Errorf("another system answers at %s, not USB stick %d's boot image", k.Address, k.ID)
	}
	if err != nil {
		return nil, fmt.Errorf("reach USB stick %d's boot image at %s: %w", k.ID, k.Address, err)
	}
	return m, nil
}

// reachStick reaches a stick's boot image once it has told Lanvoy it
// started, reads its machine, identifies it, and keeps the inspection.
func (s *Service) reachStick(ctx context.Context, k Stick) {
	ctx, cancel := context.WithTimeout(ctx, s.bootTimeout)
	defer cancel()
	report, err := s.readStick(ctx, k)
	if err != nil {
		slog.Error("reaching a USB stick", "stick", k.ID, "error", err)
		_ = s.stickEvent(ctx, s.db, k, 0, "started", "Lanvoy could not read the machine: "+err.Error())
		return
	}
	id, name, err := s.identify(ctx, report)
	if err == nil {
		err = s.recordInspection(ctx, id, report)
	}
	if err == nil {
		_, err = s.db.Exec(ctx, "UPDATE live.sticks SET machine_id = $2, started_at = $3 WHERE id = $1", k.ID, id, s.now())
	}
	if err != nil {
		slog.Error("recording a USB stick's start", "stick", k.ID, "error", err)
		return
	}
	_ = s.stickEvent(ctx, s.db, k, id, "started", "on "+name)
	s.notify(id)
}

// readStick reads a stick's machine through its boot image, waiting for it
// as it starts.
func (s *Service) readStick(ctx context.Context, k Stick) (boot.Report, error) {
	_, hostKey, lanvoyKey, err := s.stickKeys(ctx, k.ID)
	if err != nil {
		return boot.Report{}, err
	}
	signer, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		return boot.Report{}, err
	}
	return boot.Reach(ctx, s.dialer, k.Address.String(), signer.PublicKey(), pem.EncodeToMemory(mustBlock(lanvoyKey)))
}

// identify finds the machine a boot image reads, by its system UUID in any
// byte order, or brings it into the model, observed, named by its serial
// number. A machine that enters this way is in no one's scope.
func (s *Service) identify(ctx context.Context, r boot.Report) (id int64, name string, err error) {
	// A machine gone comes back.
	err = s.db.QueryRow(ctx, `
		UPDATE live.machines SET gone_at = NULL
		WHERE id = (SELECT id FROM live.machines WHERE lower(system_uuid::text) = ANY($1) ORDER BY id LIMIT 1)
		RETURNING id, host_name`,
		uuidSpellings(strings.ToLower(r.UUID))).Scan(&id, &name)
	if !errors.Is(err, pgx.ErrNoRows) {
		return id, name, err
	}
	serial := ""
	if usableSerial(r.SerialNumber) {
		serial = r.SerialNumber
	}
	name = label(management.Identity{UUID: r.UUID, SerialNumber: serial})
	err = s.db.QueryRow(ctx, `
		INSERT INTO live.machines (system_uuid, serial_number, address, state, connected_at, host_name, distribution, version, kernel, time_zone,
		                           maker, model)
		VALUES ($1, $2, '', $3, $4, $5, '', '', '', '', $6, $7) RETURNING id`,
		r.UUID, serial, Observed, s.now(), name, strings.TrimSpace(r.Manufacturer), strings.TrimSpace(r.Model)).Scan(&id)
	if err != nil {
		return 0, "", fmt.Errorf("bring the machine into the model: %w", err)
	}
	return id, name, nil
}

// endStick ends a stick: its keys are forgotten, and an event, if any, says
// why. A stick that served no installation gives its address back to the
// plan.
func (s *Service) endStick(ctx context.Context, k Stick, event, detail string) error {
	if k.UsedAt.IsZero() && s.addresses != nil {
		if err := s.addresses.Release(ctx, k.MadeBy, k.Address, stickHolder(k.ID)); err != nil {
			return err
		}
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE live.sticks SET ended_at = $2, token = NULL, host_key = NULL, lanvoy_key = NULL
			WHERE id = $1 AND ended_at IS NULL`, k.ID, s.now())
		if err != nil || tag.RowsAffected() == 0 || event == "" {
			return err
		}
		return s.stickEvent(ctx, tx, k, k.Machine, event, detail)
	})
}

// EndExpiredSticks ends the sticks past their time that served no
// installation: a boot image still waiting on one switches its machine off.
func (s *Service) EndExpiredSticks(ctx context.Context) error {
	rows, err := s.db.Query(ctx, "SELECT "+stickColumns+` FROM live.sticks
		WHERE ended_at IS NULL AND used_at IS NULL AND expires_at <= $1`, s.now())
	if err != nil {
		return err
	}
	var expired []Stick
	for rows.Next() {
		k, err := scanStick(rows)
		if err != nil {
			rows.Close()
			return err
		}
		expired = append(expired, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, k := range expired {
		detail := "its address back to the plan"
		if k.Machine != 0 && s.switchOffStick(ctx, k) {
			detail += "; the machine it waited on switched off"
		}
		errs = append(errs, s.endStick(ctx, k, "expired", detail))
	}
	return errors.Join(errs...)
}

// switchOffStick switches off the machine a stick's boot image waits on, if
// it answers, and reports whether it did.
func (s *Service) switchOffStick(ctx context.Context, k Stick) bool {
	ctx, cancel := context.WithTimeout(ctx, s.readTimeout)
	defer cancel()
	m, err := s.dialStick(ctx, k)
	if err != nil {
		return false
	}
	defer func() { _ = m.Close() }()
	_, err = m.Run(ctx, "systemctl --no-block poweroff", nil)
	return err == nil
}

// stickEvent enters what became of a stick in the history, under the person
// who made it.
func (s *Service) stickEvent(ctx context.Context, db execer, k Stick, machine int64, event, detail string) error {
	var m *int64
	if machine != 0 {
		m = &machine
	}
	_, err := db.Exec(ctx, `
		INSERT INTO history.stick_events (recorded_at, stick_id, person_id, machine_id, event, detail)
		VALUES ($1, $2, $3, $4, $5, $6)`, s.now(), k.ID, k.MadeBy, m, event, detail)
	if err != nil {
		return fmt.Errorf("record what became of the USB stick: %w", err)
	}
	return nil
}
