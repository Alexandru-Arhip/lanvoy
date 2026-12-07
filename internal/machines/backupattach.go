package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/pbs"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// What attaching a backup server sets up on it, as
// design/features/storage-and-backups.md describes: garbage collection
// daily, and a daily verification that rereads each backup not verified
// yet, and each again once its last verification is 30 days old.
const (
	gcSchedule     = "daily"
	verifySchedule = "daily"
	verifyAgain    = 30 // days
	// backupTokenName and checkTokenName are the names of a cluster's
	// tokens on the backup server: the one its members back up with, and
	// the one made for checking that they reach the server, removed after.
	backupTokenName = "backup"
	checkTokenName  = "check"
	// grantWait bounds how long the backup server takes to apply a
	// permission just given, which it reads from a cache it renews every
	// few seconds.
	grantWait = 30 * time.Second
)

// datastoreName is what a datastore may be named, as the backup server
// checks; storageName, a storage of Proxmox VE.
var (
	datastoreName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{2,31}$`)
	storageName   = regexp.MustCompile(`^[a-z][a-z0-9_.-]*[a-z0-9]$`)
)

// backupPoolsScript lists the backup server's ZFS pools, one per line.
const backupPoolsScript = `zpool list -H -o name 2>/dev/null || true`

// datasetScript creates the ZFS dataset a datastore lives in, when its
// first input line says create, then prints the dataset's mount point and
// whether it is mounted, as zfs list writes them; nothing when it does not
// exist. Its input gives the pool, then the datastore's name. The dataset
// is POOL/datastore/NAME, mounted at /mnt/datastore/NAME, where the backup
// server's own disk setup puts datastores; POOL/datastore holds them and is
// never mounted itself. It holds no single quote.
const datasetScript = `set -eu
read -r mode
read -r pool
read -r name
dataset="$pool/datastore/$name"
if [ "$mode" = create ]; then
  zfs list -H -o name "$pool/datastore" >/dev/null 2>&1 || zfs create -o canmount=off "$pool/datastore"
  zfs list -H -o name "$dataset" >/dev/null 2>&1 || zfs create -o mountpoint="/mnt/datastore/$name" "$dataset"
fi
zfs list -H -o mountpoint,mounted "$dataset" 2>/dev/null || true
`

// BackupPools returns the ZFS pools a backup server has, which a
// datastore can live on, and the one it runs from, which the form offers
// first; empty when it does not run from one.
func (s *Service) BackupPools(ctx context.Context, server int64) ([]string, string, error) {
	if _, err := s.BackupServer(ctx, server); err != nil {
		return nil, "", err
	}
	m, err := s.operable(ctx, server, false)
	if err != nil {
		return nil, "", err
	}
	out, err := s.runAsLanvoy(ctx, m, asRoot(AccountName, backupPoolsScript), nil)
	if err != nil {
		return nil, "", fmt.Errorf("read the pools of %s: %w", m.HostName, err)
	}
	pools := strings.Fields(string(out))
	root, err := s.rootPool(ctx, MemberStatus{Name: m.HostName, Machine: m.ID})
	if err != nil {
		return nil, "", err
	}
	if !slices.Contains(pools, root) {
		root = ""
	}
	return pools, root, nil
}

// AttachBackupServerParameters attach a backup server to a cluster, as
// previewed: the pool its datastore lives on, the datastore, named after
// the cluster, the storage the cluster knows it by, named after the server,
// and how the server runs on the cluster, "guest" or "member", which is
// flagged; empty when it runs elsewhere; how many daily, weekly and monthly
// backups of each guest the datastore keeps. RequestedBy is whose the key's
// printable copy is.
type AttachBackupServerParameters struct {
	Server      int64  `json:"server"`
	ServerName  string `json:"serverName"`
	Cluster     int64  `json:"cluster"`
	ClusterName string `json:"clusterName"`
	Pool        string `json:"pool"`
	Datastore   string `json:"datastore"`
	Storage     string `json:"storage"`
	Placement   string `json:"placement,omitempty"`
	KeepDaily   int    `json:"keepDaily"`
	KeepWeekly  int    `json:"keepWeekly"`
	KeepMonthly int    `json:"keepMonthly"`
	RequestedBy int64  `json:"requestedBy,omitempty"`
}

// dataset is the ZFS dataset the datastore lives in.
func (p AttachBackupServerParameters) dataset() string {
	return p.Pool + "/datastore/" + p.Datastore
}

// path is where the datastore lives.
func (p AttachBackupServerParameters) path() string {
	return "/mnt/datastore/" + p.Datastore
}

// user is the cluster's own account on the backup server.
func (p AttachBackupServerParameters) user() string {
	return AccountName + "-" + p.Datastore + "@pbs"
}

// pendingAttachment returns a backup server's attachment to a cluster;
// false when there is none.
func (s *Service) pendingAttachment(ctx context.Context, server, cluster int64) (BackupAttachment, bool, error) {
	list, err := s.backupAttachments(ctx, "a.server_id = $1 AND a.cluster_id = $2", server, cluster)
	if err != nil || len(list) == 0 {
		return BackupAttachment{}, false, err
	}
	return list[0], true, nil
}

// AttachBackupServerParametersFor checks that a backup server can be
// attached to a cluster, its datastore on pool, empty for the pool it runs
// from, keeping so many daily, weekly and monthly backups of each guest.
func (s *Service) AttachBackupServerParametersFor(ctx context.Context, server, cluster int64, pool string, daily, weekly, monthly int) (AttachBackupServerParameters, error) {
	p := AttachBackupServerParameters{Server: server, Cluster: cluster, Pool: pool, KeepDaily: daily, KeepWeekly: weekly, KeepMonthly: monthly}
	if err := checkKeeps(daily, weekly, monthly); err != nil {
		return p, err
	}
	b, err := s.BackupServer(ctx, server)
	if err != nil {
		return p, err
	}
	p.ServerName = b.Name
	c, err := s.operableCluster(ctx, cluster)
	if err != nil {
		return p, err
	}
	p.ClusterName = c.Name
	pending, resumes, err := s.pendingAttachment(ctx, server, cluster)
	if err != nil {
		return p, err
	}
	if resumes && !pending.AttachedAt.IsZero() {
		return p, fmt.Errorf("%s is attached to the cluster %s already", b.Name, c.Name)
	}
	pools, root, err := s.BackupPools(ctx, server)
	if err != nil {
		return p, err
	}
	if len(pools) == 0 {
		return p, fmt.Errorf("%s has no ZFS pool, which a datastore Lanvoy creates needs; create one on its disks first", b.Name)
	}
	if p.Pool == "" {
		p.Pool = root
		if p.Pool == "" {
			p.Pool = pools[0]
		}
	}
	if !slices.Contains(pools, p.Pool) {
		return p, fmt.Errorf("%s has no ZFS pool %s; it has %s", b.Name, p.Pool, strings.Join(pools, ", "))
	}
	p.Datastore, p.Storage = c.Name, strings.ToLower(b.Name)
	if resumes {
		p.Datastore, p.Storage = pending.Datastore, pending.Storage
	}
	if !datastoreName.MatchString(p.Datastore) {
		return p, fmt.Errorf("the datastore takes the cluster's name, %s, which a datastore cannot have: "+
			"3 to 32 letters, digits, dots, hyphens and underscores, not starting with a dot or hyphen", p.Datastore)
	}
	if !storageName.MatchString(p.Storage) {
		return p, fmt.Errorf("the storage takes the backup server's name, %s, which a storage of Proxmox VE cannot have", p.Storage)
	}
	if !resumes {
		if err := s.backupNamesFree(ctx, p, c); err != nil {
			return p, err
		}
	}
	if p.Placement, err = s.backupPlacement(ctx, server, cluster); err != nil {
		return p, err
	}
	return p, nil
}

// backupNamesFree refuses names a new attachment would take that another
// datastore, verification job or storage has already.
func (s *Service) backupNamesFree(ctx context.Context, p AttachBackupServerParameters, c Cluster) error {
	if slices.ContainsFunc(c.Status.Definitions, func(d proxmox.StorageDefinition) bool { return d.Name == p.Storage }) {
		return fmt.Errorf("the cluster %s has a storage %s already, the name the backup server's would take", c.Name, p.Storage)
	}
	client, err := s.backupClient(ctx, p.Server)
	if err != nil {
		return err
	}
	defer client.Close()
	stores, err := client.Datastores(ctx)
	if err != nil {
		return fmt.Errorf("read the datastores of %s: %w", p.ServerName, err)
	}
	if slices.ContainsFunc(stores, func(d pbs.Datastore) bool { return d.Name == p.Datastore }) {
		return fmt.Errorf("%s has a datastore %s already, the name the cluster's would take", p.ServerName, p.Datastore)
	}
	jobs, err := client.VerifyJobs(ctx)
	if err != nil {
		return fmt.Errorf("read the verification jobs of %s: %w", p.ServerName, err)
	}
	if slices.ContainsFunc(jobs, func(j pbs.VerifyJob) bool { return j.ID == p.Datastore }) {
		return fmt.Errorf("%s has a verification job %s already, the name the cluster's would take", p.ServerName, p.Datastore)
	}
	prunes, err := client.PruneJobs(ctx)
	if err != nil {
		return fmt.Errorf("read the prune jobs of %s: %w", p.ServerName, err)
	}
	if slices.ContainsFunc(prunes, func(j pbs.PruneJob) bool { return j.ID == p.Datastore }) {
		return fmt.Errorf("%s has a prune job %s already, the name the cluster's would take", p.ServerName, p.Datastore)
	}
	users, err := client.Users(ctx)
	if err != nil {
		return fmt.Errorf("read the users of %s: %w", p.ServerName, err)
	}
	if slices.Contains(users, p.user()) {
		return fmt.Errorf("%s has a user %s already, the name the cluster's account would take", p.ServerName, p.user())
	}
	return nil
}

func (s *Service) attachBackupServerAction(raw json.RawMessage) (changes.Action, error) {
	var p AttachBackupServerParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Server == 0 || p.Cluster == 0 || p.Pool == "" || p.Datastore == "" || p.Storage == "" {
		return nil, errors.New("attaching a backup server needs the server, the cluster, the pool, the datastore and the storage")
	}
	if p.KeepDaily == 0 && p.KeepWeekly == 0 && p.KeepMonthly == 0 {
		p.KeepDaily, p.KeepWeekly, p.KeepMonthly = SuggestedDaily, SuggestedWeekly, SuggestedMonthly
	}
	if err := checkKeeps(p.KeepDaily, p.KeepWeekly, p.KeepMonthly); err != nil {
		return nil, err
	}
	return &attachBackupServer{s: s, p: p}, nil
}

type attachBackupServer struct {
	s *Service
	p AttachBackupServerParameters
}

// Targets: the cluster, whose storage it joins, and the backup server.
func (a *attachBackupServer) Targets() []string {
	return []string{clusterTarget(a.p.Cluster), machineTarget(a.p.Server)}
}

func (a *attachBackupServer) Access() bool { return false }

func (a *attachBackupServer) Steps(ctx context.Context) ([]changes.Step, error) {
	if _, err := a.s.operableCluster(ctx, a.p.Cluster); err != nil {
		return nil, err
	}
	m, err := a.s.operable(ctx, a.p.Server, false)
	if err != nil {
		return nil, err
	}
	b, err := a.s.BackupServer(ctx, a.p.Server)
	if err != nil {
		return nil, err
	}
	who := "the person who asked"
	if a.p.RequestedBy != 0 {
		if err := a.s.db.QueryRow(ctx, "SELECT name FROM accounts.people WHERE id = $1", a.p.RequestedBy).Scan(&who); err != nil {
			return nil, fmt.Errorf("find who asks: %w", err)
		}
	}
	steps := []changes.Step{
		&datasetStep{s: a.s, m: m, p: a.p},
		&datastoreStep{s: a.s, p: a.p},
		&verifyJobStep{s: a.s, p: a.p},
		&pruneJobStep{s: a.s, server: a.p.Server, serverName: a.p.ServerName, cluster: a.p.ClusterName, store: a.p.Datastore,
			daily: a.p.KeepDaily, weekly: a.p.KeepWeekly, monthly: a.p.KeepMonthly},
		&backupKeyStep{s: a.s, p: a.p},
		&clusterAccountStep{s: a.s, p: a.p},
		&reachStep{s: a.s, p: a.p, fingerprint: b.Fingerprint},
		&backupStorageStep{s: a.s, p: a.p, fingerprint: b.Fingerprint},
		&attachedStep{s: a.s, p: a.p, who: who},
	}
	if a.p.Placement != "" {
		steps = append(steps, &placementStep{s: a.s, p: a.p})
	}
	return steps, nil
}

// datasetStep creates the ZFS dataset the datastore lives in.
type datasetStep struct {
	s *Service
	m Machine
	p AttachBackupServerParameters
}

func (st *datasetStep) Name() string {
	return fmt.Sprintf("Create the ZFS dataset %s on %s, mounted at %s", st.p.dataset(), st.p.ServerName, st.p.path())
}

func (st *datasetStep) Effects() changes.Effects { return changes.Effects{} }

func (st *datasetStep) run(ctx context.Context, mode string) (bool, error) {
	out, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, datasetScript), []byte(mode+"\n"+st.p.Pool+"\n"+st.p.Datastore+"\n"))
	if err != nil {
		return false, fmt.Errorf("the dataset %s on %s: %w", st.p.dataset(), st.p.ServerName, err)
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return false, nil
	}
	if len(fields) != 2 || fields[0] != st.p.path() {
		return false, fmt.Errorf("the dataset %s on %s is mounted at %s, not %s", st.p.dataset(), st.p.ServerName, strings.TrimSpace(string(out)), st.p.path())
	}
	return fields[1] == "yes", nil
}

func (st *datasetStep) Done(ctx context.Context) (bool, error) { return st.run(ctx, "check") }

func (st *datasetStep) Do(ctx context.Context) error {
	_, err := st.run(ctx, "create")
	return err
}

func (st *datasetStep) Check(ctx context.Context) error {
	mounted, err := st.run(ctx, "check")
	if err == nil && !mounted {
		err = fmt.Errorf("the dataset %s on %s is not mounted", st.p.dataset(), st.p.ServerName)
	}
	return err
}

// datastoreStep creates the datastore, with garbage collection.
type datastoreStep struct {
	s *Service
	p AttachBackupServerParameters
}

func (st *datastoreStep) Name() string {
	return fmt.Sprintf("Create the datastore %s on %s at %s, with garbage collection daily", st.p.Datastore, st.p.ServerName, st.p.path())
}

func (st *datastoreStep) Effects() changes.Effects { return changes.Effects{} }

func (st *datastoreStep) Done(ctx context.Context) (bool, error) {
	client, err := st.s.backupClient(ctx, st.p.Server)
	if err != nil {
		return false, err
	}
	defer client.Close()
	stores, err := client.Datastores(ctx)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(stores, func(d pbs.Datastore) bool { return d.Name == st.p.Datastore })
	if i >= 0 && stores[i].Path != st.p.path() {
		return false, fmt.Errorf("the datastore %s on %s is at %s, not %s", st.p.Datastore, st.p.ServerName, stores[i].Path, st.p.path())
	}
	return i >= 0, nil
}

func (st *datastoreStep) Do(ctx context.Context) error {
	client, err := st.s.backupClient(ctx, st.p.Server)
	if err != nil {
		return err
	}
	defer client.Close()
	return client.CreateDatastore(ctx, st.p.Datastore, st.p.path(), gcSchedule, "Lanvoy: backups of the cluster "+st.p.ClusterName)
}

func (st *datastoreStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s lists no datastore %s", st.p.ServerName, st.p.Datastore)
	}
	return err
}

// verifyJobStep has the backup server reread the datastore's backups.
type verifyJobStep struct {
	s *Service
	p AttachBackupServerParameters
}

func (st *verifyJobStep) Name() string {
	return fmt.Sprintf("Have %s verify the backups in %s daily: each not verified yet, and each again %d days after its last verification",
		st.p.ServerName, st.p.Datastore, verifyAgain)
}

func (st *verifyJobStep) Effects() changes.Effects { return changes.Effects{} }

func (st *verifyJobStep) Done(ctx context.Context) (bool, error) {
	client, err := st.s.backupClient(ctx, st.p.Server)
	if err != nil {
		return false, err
	}
	defer client.Close()
	jobs, err := client.VerifyJobs(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(jobs, func(j pbs.VerifyJob) bool { return j.ID == st.p.Datastore && j.Store == st.p.Datastore }), nil
}

func (st *verifyJobStep) Do(ctx context.Context) error {
	client, err := st.s.backupClient(ctx, st.p.Server)
	if err != nil {
		return err
	}
	defer client.Close()
	skip, days := true, verifyAgain
	return client.CreateVerifyJob(ctx, pbs.VerifyJob{ID: st.p.Datastore, Store: st.p.Datastore, Schedule: verifySchedule,
		IgnoreVerified: &skip, OutdatedAfter: &days, Comment: "Lanvoy: proves the backups of the cluster " + st.p.ClusterName + " can be restored"})
}

func (st *verifyJobStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s lists no verification job %s", st.p.ServerName, st.p.Datastore)
	}
	return err
}

// backupKeyStep creates the key that encrypts the cluster's backups and
// keeps it sealed, before it leaves Lanvoy, so a step that fails later
// never leaves backups encrypted with a key Lanvoy does not hold.
type backupKeyStep struct {
	s *Service
	p AttachBackupServerParameters
}

func (st *backupKeyStep) Name() string {
	return fmt.Sprintf("Create a key that encrypts the backups of %s before they leave the cluster, and seal it among Lanvoy's secrets", st.p.ClusterName)
}

func (st *backupKeyStep) Effects() changes.Effects { return changes.Effects{} }

func (st *backupKeyStep) Done(ctx context.Context) (bool, error) {
	_, found, err := st.s.pendingAttachment(ctx, st.p.Server, st.p.Cluster)
	return found, err
}

func (st *backupKeyStep) Do(ctx context.Context) error {
	key, err := pbs.NewKey(st.s.now())
	if err != nil {
		return err
	}
	var keyFor *int64
	if st.p.RequestedBy != 0 {
		keyFor = &st.p.RequestedBy
	}
	return pgx.BeginFunc(ctx, st.s.db, func(tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO live.backup_attachments (server_id, cluster_id, datastore, storage, encryption_key, key_fingerprint, key_created_at, key_for,
			                                     keep_daily, keep_weekly, keep_monthly)
			VALUES ($1, $2, $3, $4, '\x', $5, $6, $7, $8, $9, $10) RETURNING id`,
			st.p.Server, st.p.Cluster, st.p.Datastore, st.p.Storage, key.Fingerprint, key.Created, keyFor,
			st.p.KeepDaily, st.p.KeepWeekly, st.p.KeepMonthly).Scan(&id); err != nil {
			return fmt.Errorf("keep the key: %w", err)
		}
		_, err := tx.Exec(ctx, "UPDATE live.backup_attachments SET encryption_key = $2 WHERE id = $1", id, st.s.box.Seal(key.JSON, backupKeyPlace(id)))
		return err
	})
}

