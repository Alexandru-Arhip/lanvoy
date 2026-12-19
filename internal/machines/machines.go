// Package machines holds the machines Lanvoy manages and the work of the SSH
// and Redfish connectors on them, as design/concepts/model.md,
// design/features/operating-systems.md and design/features/bare-metal.md
// describe. A machine reached both ways is one machine.
//
// Each connector provides the five parts design/architecture.md lists:
// identity, the system UUID and the serial number; observation, what read
// returns, and what the management interface reports; relations, none for a
// lone machine; steps; and their effects.
package machines

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/boot"
	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/install"
	"github.com/Alexandru-Arhip/lanvoy/internal/media"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

const (
	// AccountName is Lanvoy's own account on every machine, which serves
	// Lanvoy's steps only.
	AccountName = "lanvoy"

	// CredentialsLifetime is how long given credentials wait for the change
	// that connects a machine with them.
	CredentialsLifetime = 24 * time.Hour
)

var (
	// ErrCredentialsGone means the credentials given to connect a machine
	// were used up or waited too long.
	ErrCredentialsGone = errors.New("the credentials given to connect the machine are gone; preview the connection again")

	// ErrNoMachine means no machine has the given id.
	ErrNoMachine = errors.New("no such machine")
)

// Service holds the machines and does the SSH connector's work on them.
type Service struct {
	db     *pgxpool.Pool
	box    *secrets.Box
	dialer sshconn.Dialer
	now    func() time.Time

	// How often and how long Observe reads; tests shorten them.
	readInterval time.Duration
	readTimeout  time.Duration
	// How long a restart may take, and how often Lanvoy looks whether it
	// answers; tests shorten them.
	restartTimeout time.Duration
	restartPoll    time.Duration
	// How long a machine may take to switch its power, and how often Lanvoy
	// looks; tests shorten them.
	powerTimeout time.Duration
	powerPoll    time.Duration
	// The network timer, how long Lanvoy waits before reaching the machine
	// on new settings, how early it confirms them before the timer ends,
	// how long past the timer it looks whether the machine came back, how
	// often it tries, and how long each try may take; tests shorten them.
	netTimer, netSettle, netMargin, netGrace, netPoll, netTry time.Duration
	// addresses are the plan's, for network changes; nil until set.
	addresses Addresses
	// releases are the catalog's; tests change them.
	releases []catalog.Release
	// dns checks the records machines need and gives their subnet's DNS
	// servers; nil until set.
	dns DNSChecks

	notified func(machineID int64)
	// round runs after each round of reads.
	round func(context.Context)
	// pendingWork works out pending updates beside the reads; pendingBusy
	// holds the machines it is working on.
	pendingWork sync.WaitGroup
	pendingBusy sync.Map
	// hardwareBusy holds the machines whose hardware is being read beside
	// the reads; hardwareTried, when each was last tried.
	hardwareBusy  sync.Map
	hardwareTried sync.Map
	// sensorDefinitions holds, per machine, the sensors its IPMI interface
	// defined at the last full read, which each round reads.
	sensorDefinitions sync.Map
	// flags raises what a machine owes; nil leaves it unflagged.
	flags *flags.Service
	// terminalAuthority returns the public key of the authority adopted
	// machines trust for terminals; nil skips it.
	terminalAuthority func(context.Context) (string, error)
	// media serves copies of images to management interfaces; nil until
	// set. bootImage is Lanvoy's boot image, and bootTimeout bounds a
	// start from it; tests change them.
	media       *media.Server
	bootImage   string
	bootTimeout time.Duration
	// images are the catalog's; nil until set. installTimeout bounds an
	// installation and installPoll paces its waits; tests shorten them.
	images                      Images
	installTimeout, installPoll time.Duration
	// writeInstaller writes the copy of an installer with its answer;
	// tests read the answer back from it.
	writeInstaller func(ctx context.Context, src, dst string, a install.Answer) error
	// consoleHolders says, per machine, what of Lanvoy's own holds its
	// console, as an installation does.
	consoleHolders sync.Map
	// reckonedAt holds, per cluster, when its room was last reckoned and
	// what it held then.
	reckonedAt sync.Map

	// sticks are how a USB stick's boot image reaches Lanvoy; nil until
	// set. stickLifetime bounds a stick, which tests shorten.
	sticks        *stickServing
	stickLifetime time.Duration
	// wipePoll is how often a wipe reads where it stands; tests shorten it.
	wipePoll time.Duration
	// stickReaches holds the sticks Lanvoy is reaching, one reach each.
	stickReaches sync.Map
	// assets keeps the asset of every physical machine; nil until set.
	assets Assets

	// clusterNotified is called whenever the service records something
	// about a cluster; nil for none. kubernetesNotified, about a Kubernetes
	// cluster.
	clusterNotified    func(clusterID int64)
	kubernetesNotified func(clusterID int64)
	// clusterAddress maps a member's address to where its API answers;
	// tests point it at a pretend cluster. Nil leaves it as it is.
	clusterAddress func(address string) string
	// joinTimeout bounds how long a cluster takes to list a member it
	// created or joined, holding its majority, and joinPoll paces the
	// look; tests shorten them.
	joinTimeout, joinPoll time.Duration
	// guestTimeout bounds a guest's first boot, until Lanvoy signs in and
	// cloud-init has finished, and guestPoll paces the waits; tests shorten
	// them. writeSeed writes a virtual machine's seed for cloud-init, as an
	// ISO image; tests read the files back from it.
	guestTimeout, guestPoll time.Duration
	writeSeed               func(ctx context.Context, files map[string][]byte, dst string) error
	// storageWait bounds how long a member takes to report a new storage
	// active. rebuildPoll paces the reads of a pool's rebuild, which fails
	// once it has not advanced for rebuildStall. Tests shorten them.
	storageWait, rebuildPoll, rebuildStall time.Duration
	// backupAddress maps a backup server's address to where its API
	// answers; tests point it at a pretend server. Nil leaves it as it is.
	// backupTaskPoll paces the waits for its tasks; zero for the client's
	// own.
	backupAddress  func(address string) string
	backupTaskPoll time.Duration
	// foreignTasks are the backup tasks of members, by UPID, that no job
	// of Lanvoy's ran, so their logs are read once.
	foreignTasks sync.Map
	// serviceSettle is how long a restarted daemon or container must keep
	// running, and healthPoll how often Lanvoy asks whether a restarted
	// container is healthy; tests shorten them.
	serviceSettle time.Duration
	healthPoll    time.Duration
	// rolloutPoll is how often Lanvoy reads a workload's rollout, and
	// rolloutStall how long it may go without progress; tests shorten them.
	rolloutPoll  time.Duration
	rolloutStall time.Duration
}

