package machines

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// ErrNoCluster means no cluster has the given id.
var ErrNoCluster = errors.New("no such cluster")

// Cluster is a Proxmox VE cluster as the record holds it, as
// design/concepts/model.md describes: identified by Proxmox VE's own cluster
// ID, with what Lanvoy read of it last, at ReadAt. An unreachable cluster
// keeps it, so old data is never shown as current.
type Cluster struct {
	ID          int64
	PlatformID  string
	Name        string
	ConnectedAt time.Time
	ReadAt      time.Time
	// Status is what the cluster said of itself at ReadAt; nil until read.
	Status *ClusterStatus
	// ClusterSubnet is the plan subnet its traffic runs on, where Lanvoy
	// formed it with one; zero otherwise.
	ClusterSubnet int64

	Reachable   bool
	MissedReads int
	ReadError   string
}

// ClusterStatus is what a cluster says of itself: whether it is a lone
// member, whether it holds a majority, the Proxmox VE version its members
// run, its members and its storage.
type ClusterStatus struct {
	Standalone bool              `json:"standalone"`
	Majority   bool              `json:"majority"`
	Version    string            `json:"version"`
	Members    []MemberStatus    `json:"members"`
	Storage    []proxmox.Storage `json:"storage"`
}

// MemberStatus is one member as its cluster reports it: its name and
// address there, whether it is online, its processors and how busy they are,
// from 0 to 1, its memory and local disk, and what of them is used. Machine
// is the machine Lanvoy knows it as; zero when Lanvoy does not reach it.
type MemberStatus struct {
	Name       string  `json:"name"`
	Address    string  `json:"address"`
	Online     bool    `json:"online"`
	CPUs       int     `json:"cpus"`
	CPUUsed    float64 `json:"cpuUsed"`
	Memory     int64   `json:"memory"`
	MemoryUsed int64   `json:"memoryUsed"`
	Disk       int64   `json:"disk"`
	DiskUsed   int64   `json:"diskUsed"`
	Machine    int64   `json:"-"`
}

// Guest is what a cluster reads of one guest: its kind, "qemu" for a
// virtual machine or "lxc" for a container, its ID in the cluster, its name,
// the member that hosts it, its state, what it is given, its disks, network
// cards and snapshots, and the addresses it reports while it runs, at
// ReadAt.
type Guest struct {
	Kind       string              `json:"kind"`
	ID         int                 `json:"id"`
	UID        string              `json:"uid,omitempty"`
	Name       string              `json:"name"`
	Node       string              `json:"node"`
	State      string              `json:"state"`
	Template   bool                `json:"template,omitempty"`
	CPUs       int                 `json:"cpus"`
	Memory     int64               `json:"memory"`
	Disks      []proxmox.Disk      `json:"disks"`
	Cards      []proxmox.Card      `json:"cards"`
	Snapshots  []proxmox.Snapshot  `json:"snapshots"`
	Interfaces []proxmox.Interface `json:"interfaces"`
	// AddressesNote says why the addresses are not known; empty when they
	// are.
	AddressesNote string    `json:"addressesNote,omitempty"`
	ReadAt        time.Time `json:"readAt"`
}

// KindName is how people call a guest's kind.
func (g Guest) KindName() string {
	if g.Kind == proxmox.Container {
		return "container"
	}
	return "virtual machine"
}

// MACs lists the MAC addresses the cluster gave a guest's cards.
func (g Guest) MACs() []string {
	var macs []string
	for _, c := range g.Cards {
		if c.MAC != "" {
			macs = append(macs, c.MAC)
		}
	}
	return macs
}

// ClusterPart is how a machine belongs to a cluster: as a member, under the
// name the cluster knows it by, or as a guest, with what the cluster reads of
// it and the machine of the member that hosts it now, zero when Lanvoy does
// not reach that member. Majority is whether the cluster held one when last
// read.
type ClusterPart struct {
	ID       int64
	Name     string
	Member   string
	Guest    *Guest
	Host     int64
	Majority bool
}

