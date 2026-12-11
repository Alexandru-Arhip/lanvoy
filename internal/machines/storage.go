package machines

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// MemberStorage is what a read of one member's storage found, as
// design/features/storage-and-backups.md describes: the state of each
// storage it may use, its ZFS pools, its LVM volume groups and thin pools. A
// read that fails keeps what the last one found, at ReadAt, with the reason
// in Error; ReadAt is zero when no read ever succeeded.
type MemberStorage struct {
	Member       string                 `json:"member"`
	ReadAt       time.Time              `json:"readAt"`
	Error        string                 `json:"error,omitempty"`
	States       []proxmox.StorageState `json:"states"`
	Pools        []MemberPool           `json:"pools"`
	VolumeGroups []proxmox.VolumeGroup  `json:"volumeGroups"`
	ThinPools    []proxmox.ThinPool     `json:"thinPools"`
}

// MemberPool is a ZFS pool as read, with its last scrub or resilver read in
// its member's time zone; LastScan is nil when none ran, or what zpool wrote
// of it could not be read.
type MemberPool struct {
	proxmox.Pool
	LastScan *proxmox.Scan `json:"lastScan,omitempty"`
}

// CephRead is the health of a cluster's own Ceph, as read at ReadAt. A read
// that fails keeps the last health, with the reason in Error.
type CephRead struct {
	proxmox.Ceph
	ReadAt time.Time `json:"readAt"`
	Error  string    `json:"error,omitempty"`
}

// readStorage reads each online member's storage, at once. An offline
// member is not read.
func (s *Service) readStorage(ctx context.Context, client *proxmox.Client, members []proxmox.Member) []MemberStorage {
	out := make([]MemberStorage, len(members))
	now := s.now()
	var wg sync.WaitGroup
	for i, m := range members {
		if !m.Online {
			out[i] = MemberStorage{Member: m.Name, Error: "it is offline"}
			continue
		}
		wg.Go(func() { out[i] = readMemberStorage(ctx, client, m.Name, now) })
	}
	wg.Wait()
	return out
}

func readMemberStorage(ctx context.Context, client *proxmox.Client, member string, now time.Time) MemberStorage {
	failed := func(what string, err error) MemberStorage {
		return MemberStorage{Member: member, Error: fmt.Sprintf("its %s could not be read: %v", what, err)}
	}
	ms := MemberStorage{Member: member, ReadAt: now}
	var err error
	if ms.States, err = client.StorageStates(ctx, member); err != nil {
		return failed("storage", err)
	}
	loc, err := client.Location(ctx, member)
	if err != nil {
		return failed("time zone", err)
	}
	pools, err := client.Pools(ctx, member)
	if err != nil {
		return failed("ZFS pools", err)
	}
	for _, p := range pools {
		mp := MemberPool{Pool: p}
		if scan, ok := proxmox.ParseScan(p.Scan, loc); ok {
			mp.LastScan = &scan
		}
		ms.Pools = append(ms.Pools, mp)
	}
	if ms.VolumeGroups, err = client.VolumeGroups(ctx, member); err != nil {
		return failed("LVM volume groups", err)
	}
	if ms.ThinPools, err = client.ThinPools(ctx, member); err != nil {
		return failed("LVM thin pools", err)
	}
	return ms
}

// readCeph reads the health of the cluster's own Ceph, when a storage uses
// it; nil when none does.
func (s *Service) readCeph(ctx context.Context, client *proxmox.Client, defs []proxmox.StorageDefinition) *CephRead {
	if !slices.ContainsFunc(defs, func(d proxmox.StorageDefinition) bool { return d.OwnCeph() && !d.Disabled }) {
		return nil
	}
	ceph, err := client.Ceph(ctx)
	if err != nil {
		return &CephRead{Error: "its health could not be read: " + err.Error()}
	}
	return &CephRead{Ceph: ceph, ReadAt: s.now()}
}

// keptStorage is what the record keeps of a read of a cluster's storage: a
// member, or the cluster's Ceph, whose read failed keeps what was read of it
// before, with the reason.
func keptStorage(read []MemberStorage, ceph *CephRead, before *ClusterStatus) ([]MemberStorage, *CephRead) {
	out := make([]MemberStorage, 0, len(read))
	for _, ms := range read {
		if ms.Error != "" && before != nil {
			if i := slices.IndexFunc(before.MemberStorage, func(b MemberStorage) bool { return b.Member == ms.Member }); i >= 0 {
				kept := before.MemberStorage[i]
				kept.Error = ms.Error
				ms = kept
			}
		}
		out = append(out, ms)
	}
	if ceph != nil && ceph.Error != "" && before != nil && before.Ceph != nil {
		kept := *before.Ceph
		kept.Error = ceph.Error
		ceph = &kept
	}
	return out, ceph
}