// UseFlags has the service flag the accounts work a machine owes. Set it
// before the service is used.
func (s *Service) UseFlags(fl *flags.Service) {
	s.flags = fl
}

// OnMachine has the service call f whenever it records something about a
// machine, for live state. Set it before the service is used.
func (s *Service) OnMachine(f func(machineID int64)) {
	s.notified = f
}

func (s *Service) notify(machineID int64) {
	if s.notified != nil {
		s.notified(machineID)
	}
}

// New returns a Service that keeps its record in db, connected as the core's
// role, encrypts secrets with box, and reaches machines through dialer.
func New(db *pgxpool.Pool, box *secrets.Box, dialer sshconn.Dialer) *Service {
	return &Service{
		db: db, box: box, dialer: dialer, now: time.Now,
		readInterval: ReadInterval, readTimeout: ReadTimeout,
		restartTimeout: restartTimeout, restartPoll: 5 * time.Second,
		powerTimeout: powerTimeout, powerPoll: 5 * time.Second,
		bootImage: boot.ImagePath, bootTimeout: bootImageTimeout,
		installTimeout: installTimeout, installPoll: installPoll, writeInstaller: install.Write,
		stickLifetime: StickLifetime, wipePoll: wipePoll,
		releases: catalog.Releases,
		netTimer: RevertAfter, netSettle: 5 * time.Second, netMargin: 10 * time.Second,
		netGrace: time.Minute, netPoll: 3 * time.Second, netTry: 15 * time.Second,
		joinTimeout: 2 * time.Minute, joinPoll: 5 * time.Second,
		guestTimeout: guestTimeout, guestPoll: 5 * time.Second, writeSeed: writeSeedISO,
		storageWait: time.Minute, rebuildPoll: 10 * time.Second, rebuildStall: 30 * time.Minute,
		serviceSettle: defaultServiceSettle, healthPoll: defaultHealthPoll,
		rolloutPoll: defaultRolloutPoll, rolloutStall: defaultRolloutStall,
	}
}

