package machines

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// SpaceThresholds are where a pool or a backup datastore is flagged, as
// design/features/dashboard.md sets them: 80% full for attention, where ZFS
// starts to slow down, and 90% to act on now, each flag falling back 5 points
// below.
var SpaceThresholds = flags.Thresholds{Attention: 0.8, ActNow: 0.9, Margin: 0.05}

// ReckonEvery is how often Lanvoy reckons whether a cluster's other members
// could hold the guests of its largest member; it reckons sooner when the
// cluster's guests or members change.
const ReckonEvery = 5 * time.Minute

// MemberCapacity is what a member holds and what of it is in use: its
// processors, those given to its running guests and their load now, from 0
// to 1, and its memory, that given to its running guests, and that used now.
type MemberCapacity struct {
	Name          string
	Machine       int64
	Online        bool
	InMaintenance bool
	Cores         int
	CPUsGiven     int
	Load          float64
	Memory        int64
	MemoryGiven   int64
	MemoryUsed    int64
}

// Reckoning says whether a cluster's other members could hold every guest of
// its largest member, the one whose running guests are given the most
// memory, as its maintenance would move them; Why says which guests they
// could not, and why, with the figures.
type Reckoning struct {
	Member string
	Holds  bool
	Why    string
	At     time.Time
}

// ClusterCapacity is a cluster's members' capacity and its last reckoning;
// Reckoning is nil for a cluster of one, or before the first.
type ClusterCapacity struct {
	ID        int64
	Name      string
	Members   []MemberCapacity
	Reckoning *Reckoning
}

// The kinds of storage capacity lists.
const (
	ZFSPool  = "zfs"
	ThinPool = "lvm-thin"
)

// StorageCapacity is a pool's or a storage's space: a ZFS pool, an LVM thin
// pool, with its metadata, or another storage of the cluster by its type.
// Member is empty for a storage the members share.
type StorageCapacity struct {
	Cluster      int64
	ClusterName  string
	Member       string
	Name         string
	Kind         string
	Size         int64
	Used         int64
	MetadataSize int64
	MetadataUsed int64
}

// DatastoreCapacity is a backup server's datastore's space.
type DatastoreCapacity struct {
	Server     int64
	ServerName string
	Name       string
	Size       int64
	Used       int64
}

// Capacity is what design/features/dashboard.md calls capacity: clusters
// and their members, the pools flagged at fixed thresholds, the other
// storage, and the backup datastores.
type Capacity struct {
	Clusters   []ClusterCapacity
	Pools      []StorageCapacity
	Storage    []StorageCapacity
	Datastores []DatastoreCapacity
}

// memberCapacity reckons a cluster's members' figures from its status and
// the guests the record holds: stopped guests count nowhere.
func memberCapacity(c Cluster, held map[int]heldGuest) []MemberCapacity {
	if c.Status == nil {
		return nil
	}
	cpus, memory := map[string]int{}, map[string]int64{}
	for _, h := range held {
		if h.guest.State == "running" && !h.guest.Template {
			cpus[h.guest.Node] += h.guest.CPUs
			memory[h.guest.Node] += h.guest.Memory
		}
	}
	out := make([]MemberCapacity, 0, len(c.Status.Members))
	for _, m := range c.Status.Members {
		out = append(out, MemberCapacity{
			Name: m.Name, Machine: m.Machine, Online: m.Online, InMaintenance: m.Maintenance != nil,
			Cores: m.CPUs, CPUsGiven: cpus[m.Name], Load: m.CPUUsed,
			Memory: m.Memory, MemoryGiven: memory[m.Name], MemoryUsed: m.MemoryUsed,
		})
	}
	return out
}