// The states a storage is in on a member.
const (
	StorageAvailable   = "available"
	StorageUnavailable = "unavailable"
	StorageDisabled    = "disabled"
	StorageUnknown     = "unknown" // The member's storage was not read.
)

// StorageView is a cluster's storage as Lanvoy shows it: each storage it
// defines, with its state on each member and the guests on it; its members'
// ZFS pools, LVM volume groups and thin pools; the health of its own Ceph,
// nil when it uses none; and when each member's storage was read.
type StorageView struct {
	Storage      []StorageEntry
	Pools        []PoolEntry
	VolumeGroups []VolumeGroupEntry
	ThinPools    []ThinPoolEntry
	Ceph         *CephRead
	Reads        []StorageRead
}

// StorageEntry is one storage the cluster defines: what backs it, as a
// folder, a pool or an NFS export, its state and space on each member that
// may use it, and the guests with a disk on it.
type StorageEntry struct {
	proxmox.StorageDefinition
	Backing string
	Shared  bool
	Members []StorageOnMember
	Guests  []GuestOnStorage
}

// StorageOnMember is a storage's state on one member, and its space there.
type StorageOnMember struct {
	Member string
	State  string
	Size   int64
	Used   int64
}

// GuestOnStorage is a guest with a disk on a storage, and the member that
// holds it.
type GuestOnStorage struct {
	Machine int64
	Name    string
	Node    string
}

// PoolEntry is one ZFS pool of a member: the storage defined on it, the
// guests with a disk on that storage, and when it was read.
type PoolEntry struct {
	Member string
	MemberPool
	Storage   []string
	Guests    []GuestOnStorage
	ReadAt    time.Time
	ReadError string
}

// VolumeGroupEntry is one LVM volume group of a member.
type VolumeGroupEntry struct {
	Member string
	proxmox.VolumeGroup
}

// ThinPoolEntry is one LVM thin pool of a member.
type ThinPoolEntry struct {
	Member string
	proxmox.ThinPool
}

// StorageRead is when a member's storage was last read, and why the read
// after it failed; Error is empty when the last read succeeded.
type StorageRead struct {
	Member string
	ReadAt time.Time
	Error  string
}

// ClusterStorage returns a cluster's storage as Lanvoy shows it.
func (s *Service) ClusterStorage(ctx context.Context, c Cluster) (StorageView, error) {
	held, err := s.heldGuests(ctx, c.ID)
	if err != nil {
		return StorageView{}, err
	}
	return storageView(c, held), nil
}