// Kinds returns the actions this package provides, for the change engine.
func (s *Service) Kinds() map[string]changes.Kind {
	return map[string]changes.Kind{
		ConnectKind:           s.connectAction,
		ConnectInterfaceKind:  s.connectInterfaceAction,
		ConnectClusterKind:    s.connectClusterAction,
		ConnectKubernetesKind: s.connectKubernetesAction,
		FormClusterKind:       s.formClusterAction,
		AddMemberKind:         s.addMemberAction,
		RemoveMemberKind:      s.removeMemberAction,
		CreateGuestKind:       s.createGuestAction,
		ChangeGuestKind:       s.changeGuestAction,
		DeleteGuestKind:       s.deleteGuestAction,
		CloneGuestKind:        s.cloneGuestAction,
		SnapshotGuestKind:     s.snapshotGuestAction,
		RollbackGuestKind:     s.rollbackGuestAction,
		DeleteSnapshotKind:    s.deleteSnapshotAction,
		MigrateGuestKind:      s.migrateGuestAction,
		MaintainMemberKind:    s.maintainMemberAction,
		ReturnMemberKind:      s.returnMemberAction,
		UpdateClusterKind:     s.updateClusterAction,
		CreatePoolKind:        s.createPoolAction,
		AddPoolKind:           s.addPoolAction,
		ReplaceDiskKind:       s.replaceDiskAction,
		DestroyPoolKind:       s.destroyPoolAction,
		EmergencyKeysKind:     s.emergencyKeysAction,
		AdoptKind:             s.adoptAction,
		RemoveKind:            s.removeAction,
		TimeZoneKind:          s.timeZoneAction,

		CreateLocalUserKind: s.createLocalUserAction,
		LocalUserKeysKind:   s.localUserKeysAction,
		RemoveLocalUserKind: s.removeLocalUserAction,

		RenameKind:      s.renameAction,
		TimeServersKind: s.timeServersAction,
		ConsoleKind:     s.consoleAction,
		PackagesKind:    s.packagesAction,
		UpdatesKind:     s.updatesAction,
		RestartKind:     s.restartAction,

		RestartServiceKind:   s.restartServiceAction,
		RestartContainerKind: s.restartContainerAction,
		RestartStackKind:     s.restartStackAction,
		RestartWorkloadKind:  s.restartWorkloadAction,

		InspectKind:  s.inspectAction,
		InstallKind:  s.installAction,
		WipeKind:     s.wipeAction,
		PowerOnKind:  s.powerOnAction,
		ShutDownKind: s.shutDownAction,
		ForceOffKind: s.forceOffAction,

		ConfigureNetworkKind: s.configureNetworkAction,
		RemoveNetworkKind:    s.removeNetworkAction,
		ResolversKind:        s.resolversAction,

		ConnectBackupServerKind: s.connectBackupServerAction,
		AttachBackupServerKind:  s.attachBackupServerAction,
		SetBackupJobKind:        s.setBackupJobAction,
		DeleteBackupJobKind:     s.deleteBackupJobAction,
		BackUpNowKind:           s.backUpNowAction,
		SetRetentionKind:        s.setRetentionAction,
		RestoreGuestKind:        s.restoreGuestAction,
		RestoreAsNewKind:        s.restoreAsNewAction,
	}
}

// Credentials are what a person gives Lanvoy to connect a machine: an
// account that is root or may use sudo without a password, with its password
// or private key.
type Credentials struct {
	Username   string `json:"username"`
	Password   string `json:"password,omitempty"`
	PrivateKey []byte `json:"private_key,omitempty"`
}

func (c Credentials) auth() sshconn.Auth {
	return sshconn.Auth{Password: c.Password, PrivateKey: c.PrivateKey}
}

