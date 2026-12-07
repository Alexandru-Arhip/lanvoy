package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/pbs"
)

// The actions of backup servers, as design/features/storage-and-backups.md
// describes them: connecting one is an access change, since it gives Lanvoy
// an administrator's token there; attaching it to a cluster is a change.
const (
	ConnectBackupServerKind = "connect-backup-server"
	AttachBackupServerKind  = "attach-backup-server"
)

// BackupAPIUser is Lanvoy's own account on a backup server's API: the same
// name as its account on the machine, in the server's PAM realm, with one
// API token of the same name.
const (
	BackupAPIUser  = AccountName + "@pam"
	BackupAPIToken = BackupAPIUser + "!" + AccountName
)

// BackupServerProduct is how a machine's read names Proxmox Backup Server.
const BackupServerProduct = "Proxmox Backup Server"

// Datastore space, as design/features/dashboard.md flags it.
const (
	datastoreAttention = 0.8
	datastoreActNow    = 0.9
)

// ErrNoBackupServer means a machine is not connected as a backup server.
var ErrNoBackupServer = errors.New("the machine is not connected as a backup server")

// BackupServer is a machine connected as a backup server: the certificate
// Lanvoy trusts there, when it connected it, what it read last of its
// datastores and when, why the last read failed, if it did, and the
// clusters it is attached to.
type BackupServer struct {
	Machine     int64
	Name        string
	Fingerprint string
	ConnectedAt time.Time
	ReadAt      time.Time
	ReadError   string
	MissedReads int
	Datastores  []DatastoreRead
	Attachments []BackupAttachment
}

// DatastoreRead is one datastore as Lanvoy last read it: where it is, its
// space, and why its space could not be read, if it could not.
type DatastoreRead struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Total     int64  `json:"total"`
	Used      int64  `json:"used"`
	Available int64  `json:"available"`
	Error     string `json:"error,omitempty"`
}

// Full is how full the datastore is, from 0 to 1; 0 when its size is not
// known.
func (d DatastoreRead) Full() float64 {
	if d.Total <= 0 {
		return 0
	}
	return float64(d.Used) / float64(d.Total)
}

// backupStatus is what the record keeps of a backup server's read.
type backupStatus struct {
	Datastores []DatastoreRead `json:"datastores"`
}

// BackupAttachment is a backup server attached to a cluster: the datastore
// holding the cluster's backups, the storage the cluster knows it by, the
// key that encrypts them, by its fingerprint, the person whose printable
// copy it is and when they opened it, zero until they do. AttachedAt is
// zero while attaching has not finished.
type BackupAttachment struct {
	ID             int64
	Server         int64
	Cluster        int64
	ClusterName    string
	Datastore      string
	Storage        string
	KeyFingerprint string
	KeyCreatedAt   time.Time
	KeyFor         int64
	KeyForName     string
	KeyShownAt     time.Time
	AttachedAt     time.Time
}

// KeyWaiting reports whether the key's printable copy waits to be opened.
func (a BackupAttachment) KeyWaiting() bool {
	return !a.AttachedAt.IsZero() && a.KeyShownAt.IsZero()
}

// BackupServer returns a machine connected as a backup server.
func (s *Service) BackupServer(ctx context.Context, machine int64) (BackupServer, error) {
	b := BackupServer{Machine: machine}
	var readAt *time.Time
	var status *backupStatus
	err := s.db.QueryRow(ctx, `
		SELECT m.host_name, b.fingerprint, b.connected_at, b.read_at, b.read_error, b.missed_reads, b.status
		FROM live.backup_servers b JOIN live.machines m ON m.id = b.machine_id
		WHERE b.machine_id = $1 AND m.gone_at IS NULL`, machine).Scan(
		&b.Name, &b.Fingerprint, &b.ConnectedAt, &readAt, &b.ReadError, &b.MissedReads, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return BackupServer{}, ErrNoBackupServer
	}
	if err != nil {
		return BackupServer{}, err
	}
	if readAt != nil {
		b.ReadAt = *readAt
	}
	if status != nil {
		b.Datastores = status.Datastores
	}
	b.Attachments, err = s.backupAttachments(ctx, "a.server_id = $1", machine)
	return b, err
}