func (st *backupKeyStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = errors.New("Lanvoy keeps no key for the backups") //nolint:staticcheck // Lanvoy is a name.
	}
	return err
}

func backupKeyPlace(attachment int64) string {
	return fmt.Sprintf("the key that encrypts backups, attachment %d", attachment)
}

// attachmentKey opens the key Lanvoy keeps for an attachment.
func (s *Service) attachmentKey(ctx context.Context, id int64) (pbs.Key, error) {
	var sealed []byte
	if err := s.db.QueryRow(ctx, "SELECT encryption_key FROM live.backup_attachments WHERE id = $1", id).Scan(&sealed); err != nil {
		return pbs.Key{}, err
	}
	file, err := s.box.Open(sealed, backupKeyPlace(id))
	if err != nil {
		return pbs.Key{}, fmt.Errorf("the key Lanvoy keeps for the backups: %w", err)
	}
	return pbs.ReadKey(file)
}

// clusterAccountStep creates the cluster's own account on the backup
// server, which may back up to its datastore and restore its own backups,
// and nothing else: not prune, not delete.
type clusterAccountStep struct {
	s *Service
	p AttachBackupServerParameters
}

func (st *clusterAccountStep) Name() string {
	return fmt.Sprintf("Create the cluster's own account on %s, %s, which may back up to the datastore %s and restore its own backups, and nothing else",
		st.p.ServerName, st.p.user(), st.p.Datastore)
}