// GiveCredentials keeps credentials, encrypted, for the change that connects
// a machine with them, and returns the handle that change names. They never
// enter the change itself, which is history.
func (s *Service) GiveCredentials(ctx context.Context, c Credentials) (string, error) {
	if c.Username == "" || (c.Password == "" && len(c.PrivateKey) == 0) {
		return "", errors.New("credentials need a user name and a password or a private key")
	}
	if len(c.PrivateKey) > 0 {
		if _, err := ssh.ParsePrivateKey(c.PrivateKey); err != nil {
			return "", fmt.Errorf("read the private key: %w", err)
		}
	}
	plain, err := json.Marshal(c) //nolint:gosec // Sealed at once; never kept in plain text.
	if err != nil {
		return "", err
	}
	handle := newHandle()
	_, err = s.db.Exec(ctx,
		"INSERT INTO engine.given_credentials (handle, secret, given_at) VALUES ($1, $2, $3)",
		handle, s.box.Seal(plain, credentialsPlace(handle)), s.now())
	if err != nil {
		return "", fmt.Errorf("keep the credentials: %w", err)
	}
	return handle, nil
}

// credentials returns the credentials kept under handle, unless they are gone.
func (s *Service) credentials(ctx context.Context, handle string) (Credentials, bool, error) {
	var sealed []byte
	var givenAt time.Time
	err := s.db.QueryRow(ctx,
		"SELECT secret, given_at FROM engine.given_credentials WHERE handle = $1", handle).Scan(&sealed, &givenAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Credentials{}, false, nil
	}
	if err != nil {
		return Credentials{}, false, fmt.Errorf("read the given credentials: %w", err)
	}
	if s.now().Sub(givenAt) >= CredentialsLifetime {
		return Credentials{}, false, s.forget(ctx, handle)
	}
	plain, err := s.box.Open(sealed, credentialsPlace(handle))
	if err != nil {
		return Credentials{}, false, fmt.Errorf("the given credentials: %w", err)
	}
	var c Credentials
	if err := json.Unmarshal(plain, &c); err != nil {
		return Credentials{}, false, fmt.Errorf("read the given credentials: %w", err)
	}
	return c, true, nil
}

// forget deletes the credentials kept under handle.
func (s *Service) forget(ctx context.Context, handle string) error {
	if _, err := s.db.Exec(ctx, "DELETE FROM engine.given_credentials WHERE handle = $1", handle); err != nil {
		return fmt.Errorf("forget the given credentials: %w", err)
	}
	return nil
}

// ForgetExpiredCredentials deletes the credentials that waited longer than
// CredentialsLifetime.
func (s *Service) ForgetExpiredCredentials(ctx context.Context) error {
	_, err := s.db.Exec(ctx, "DELETE FROM engine.given_credentials WHERE given_at <= $1", s.now().Add(-CredentialsLifetime))
	return err
}

// State is how far Lanvoy may act on a machine.
type State string

// The machine states of design/concepts/model.md.
const (
	Observed State = "observed"
	Adopted  State = "adopted"
	Built    State = "built"
)

// Machine is a machine as the record holds it. Its facts are the last ones
// read from its operating system, at ReadAt; an unreachable machine keeps
// them, so old data is never shown as current.
//
// Lanvoy reaches a machine through its operating system, over SSH, through
// its management interface, or both, as design/concepts/model.md says. A
// machine known through its interface alone has no address and no facts
// beyond its host name, which is the label Lanvoy gives it, and its system
// UUID and serial number; its ReadAt is zero.
type Machine struct {
	ID          int64
	Address     string
	State       State
	ConnectedAt time.Time
	ReadAt      time.Time
	Facts

	// OSReached: Lanvoy reaches its operating system over SSH.
	OSReached bool
	// Management is its management interface; nil without one.
	Management *ManagementInterface
	// Inspection is what Lanvoy's boot image last read of it; nil until
	// inspected.
	Inspection *Inspection
	// WaitingStick is the USB stick whose boot image waits on it, for an
	// installation; nil without one.
	WaitingStick *Stick
	// WipedAt is when its disks were last wiped, by the change WipedBy;
	// zero for a machine never wiped.
	WipedAt time.Time
	WipedBy int64

	Reachable   bool
	MissedReads int
	ReadError   string

	// ApprovalForEveryChange: every change reaching the machine needs
	// approval, not only risky ones.
	ApprovalForEveryChange bool

	// Updates are what the record holds of its updates; nil until read.
	Updates *Updates

	// Answered is the identity it answered with through Lanvoy's own
	// account once that no longer matched, until an engineer confirms it
	// is the same machine; nil without one.
	Answered *AnsweredIdentity
	// GoneAt is when it left the model, and GoneWhy why, as its history
	// says; zero and empty while it is in it.
	GoneAt  time.Time
	GoneWhy string

	// Cluster is how it belongs to a cluster, as a member or a guest; nil
	// for neither.
	Cluster *ClusterPart
}