// backupAttachments returns the attachments the condition on a, the
// attachment, and c, its cluster, selects.
func (s *Service) backupAttachments(ctx context.Context, where string, args ...any) ([]BackupAttachment, error) {
	rows, err := s.db.Query(ctx, `
		SELECT a.id, a.server_id, a.cluster_id, c.name, a.datastore, a.storage, a.key_fingerprint, a.key_created_at,
		       coalesce(a.key_for, 0), coalesce(p.name, ''), a.key_shown_at, a.attached_at
		FROM live.backup_attachments a
		JOIN live.clusters c ON c.id = a.cluster_id
		LEFT JOIN accounts.people p ON p.id = a.key_for
		WHERE `+where+` ORDER BY c.name, a.id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BackupAttachment, error) {
		var a BackupAttachment
		var shown, attached *time.Time
		err := row.Scan(&a.ID, &a.Server, &a.Cluster, &a.ClusterName, &a.Datastore, &a.Storage, &a.KeyFingerprint, &a.KeyCreatedAt,
			&a.KeyFor, &a.KeyForName, &shown, &attached)
		if shown != nil {
			a.KeyShownAt = *shown
		}
		if attached != nil {
			a.AttachedAt = *attached
		}
		return a, err
	})
}

// backupEndpoint returns where a backup server's API answers: the machine's
// address, as every member of a cluster reaches it too, and the port.
func (s *Service) backupEndpoint(m Machine) (string, int) {
	address := m.Address
	if s.backupAddress != nil {
		address = s.backupAddress(address)
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return address, pbs.Port
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return host, pbs.Port
	}
	return host, n
}

// backupClient returns a client for a backup server's API, signed in with
// Lanvoy's own token, trusting the certificate Lanvoy recorded.
func (s *Service) backupClient(ctx context.Context, machine int64) (*pbs.Client, error) {
	var tokenID, fingerprint string
	var sealed []byte
	err := s.db.QueryRow(ctx, "SELECT token_id, token_secret, fingerprint FROM live.backup_servers WHERE machine_id = $1", machine).Scan(
		&tokenID, &sealed, &fingerprint)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoBackupServer
	}
	if err != nil {
		return nil, fmt.Errorf("read Lanvoy's access to the backup server %d: %w", machine, err)
	}
	if sealed == nil {
		return nil, errNoToken
	}
	secret, err := s.box.Open(sealed, backupTokenPlace(machine))
	if err != nil {
		return nil, fmt.Errorf("the API token Lanvoy keeps for the backup server %d: %w", machine, err)
	}
	m, err := s.Machine(ctx, machine)
	if err != nil {
		return nil, err
	}
	host, port := s.backupEndpoint(m)
	c, err := pbs.New(net.JoinHostPort(host, strconv.Itoa(port)), tokenID, string(secret), fingerprint)
	if err != nil {
		return nil, err
	}
	if s.backupTaskPoll > 0 {
		c.SetTaskPoll(s.backupTaskPoll)
	}
	return c, nil
}

func backupTokenPlace(machine int64) string {
	return fmt.Sprintf("Lanvoy's API token for the backup server %d", machine)
}

// runsBackupServer reports whether a machine runs Proxmox Backup Server, as
// its read found.
func runsBackupServer(m Machine) bool {
	return slices.ContainsFunc(m.Products, func(p Product) bool { return p.Name == BackupServerProduct })
}

// backupLookScript prints what connecting a backup server needs to know, as
// root: the Proxmox Backup Server version and the SHA-256 fingerprint of the
// certificate it shows. It holds no single quote, so it can run inside
// sh -c '...'.
const backupLookScript = `export LC_ALL=C.UTF-8
printf "version=%s\n" "$(dpkg-query -W -f="\${Version}" proxmox-backup-server 2>/dev/null || true)"
printf "fingerprint=%s\n" "$(proxmox-backup-manager cert info 2>/dev/null | sed -n "s/^Fingerprint (sha256): //p")"
`

// backupTokenScript creates Lanvoy's own account on the backup server's API
// with the Admin role, or repairs it, and gives it a new API token with the
// same role, which the server requires of a token besides its user. It
// prints the token as proxmox-backup-manager does: "Result: " followed by
// JSON. It holds no single quote.
const backupTokenScript = `set -eu
export LC_ALL=C.UTF-8
if ! proxmox-backup-manager user list --output-format json | grep -q "\"userid\":\"` + BackupAPIUser + `\""; then
  proxmox-backup-manager user create ` + BackupAPIUser + ` --comment Lanvoy >/dev/null
fi
proxmox-backup-manager user update ` + BackupAPIUser + ` --enable true >/dev/null
proxmox-backup-manager acl update / Admin --auth-id ` + BackupAPIUser + ` >/dev/null
proxmox-backup-manager user delete-token ` + BackupAPIUser + ` ` + AccountName + ` >/dev/null 2>&1 || true
proxmox-backup-manager user generate-token ` + BackupAPIUser + ` ` + AccountName + ` --comment Lanvoy
proxmox-backup-manager acl update / Admin --auth-id "` + BackupAPIToken + `" >/dev/null
`

// ConnectBackupServerParameters say which machine to connect as a backup
// server.
type ConnectBackupServerParameters struct {
	Machine     int64 `json:"machine"`
	RequestedBy int64 `json:"requestedBy,omitempty"`
}

func (s *Service) connectBackupServerAction(raw json.RawMessage) (changes.Action, error) {
	var p ConnectBackupServerParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Machine == 0 {
		return nil, errors.New("connecting a backup server needs its machine")
	}
	return &connectBackupServer{s: s, p: p}, nil
}

type connectBackupServer struct {
	s *Service
	p ConnectBackupServerParameters
}

func (c *connectBackupServer) Targets() []string { return []string{machineTarget(c.p.Machine)} }

func (c *connectBackupServer) Access() bool { return true }

// backupSight is what connecting a backup server finds on its machine.
type backupSight struct {
	version     string
	fingerprint string
}

func (c *connectBackupServer) Steps(ctx context.Context) ([]changes.Step, error) {
	m, err := c.s.operable(ctx, c.p.Machine, false)
	if err != nil {
		return nil, err
	}
	if !runsBackupServer(m) {
		return nil, fmt.Errorf("%s does not run Proxmox Backup Server", m.HostName)
	}
	seen, err := c.s.lookAtBackupServer(ctx, m)
	if err != nil {
		return nil, err
	}
	return []changes.Step{&backupAccountStep{s: c.s, m: m, seen: seen}}, nil
}

// lookAtBackupServer reads what connecting a backup server needs from its
// machine.
func (s *Service) lookAtBackupServer(ctx context.Context, m Machine) (backupSight, error) {
	out, err := s.runAsLanvoy(ctx, m, asRoot(AccountName, backupLookScript), nil)
	if err != nil {
		return backupSight{}, fmt.Errorf("read Proxmox Backup Server on %s: %w", m.HostName, err)
	}
	var seen backupSight
	for line := range strings.Lines(string(out)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch key {
		case "version":
			seen.version = value
		case "fingerprint":
			seen.fingerprint = pbs.NormalFingerprint(value)
		}
	}
	switch {
	case seen.version == "":
		return backupSight{}, fmt.Errorf("%s does not run Proxmox Backup Server", m.HostName)
	case seen.fingerprint == "":
		return backupSight{}, fmt.Errorf("Proxmox Backup Server on %s gives no certificate fingerprint", m.HostName) //nolint:staticcheck // Proxmox is a name.
	}
	return seen, nil
}

// backupAccountStep creates Lanvoy's own account on the server's API and
// keeps its token, trusting the certificate the preview showed.
type backupAccountStep struct {
	s    *Service
	m    Machine
	seen backupSight
}

func (st *backupAccountStep) Name() string {
	return fmt.Sprintf("Create Lanvoy's own account on the Proxmox Backup Server %s of %s, %s, with the Admin role and an API token, "+
		"and trust its certificate alone, SHA-256 %s", st.seen.version, st.m.HostName, BackupAPIUser, st.seen.fingerprint)
}

func (st *backupAccountStep) Effects() changes.Effects { return changes.Effects{} }

// Done reports whether Lanvoy keeps a token that works, trusting the
// certificate the preview showed.
func (st *backupAccountStep) Done(ctx context.Context) (bool, error) {
	var fingerprint string
	err := st.s.db.QueryRow(ctx, "SELECT fingerprint FROM live.backup_servers WHERE machine_id = $1", st.m.ID).Scan(&fingerprint)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && fingerprint != st.seen.fingerprint) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	client, err := st.s.backupClient(ctx, st.m.ID)
	if errors.Is(err, errNoToken) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer client.Close()
	_, err = client.Version(ctx)
	var cert *pbs.CertificateError
	if errors.Is(err, pbs.ErrUnauthorized) || errors.As(err, &cert) {
		return false, nil
	}
	return err == nil, err
}

func (st *backupAccountStep) Do(ctx context.Context) error {
	// The certificate is the one the preview showed, or the change stops.
	seen, err := st.s.lookAtBackupServer(ctx, st.m)
	if err != nil {
		return err
	}
	if seen.fingerprint != st.seen.fingerprint {
		return fmt.Errorf("%s shows another certificate since the preview, SHA-256 %s; preview connecting it again", st.m.HostName, seen.fingerprint)
	}
	out, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, backupTokenScript), nil)
	if err != nil {
		return fmt.Errorf("create Lanvoy's account on the backup server: %w", err)
	}
	var token struct {
		ID    string `json:"tokenid"`
		Value string `json:"value"`
	}
	start := strings.IndexByte(string(out), '{')
	if start < 0 || json.Unmarshal(out[start:], &token) != nil || token.Value == "" {
		return fmt.Errorf("read the API token proxmox-backup-manager made: %q", out)
	}
	if _, err := st.s.db.Exec(ctx, `
		INSERT INTO live.backup_servers (machine_id, fingerprint, token_id, token_secret, connected_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (machine_id) DO UPDATE SET fingerprint = EXCLUDED.fingerprint, token_id = EXCLUDED.token_id,
		    token_secret = EXCLUDED.token_secret, connected_at = EXCLUDED.connected_at`,
		st.m.ID, st.seen.fingerprint, token.ID, st.s.box.Seal([]byte(token.Value), backupTokenPlace(st.m.ID)), st.s.now()); err != nil {
		return fmt.Errorf("keep the API token: %w", err)
	}
	// Its datastores show at once, rather than at the next round.
	_ = st.s.observeBackupServer(ctx, st.m.ID)
	return nil
}

func (st *backupAccountStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = errors.New("the backup server refuses the API token Lanvoy keeps")
	}
	return err
}

// readBackupServer reads a backup server's datastores and their space.
func readBackupServer(ctx context.Context, client *pbs.Client) (backupStatus, error) {
	stores, err := client.Datastores(ctx)
	if err != nil {
		return backupStatus{}, err
	}
	usage, err := client.Usage(ctx)
	if err != nil {
		return backupStatus{}, err
	}
	st := backupStatus{Datastores: []DatastoreRead{}}
	for _, d := range stores {
		r := DatastoreRead{Name: d.Name, Path: d.Path, Error: "the backup server gives no space for it"}
		if i := slices.IndexFunc(usage, func(u pbs.Usage) bool { return u.Store == d.Name }); i >= 0 {
			u := usage[i]
			r.Total, r.Used, r.Available, r.Error = u.Total, u.Used, u.Available, u.Error
		}
		st.Datastores = append(st.Datastores, r)
	}
	slices.SortFunc(st.Datastores, func(a, b DatastoreRead) int { return strings.Compare(a.Name, b.Name) })
	return st, nil
}

// observeBackupServer reads one backup server and records what it found,
// or why it found nothing, which keeps what it read last.
func (s *Service) observeBackupServer(ctx context.Context, id int64) error {
	client, err := s.backupClient(ctx, id)
	if errors.Is(err, errNoToken) || errors.Is(err, ErrNoBackupServer) {
		return nil
	}
	if err != nil {
		return err
	}
	defer client.Close()
	before, err := s.BackupServer(ctx, id)
	if err != nil {
		return err
	}
	readCtx, cancel := context.WithTimeout(ctx, s.readTimeout)
	status, readErr := readBackupServer(readCtx, client)
	cancel()
	if ctx.Err() != nil {
		// Lanvoy is stopping: that is no missed read.
		return nil
	}
	defer s.notify(id)
	if readErr != nil {
		if _, err := s.db.Exec(ctx, "UPDATE live.backup_servers SET missed_reads = missed_reads + 1, read_error = $2 WHERE machine_id = $1",
			id, readErr.Error()); err != nil {
			return err
		}
		var cert *pbs.CertificateError
		if errors.As(readErr, &cert) && s.flags != nil {
			_ = s.flags.Raise(ctx, backupCertificateFlag(id), flags.ActNow, fmt.Sprintf(
				"The backup server %s shows another certificate than the one Lanvoy trusts, SHA-256 %s. "+
					"Lanvoy does not reach it until an engineer connects it again.", before.Name, cert.Shown))
		}
		s.flagBackupAttachments(ctx, "a.server_id = $1", id)
		// Its jobs whose time comes now are flagged as not run.
		for _, a := range before.Attachments {
			s.flagBackups(ctx, a.Cluster)
			s.notifyCluster(a.Cluster)
		}
		return nil
	}
	if _, err := s.db.Exec(ctx, "UPDATE live.backup_servers SET status = $2, read_at = $3, missed_reads = 0, read_error = '' WHERE machine_id = $1",
		id, status, s.now()); err != nil {
		return err
	}
	if s.flags != nil {
		_ = s.flags.Clear(ctx, backupCertificateFlag(id))
		s.flagDatastores(ctx, before, status.Datastores)
	}
	s.flagBackupAttachments(ctx, "a.server_id = $1", id)
	readCtx, cancel = context.WithTimeout(ctx, s.readTimeout)
	defer cancel()
	s.readServerBackups(readCtx, client, id)
	return nil
}

func backupCertificateFlag(machine int64) string {
	return fmt.Sprintf("backup certificate:%d", machine)
}

func datastoreFlag(machine int64, store string) string {
	return fmt.Sprintf("datastore space:%d:%s", machine, store)
}

func backupKeyFlag(attachment int64) string { return fmt.Sprintf("backup key:%d", attachment) }

func backupPlacementFlag(attachment int64) string {
	return fmt.Sprintf("backup placement:%d", attachment)
}

// flagDatastores raises or clears each datastore's flag by its space, as
// design/features/dashboard.md sets the thresholds, and clears those of
// datastores gone.
func (s *Service) flagDatastores(ctx context.Context, before BackupServer, now []DatastoreRead) {
	for _, d := range before.Datastores {
		if !slices.ContainsFunc(now, func(n DatastoreRead) bool { return n.Name == d.Name }) {
			_ = s.flags.Clear(ctx, datastoreFlag(before.Machine, d.Name))
		}
	}
	for _, d := range now {
		subject := datastoreFlag(before.Machine, d.Name)
		full := d.Full()
		text := fmt.Sprintf("The datastore %s on %s is %d%% full: %s of %s used.", d.Name, before.Name, int(full*100), spaceText(d.Used), spaceText(d.Total))
		switch {
		case d.Error != "":
			// Its space is not known: the flag stays as it was.
		case full >= datastoreActNow:
			_ = s.flags.Raise(ctx, subject, flags.ActNow, text+" Backups to it will soon fail.")
		case full >= datastoreAttention:
			_ = s.flags.Raise(ctx, subject, flags.Attention, text)
		default:
			_ = s.flags.Clear(ctx, subject)
		}
	}
}

// spaceText writes a space to one decimal, in the binary units people
// read, as a datastore's flag gives it.
func spaceText(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	value, exp := float64(n)/unit, 0
	for value >= unit && exp < 4 {
		value /= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", value, "KMGTP"[exp])
}

// backupPlacement says how a backup server's machine runs on the cluster it
// is attached to: "guest", "member", or empty when it runs elsewhere.
func (s *Service) backupPlacement(ctx context.Context, server, cluster int64) (string, error) {
	var on *int64
	var guest, member bool
	err := s.db.QueryRow(ctx, "SELECT cluster_id, guest_id IS NOT NULL, member_name IS NOT NULL FROM live.machines WHERE id = $1", server).Scan(
		&on, &guest, &member)
	if err != nil || on == nil || *on != cluster {
		return "", err
	}
	switch {
	case guest:
		return "guest", nil
	case member:
		return "member", nil
	}
	return "", nil
}

// placementText says why a backup server on the cluster it backs up is
// flagged.
func placementText(server, cluster, placement string) string {
	if placement == "guest" {
		return fmt.Sprintf("%s, a backup server of the cluster %s, runs as a guest of that cluster: its backups would go down with the cluster. "+
			"Move it to a physical machine of its own.", server, cluster)
	}
	return fmt.Sprintf("%s, a backup server of the cluster %s, is a member of that cluster: its backups would go down with that member. "+
		"Move it to a physical machine of its own.", server, cluster)
}

// flagBackupAttachments raises or clears the flags of the attachments the
// condition selects, as design/concepts/record.md lists them: a backup
// server that runs on the cluster it backs up, and a key whose printable
// copy waits to be opened.
func (s *Service) flagBackupAttachments(ctx context.Context, where string, args ...any) {
	if s.flags == nil {
		return
	}
	list, err := s.backupAttachments(ctx, where, args...)
	if err != nil {
		return
	}
	for _, a := range list {
		var server string
		if err := s.db.QueryRow(ctx, "SELECT host_name FROM live.machines WHERE id = $1", a.Server).Scan(&server); err != nil {
			continue
		}
		placement, err := s.backupPlacement(ctx, a.Server, a.Cluster)
		switch {
		case err != nil:
		case placement != "" && !a.AttachedAt.IsZero():
			_ = s.flags.Raise(ctx, backupPlacementFlag(a.ID), flags.Attention, placementText(server, a.ClusterName, placement))
		case placement == "":
			_ = s.flags.Clear(ctx, backupPlacementFlag(a.ID))
		}
		if a.KeyWaiting() {
			_ = s.flags.Raise(ctx, backupKeyFlag(a.ID), flags.Attention, keyWaitingText(server, a))
		} else {
			_ = s.flags.Clear(ctx, backupKeyFlag(a.ID))
		}
	}
}

// keyWaitingText says whose printable copy of a key waits to be opened.
func keyWaitingText(server string, a BackupAttachment) string {
	who := a.KeyForName
	if who == "" {
		who = "The person who attached it"
	}
	return fmt.Sprintf("The printable copy of the key that encrypts the backups of the cluster %s on %s has not been opened. "+
		"%s can open it once, from %s's page, and keep it offline.", a.ClusterName, server, who, server)
}