// Clusters returns every connected cluster.
func (s *Service) Clusters(ctx context.Context) ([]Cluster, error) {
	rows, err := s.db.Query(ctx, "SELECT id FROM live.clusters ORDER BY name, id")
	if err != nil {
		return nil, fmt.Errorf("list the clusters: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("list the clusters: %w", err)
	}
	clusters := make([]Cluster, 0, len(ids))
	for _, id := range ids {
		c, err := s.Cluster(ctx, id)
		if err != nil {
			return nil, err
		}
		clusters = append(clusters, c)
	}
	return clusters, nil
}

// Cluster returns the cluster with the given id, its members joined to the
// machines Lanvoy knows them as.
func (s *Service) Cluster(ctx context.Context, id int64) (Cluster, error) {
	var c Cluster
	var readAt *time.Time
	err := s.db.QueryRow(ctx, `
		SELECT id, platform_id, name, connected_at, read_at, status, reachable, missed_reads, read_error, coalesce(cluster_subnet, 0)
		FROM live.clusters WHERE id = $1`, id).Scan(
		&c.ID, &c.PlatformID, &c.Name, &c.ConnectedAt, &readAt, &c.Status, &c.Reachable, &c.MissedReads, &c.ReadError, &c.ClusterSubnet)
	if errors.Is(err, pgx.ErrNoRows) {
		return Cluster{}, ErrNoCluster
	}
	if err != nil {
		return Cluster{}, fmt.Errorf("read the cluster: %w", err)
	}
	if readAt != nil {
		c.ReadAt = *readAt
	}
	if c.Status != nil {
		members, err := s.memberMachines(ctx, s.db, id)
		if err != nil {
			return Cluster{}, err
		}
		for i, m := range c.Status.Members {
			c.Status.Members[i].Machine = members[m.Name]
		}
	}
	return c, nil
}

// lister is what lists rows from the record: the pool, or a transaction.
type lister interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// memberMachines returns the machines of a cluster's members, by the names
// the cluster knows them by.
func (s *Service) memberMachines(ctx context.Context, q lister, cluster int64) (map[string]int64, error) {
	rows, err := q.Query(ctx, `
		SELECT member_name, id FROM live.machines WHERE cluster_id = $1 AND member_name IS NOT NULL AND gone_at IS NULL`, cluster)
	if err != nil {
		return nil, fmt.Errorf("read the cluster's members: %w", err)
	}
	defer rows.Close()
	members := map[string]int64{}
	for rows.Next() {
		var name string
		var id int64
		if err := rows.Scan(&name, &id); err != nil {
			return nil, err
		}
		members[name] = id
	}
	return members, rows.Err()
}

// clusterPart reads how machine id belongs to a cluster; nil for none.
func (s *Service) clusterPart(ctx context.Context, id int64) (*ClusterPart, error) {
	var p ClusterPart
	var member *string
	var host *int64
	var majority *bool
	err := s.db.QueryRow(ctx, `
		SELECT c.id, c.name, m.member_name, m.guest, m.host_id, (c.status->>'majority')::boolean
		FROM live.machines m JOIN live.clusters c ON c.id = m.cluster_id
		WHERE m.id = $1`, id).Scan(&p.ID, &p.Name, &member, &p.Guest, &host, &majority)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the machine's cluster: %w", err)
	}
	if member != nil {
		p.Member = *member
	}
	if host != nil {
		p.Host = *host
	}
	// A cluster not read yet has not lost its majority.
	p.Majority = majority == nil || *majority
	return &p, nil
}

// clusterTarget names a cluster as the target of a change, locked while the
// change runs.
func clusterTarget(id int64) string {
	return fmt.Sprintf("cluster:%d", id)
}

// majorityRefusal says why a change on a machine of a cluster without a
// majority is refused, as design/features/virtual-machines.md says; nil when
// it is not.
func majorityRefusal(m Machine) error {
	if m.Cluster == nil || m.Cluster.Majority {
		return nil
	}
	return fmt.Errorf("%s's cluster %s has lost its majority, and refuses every change until most of its members answer again",
		m.HostName, m.Cluster.Name)
}