// Capacity returns the capacity of every cluster, pool, storage and backup
// datastore Lanvoy reads.
func (s *Service) Capacity(ctx context.Context) (Capacity, error) {
	var out Capacity
	clusters, err := s.Clusters(ctx)
	if err != nil {
		return Capacity{}, err
	}
	for _, c := range clusters {
		held, err := s.heldGuests(ctx, c.ID)
		if err != nil {
			return Capacity{}, err
		}
		cc := ClusterCapacity{ID: c.ID, Name: c.Name, Members: memberCapacity(c, held)}
		if cc.Reckoning, err = s.reckoning(ctx, c.ID); err != nil {
			return Capacity{}, err
		}
		out.Clusters = append(out.Clusters, cc)
		v := storageView(c, held)
		for _, p := range v.Pools {
			out.Pools = append(out.Pools, StorageCapacity{Cluster: c.ID, ClusterName: c.Name, Member: p.Member, Name: p.Name, Kind: ZFSPool, Size: p.Size, Used: p.Alloc})
		}
		for _, p := range v.ThinPools {
			out.Pools = append(out.Pools, StorageCapacity{
				Cluster: c.ID, ClusterName: c.Name, Member: p.Member, Name: p.VG + "/" + p.Name, Kind: ThinPool,
				Size: p.Size, Used: p.Used, MetadataSize: p.MetadataSize, MetadataUsed: p.MetadataUsed,
			})
		}
		for _, e := range v.Storage {
			// ZFS and thin pools show as pools; a backup server's storage,
			// as its datastore.
			if e.Type == "zfspool" || e.Type == "lvmthin" || e.Type == "pbs" {
				continue
			}
			for _, m := range e.Members {
				if m.Size <= 0 {
					continue
				}
				member := m.Member
				if e.Shared {
					member = ""
				}
				out.Storage = append(out.Storage, StorageCapacity{Cluster: c.ID, ClusterName: c.Name, Member: member, Name: e.Name, Kind: e.Type, Size: m.Size, Used: m.Used})
				if e.Shared {
					break
				}
			}
		}
	}
	rows, err := s.db.Query(ctx, "SELECT machine_id FROM live.backup_servers ORDER BY machine_id")
	if err != nil {
		return Capacity{}, err
	}
	servers, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return Capacity{}, err
	}
	for _, id := range servers {
		b, err := s.BackupServer(ctx, id)
		if err != nil {
			return Capacity{}, err
		}
		for _, d := range b.Datastores {
			if d.Error == "" && d.Total > 0 {
				out.Datastores = append(out.Datastores, DatastoreCapacity{Server: b.Machine, ServerName: b.Name, Name: d.Name, Size: d.Total, Used: d.Used})
			}
		}
	}
	return out, nil
}