func (st *clusterAccountStep) Effects() changes.Effects { return changes.Effects{} }

func (st *clusterAccountStep) Done(ctx context.Context) (bool, error) {
	client, err := st.s.backupClient(ctx, st.p.Server)
	if err != nil {
		return false, err
	}
	defer client.Close()
	return accountMay(ctx, client, st.p.user(), st.p.Datastore)
}

// accountMay reports whether authID may back up to the datastore.
func accountMay(ctx context.Context, client *pbs.Client, authID, store string) (bool, error) {
	acls, err := client.ACLs(ctx, "/datastore/"+store)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(acls, func(a pbs.ACL) bool { return a.AuthID == authID && a.Role == pbs.BackupRole }), nil
}

// waitGranted waits until the backup server lists the datastore to the
// token id, which it does a few seconds after the token's permission is
// given, as its cache renews.
func (s *Service) waitGranted(ctx context.Context, host string, port int, id, secret, fingerprint, store string) error {
	client, err := pbs.New(net.JoinHostPort(host, strconv.Itoa(port)), id, secret, fingerprint)
	if err != nil {
		return err
	}
	defer client.Close()
	poll := s.backupTaskPoll
	if poll <= 0 {
		poll = time.Second
	}
	deadline := time.Now().Add(grantWait)
	for {
		stores, err := client.Visible(ctx)
		if err != nil {
			return fmt.Errorf("list the datastores the token %s sees: %w", id, err)
		}
		if slices.Contains(stores, store) {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("the backup server lists no datastore %s to the token %s after %s", store, id, grantWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

func (st *clusterAccountStep) Do(ctx context.Context) error {
	client, err := st.s.backupClient(ctx, st.p.Server)
	if err != nil {
		return err
	}
	defer client.Close()
	users, err := client.Users(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(users, st.p.user()) {
		if err := client.CreateUser(ctx, st.p.user(), "Lanvoy: backups of the cluster "+st.p.ClusterName); err != nil {
			return err
		}
	}
	return client.Grant(ctx, "/datastore/"+st.p.Datastore, pbs.BackupRole, st.p.user())
}

func (st *clusterAccountStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s may not back up to the datastore %s", st.p.user(), st.p.Datastore)
	}
	return err
}

// backupStorageAdded reports whether the cluster has the attachment's
// storage, on its backup server's datastore.
func (s *Service) backupStorageAdded(ctx context.Context, p AttachBackupServerParameters) (bool, error) {
	client, err := s.clusterClient(ctx, p.Cluster)
	if err != nil {
		return false, err
	}
	defer client.Close()
	defs, err := client.StorageDefinitions(ctx)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(defs, func(d proxmox.StorageDefinition) bool { return d.Name == p.Storage })
	if i < 0 {
		return false, nil
	}
	if d := defs[i]; d.Type != proxmox.BackupServerType || d.Store != p.Datastore {
		return false, fmt.Errorf("the cluster %s has a storage %s already, which is not the datastore %s of %s", p.ClusterName, p.Storage, p.Datastore, p.ServerName)
	}
	return true, nil
}

// onlineMembers returns the cluster's members that are online now.
func (s *Service) onlineMembers(ctx context.Context, cluster int64) ([]string, error) {
	c, err := s.operableCluster(ctx, cluster)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range c.Status.Members {
		if m.Online {
			out = append(out, m.Name)
		}
	}
	return out, nil
}

// reachStep checks that every online member reaches the backup server,
// trusts its certificate and signs in, before the cluster's storage
// changes. A member's scan names its token's secret in its address, which
// Proxmox VE logs, so it uses a token made for the check, removed after it.
type reachStep struct {
	s           *Service
	p           AttachBackupServerParameters
	fingerprint string
}

func (st *reachStep) Name() string {
	return fmt.Sprintf("Check that every online member of %s reaches %s and trusts its certificate, through an API token made for the check and removed after it",
		st.p.ClusterName, st.p.ServerName)
}

func (st *reachStep) Effects() changes.Effects { return changes.Effects{} }

// Done: once the storage is added, its members' state tells instead.
func (st *reachStep) Done(ctx context.Context) (bool, error) {
	return st.s.backupStorageAdded(ctx, st.p)
}

func (st *reachStep) Do(ctx context.Context) error {
	m, err := st.s.Machine(ctx, st.p.Server)
	if err != nil {
		return err
	}
	host, port := st.s.backupEndpoint(m)
	members, err := st.s.onlineMembers(ctx, st.p.Cluster)
	if err != nil {
		return err
	}
	server, err := st.s.backupClient(ctx, st.p.Server)
	if err != nil {
		return err
	}
	defer server.Close()
	id, secret, err := server.GenerateToken(ctx, st.p.user(), checkTokenName, "Lanvoy: checks that the cluster's members reach the server")
	if err != nil {
		return fmt.Errorf("make the token for the check: %w", err)
	}
	defer func() { _ = server.DeleteToken(context.WithoutCancel(ctx), st.p.user(), checkTokenName) }()
	if err := server.Grant(ctx, "/datastore/"+st.p.Datastore, pbs.BackupRole, id); err != nil {
		return err
	}
	if err := st.s.waitGranted(ctx, host, port, id, secret, st.fingerprint, st.p.Datastore); err != nil {
		return err
	}
	cluster, err := st.s.clusterClient(ctx, st.p.Cluster)
	if err != nil {
		return err
	}
	defer cluster.Close()
	var failed []string
	for _, member := range members {
		stores, err := cluster.ScanBackupServer(ctx, member, host, port, id, secret, st.fingerprint)
		switch {
		case err != nil:
			failed = append(failed, fmt.Sprintf("%s: %v", member, err))
		case !slices.Contains(stores, st.p.Datastore):
			failed = append(failed, fmt.Sprintf("%s: the server lists no datastore %s to it", member, st.p.Datastore))
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("not every online member of %s reaches %s: %s", st.p.ClusterName, st.p.ServerName, strings.Join(failed, "; "))
	}
	return nil
}

func (st *reachStep) Check(context.Context) error { return nil }

// backupStorageStep adds the datastore to the cluster as a storage for
// backups, encrypted with the key, signed in with the cluster's token,
// made here so its secret never leaves the step: the cluster keeps it, and
// Lanvoy does not. It then waits until every online member can use it.
type backupStorageStep struct {
	s           *Service
	p           AttachBackupServerParameters
	fingerprint string
}

func (st *backupStorageStep) Name() string {
	return fmt.Sprintf("Add the datastore %s to %s as the storage %s, for backups, encrypted with the key, signed in with a new API token of %s, "+
		"and check that every online member can use it", st.p.Datastore, st.p.ClusterName, st.p.Storage, st.p.user())
}

func (st *backupStorageStep) Effects() changes.Effects { return changes.Effects{} }

func (st *backupStorageStep) Done(ctx context.Context) (bool, error) {
	return st.s.backupStorageAdded(ctx, st.p)
}

func (st *backupStorageStep) Do(ctx context.Context) error {
	a, found, err := st.s.pendingAttachment(ctx, st.p.Server, st.p.Cluster)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("Lanvoy keeps no key for the backups") //nolint:staticcheck // Lanvoy is a name.
	}
	key, err := st.s.attachmentKey(ctx, a.ID)
	if err != nil {
		return err
	}
	m, err := st.s.Machine(ctx, st.p.Server)
	if err != nil {
		return err
	}
	host, port := st.s.backupEndpoint(m)
	server, err := st.s.backupClient(ctx, st.p.Server)
	if err != nil {
		return err
	}
	defer server.Close()
	id, secret, err := server.GenerateToken(ctx, st.p.user(), backupTokenName, "Lanvoy: backs up the cluster "+st.p.ClusterName)
	if err != nil {
		return fmt.Errorf("make the cluster's token: %w", err)
	}
	if err := server.Grant(ctx, "/datastore/"+st.p.Datastore, pbs.BackupRole, id); err != nil {
		return err
	}
	// Proxmox VE adds the storage only once the server lists the datastore
	// to the token.
	if err := st.s.waitGranted(ctx, host, port, id, secret, st.fingerprint, st.p.Datastore); err != nil {
		return err
	}
	cluster, err := st.s.clusterClient(ctx, st.p.Cluster)
	if err != nil {
		return err
	}
	defer cluster.Close()
	return cluster.AddBackupStorage(ctx, proxmox.BackupStorage{Name: st.p.Storage, Server: host, Port: port, Datastore: st.p.Datastore,
		Username: id, Password: secret, Fingerprint: st.fingerprint, EncryptionKey: key.JSON})
}

func (st *backupStorageStep) Check(ctx context.Context) error {
	cluster, err := st.s.clusterClient(ctx, st.p.Cluster)
	if err != nil {
		return err
	}
	defer cluster.Close()
	members, err := st.s.onlineMembers(ctx, st.p.Cluster)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(st.s.storageWait)
	for {
		var inactive []string
		for _, member := range members {
			states, err := cluster.StorageStates(ctx, member)
			if err != nil || !slices.ContainsFunc(states, func(s proxmox.StorageState) bool { return s.Name == st.p.Storage && s.Active }) {
				inactive = append(inactive, member)
			}
		}
		if len(inactive) == 0 {
			return st.s.observeCluster(ctx, st.p.Cluster)
		}
		if !time.Now().Before(deadline) {
			verb := "do"
			if len(inactive) == 1 {
				verb = "does"
			}
			return fmt.Errorf("%s %s not report the storage %s active after %s", joinNames(inactive), verb, st.p.Storage, st.s.storageWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(st.s.joinPoll):
		}
	}
}

// attachedStep records the attachment as done, which offers the key's
// printable copy to the person who asked, once.
type attachedStep struct {
	s   *Service
	p   AttachBackupServerParameters
	who string
}

func (st *attachedStep) Name() string {
	return fmt.Sprintf("Offer %s the printable copy of the key, once, to keep offline; no one sees the key again", st.who)
}

func (st *attachedStep) Effects() changes.Effects { return changes.Effects{} }

func (st *attachedStep) Done(ctx context.Context) (bool, error) {
	a, found, err := st.s.pendingAttachment(ctx, st.p.Server, st.p.Cluster)
	return found && !a.AttachedAt.IsZero(), err
}

func (st *attachedStep) Do(ctx context.Context) error {
	if _, err := st.s.db.Exec(ctx, "UPDATE live.backup_attachments SET attached_at = $3 WHERE server_id = $1 AND cluster_id = $2",
		st.p.Server, st.p.Cluster, st.s.now()); err != nil {
		return err
	}
	st.s.flagBackupAttachments(ctx, "a.server_id = $1 AND a.cluster_id = $2", st.p.Server, st.p.Cluster)
	st.s.notify(st.p.Server)
	return nil
}

func (st *attachedStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = errors.New("the attachment is not recorded")
	}
	return err
}

// placementStep flags a backup server that runs on the cluster it backs
// up, which the preview shows before approval.
type placementStep struct {
	s *Service
	p AttachBackupServerParameters
}

func (st *placementStep) Name() string {
	what := "runs as a guest of"
	if st.p.Placement == "member" {
		what = "is a member of"
	}
	return fmt.Sprintf("Flag that %s %s %s, the cluster it backs up, so its backups would go down with it", st.p.ServerName, what, st.p.ClusterName)
}

func (st *placementStep) Effects() changes.Effects { return changes.Effects{} }

func (st *placementStep) Done(context.Context) (bool, error) { return false, nil }

func (st *placementStep) Do(ctx context.Context) error {
	a, found, err := st.s.pendingAttachment(ctx, st.p.Server, st.p.Cluster)
	if err != nil || !found || st.s.flags == nil {
		return err
	}
	return st.s.flags.Raise(ctx, backupPlacementFlag(a.ID), flags.Attention, placementText(st.p.ServerName, st.p.ClusterName, st.p.Placement))
}

func (st *placementStep) Check(context.Context) error { return nil }
