package machines

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/pbs"
	"github.com/Alexandru-Arhip/lanvoy/internal/pbs/pbstest"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

// backupRun answers the scripts of backup servers as a machine running
// Proxmox Backup Server would, through its pretend server; false for
// another script.
func (p *pretendMachine) backupRun(username string, privileged bool, script string, stdin []byte) ([]byte, bool, error) {
	switch script {
	case asRoot(username, backupLookScript), asRoot(username, backupTokenScript), asRoot(username, backupPoolsScript), asRoot(username, datasetScript):
	default:
		return nil, false, nil
	}
	if !privileged {
		return nil, true, errors.New("exit status 1: sudo: a password is required")
	}
	switch script {
	case asRoot(username, backupLookScript):
		if p.backup == nil {
			return []byte("version=\nfingerprint=\n"), true, nil
		}
		return fmt.Appendf(nil, "version=4.2.15-1\nfingerprint=%s\n", p.backup.Fingerprint()), true, nil
	case asRoot(username, backupTokenScript):
		if p.backup == nil {
			return nil, true, errors.New("exit status 127: sh: 2: proxmox-backup-manager: not found")
		}
		secret := p.backup.AddToken(BackupAPIToken)
		p.backup.Grant("/", pbs.AdminRole, BackupAPIUser)
		p.backup.Grant("/", pbs.AdminRole, BackupAPIToken)
		return fmt.Appendf(nil, "Result: {\n  \"tokenid\": %q,\n  \"value\": %q\n}\n", BackupAPIToken, secret), true, nil
	case asRoot(username, backupPoolsScript):
		return []byte(strings.Join(p.zfsPools, "\n") + "\n"), true, nil
	}
	lines := strings.Split(strings.TrimSpace(string(stdin)), "\n")
	if len(lines) != 3 {
		return nil, true, errors.New("exit status 1: read: end of input")
	}
	mode, pool, name := lines[0], lines[1], lines[2]
	dataset, mountpoint := pool+"/datastore/"+name, "/mnt/datastore/"+name
	if mode == "create" {
		if !slices.Contains(p.zfsPools, pool) {
			return nil, true, fmt.Errorf("exit status 1: cannot create '%s/datastore': no such pool '%s'", pool, pool)
		}
		if p.datasets == nil {
			p.datasets = map[string]string{}
		}
		if _, ok := p.datasets[dataset]; !ok {
			p.datasets[dataset] = mountpoint
			p.backup.Update(func(s *pbstest.State) { s.Folders[mountpoint] = 100 << 30 })
		}
	}
	if at, ok := p.datasets[dataset]; ok {
		return []byte(at + "\tyes\n"), true, nil
	}
	return nil, true, nil
}

// backupFixture is the pretend cluster office, of lab-1 and lab-2, and
// lab-metal, a machine of its own running a pretend backup server on its
// ZFS system pool, connected over SSH.
type backupFixture struct {
	*fixture
	pc      *proxmoxtest.Cluster
	cluster int64
	metal   *pretendMachine
	server  int64
	srv     *pbstest.Server
}

// addMachine adds a pretend machine the debian user's key signs in to.
func (f *fixture) addMachine(t *testing.T, address, hostName string) *pretendMachine {
	t.Helper()
	signer, err := ssh.ParsePrivateKey(f.givenKey)
	if err != nil {
		t.Fatal(err)
	}
	m := newPretendMachine(t, address, hostName, signer.PublicKey())
	f.machines.dialer.(*pretendDialer).add(m)
	return m
}