// reckoning returns a cluster's last reckoning, or nil.
func (s *Service) reckoning(ctx context.Context, cluster int64) (*Reckoning, error) {
	var r Reckoning
	err := s.db.QueryRow(ctx, "SELECT member, holds, why, reckoned_at FROM live.cluster_reckonings WHERE cluster_id = $1", cluster).Scan(
		&r.Member, &r.Holds, &r.Why, &r.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func clusterRoomFlag(cluster int64) string { return fmt.Sprintf("cluster room:%d", cluster) }

// largestMember is the online member, not in maintenance, whose running
// guests are given the most memory, the first by name among equals; false
// when none is online.
func largestMember(c Cluster, held map[int]heldGuest) (MemberStatus, bool) {
	given := map[string]int64{}
	for _, h := range held {
		if h.guest.State == "running" {
			given[h.guest.Node] += h.guest.Memory
		}
	}
	var candidates []MemberStatus
	for _, m := range c.Status.Members {
		if m.Online && m.Maintenance == nil {
			candidates = append(candidates, m)
		}
	}
	if len(candidates) == 0 {
		return MemberStatus{}, false
	}
	slices.SortFunc(candidates, func(a, b MemberStatus) int {
		if given[a.Name] != given[b.Name] {
			return cmp.Compare(given[b.Name], given[a.Name])
		}
		return strings.Compare(a.Name, b.Name)
	})
	return candidates[0], true
}

// reckon reckons whether the other members of a cluster could hold every
// guest of its largest member, with the plan its maintenance makes, keeps the
// reckoning, and raises or clears the flag for attention: they could not
// when the maintenance would refuse to start, as design/features/dashboard.md
// says. A cluster of one is not reckoned.
func (s *Service) reckon(ctx context.Context, c Cluster, held map[int]heldGuest) error {
	if c.Status == nil || len(c.Status.Members) < 2 {
		if _, err := s.db.Exec(ctx, "DELETE FROM live.cluster_reckonings WHERE cluster_id = $1", c.ID); err != nil {
			return err
		}
		return s.clearFlag(ctx, clusterRoomFlag(c.ID))
	}
	largest, ok := largestMember(c, held)
	if !ok {
		// No member answers: the last reckoning stands.
		return nil
	}
	plan, refused, err := s.maintenancePlan(ctx, c, largest.Name)
	if err != nil {
		return err
	}
	why := stuck(plan)
	if refused != "" {
		why = append(why, refused)
	}
	r := Reckoning{Member: largest.Name, Holds: len(why) == 0, Why: strings.Join(why, "; "), At: s.now()}
	if _, err := s.db.Exec(ctx, `
		INSERT INTO live.cluster_reckonings (cluster_id, member, holds, why, reckoned_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (cluster_id) DO UPDATE SET member = EXCLUDED.member, holds = EXCLUDED.holds, why = EXCLUDED.why, reckoned_at = EXCLUDED.reckoned_at`,
		c.ID, r.Member, r.Holds, r.Why, r.At); err != nil {
		return err
	}
	if r.Holds {
		return s.clearFlag(ctx, clusterRoomFlag(c.ID))
	}
	if s.flags == nil {
		return nil
	}
	return s.flags.Raise(ctx, clusterRoomFlag(c.ID), flags.Attention, fmt.Sprintf(
		"The other members of the cluster %s could not hold every guest of %s, its largest member, if it went down: %s. Its maintenance would refuse to start.",
		c.Name, r.Member, r.Why))
}

func (s *Service) clearFlag(ctx context.Context, subject string) error {
	if s.flags == nil {
		return nil
	}
	return s.flags.Clear(ctx, subject)
}

// reckoned is when a cluster was last reckoned, and what it held then.
type reckoned struct {
	at  time.Time
	key string
}

// reckonKey sums up what a reckoning depends on: the members, whether they
// answer or are in maintenance, and the guests, where they run and what they
// are given.
func reckonKey(c Cluster, held map[int]heldGuest) string {
	var parts []string
	for _, m := range c.Status.Members {
		parts = append(parts, fmt.Sprintf("m %s %t %t %d", m.Name, m.Online, m.Maintenance != nil, m.Memory))
	}
	for _, h := range held {
		parts = append(parts, fmt.Sprintf("g %d %s %s %d %d", h.guest.ID, h.guest.Node, h.guest.State, h.guest.Memory, h.guest.CPUs))
	}
	slices.Sort(parts)
	return strings.Join(parts, "\n")
}

// reckonIfDue reckons a cluster read just now, once ReckonEvery has passed
// since its last reckoning, or sooner if its guests or members changed.
func (s *Service) reckonIfDue(ctx context.Context, id int64) {
	c, err := s.Cluster(ctx, id)
	if err != nil || c.Status == nil {
		return
	}
	held, err := s.heldGuests(ctx, id)
	if err != nil {
		return
	}
	key := reckonKey(c, held)
	if v, ok := s.reckonedAt.Load(id); ok {
		last := v.(reckoned)
		if last.key == key && s.now().Sub(last.at) < ReckonEvery {
			return
		}
	}
	if err := s.reckon(ctx, c, held); err != nil {
		if ctx.Err() == nil {
			slog.Warn("reckoning a cluster's room", "cluster", c.Name, "error", err)
		}
		return
	}
	s.reckonedAt.Store(id, reckoned{at: s.now(), key: key})
}
