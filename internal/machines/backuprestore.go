package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// Restoring a guest, as design/features/storage-and-backups.md describes:
// over the guest itself, which destroys its state since the backup, or as a
// new guest, with an identity of its own, as a copy takes one.
const (
	RestoreGuestKind = "restore-guest"
	RestoreAsNewKind = "restore-guest-as-new"
)

// ErrNoBackup means the guest has no such backup.
var ErrNoBackup = errors.New("the guest has no such backup")

// Backup is one backup of a guest a backup server holds: on which
// attachment's datastore, as which storage of its cluster; the guest, by
// kind, ID, record and name, as Lanvoy knew it, and whether Lanvoy built
// it; when it was taken, by which job, with its notes, size, encryption
// and last verification.
type Backup struct {
	Attachment     int64
	Server         int64
	ServerName     string
	Storage        string
	Datastore      string
	Cluster        int64
	Kind           string
	GuestID        int
	TakenAt        time.Time
	Machine        int64
	GuestName      string
	Built          bool
	Job            int64
	JobName        string
	Notes          string
	Size           int64
	Encrypted      bool
	KeyFingerprint string
	Verified       string
	VerifiedAt     time.Time
}

// Volume is the backup as its cluster names it.
func (b Backup) Volume() string { return proxmox.BackupVolume(b.Storage, b.Kind, b.GuestID, b.TakenAt) }

// TakenText writes when the backup was taken, as previews give it.
func (b Backup) TakenText() string { return b.TakenAt.UTC().Format("2006-01-02 15:04 UTC") }