// withBackupServer has m run a pretend backup server on its ZFS system
// pool, which the members of pc reach unless one has no route to it. As
// the real one, it applies a new permission late: here, two checks late.
func (f *fixture) withBackupServer(t *testing.T, m *pretendMachine, pc *proxmoxtest.Cluster) *pbstest.Server {
	t.Helper()
	srv := pbstest.New(t, pbstest.State{ACLLag: 2})
	m.mu.Lock()
	m.facts.Products = append(m.facts.Products, Product{Name: BackupServerProduct, Version: "4.2.15-1"})
	m.backup, m.zfsPools, m.rootFS = srv, []string{"rpool"}, "zfs rpool/ROOT/pbs-1"
	m.mu.Unlock()
	f.machines.backupAddress = func(string) string { return srv.Address() }
	f.machines.storageWait, f.machines.backupTaskPoll = 2*time.Second, time.Millisecond
	f.machines.UseFlags(flags.New(f.db.Core))
	host, port := srv.HostPort()
	pc.Update(func(s *proxmoxtest.State) {
		s.BackupScan = func(server string, p int, username, password, fingerprint string) ([]string, error) {
			if server != host || p != port {
				return nil, fmt.Errorf("error fetching datastores - connect to %s failed: Connection refused", net.JoinHostPort(server, strconv.Itoa(p)))
			}
			return srv.Scan(username, password, fingerprint)
		}
		s.BackupSpace = 100 << 30
	})
	return srv
}

func newBackupFixture(t *testing.T) *backupFixture {
	t.Helper()
	f := newFixture(t)
	pc, cluster := f.storageCluster(t)
	metal := f.addMachine(t, "192.168.150.13", "lab-metal")
	srv := f.withBackupServer(t, metal, pc)
	if report := f.connectAt(t, metal.address, f.debianKey()); report.State != changes.Succeeded {
		t.Fatalf("connect lab-metal: %s", report.State)
	}
	m, err := f.machines.machineAt(t.Context(), metal.address)
	if err != nil {
		t.Fatal(err)
	}
	return &backupFixture{fixture: f, pc: pc, cluster: cluster, metal: metal, server: m.ID, srv: srv}
}

// connectBackup connects lab-metal as a backup server.
func (b *backupFixture) connectBackup(t *testing.T) changes.Preview {
	t.Helper()
	p, report := b.previewAndRun(t, ConnectBackupServerKind, ConnectBackupServerParameters{Machine: b.server, RequestedBy: b.grace})
	if report.State != changes.Succeeded {
		t.Fatalf("connect the backup server: %s %+v", report.State, report.Steps)
	}
	return p
}

// attach previews attaching lab-metal to office, as Grace asks, and runs it.
func (b *backupFixture) attach(t *testing.T) (changes.Preview, changes.Report) {
	t.Helper()
	params, err := b.machines.AttachBackupServerParametersFor(t.Context(), b.server, b.cluster, "", 7, 4, 6)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	params.RequestedBy = b.grace
	return b.previewAndRun(t, AttachBackupServerKind, params)
}

// sentStorage returns the form Lanvoy sent the cluster to add a storage.
func (b *backupFixture) sentStorage(t *testing.T) map[string]string {
	t.Helper()
	for _, s := range b.pc.Sent() {
		if s.Method == "POST" && s.Path == "/storage" && s.Form.Get("type") == proxmox.BackupServerType {
			out := map[string]string{}
			for k := range s.Form {
				out[k] = s.Form.Get(k)
			}
			return out
		}
	}
	return nil
}

func TestConnectingABackupServerCreatesLanvoysAccountAndTrustsItsCertificate(t *testing.T) {
	t.Parallel()
	b := newBackupFixture(t)
	ctx := t.Context()
	b.srv.Update(func(s *pbstest.State) {
		s.Datastores = []pbstest.Datastore{{Name: "archive", Path: "/mnt/datastore/archive", Total: 200 << 30, Used: 50 << 30}}
	})

	p := b.connectBackup(t)
	if !p.Access {
		t.Error("connecting a backup server is not an access change")
	}
	want := fmt.Sprintf("Create Lanvoy's own account on the Proxmox Backup Server 4.2.15-1 of lab-metal, lanvoy@pam, with the Admin role and an API token, "+
		"and trust its certificate alone, SHA-256 %s", b.srv.Fingerprint())
	if names := stepNames(p.Steps); len(names) != 1 || names[0] != want {
		t.Fatalf("steps: %q", names)
	}
	server, err := b.machines.BackupServer(ctx, b.server)
	if err != nil {
		t.Fatal(err)
	}
	if server.Fingerprint != b.srv.Fingerprint() || server.ReadError != "" {
		t.Fatalf("the backup server: %+v", server)
	}
	// An adopted server's datastores show, with their space, at once.
	if len(server.Datastores) != 1 || server.Datastores[0] != (DatastoreRead{Name: "archive", Path: "/mnt/datastore/archive", Total: 200 << 30, Used: 50 << 30, Available: 150 << 30}) {
		t.Fatalf("datastores: %+v", server.Datastores)
	}
	// The token Lanvoy keeps is sealed, and works.
	secret := b.srv.Secret(BackupAPIToken)
	if secret == "" {
		t.Fatal("the backup server holds no token for Lanvoy")
	}
	if n := b.count(t, "SELECT count(*) FROM live.backup_servers WHERE token_id = $1 AND length(token_secret) > 0 AND position($2::bytea IN token_secret) = 0", BackupAPIToken, []byte(secret)); n != 1 {
		t.Fatalf("%d backup servers keep a sealed token", n)
	}
}