// AnsweredIdentity is an identity a machine answered with through Lanvoy's
// own account, other than its own: Through says where, "its system" or "its
// management interface". A management interface reports no serial number
// each round.
type AnsweredIdentity struct {
	UUID         string
	SerialNumber string
	Through      string
}

// Physical reports whether a machine is physical: it has a management
// interface, its system reports running on no hypervisor, or Lanvoy's boot
// image read it, which starts on hardware alone.
func (m Machine) Physical() bool {
	return m.Management != nil || m.Virtualization == "none" || m.Inspection != nil
}

// Machines returns every connected machine, leaving out those gone.
func (s *Service) Machines(ctx context.Context) ([]Machine, error) {
	rows, err := s.db.Query(ctx, "SELECT id FROM live.machines WHERE gone_at IS NULL ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("list the machines: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("list the machines: %w", err)
	}
	machines := make([]Machine, 0, len(ids))
	for _, id := range ids {
		m, err := s.Machine(ctx, id)
		if err != nil {
			return nil, err
		}
		machines = append(machines, m)
	}
	return machines, nil
}

// Machine returns the machine with the given id.
func (s *Service) Machine(ctx context.Context, id int64) (Machine, error) {
	return s.machineWhere(ctx, "id = $1", id)
}

// machineByUUID returns the machine with the given system UUID.
func (s *Service) machineByUUID(ctx context.Context, systemUUID string) (Machine, error) {
	return s.machineWhere(ctx, "system_uuid = $1", systemUUID)
}

// machineAt returns the machine most recently connected at address.
func (s *Service) machineAt(ctx context.Context, address string) (Machine, error) {
	return s.machineWhere(ctx, "address = $1 ORDER BY connected_at DESC LIMIT 1", address)
}

func (s *Service) machineWhere(ctx context.Context, where string, arg any) (Machine, error) {
	var m Machine
	var local []string
	var readAt, startedAt, wipedAt, goneAt *time.Time
	var answeredUUID *string
	var answeredSerial, goneWhy string
	err := s.db.QueryRow(ctx, `
		SELECT id, coalesce(system_uuid::text, ''), serial_number, address, state, connected_at, read_at,
		       host_name, distribution, version, kernel, started_at, time_zone, boot_id, products, local_users, settings, packages, updates, network,
		       reachable, missed_reads, read_error, approval_for_every_change, wiped_at, coalesce(wiped_by, 0),
		       ARRAY(SELECT username FROM live.local_users u WHERE u.machine_id = live.machines.id),
		       EXISTS (SELECT FROM live.machine_access a WHERE a.machine_id = live.machines.id),
		       maker, model, virtualization, hardware, answered_uuid::text, answered_serial, gone_at, services, docker,
		       coalesce((SELECT reason FROM history.machine_departures d WHERE d.machine_id = live.machines.id ORDER BY d.id DESC LIMIT 1), '')
		FROM live.machines WHERE `+where, arg).Scan(
		&m.ID, &m.SystemUUID, &m.SerialNumber, &m.Address, &m.State, &m.ConnectedAt, &readAt,
		&m.HostName, &m.Distribution, &m.Version, &m.Kernel, &startedAt, &m.TimeZone, &m.BootID, &m.Products, &m.Users, &m.Settings, &m.Packages, &m.Updates, &m.Network,
		&m.Reachable, &m.MissedReads, &m.ReadError, &m.ApprovalForEveryChange, &wipedAt, &m.WipedBy, &local, &m.OSReached,
		&m.Maker, &m.Model, &m.Virtualization, &m.Hardware, &answeredUUID, &answeredSerial, &goneAt, &m.Services, &m.Docker, &goneWhy)
	if errors.Is(err, pgx.ErrNoRows) {
		return Machine{}, ErrNoMachine
	}
	if err != nil {
		return Machine{}, fmt.Errorf("read the machine: %w", err)
	}
	if readAt != nil {
		m.ReadAt = *readAt
	}
	if startedAt != nil {
		m.StartedAt = *startedAt
	}
	if wipedAt != nil {
		m.WipedAt = *wipedAt
	}
	if goneAt != nil {
		m.GoneAt, m.GoneWhy = *goneAt, goneWhy
	}
	for i := range m.Users {
		m.Users[i].Local = slices.Contains(local, m.Users[i].Name)
	}
	if m.Management, err = s.machineInterface(ctx, m.ID); err != nil {
		return Machine{}, err
	}
	if m.Inspection, err = s.Inspection(ctx, m.ID); err != nil {
		return Machine{}, err
	}
	if m.WaitingStick, err = s.waitingStick(ctx, m.ID); err != nil {
		return Machine{}, err
	}
	if m.Cluster, err = s.clusterPart(ctx, m.ID); err != nil {
		return Machine{}, err
	}
	switch {
	case answeredUUID != nil:
		m.Answered = &AnsweredIdentity{UUID: *answeredUUID, SerialNumber: answeredSerial, Through: "its system"}
	case m.Management != nil && m.Management.AnsweredUUID != "":
		m.Answered = &AnsweredIdentity{UUID: m.Management.AnsweredUUID, Through: "its management interface"}
	}
	return m, nil
}