// storageView builds a cluster's storage view from its status and the guests
// the record holds.
func storageView(c Cluster, held map[int]heldGuest) StorageView {
	var v StorageView
	if c.Status == nil {
		return v
	}
	st := c.Status
	guests := slices.SortedFunc(maps.Values(held), func(a, b heldGuest) int {
		return cmp.Or(strings.Compare(a.guest.Name, b.guest.Name), cmp.Compare(a.machine, b.machine))
	})
	// on lists the guests with a disk on one of the storage named, on the
	// member named; any member when member is empty.
	on := func(member string, storage ...string) []GuestOnStorage {
		out := []GuestOnStorage{}
		for _, h := range guests {
			if member != "" && h.guest.Node != member {
				continue
			}
			if slices.ContainsFunc(h.guest.Disks, func(d proxmox.Disk) bool { return slices.Contains(storage, d.Storage) }) {
				out = append(out, GuestOnStorage{Machine: h.machine, Name: h.guest.Name, Node: h.guest.Node})
			}
		}
		return out
	}
	reads := map[string]MemberStorage{}
	for _, ms := range st.MemberStorage {
		reads[ms.Member] = ms
		v.Reads = append(v.Reads, StorageRead{Member: ms.Member, ReadAt: ms.ReadAt, Error: ms.Error})
	}
	defs := st.Definitions
	if defs == nil {
		// A record from before Lanvoy read the storage configuration: each
		// storage a member lists, until the next read.
		for _, s := range st.Storage {
			if !slices.ContainsFunc(defs, func(d proxmox.StorageDefinition) bool { return d.Name == s.Name }) {
				defs = append(defs, proxmox.StorageDefinition{Name: s.Name, Type: s.Type, Content: s.Content})
			}
		}
	}
	for _, d := range defs {
		e := StorageEntry{StorageDefinition: d, Backing: backing(d), Guests: on("", d.Name)}
		e.Shared = slices.ContainsFunc(st.Storage, func(s proxmox.Storage) bool { return s.Name == d.Name && s.Shared })
		for _, m := range st.Members {
			if len(d.Nodes) > 0 && !slices.Contains(d.Nodes, m.Name) {
				continue
			}
			om := StorageOnMember{Member: m.Name, State: StorageUnknown}
			ms, read := reads[m.Name]
			i := slices.IndexFunc(ms.States, func(s proxmox.StorageState) bool { return s.Name == d.Name })
			switch {
			case d.Disabled:
				om.State = StorageDisabled
			case !read || ms.ReadAt.IsZero() || i < 0:
			case !ms.States[i].Enabled:
				om.State = StorageDisabled
			case ms.States[i].Active:
				om.State = StorageAvailable
			default:
				om.State = StorageUnavailable
			}
			if i >= 0 {
				om.Size, om.Used = ms.States[i].Size, ms.States[i].Used
			} else if j := slices.IndexFunc(st.Storage, func(s proxmox.Storage) bool { return s.Name == d.Name && s.Node == m.Name }); j >= 0 {
				// The cluster's list gives its space, a little behind.
				om.Size, om.Used = st.Storage[j].Size, st.Storage[j].Used
			}
			e.Members = append(e.Members, om)
		}
		v.Storage = append(v.Storage, e)
	}
	for _, ms := range st.MemberStorage {
		for _, p := range ms.Pools {
			e := PoolEntry{Member: ms.Member, MemberPool: p, Storage: []string{}, ReadAt: ms.ReadAt, ReadError: ms.Error}
			for _, d := range st.Definitions {
				pool, _, _ := strings.Cut(d.Pool, "/")
				if d.Type == "zfspool" && pool == p.Name && (len(d.Nodes) == 0 || slices.Contains(d.Nodes, ms.Member)) {
					e.Storage = append(e.Storage, d.Name)
				}
			}
			e.Guests = on(ms.Member, e.Storage...)
			v.Pools = append(v.Pools, e)
		}
		for _, vg := range ms.VolumeGroups {
			v.VolumeGroups = append(v.VolumeGroups, VolumeGroupEntry{Member: ms.Member, VolumeGroup: vg})
		}
		for _, tp := range ms.ThinPools {
			v.ThinPools = append(v.ThinPools, ThinPoolEntry{Member: ms.Member, ThinPool: tp})
		}
	}
	v.Ceph = st.Ceph
	return v
}

// backing is what backs a storage, as its type names it.
func backing(d proxmox.StorageDefinition) string {
	switch d.Type {
	case "dir", "btrfs":
		return d.Path
	case "zfspool":
		return d.Pool
	case "lvm":
		return d.VG
	case "lvmthin":
		return d.VG + "/" + d.ThinPool
	case "nfs":
		return d.Server + ":" + d.Export
	case "cifs":
		return "//" + d.Server + "/" + d.Share
	case "rbd":
		if d.MonHost != "" {
			return d.Pool + " on the Ceph at " + d.MonHost
		}
		return d.Pool
	case "cephfs":
		return d.FSName
	case "pbs":
		return d.Server + ":" + d.Store
	}
	return ""
}

// The flags a cluster's storage raises, as design/concepts/record.md lists
// them.
func poolHealthFlag(cluster int64, member, pool string) string {
	return fmt.Sprintf("pool health:%d:%s:%s", cluster, member, pool)
}

func poolDataFlag(cluster int64, member, pool string) string {
	return fmt.Sprintf("pool data:%d:%s:%s", cluster, member, pool)
}

func poolWarningFlag(cluster int64, member, pool string) string {
	return fmt.Sprintf("pool warning:%d:%s:%s", cluster, member, pool)
}

func poolSpaceFlag(cluster int64, member, pool string) string {
	return fmt.Sprintf("pool space:%d:%s:%s", cluster, member, pool)
}

func thinPoolSpaceFlag(cluster int64, member, pool string) string {
	return fmt.Sprintf("thin pool space:%d:%s:%s", cluster, member, pool)
}

func storageFlag(cluster int64, member, storage string) string {
	return fmt.Sprintf("storage unavailable:%d:%s:%s", cluster, member, storage)
}

func cephFlag(cluster int64) string { return fmt.Sprintf("ceph health:%d", cluster) }

// storageFlagMember is the member a flag of the cluster's storage names;
// false for any other flag.
func storageFlagMember(subject string, cluster int64) (string, bool) {
	for _, kind := range []string{"pool health", "pool data", "pool warning", "pool space", "thin pool space", "storage unavailable"} {
		if rest, ok := strings.CutPrefix(subject, fmt.Sprintf("%s:%d:", kind, cluster)); ok {
			member, _, found := strings.Cut(rest, ":")
			return member, found
		}
	}
	return "", false
}