func TestOnlyAMachineRunningProxmoxBackupServerIsConnectedAsOne(t *testing.T) {
	t.Parallel()
	b := newBackupFixture(t)
	lab1, err := b.machines.machineAt(t.Context(), b.lab1.address)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.engine.Preview(t.Context(), b.grace, ConnectBackupServerKind, ConnectBackupServerParameters{Machine: lab1.ID}); err == nil ||
		!strings.HasSuffix(err.Error(), ": lab-1 does not run Proxmox Backup Server") {
		t.Fatalf("a machine without it: %v", err)
	}
}

func TestABackupServerIsAttachedWithAVerifiedDatastoreAsEncryptedStorageEveryMemberReaches(t *testing.T) {
	t.Parallel()
	b := newBackupFixture(t)
	ctx := t.Context()
	b.connectBackup(t)

	p, report := b.attach(t)
	if report.State != changes.Succeeded {
		t.Fatalf("attach: %s %+v", report.State, report.Steps)
	}
	if p.Access {
		t.Error("attaching is an access change")
	}
	want := []string{
		"Create the ZFS dataset rpool/datastore/office on lab-metal, mounted at /mnt/datastore/office",
		"Create the datastore office on lab-metal at /mnt/datastore/office, with garbage collection daily",
		"Have lab-metal verify the backups in office daily: each not verified yet, and each again 30 days after its last verification",
		"Have lab-metal prune the datastore office daily, keeping 7 daily, 4 weekly and 6 monthly backups of each guest of office; " +
			"the cluster's own token cannot delete backups",
		"Create a key that encrypts the backups of office before they leave the cluster, and seal it among Lanvoy's secrets",
		"Create the cluster's own account on lab-metal, lanvoy-office@pbs, which may back up to the datastore office and restore its own backups, and nothing else",
		"Check that every online member of office reaches lab-metal and trusts its certificate, through an API token made for the check and removed after it",
		"Add the datastore office to office as the storage lab-metal, for backups, encrypted with the key, signed in with a new API token of lanvoy-office@pbs, " +
			"and check that every online member can use it",
		"Offer Grace Example the printable copy of the key, once, to keep offline; no one sees the key again",
	}
	if names := stepNames(p.Steps); !slices.Equal(names, want) {
		t.Fatalf("steps:\n%q\nwant\n%q", names, want)
	}

	// On the backup server: the datastore with its verification, and the
	// cluster's account, whose one token may back up there alone.
	st := b.srv.State()
	if len(st.Datastores) != 1 || st.Datastores[0].Name != "office" || st.Datastores[0].Path != "/mnt/datastore/office" || st.Datastores[0].GCSchedule != "daily" {
		t.Fatalf("datastores: %+v", st.Datastores)
	}
	if len(st.VerifyJobs) != 1 || st.VerifyJobs[0].Store != "office" || st.VerifyJobs[0].Schedule != "daily" ||
		!*st.VerifyJobs[0].IgnoreVerified || *st.VerifyJobs[0].OutdatedAfter != 30 {
		t.Fatalf("verification jobs: %+v", st.VerifyJobs)
	}
	if tokens := st.Tokens["lanvoy-office@pbs"]; !slices.Equal(tokens, []string{"backup"}) {
		t.Fatalf("the cluster's tokens: %q", tokens)
	}
	var granted []string
	for _, a := range st.ACLs {
		if strings.HasPrefix(a.AuthID, "lanvoy-office@pbs") {
			granted = append(granted, a.AuthID+" "+a.Role+" "+a.Path)
		}
	}
	if !slices.Equal(granted, []string{"lanvoy-office@pbs DatastoreBackup /datastore/office", "lanvoy-office@pbs!backup DatastoreBackup /datastore/office"}) {
		t.Fatalf("the cluster's permissions: %q", granted)
	}

	// On the cluster: the storage, encrypted with the key Lanvoy keeps,
	// trusting the server's certificate, which every member uses.
	sent := b.sentStorage(t)
	host, port := b.srv.HostPort()
	if sent["storage"] != "lab-metal" || sent["server"] != host || sent["port"] != strconv.Itoa(port) || sent["datastore"] != "office" ||
		sent["username"] != "lanvoy-office@pbs!backup" || sent["fingerprint"] != b.srv.Fingerprint() || sent["content"] != "backup" {
		t.Fatalf("the storage: %v", sent)
	}
	key, err := pbs.ReadKey([]byte(sent["encryption-key"]))
	if err != nil {
		t.Fatalf("the storage's key: %v", err)
	}
	if _, err := b.srv.Scan(sent["username"], sent["password"], b.srv.Fingerprint()); err != nil {
		t.Fatalf("the storage's token: %v", err)
	}
	server, err := b.machines.BackupServer(ctx, b.server)
	if err != nil {
		t.Fatal(err)
	}
	if len(server.Attachments) != 1 {
		t.Fatalf("attachments: %+v", server.Attachments)
	}
	a := server.Attachments[0]
	if a.ClusterName != "office" || a.Datastore != "office" || a.Storage != "lab-metal" || a.KeyFingerprint != key.Fingerprint ||
		a.KeyFor != b.grace || !a.KeyShownAt.IsZero() || a.AttachedAt.IsZero() {
		t.Fatalf("the attachment: %+v", a)
	}
	for _, member := range []string{"lab-1", "lab-2"} {
		states, err := pcClient(t, b).StorageStates(ctx, member)
		if err != nil || !slices.ContainsFunc(states, func(s proxmox.StorageState) bool { return s.Name == "lab-metal" && s.Active }) {
			t.Fatalf("%s's storage: %+v %v", member, states, err)
		}
	}
	// The member's check went through a token of its own, gone since, so
	// the secret Proxmox VE logged with the address opens nothing.
	if scans := b.srv.Scans(); len(scans) < 2 || scans[0] != "lanvoy-office@pbs!check" || scans[1] != "lanvoy-office@pbs!check" {
		t.Fatalf("the members' checks: %q", scans)
	}
	// The datastore's space shows.
	b.observeOnce(t)
	if server, err = b.machines.BackupServer(ctx, b.server); err != nil || len(server.Datastores) != 1 || server.Datastores[0].Total != 100<<30 {
		t.Fatalf("the datastore's space: %+v %v", server.Datastores, err)
	}
	if msg := b.flagText(t, backupKeyFlag(a.ID)); msg != "The printable copy of the key that encrypts the backups of the cluster office on lab-metal has not been opened. "+
		"Grace Example can open it once, from lab-metal's page, and keep it offline." {
		t.Fatalf("the key's flag: %q", msg)
	}
	if msg := b.flagText(t, backupPlacementFlag(a.ID)); msg != "" {
		t.Fatalf("a backup server of its own is flagged: %q", msg)
	}
}