// backups returns the backups the condition on b, the backup, and a, its
// attachment, selects, the newest first.
func (s *Service) backups(ctx context.Context, where string, args ...any) ([]Backup, error) {
	rows, err := s.db.Query(ctx, `
		SELECT b.attachment_id, a.server_id, m.host_name, a.storage, a.datastore, a.cluster_id, b.kind, b.guest_id, b.taken_at,
		       coalesce(b.machine_id, 0), b.guest_name, b.built, coalesce(b.job_id, 0), coalesce(j.name, ''), b.notes, b.size, b.encrypted,
		       b.key_fingerprint, b.verified, b.verified_at
		FROM live.backups b
		JOIN live.backup_attachments a ON a.id = b.attachment_id
		JOIN live.machines m ON m.id = a.server_id
		LEFT JOIN live.backup_jobs j ON j.id = b.job_id
		WHERE `+where+` ORDER BY b.taken_at DESC, b.guest_id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Backup, error) {
		var b Backup
		var verified *time.Time
		err := row.Scan(&b.Attachment, &b.Server, &b.ServerName, &b.Storage, &b.Datastore, &b.Cluster, &b.Kind, &b.GuestID, &b.TakenAt,
			&b.Machine, &b.GuestName, &b.Built, &b.Job, &b.JobName, &b.Notes, &b.Size, &b.Encrypted, &b.KeyFingerprint, &b.Verified, &verified)
		if verified != nil {
			b.VerifiedAt = *verified
		}
		return b, err
	})
}

// GuestBackups returns the backups of a guest of a cluster, by its record,
// which may be gone, the newest first.
func (s *Service) GuestBackups(ctx context.Context, cluster, machine int64) ([]Backup, error) {
	return s.backups(ctx, "a.cluster_id = $1 AND b.machine_id = $2", cluster, machine)
}

// backupOf returns one backup of a guest of a cluster.
func (s *Service) backupOf(ctx context.Context, cluster, machine, attachment int64, taken time.Time) (Backup, error) {
	list, err := s.backups(ctx, "a.cluster_id = $1 AND b.machine_id = $2 AND b.attachment_id = $3 AND b.taken_at = $4", cluster, machine, attachment, taken)
	if err != nil {
		return Backup{}, err
	}
	if len(list) == 0 {
		return Backup{}, ErrNoBackup
	}
	return list[0], nil
}

// AttachmentOf returns the attachment of a backup server to a cluster,
// attaching finished.
func (s *Service) AttachmentOf(ctx context.Context, server, cluster int64) (int64, error) {
	list, err := s.backupAttachments(ctx, "a.server_id = $1 AND a.cluster_id = $2 AND a.attached_at IS NOT NULL", server, cluster)
	if err != nil {
		return 0, err
	}
	if len(list) == 0 {
		return 0, ErrNoAttachment
	}
	return list[0].ID, nil
}

// serverReached refuses a restore from a backup server Lanvoy cannot reach
// now.
func (s *Service) serverReached(ctx context.Context, b Backup) error {
	client, err := s.backupClient(ctx, b.Server)
	if err != nil {
		return err
	}
	defer client.Close()
	if _, err := client.Version(ctx); err != nil {
		return fmt.Errorf("the backup server %s cannot be reached, so no restore starts from it: %w", b.ServerName, err)
	}
	return nil
}

// RestoreParameters restore a guest over itself from one of its backups,
// as previewed. Running says whether it ran then, so it starts again after
// the restore, a retry's included.
type RestoreParameters struct {
	Cluster     int64     `json:"cluster"`
	Machine     int64     `json:"machine"`
	Attachment  int64     `json:"attachment"`
	TakenAt     time.Time `json:"takenAt"`
	Running     bool      `json:"running"`
	RequestedBy int64     `json:"requestedBy,omitempty"`
}

// RestoreParametersFor checks a restore of a guest over itself.
func (s *Service) RestoreParametersFor(ctx context.Context, cluster, machine, attachment int64, taken time.Time) (RestoreParameters, error) {
	p := RestoreParameters{Cluster: cluster, Machine: machine, Attachment: attachment, TakenAt: taken}
	m, g, err := s.guestOf(ctx, machine)
	if err != nil {
		return p, err
	}
	if m.Cluster.ID != cluster {
		return p, fmt.Errorf("%s is no guest of that cluster", m.HostName)
	}
	p.Running = g.State == "running"
	b, err := s.backupOf(ctx, cluster, machine, attachment, taken)
	if err != nil {
		return p, err
	}
	return p, s.serverReached(ctx, b)
}

func (s *Service) restoreGuestAction(raw json.RawMessage) (changes.Action, error) {
	var p RestoreParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cluster == 0 || p.Machine == 0 || p.Attachment == 0 || p.TakenAt.IsZero() {
		return nil, errors.New("restoring a guest needs the guest and its backup")
	}
	return &restoreGuest{s: s, p: p}, nil
}

type restoreGuest struct {
	s *Service
	p RestoreParameters
}

func (a *restoreGuest) Targets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *restoreGuest) Access() bool { return false }

// Steps: the guest shuts down, its backup is restored over it, it starts
// again if it ran, then its accounts are brought in line with access as it
// stands, since the backup holds them as they were.
func (a *restoreGuest) Steps(ctx context.Context) ([]changes.Step, error) {
	s := a.s
	m, g, err := s.guestOf(ctx, a.p.Machine)
	if err != nil {
		return nil, err
	}
	b, err := s.backupOf(ctx, a.p.Cluster, a.p.Machine, a.p.Attachment, a.p.TakenAt)
	if err != nil {
		return nil, err
	}
	if err := s.serverReached(ctx, b); err != nil {
		return nil, err
	}
	d, ok := firstDisk(g)
	if !ok {
		return nil, fmt.Errorf("%s has no disk to restore onto", m.HostName)
	}
	running := a.p.Running
	from := "its backup of " + b.TakenText()
	var steps []changes.Step
	if running {
		steps = append(steps, &guestPowerStep{s: s, m: m, guest: g, cluster: a.p.Cluster, action: proxmox.Shutdown, why: " to restore it from " + from})
	}
	steps = append(steps, &restoreOverStep{s: s, m: m, guest: g, backup: b, storage: d.Storage})
	if running {
		steps = append(steps, &guestPowerStep{s: s, m: m, guest: g, cluster: a.p.Cluster, action: proxmox.Start, why: " from " + from})
	}
	if m.OSReached {
		steps = append(steps, &accountsInLineStep{s: s, m: m, from: from, what: "restore", running: running})
	}
	return steps, nil
}

// restoreOverStep restores a stopped guest from its backup, over itself,
// its disks on the storage of its first.
type restoreOverStep struct {
	s       *Service
	m       Machine
	guest   Guest
	backup  Backup
	storage string
}

func (st *restoreOverStep) Name() string {
	return fmt.Sprintf("Restore the %s %s over itself from its backup of %s on %s, its disks onto %s: everything returns to that moment; "+
		"if the restore fails, %s stays stopped, and a retry restores it again", kindWord(st.guest.Kind), st.m.HostName, st.backup.TakenText(),
		st.backup.ServerName, st.storage, st.m.HostName)
}

func (st *restoreOverStep) Effects() changes.Effects {
	return changes.Effects{Destroys: []string{fmt.Sprintf("everything %s took since its backup of %s; it cannot be undone", st.m.HostName, st.backup.TakenText())}}
}

// Done: a restore leaves nothing to tell it by, so it runs again on a
// retry, as one that failed halfway must.
func (st *restoreOverStep) Done(context.Context) (bool, error) { return false, nil }

func (st *restoreOverStep) Do(ctx context.Context) error {
	if err := st.s.serverReached(ctx, st.backup); err != nil {
		return err
	}
	client, err := st.s.clusterClient(ctx, st.backup.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if err != nil {
		return err
	}
	if err := client.Restore(ctx, res.Node, res.Kind, res.ID, st.backup.Volume(), st.storage, true); err != nil {
		return fmt.Errorf("restore %s from its backup of %s: %w", st.m.HostName, st.backup.TakenText(), err)
	}
	return nil
}

func (st *restoreOverStep) Check(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.backup.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	_, err = guestNow(ctx, client, st.guest)
	return err
}

// RestoreAsNewParameters restore a guest's backup as a new guest, as
// previewed: the backup, of a guest that may be gone; the new guest's
// name, member, storage for its disks, and address from a plan subnet.
type RestoreAsNewParameters struct {
	Cluster     int64      `json:"cluster"`
	Original    int64      `json:"original"`
	Attachment  int64      `json:"attachment"`
	TakenAt     time.Time  `json:"takenAt"`
	Name        string     `json:"name"`
	Member      string     `json:"member"`
	Storage     string     `json:"storage"`
	Subnet      int64      `json:"subnet"`
	Address     netip.Addr `json:"address"`
	RequestedBy int64      `json:"requestedBy,omitempty"`
}

// recordedGuest reads what the record holds of a guest, gone or not: its
// name, its cluster's read of it, and whether Lanvoy built it.
func (s *Service) recordedGuest(ctx context.Context, machine int64) (string, Guest, bool, error) {
	var name string
	var g *Guest
	var state State
	if err := s.db.QueryRow(ctx, "SELECT host_name, guest, state FROM live.machines WHERE id = $1", machine).Scan(&name, &g, &state); err != nil {
		return "", Guest{}, false, err
	}
	if g == nil {
		return "", Guest{}, false, fmt.Errorf("the machine %d is no guest", machine)
	}
	return name, *g, state == Built, nil
}

// RestoreAsNewParametersFor checks a restore of a backup as a new guest on
// a member, its disks on storage, empty for those of the original, and
// takes the next free address of its subnet.
func (s *Service) RestoreAsNewParametersFor(ctx context.Context, person, cluster, original, attachment int64, taken time.Time,
	name string, subnet int64, member, storage string) (RestoreAsNewParameters, error) {
	p := RestoreAsNewParameters{Cluster: cluster, Original: original, Attachment: attachment, TakenAt: taken, Name: name, Member: member,
		Storage: storage, Subnet: subnet, RequestedBy: person}
	if s.addresses == nil {
		return p, errors.New("this Lanvoy keeps no address plan")
	}
	if _, _, err := s.checkRestoreAsNew(ctx, &p); err != nil {
		return p, err
	}
	var err error
	if p.Address, err = s.addresses.Offer(ctx, subnet); err != nil {
		return p, err
	}
	return p, nil
}

// checkRestoreAsNew checks that a backup can be restored as p asks, now,
// filling in the member and storage of the original where p names none,
// and returns the backup and the original as the record holds it.
func (s *Service) checkRestoreAsNew(ctx context.Context, p *RestoreAsNewParameters) (Backup, Guest, error) {
	c, err := s.operableCluster(ctx, p.Cluster)
	if err != nil {
		return Backup{}, Guest{}, err
	}
	b, err := s.backupOf(ctx, p.Cluster, p.Original, p.Attachment, p.TakenAt)
	if err != nil {
		return Backup{}, Guest{}, err
	}
	_, g, _, err := s.recordedGuest(ctx, p.Original)
	if err != nil {
		return Backup{}, Guest{}, err
	}
	switch {
	case !hostNamePattern.MatchString(p.Name):
		return b, g, fmt.Errorf("%q is no host name: small letters, digits and hyphens, at most 63", p.Name)
	case p.Subnet == 0:
		return b, g, errors.New("the restored guest needs a subnet of the plan for its address")
	case !b.Built:
		return b, g, fmt.Errorf("Lanvoy restores as new only the guests it built, whose systems take a new identity from it; %s is not one", b.GuestName) //nolint:staticcheck // Lanvoy is a name.
	case len(g.Cards) == 0:
		return b, g, fmt.Errorf("%s has no network card for the new guest's address", b.GuestName)
	}
	if p.Member == "" {
		p.Member = g.Node
	}
	if p.Storage == "" {
		if d, ok := firstDisk(g); ok {
			p.Storage = d.Storage
		}
	}
	if taken, err := s.guestNamed(ctx, p.Cluster, p.Name); err != nil {
		return b, g, err
	} else if taken != 0 {
		if held, err := s.Machine(ctx, taken); err != nil || !p.Address.IsValid() || held.Address != p.Address.String() {
			return b, g, fmt.Errorf("the cluster %s already has a guest called %s", c.Name, p.Name)
		}
	}
	needs := guestNeeds(g)
	needs.Storage = p.Storage
	rooms, _, _, err := s.Room(ctx, p.Cluster, needs)
	if err != nil {
		return b, g, err
	}
	i := slices.IndexFunc(rooms, func(r MemberRoom) bool { return r.Member == p.Member })
	switch {
	case i < 0:
		return b, g, fmt.Errorf("the cluster %s has no member %s", c.Name, p.Member)
	case !rooms[i].Holds:
		return b, g, fmt.Errorf("%s cannot hold the restored guest: %s", p.Member, rooms[i].Why)
	}
	return b, g, s.serverReached(ctx, b)
}

func (s *Service) restoreAsNewAction(raw json.RawMessage) (changes.Action, error) {
	var p RestoreAsNewParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cluster == 0 || p.Original == 0 || p.Attachment == 0 || p.TakenAt.IsZero() || p.Name == "" || !p.Address.IsValid() {
		return nil, errors.New("restoring a backup as a new guest needs the backup, the new guest's name and its address")
	}
	return &restoreAsNew{s: s, p: p}, nil
}

type restoreAsNew struct {
	s *Service
	p RestoreAsNewParameters
}

// Targets: the cluster, so its reads take the new guest as Lanvoy's own.
func (a *restoreAsNew) Targets() []string { return []string{clusterTarget(a.p.Cluster)} }

func (a *restoreAsNew) Access() bool { return false }

// Steps: the backup is restored under a new ID, then built as a copy is,
// with a new identity; accounts it holds of people without access now are
// locked.
func (a *restoreAsNew) Steps(ctx context.Context) ([]changes.Step, error) {
	s, p := a.s, a.p
	b, g, err := s.checkRestoreAsNew(ctx, &p)
	if err != nil {
		return nil, err
	}
	c, err := s.operableCluster(ctx, p.Cluster)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(c.Status.Members, func(ms MemberStatus) bool { return ms.Name == p.Member })
	if i < 0 || c.Status.Members[i].Machine == 0 {
		return nil, fmt.Errorf("Lanvoy does not reach %s's system, which restoring a guest as new needs", p.Member) //nolint:staticcheck // Lanvoy is a name.
	}
	member, err := s.Machine(ctx, c.Status.Members[i].Machine)
	if err != nil {
		return nil, err
	}
	if !member.OSReached || !member.Reachable {
		return nil, fmt.Errorf("Lanvoy does not reach %s's system, which restoring a guest as new needs", p.Member) //nolint:staticcheck // Lanvoy is a name.
	}
	subnet, err := s.addresses.SubnetFor(ctx, p.Subnet)
	if err != nil {
		return nil, err
	}
	if !subnet.Network.Contains(p.Address) {
		return nil, fmt.Errorf("%s is not in the subnet %s", p.Address, subnet.Network)
	}
	keys, err := s.EmergencyKeys(ctx)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, errors.New("the company's emergency keys must be registered before Lanvoy restores a guest as new")
	}
	d, _ := firstDisk(g)
	gp := &guestPlan{s: s, cluster: c.Name, member: memberRef{id: member.ID, name: p.Member}, subnet: subnet, keys: keys,
		original: &Machine{ID: p.Original, HostName: b.GuestName},
		p: CreateGuestParameters{
			Cluster: p.Cluster, Kind: b.Kind, Name: p.Name, Member: p.Member, CPUs: g.CPUs, Memory: g.Memory, Disk: d.Size,
			Storage: p.Storage, Bridge: g.Cards[0].Bridge, Subnet: p.Subnet, Address: p.Address, RequestedBy: p.RequestedBy,
		}}
	rest, err := gp.buildSteps(ctx)
	if err != nil {
		return nil, err
	}
	locked, err := s.lostAccess(ctx, p.Cluster, p.Original)
	if err != nil {
		return nil, err
	}
	steps := []changes.Step{&restoreNewStep{g: gp, backup: b}}
	if len(locked) > 0 {
		last := rest[len(rest)-1]
		rest = append(rest[:len(rest)-1], &lockRestoredStep{s: s, g: gp, accounts: locked}, last)
	}
	return append(steps, rest...), nil
}

// lostAccess returns the accounts the record holds on a guest of people who
// have no account on the cluster's guests now, which a backup of it holds
// as they were, to lock on a guest restored from it.
func (s *Service) lostAccess(ctx context.Context, cluster, original int64) ([]MachineAccount, error) {
	now, err := s.clusterAccounts(ctx, cluster)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, "SELECT person_id, username, name FROM live.machine_accounts WHERE machine_id = $1 ORDER BY username", original)
	if err != nil {
		return nil, err
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (MachineAccount, error) {
		var a MachineAccount
		err := row.Scan(&a.Person, &a.Username, &a.Name)
		return a, err
	})
	if err != nil {
		return nil, err
	}
	var out []MachineAccount
	for _, a := range held {
		if !slices.ContainsFunc(now, func(n MachineAccount) bool { return n.Person == a.Person }) {
			a.Active, a.Keys = false, []string{}
			out = append(out, a)
		}
	}
	return out, nil
}

// restoreNewStep restores the backup under a new ID, on the member and
// storage chosen, as a stopped guest with cards of new MAC addresses, names
// it, gives its card its address, and records it at once, so the cluster's
// reads find it Lanvoy's.
type restoreNewStep struct {
	g      *guestPlan
	backup Backup
}

func (st *restoreNewStep) Name() string {
	g := st.g
	vlan := ""
	if g.subnet.VLAN != 0 {
		vlan = fmt.Sprintf(" in VLAN %d", g.subnet.VLAN)
	}
	return fmt.Sprintf("Restore the %s %s from its backup of %s on %s as %s on %s, its disks onto %s; the new guest's card, on %s%s, gets a new MAC address and %s",
		g.kindName(), st.backup.GuestName, st.backup.TakenText(), st.backup.ServerName, g.p.Name, g.p.Member, g.p.Storage, g.p.Bridge, vlan, g.prefix())
}

func (st *restoreNewStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

// restored returns the new guest on its member, by its name, and whether
// its card is set; false when it does not exist.
func (st *restoreNewStep) restored(ctx context.Context, client *proxmox.Client) (proxmox.GuestResources, bool, bool, error) {
	res, found, err := st.g.find(ctx, client)
	if err != nil || !found {
		return res, found, false, err
	}
	raw, err := client.RawConfig(ctx, st.g.p.Member, st.g.p.Kind, res.ID)
	if err != nil {
		return res, true, false, err
	}
	return res, true, st.g.cardSet(raw["net0"]), nil
}

func (st *restoreNewStep) Done(ctx context.Context) (bool, error) {
	client, err := st.g.s.clusterClient(ctx, st.g.p.Cluster)
	if err != nil {
		return false, err
	}
	defer client.Close()
	_, found, set, err := st.restored(ctx, client)
	return found && set, err
}

func (st *restoreNewStep) Do(ctx context.Context) error {
	s, g := st.g.s, st.g
	client, err := s.clusterClient(ctx, g.p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	res, found, _, err := st.restored(ctx, client)
	if err != nil {
		return err
	}
	if !found {
		if err := s.serverReached(ctx, st.backup); err != nil {
			return err
		}
		if held, err := s.addresses.Holds(ctx, g.p.Address, g.holder()); err != nil {
			return err
		} else if !held {
			if err := s.addresses.Hold(ctx, g.p.RequestedBy, g.p.Address, g.holder(),
				"the address of "+g.p.Name+", a guest Lanvoy restores from a backup of "+st.backup.GuestName); err != nil {
				return err
			}
		}
		id, err := client.NextID(ctx)
		if err != nil {
			return err
		}
		if err := client.Restore(ctx, g.p.Member, g.p.Kind, id, st.backup.Volume(), g.p.Storage, false); err != nil {
			// Nothing holds the address yet but the plan.
			_ = s.addresses.Release(context.WithoutCancel(ctx), g.p.RequestedBy, g.p.Address, g.holder())
			return fmt.Errorf("restore %s from its backup of %s: %w", st.backup.GuestName, st.backup.TakenText(), err)
		}
		// It takes the original's name from the backup; its own comes at once.
		key := "name"
		if g.p.Kind == proxmox.Container {
			key = "hostname"
		}
		if err := client.SetConfig(ctx, g.p.Member, g.p.Kind, id, map[string][]string{key: {g.p.Name}}); err != nil {
			return fmt.Errorf("name the restored guest %s: %w", g.p.Name, err)
		}
		res.ID = id
	}
	if err := g.setCopyCard(ctx, client, res.ID); err != nil {
		return err
	}
	return s.recordNewGuest(ctx, client, g, res.ID)
}

func (st *restoreNewStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the cluster %s has no %s %s with its own address", st.g.cluster, st.g.kindName(), st.g.p.Name)
	}
	return err
}

// lockRestoredStep locks, on a guest restored as new, the accounts its
// backup holds of people who have no access to the cluster's guests now.
type lockRestoredStep struct {
	s        *Service
	g        *guestPlan
	accounts []MachineAccount
}

func (st *lockRestoredStep) Name() string {
	var names []string
	for _, a := range st.accounts {
		names = append(names, a.Username)
	}
	return fmt.Sprintf("Lock on %s the %s of %s, which the backup holds, since %s no access to the cluster's guests now",
		st.g.p.Name, plural(len(names), "account", "accounts"), joinNames(names), plural(len(names), "its owner has", "their owners have"))
}

func (st *lockRestoredStep) Effects() changes.Effects { return changes.Effects{} }

func (st *lockRestoredStep) Done(context.Context) (bool, error) { return false, nil }

func (st *lockRestoredStep) Do(ctx context.Context) error {
	s := st.s
	id, err := s.guestNamed(ctx, st.g.p.Cluster, st.g.p.Name)
	if err != nil {
		return err
	}
	if id == 0 {
		return fmt.Errorf("%s is not recorded as a guest of the cluster %s", st.g.p.Name, st.g.cluster)
	}
	m, err := s.Machine(ctx, id)
	if err != nil {
		return err
	}
	for _, a := range st.accounts {
		if _, err := s.db.Exec(ctx, `
			INSERT INTO live.machine_accounts (machine_id, person_id, username, name, active, keys, owed_since) VALUES ($1, $2, $3, $4, false, '{}', $5)
			ON CONFLICT (machine_id, person_id) DO UPDATE SET active = false, keys = '{}', owed_since = EXCLUDED.owed_since`,
			m.ID, a.Person, a.Username, a.Name, s.now()); err != nil {
			return err
		}
	}
	if _, err := s.catchUp(ctx, m); err != nil {
		return fmt.Errorf("lock the accounts on %s: %w", m.HostName, err)
	}
	return nil
}

func (st *lockRestoredStep) Check(ctx context.Context) error {
	id, err := st.s.guestNamed(ctx, st.g.p.Cluster, st.g.p.Name)
	if err != nil || id == 0 {
		return err
	}
	var owed int
	if err := st.s.db.QueryRow(ctx, "SELECT count(*) FROM live.machine_accounts WHERE machine_id = $1 AND owed_since IS NOT NULL", id).Scan(&owed); err != nil {
		return err
	}
	if owed > 0 {
		return fmt.Errorf("%s still owes %d %s", st.g.p.Name, owed, plural(owed, "account", "accounts"))
	}
	return nil
}