type storageAlert struct {
	level   flags.Level
	message string
}

// flagStorage raises or clears the flags of a cluster's storage: a pool
// that is not healthy, or lost data, to act on now, as a storage a member
// online cannot use; a healthy pool whose disks met errors, or whose last
// scrub repaired data, for attention; Ceph by its own health. The flags of a
// member whose storage could not be read stay as they are, and those of a
// pool or storage gone clear.
func (s *Service) flagStorage(ctx context.Context, c Cluster, v StorageView) {
	if s.flags == nil || c.Status == nil {
		return
	}
	unread := map[string]bool{}
	for _, r := range v.Reads {
		if r.Error != "" {
			unread[r.Member] = true
		}
	}
	online := map[string]bool{}
	for _, m := range c.Status.Members {
		online[m.Name] = m.Online
	}
	alerts := map[string]storageAlert{}
	for _, p := range v.Pools {
		if unread[p.Member] {
			continue
		}
		for subject, alert := range poolAlerts(c.ID, p) {
			alerts[subject] = alert
		}
	}
	for _, e := range v.Storage {
		for _, m := range e.Members {
			if unread[m.Member] || !online[m.Member] || m.State != StorageUnavailable {
				continue
			}
			var guests []GuestOnStorage
			if e.Shared {
				// A shared storage's guests elsewhere still reach it.
				for _, g := range e.Guests {
					if g.Node == m.Member {
						guests = append(guests, g)
					}
				}
			} else {
				guests = e.Guests
			}
			alerts[storageFlag(c.ID, m.Member, e.Name)] = storageAlert{flags.ActNow, fmt.Sprintf(
				"The storage %s is unavailable on %s, though %s is online. %s",
				e.Name, m.Member, m.Member, guestsText(guests, "No guest of "+m.Member+" uses it."))}
		}
	}
	for subject, alert := range alerts {
		_ = s.flags.Raise(ctx, subject, alert.level, alert.message)
	}
	measured := s.flagPoolSpace(ctx, c, v, unread)
	if raised, err := s.flags.List(ctx); err == nil {
		for _, f := range raised {
			member, ours := storageFlagMember(f.Subject, c.ID)
			if _, still := alerts[f.Subject]; ours && !still && !measured[f.Subject] && !unread[member] {
				_ = s.flags.Clear(ctx, f.Subject)
			}
		}
	}
	switch ceph := v.Ceph; {
	case ceph == nil:
		_ = s.flags.Clear(ctx, cephFlag(c.ID))
	case ceph.Error != "" || ceph.Health == "":
		// Its health is not known: the flag stays as it is.
	case ceph.Health == "HEALTH_ERR":
		_ = s.flags.Raise(ctx, cephFlag(c.ID), flags.ActNow, cephText(c, ceph.Ceph))
	case ceph.Health == "HEALTH_WARN":
		_ = s.flags.Raise(ctx, cephFlag(c.ID), flags.Attention, cephText(c, ceph.Ceph))
	default:
		_ = s.flags.Clear(ctx, cephFlag(c.ID))
	}
}

func cephText(c Cluster, ceph proxmox.Ceph) string {
	text := fmt.Sprintf("Ceph on the cluster %s reports %s", c.Name, ceph.Health)
	if len(ceph.Checks) > 0 {
		text += ": " + strings.Join(ceph.Checks, "; ")
	}
	return text + "."
}