// pcClient returns a client for the pretend cluster, signed in as Lanvoy.
func pcClient(t *testing.T, b *backupFixture) *proxmox.Client {
	t.Helper()
	c, err := b.machines.clusterClient(t.Context(), b.cluster)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// flagText returns the message of the flag on subject; empty when none is raised.
func (f *fixture) flagText(t *testing.T, subject string) string {
	t.Helper()
	list, err := flags.New(f.db.Core).List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, fl := range list {
		if fl.Subject == subject {
			return fl.Message
		}
	}
	return ""
}

func TestTheKeyShowsOnceToWhoAttachedAndNeverAgain(t *testing.T) {
	t.Parallel()
	b := newBackupFixture(t)
	ctx := t.Context()
	b.connectBackup(t)
	if _, err := b.machines.OpenBackupKey(ctx, b.server, b.cluster, b.grace); !errors.Is(err, ErrNoAttachment) {
		t.Fatalf("a key before attaching: %v", err)
	}
	if _, report := b.attach(t); report.State != changes.Succeeded {
		t.Fatalf("attach: %s", report.State)
	}
	var other int64
	if err := b.db.Core.QueryRow(ctx, "INSERT INTO accounts.people (name) VALUES ('Alan Example') RETURNING id").Scan(&other); err != nil {
		t.Fatal(err)
	}
	if _, err := b.machines.OpenBackupKey(ctx, b.server, b.cluster, other); !errors.Is(err, ErrKeyNotYours) {
		t.Fatalf("someone else: %v", err)
	}
	k, err := b.machines.OpenBackupKey(ctx, b.server, b.cluster, b.grace)
	if err != nil {
		t.Fatalf("open the key: %v", err)
	}
	read, err := pbs.ReadKey([]byte(k.Text))
	if err != nil || read.Fingerprint != k.Fingerprint || k.Fingerprint != pbsKeyOf(t, b.sentStorage(t)) {
		t.Fatalf("the copy holds another key than the cluster's: %+v %v", k, err)
	}
	if k.Server != "lab-metal" || k.Cluster != "office" || k.Datastore != "office" || k.Storage != "lab-metal" {
		t.Fatalf("what the copy is for: %+v", k)
	}
	if len(k.QR) < 21 || len(k.QR[0]) != len(k.QR) || strings.Trim(strings.Join(k.QR, ""), "01") != "" {
		t.Fatalf("the QR code: %d rows", len(k.QR))
	}
	if _, err := b.machines.OpenBackupKey(ctx, b.server, b.cluster, b.grace); !errors.Is(err, ErrKeyShown) {
		t.Fatalf("a second time: %v", err)
	}
	if msg := b.flagText(t, "backup key:1"); msg != "" {
		t.Fatalf("the key's flag stays: %q", msg)
	}
	b.observeOnce(t)
	if msg := b.flagText(t, "backup key:1"); msg != "" {
		t.Fatalf("the key's flag comes back: %q", msg)
	}
	if n := b.count(t, "SELECT count(*) FROM history.entries WHERE kind = 'encryption key shown' AND person_id = $1 AND machine_id = $2", b.grace, b.server); n != 1 {
		t.Fatalf("%d history entries for the copy", n)
	}
}

func pbsKeyOf(t *testing.T, sent map[string]string) string {
	t.Helper()
	k, err := pbs.ReadKey([]byte(sent["encryption-key"]))
	if err != nil {
		t.Fatal(err)
	}
	return k.Fingerprint
}

func TestAMemberThatDoesNotReachTheBackupServerStopsTheAttachBeforeTheClusterChanges(t *testing.T) {
	t.Parallel()
	b := newBackupFixture(t)
	ctx := t.Context()
	b.connectBackup(t)
	b.pc.Update(func(s *proxmoxtest.State) { s.Members[1].NoBackupRoute = true })

	_, report := b.attach(t)
	if report.State != changes.Failed {
		t.Fatalf("attach: %s", report.State)
	}
	failed := report.Steps[6]
	if failed.Result != changes.StepFailed || !strings.HasPrefix(failed.Reason, "not every online member of office reaches lab-metal: lab-2: ") ||
		!strings.Contains(failed.Reason, "No route to host") {
		t.Fatalf("the check: %s %q", failed.Result, failed.Reason)
	}
	if b.sentStorage(t) != nil {
		t.Fatal("the cluster's storage changed")
	}
	if tokens := b.srv.State().Tokens["lanvoy-office@pbs"]; len(tokens) != 0 {
		t.Fatalf("the check's token stays: %q", tokens)
	}
	server, err := b.machines.BackupServer(ctx, b.server)
	if err != nil || len(server.Attachments) != 1 || !server.Attachments[0].AttachedAt.IsZero() {
		t.Fatalf("the attachment: %+v %v", server.Attachments, err)
	}
	kept := server.Attachments[0].KeyFingerprint
	if _, err := b.machines.OpenBackupKey(ctx, b.server, b.cluster, b.grace); !errors.Is(err, ErrKeyNotReady) {
		t.Fatalf("the key of an unfinished attachment: %v", err)
	}

	// Once the member reaches it, attaching again takes up where it
	// stopped, with the key it made.
	b.pc.Update(func(s *proxmoxtest.State) { s.Members[1].NoBackupRoute = false })
	if _, report := b.attach(t); report.State != changes.Succeeded {
		t.Fatalf("attach again: %s %+v", report.State, report.Steps)
	}
	if got := pbsKeyOf(t, b.sentStorage(t)); got != kept {
		t.Fatalf("the storage's key %s; Lanvoy kept %s", got, kept)
	}
	if _, err := b.machines.AttachBackupServerParametersFor(ctx, b.server, b.cluster, "", 7, 4, 6); err == nil ||
		err.Error() != "lab-metal is attached to the cluster office already" {
		t.Fatalf("attaching twice: %v", err)
	}
}

func TestAStorageAMemberCannotUseFailsTheAttach(t *testing.T) {
	t.Parallel()
	b := newBackupFixture(t)
	b.connectBackup(t)
	// The member reaches the server for the check, and still cannot use
	// the storage once it is added.
	b.pc.Update(func(s *proxmoxtest.State) { s.Members[1].Inactive = []string{"lab-metal"} })
	_, report := b.attach(t)
	if report.State != changes.Failed {
		t.Fatalf("attach: %s", report.State)
	}
	if s := report.Steps[7]; s.Result != changes.StepFailed || s.Reason != "check after acting: lab-2 does not report the storage lab-metal active after 2s" {
		t.Fatalf("the storage: %s %q", s.Result, s.Reason)
	}
}

func TestAServerWithoutAZFSPoolIsNotAttached(t *testing.T) {
	t.Parallel()
	b := newBackupFixture(t)
	b.connectBackup(t)
	b.metal.mu.Lock()
	b.metal.zfsPools, b.metal.rootFS = nil, "ext4 /dev/vda1"
	b.metal.mu.Unlock()
	if _, err := b.machines.AttachBackupServerParametersFor(t.Context(), b.server, b.cluster, "", 7, 4, 6); err == nil ||
		err.Error() != "lab-metal has no ZFS pool, which a datastore Lanvoy creates needs; create one on its disks first" {
		t.Fatalf("a server without ZFS: %v", err)
	}
	b.metal.mu.Lock()
	b.metal.zfsPools = []string{"tank"}
	b.metal.mu.Unlock()
	p, err := b.machines.AttachBackupServerParametersFor(t.Context(), b.server, b.cluster, "", 7, 4, 6)
	if err != nil || p.Pool != "tank" {
		t.Fatalf("a server with a pool beside its system: %+v %v", p, err)
	}
	if _, err := b.machines.AttachBackupServerParametersFor(t.Context(), b.server, b.cluster, "rpool", 7, 4, 6); err == nil ||
		err.Error() != "lab-metal has no ZFS pool rpool; it has tank" {
		t.Fatalf("a pool it does not have: %v", err)
	}
}

func TestNamesTakenOnTheServerOrTheClusterAreRefused(t *testing.T) {
	t.Parallel()
	b := newBackupFixture(t)
	b.connectBackup(t)
	b.srv.Update(func(s *pbstest.State) {
		s.Datastores = []pbstest.Datastore{{Name: "office", Path: "/mnt/datastore/office"}}
	})
	if _, err := b.machines.AttachBackupServerParametersFor(t.Context(), b.server, b.cluster, "", 7, 4, 6); err == nil ||
		err.Error() != "lab-metal has a datastore office already, the name the cluster's would take" {
		t.Fatalf("a datastore taken: %v", err)
	}
	b.srv.Update(func(s *pbstest.State) { s.Datastores = nil })
	b.pc.Update(func(s *proxmoxtest.State) {
		s.Definitions = append(s.Definitions, proxmox.StorageDefinition{Name: "lab-metal", Type: "dir", Path: "/srv/backups"})
	})
	b.observeOnce(t)
	if _, err := b.machines.AttachBackupServerParametersFor(t.Context(), b.server, b.cluster, "", 7, 4, 6); err == nil ||
		err.Error() != "the cluster office has a storage lab-metal already, the name the backup server's would take" {
		t.Fatalf("a storage taken: %v", err)
	}
}

func TestADatastoreIsFlaggedAsItFills(t *testing.T) {
	t.Parallel()
	b := newBackupFixture(t)
	b.connectBackup(t)
	subject := datastoreFlag(b.server, "archive")
	for _, c := range []struct {
		used  int64
		level flags.Level
		text  string
	}{
		{85, flags.Attention, "The datastore archive on lab-metal is 85% full: 85.0 GiB of 100.0 GiB used."},
		{95, flags.ActNow, "The datastore archive on lab-metal is 95% full: 95.0 GiB of 100.0 GiB used. Backups to it will soon fail."},
		{50, "", ""},
	} {
		b.srv.Update(func(s *pbstest.State) {
			s.Datastores = []pbstest.Datastore{{Name: "archive", Path: "/mnt/datastore/archive", Total: 100 << 30, Used: c.used << 30}}
		})
		b.observeOnce(t)
		list, err := flags.New(b.db.Core).List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(list, func(fl flags.Flag) bool { return fl.Subject == subject })
		switch {
		case c.level == "" && i >= 0:
			t.Fatalf("at %d%%: flagged %+v", c.used, list[i])
		case c.level != "" && (i < 0 || list[i].Level != c.level || list[i].Message != c.text):
			t.Fatalf("at %d%%: %+v", c.used, list)
		}
	}
	// A datastore whose space cannot be read keeps its flag as it was.
	b.srv.Update(func(s *pbstest.State) {
		s.Datastores[0].Used = 95 << 30
	})
	b.observeOnce(t)
	b.srv.Update(func(s *pbstest.State) { s.UsageError = map[string]string{"archive": "unable to open chunk store"} })
	b.observeOnce(t)
	if b.flagText(t, subject) == "" {
		t.Fatal("a datastore whose space is unknown lost its flag")
	}
	// A datastore gone takes its flag along.
	b.srv.Update(func(s *pbstest.State) { s.Datastores = nil })
	b.observeOnce(t)
	if msg := b.flagText(t, subject); msg != "" {
		t.Fatalf("a datastore gone stays flagged: %q", msg)
	}
}

func TestABackupServerThatShowsAnotherCertificateIsFlaggedUntilConnectedAgain(t *testing.T) {
	t.Parallel()
	b := newBackupFixture(t)
	ctx := t.Context()
	b.connectBackup(t)
	b.srv.Update(func(s *pbstest.State) {
		s.Datastores = []pbstest.Datastore{{Name: "archive", Path: "/mnt/datastore/archive", Total: 100 << 30}}
	})
	b.observeOnce(t)
	// As though the server's certificate were replaced.
	trusted := strings.Repeat("0a:", 31) + "0a"
	if _, err := b.db.Superuser.Exec(ctx, "UPDATE live.backup_servers SET fingerprint = $2 WHERE machine_id = $1", b.server, trusted); err != nil {
		t.Fatal(err)
	}
	b.observeOnce(t)
	server, err := b.machines.BackupServer(ctx, b.server)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(server.ReadError, "another certificate") || len(server.Datastores) != 1 || server.MissedReads != 1 {
		t.Fatalf("the backup server keeps its last read: %+v", server)
	}
	want := fmt.Sprintf("The backup server lab-metal shows another certificate than the one Lanvoy trusts, SHA-256 %s. "+
		"Lanvoy does not reach it until an engineer connects it again.", b.srv.Fingerprint())
	if msg := b.flagText(t, backupCertificateFlag(b.server)); msg != want {
		t.Fatalf("the flag: %q", msg)
	}
	b.connectBackup(t)
	b.observeOnce(t)
	if msg := b.flagText(t, backupCertificateFlag(b.server)); msg != "" {
		t.Fatalf("the flag stays once connected again: %q", msg)
	}
}

func TestABackupServerRunningOnTheClusterItBacksUpIsFlagged(t *testing.T) {
	t.Parallel()
	t.Run("as a guest", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		pc := f.withCluster(t, false)
		metal := f.addMachine(t, "192.168.150.13", "lab-metal")
		metal.facts.SystemUUID = vmUUID // The virtual machine db.
		f.withBackupServer(t, metal, pc)
		f.connected(t)
		if report := f.connectAt(t, metal.address, f.debianKey()); report.State != changes.Succeeded {
			t.Fatalf("connect lab-metal: %s", report.State)
		}
		f.connectCluster(t, f.lab1.address, nil)
		server, err := f.machines.machineAt(t.Context(), metal.address)
		if err != nil || server.Cluster == nil || server.Cluster.Guest == nil {
			t.Fatalf("lab-metal is no guest: %+v %v", server.Cluster, err)
		}
		checkPlacementFlag(t, f, server.ID, "Flag that lab-metal runs as a guest of lab-1, the cluster it backs up, so its backups would go down with it",
			"lab-metal, a backup server of the cluster lab-1, runs as a guest of that cluster: its backups would go down with the cluster. "+
				"Move it to a physical machine of its own.")
	})
	t.Run("as a member", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		pc := f.withCluster(t, false)
		f.withBackupServer(t, f.lab1, pc)
		f.connected(t)
		f.connectCluster(t, f.lab1.address, nil)
		server, err := f.machines.machineAt(t.Context(), f.lab1.address)
		if err != nil {
			t.Fatal(err)
		}
		checkPlacementFlag(t, f, server.ID, "Flag that lab-1 is a member of lab-1, the cluster it backs up, so its backups would go down with it",
			"lab-1, a backup server of the cluster lab-1, is a member of that cluster: its backups would go down with that member. "+
				"Move it to a physical machine of its own.")
	})
}