// dialAsLanvoy signs in to a machine with Lanvoy's own account, and refuses a
// machine whose host key changed since it was connected.
func (s *Service) dialAsLanvoy(ctx context.Context, m Machine) (sshconn.Machine, error) {
	var username, hostKeyText string
	var sealed []byte
	err := s.db.QueryRow(ctx,
		"SELECT username, private_key, host_key FROM live.machine_access WHERE machine_id = $1", m.ID).Scan(
		&username, &sealed, &hostKeyText)
	if err != nil {
		return nil, fmt.Errorf("read Lanvoy's access to machine %d: %w", m.ID, err)
	}
	key, err := s.box.Open(sealed, keyPlace(m.ID))
	if err != nil {
		return nil, fmt.Errorf("the key Lanvoy keeps for machine %d: %w", m.ID, err)
	}
	hostKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(hostKeyText))
	if err != nil {
		return nil, fmt.Errorf("read the host key of machine %d: %w", m.ID, err)
	}
	return s.dialer.Dial(ctx, m.Address, username, sshconn.Auth{PrivateKey: key}, hostKey)
}

func credentialsPlace(handle string) string {
	return "credentials given to connect a machine, " + handle
}

func keyPlace(machineID int64) string {
	return fmt.Sprintf("Lanvoy's SSH key for machine %d", machineID)
}

// newHandle returns a random version 4 UUID.
func newHandle() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails.
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// machineTarget names a machine as the target of a change, locked while the
// change runs.
func machineTarget(id int64) string {
	return fmt.Sprintf("machine:%d", id)
}

// operable returns a machine a change can act on now. It must answer, since a
// preview on old data would mislead; a change through its operating system
// also needs it adopted or built, as design/concepts/model.md says.
func (s *Service) operable(ctx context.Context, id int64, throughOS bool) (Machine, error) {
	m, err := s.Machine(ctx, id)
	if err != nil {
		return Machine{}, err
	}
	if !m.OSReached {
		return Machine{}, fmt.Errorf("no operating system on %s is connected yet; connect it over SSH first", m.HostName)
	}
	if !m.Reachable {
		return Machine{}, fmt.Errorf("%s has been unreachable since %s; a change on it waits until it answers",
			m.HostName, m.ReadAt.Format(time.RFC3339))
	}
	if err := majorityRefusal(m); err != nil {
		return Machine{}, err
	}
	if throughOS && m.State == Observed {
		return Machine{}, fmt.Errorf("%s is only observed; adopt it before changing its operating system", m.HostName)
	}
	return m, nil
}

// readNow signs in to a machine with Lanvoy's own account and reads it.
func (s *Service) readNow(ctx context.Context, m Machine) (Facts, error) {
	session, err := s.dialAsLanvoy(ctx, m)
	if err != nil {
		return Facts{}, err
	}
	defer func() { _ = session.Close() }()
	return read(ctx, session)
}

// runAsLanvoy signs in with Lanvoy's own account and runs one script.
func (s *Service) runAsLanvoy(ctx context.Context, m Machine, script string, stdin []byte) ([]byte, error) {
	session, err := s.dialAsLanvoy(ctx, m)
	if err != nil {
		return nil, err
	}
	defer func() { _ = session.Close() }()
	return session.Run(ctx, script, stdin)
}