// poolAlerts are the flags a pool raises, by subject.
func poolAlerts(cluster int64, p PoolEntry) map[string]storageAlert {
	alerts := map[string]storageAlert{}
	where := fmt.Sprintf("The ZFS pool %s on %s", p.Name, p.Member)
	guests := guestsText(p.Guests, "No guest uses it.")
	advice := ""
	if p.Action != "" {
		advice = " ZFS advises: " + p.Action
	}
	if p.Health != "ONLINE" {
		var failing []string
		for _, d := range disks(p.Devices) {
			if d.State != "ONLINE" {
				failing = append(failing, diskName(d)+" "+d.State)
			}
		}
		text := where + " is " + p.Health
		if len(failing) > 0 {
			text += ", with " + joinAnd(failing)
		}
		alerts[poolHealthFlag(cluster, p.Member, p.Name)] = storageAlert{flags.ActNow, text + ". " + guests + advice}
	}
	if p.Errors != "" && p.Errors != proxmox.NoDataErrors {
		lost, _, _ := strings.Cut(p.Errors, ", use '-v'")
		alerts[poolDataFlag(cluster, p.Member, p.Name)] = storageAlert{flags.ActNow, fmt.Sprintf(
			"%s lost data it cannot repair: %s. %s%s", where, lost, guests, advice)}
	}
	if p.Health == "ONLINE" {
		var warnings []string
		for _, d := range disks(p.Devices) {
			if errs := errorsText(d); errs != "" {
				warnings = append(warnings, diskName(d)+" met "+errs)
			}
		}
		if p.LastScan != nil && p.LastScan.RepairedAny() {
			warnings = append(warnings, fmt.Sprintf("its last scrub, on %s, repaired %s", p.LastScan.At.Format(time.DateOnly), p.LastScan.Repaired))
		}
		if len(warnings) > 0 {
			alerts[poolWarningFlag(cluster, p.Member, p.Name)] = storageAlert{flags.Attention, fmt.Sprintf(
				"%s holds, though its hardware warns: %s. %s%s", where, strings.Join(warnings, "; "), guests, advice)}
		}
	}
	return alerts
}

// disks lists a pool's disks, through its groups.
func disks(devices []proxmox.Device) []proxmox.Device {
	var out []proxmox.Device
	for _, d := range devices {
		if d.Disk {
			out = append(out, d)
		}
		out = append(out, disks(d.Devices)...)
	}
	return out
}

// diskName is how a flag names a disk: as zpool does, with where a missing
// one was.
func diskName(d proxmox.Device) string {
	if d.Message != "" {
		return d.Name + " (" + d.Message + ")"
	}
	return d.Name
}

// errorsText says what errors a disk met; empty for none.
func errorsText(d proxmox.Device) string {
	var parts []string
	var total int64
	for _, c := range []struct {
		n    int64
		kind string
	}{{d.Read, "read"}, {d.Write, "write"}, {d.Checksum, "checksum"}} {
		if c.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c.n, c.kind))
			total += c.n
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return joinAnd(parts) + " " + plural(int(total), "error", "errors")
}

// guestsText names the guests on a pool or storage, or says none, as given.
func guestsText(guests []GuestOnStorage, none string) string {
	if len(guests) == 0 {
		return none
	}
	names := make([]string, len(guests))
	for i, g := range guests {
		names[i] = g.Name
	}
	return "Guests on it: " + joinAnd(names) + "."
}

// flagPoolSpace raises or clears the space flag of each ZFS pool, by what it
// has allocated, and of each LVM thin pool, by its data or its metadata,
// whichever is fuller, at the thresholds design/features/dashboard.md sets.
// It returns the flags it measured; a member whose storage could not be read
// keeps its flags as they are.
func (s *Service) flagPoolSpace(ctx context.Context, c Cluster, v StorageView, unread map[string]bool) map[string]bool {
	measured := map[string]bool{}
	for _, p := range v.Pools {
		if unread[p.Member] || p.Size <= 0 {
			continue
		}
		subject := poolSpaceFlag(c.ID, p.Member, p.Name)
		measured[subject] = true
		full := float64(p.Alloc) / float64(p.Size)
		text := fmt.Sprintf("The ZFS pool %s on %s is %d%% full: %s of %s allocated.", p.Name, p.Member, int(full*100), spaceText(p.Alloc), spaceText(p.Size))
		_ = s.flags.Measure(ctx, subject, SpaceThresholds, full, func(l flags.Level) string {
			if l == flags.ActNow {
				return text + " Once it is full, its guests can no longer write."
			}
			return text + " ZFS slows down past 80%."
		})
	}
	for _, p := range v.ThinPools {
		if unread[p.Member] || p.Size <= 0 {
			continue
		}
		subject := thinPoolSpaceFlag(c.ID, p.Member, p.VG+"/"+p.Name)
		measured[subject] = true
		full, part, used, size := float64(p.Used)/float64(p.Size), "data", p.Used, p.Size
		if p.MetadataSize > 0 {
			if meta := float64(p.MetadataUsed) / float64(p.MetadataSize); meta > full {
				full, part, used, size = meta, "metadata", p.MetadataUsed, p.MetadataSize
			}
		}
		text := fmt.Sprintf("The LVM thin pool %s/%s on %s is %d%% full in its %s: %s of %s used.", p.VG, p.Name, p.Member, int(full*100), part, spaceText(used), spaceText(size))
		_ = s.flags.Measure(ctx, subject, SpaceThresholds, full, func(l flags.Level) string {
			if l == flags.ActNow {
				return text + " Once it is full, its guests' disks fail."
			}
			return text
		})
	}
	return measured
}