// checkPlacementFlag connects server as a backup server, attaches it to the
// only cluster, and checks that the preview says it will be flagged, and it
// is.
func checkPlacementFlag(t *testing.T, f *fixture, server int64, step, flag string) {
	t.Helper()
	if _, report := f.previewAndRun(t, ConnectBackupServerKind, ConnectBackupServerParameters{Machine: server}); report.State != changes.Succeeded {
		t.Fatalf("connect: %s %+v", report.State, report.Steps)
	}
	clusters, err := f.machines.Clusters(t.Context())
	if err != nil || len(clusters) != 1 {
		t.Fatalf("clusters: %v", err)
	}
	params, err := f.machines.AttachBackupServerParametersFor(t.Context(), server, clusters[0].ID, "", 7, 4, 6)
	if err != nil {
		t.Fatal(err)
	}
	params.RequestedBy = f.grace
	p, report := f.previewAndRun(t, AttachBackupServerKind, params)
	if names := stepNames(p.Steps); names[len(names)-1] != step {
		t.Fatalf("the preview's last step: %q", names[len(names)-1])
	}
	if report.State != changes.Succeeded {
		t.Fatalf("attach: %s %+v", report.State, report.Steps)
	}
	if msg := f.flagText(t, "backup placement:1"); msg != flag {
		t.Fatalf("the flag: %q", msg)
	}
	f.observeOnce(t)
	if msg := f.flagText(t, "backup placement:1"); msg != flag {
		t.Fatalf("the flag after a read: %q", msg)
	}
}

func TestTheKeysPrintableCopyIsAQRCodeOfItsText(t *testing.T) {
	t.Parallel()
	k, err := pbs.NewKey(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := qrRows(string(k.JSON))
	if err != nil {
		t.Fatal(err)
	}
	// The finder pattern in the top left corner: a dark square of seven,
	// a light ring inside, and a dark square of three in the middle.
	for y, want := range []string{"1111111", "1000001", "1011101", "1011101", "1011101", "1000001", "1111111"} {
		if rows[y][:7] != want {
			t.Fatalf("row %d starts %s", y, rows[y][:7])
		}
	}
}
