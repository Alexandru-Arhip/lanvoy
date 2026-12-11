package machines

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// errNoToken means Lanvoy keeps no API token for a cluster yet: connecting
// it has not finished.
var errNoToken = errors.New("Lanvoy keeps no API token for the cluster yet") //nolint:staticcheck // Lanvoy is a name.

// guestReaders is how many guests of one cluster are read at a time.
const guestReaders = 8

// OnCluster has the service call f whenever it records something about a
// cluster, for live state. Set it before the service is used.
func (s *Service) OnCluster(f func(clusterID int64)) {
	s.clusterNotified = f
}

func (s *Service) notifyCluster(id int64) {
	if s.clusterNotified != nil {
		s.clusterNotified(id)
	}
}

// clusterByPlatformID returns the id of the cluster with Proxmox VE's
// cluster ID.
func (s *Service) clusterByPlatformID(ctx context.Context, platformID string) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, "SELECT id FROM live.clusters WHERE platform_id = $1", platformID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNoCluster
	}
	return id, err
}

// clusterClient returns a client for a cluster's API, signed in with
// Lanvoy's own token, which tries its members in turn: first the machines
// Lanvoy reaches as members, then the addresses the cluster gave the others.
func (s *Service) clusterClient(ctx context.Context, id int64) (*proxmox.Client, error) {
	var tokenID, authority string
	var sealed []byte
	var status *ClusterStatus
	if err := s.db.QueryRow(ctx, "SELECT token_id, token_secret, authority, status FROM live.clusters WHERE id = $1", id).Scan(
		&tokenID, &sealed, &authority, &status); err != nil {
		return nil, fmt.Errorf("read Lanvoy's access to cluster %d: %w", id, err)
	}
	if sealed == nil {
		return nil, errNoToken
	}
	secret, err := s.box.Open(sealed, tokenPlace(id))
	if err != nil {
		return nil, fmt.Errorf("the API token Lanvoy keeps for cluster %d: %w", id, err)
	}
	rows, err := s.db.Query(ctx, `
		SELECT address FROM live.machines
		WHERE cluster_id = $1 AND member_name IS NOT NULL AND gone_at IS NULL AND address <> '' ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	addresses, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if status != nil {
		for _, m := range status.Members {
			if m.Address != "" && !slices.Contains(addresses, m.Address) {
				addresses = append(addresses, m.Address)
			}
		}
	}
	if s.clusterAddress != nil {
		for i, a := range addresses {
			addresses[i] = s.clusterAddress(a)
		}
	}
	return proxmox.New(addresses, tokenID, string(secret), []byte(authority))
}

// clusterRead is what one read of a cluster found.
type clusterRead struct {
	status      proxmox.Status
	version     string
	resources   proxmox.Resources
	definitions []proxmox.StorageDefinition
	storage     []MemberStorage
	ceph        *CephRead
	guests      []Guest
	uuids       map[int]string // Each virtual machine's system UUID, by ID.
	// backupJobs are the cluster's backup jobs, when jobsRead.
	backupJobs []proxmox.BackupJob
	jobsRead   bool
}

// readCluster reads a cluster through its API: its status, then its
// resources and storage configuration, then each guest's configuration,
// snapshots and addresses, while each member's storage is read beside them.
// held is what the record holds of the guests, by ID, which a guest whose
// configuration cannot be read keeps. A member whose storage cannot be read
// fails no read: its storage has three quarters of the read's time, so a
// slow one fails alone.
func (s *Service) readCluster(ctx context.Context, client *proxmox.Client, c Cluster, held map[int]Guest) (clusterRead, error) {
	ctx, cancel := context.WithTimeout(ctx, s.readTimeout)
	defer cancel()
	var r clusterRead
	var err error
	if r.status, err = client.Status(ctx); err != nil {
		return clusterRead{}, err
	}
	if r.status.ID != c.PlatformID {
		return clusterRead{}, fmt.Errorf("its members answer as another cluster, ID %s", r.status.ID)
	}
	v, err := client.Version(ctx)
	if err != nil {
		return clusterRead{}, err
	}
	r.version = v.Version
	if r.resources, err = client.Resources(ctx); err != nil {
		return clusterRead{}, err
	}
	if r.definitions, err = client.StorageDefinitions(ctx); err != nil {
		return clusterRead{}, err
	}
	// A cluster whose backup jobs cannot be read keeps those read before.
	if jobs, err := client.BackupJobs(ctx); err == nil {
		r.backupJobs, r.jobsRead = jobs, true
	}
	storageRead := make(chan struct{})
	go func() {
		defer close(storageRead)
		ctx, cancel := context.WithTimeout(ctx, s.readTimeout*3/4)
		defer cancel()
		r.storage = s.readStorage(ctx, client, r.status.Members)
		r.ceph = s.readCeph(ctx, client, r.definitions)
	}()
	r.resources.Guests = settledGuests(ctx, client, r.resources.Guests, held)
	r.guests = make([]Guest, len(r.resources.Guests))
	r.uuids = map[int]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	turns := make(chan struct{}, guestReaders)
	now := s.now()
	for i, res := range r.resources.Guests {
		wg.Go(func() {
			turns <- struct{}{}
			defer func() { <-turns }()
			g := Guest{
				Kind: res.Kind, ID: res.ID, UID: res.UID, Name: res.Name, Node: res.Node, State: res.State, Template: res.Template,
				CPUs: res.CPUs, Memory: res.Memory, ReadAt: now,
			}
			before, kept := held[res.ID]
			// The member tells the state as it is now.
			if state, err := client.State(ctx, res.Node, res.Kind, res.ID); err == nil {
				g.State = state
			}
			cfg, err := client.Config(ctx, res.Node, res.Kind, res.ID)
			switch {
			case err == nil:
				g.Cards, g.Disks = cfg.Cards, cfg.Disks
				// The member's configuration is as it is now; the cluster's
				// list lags behind a change.
				if cfg.CPUs > 0 {
					g.CPUs = cfg.CPUs
				}
				if cfg.Memory > 0 {
					g.Memory = cfg.Memory
				}
				mu.Lock()
				r.uuids[res.ID] = cfg.UUID
				mu.Unlock()
			case kept && before.Kind == res.Kind:
				// A guest moving between members has no configuration for a
				// moment; what was read before stands.
				g.Cards, g.Disks = before.Cards, before.Disks
			}
			if snaps, err := client.Snapshots(ctx, res.Node, res.Kind, res.ID); err == nil {
				g.Snapshots = snaps
			} else if kept {
				g.Snapshots = before.Snapshots
			}
			switch {
			case g.State != "running":
				g.AddressesNote = "it is not running"
			case res.Kind == proxmox.VirtualMachine && err == nil && !cfg.Agent:
				g.AddressesNote = "its guest agent is off"
			default:
				ifaces, err := client.Interfaces(ctx, res.Node, res.Kind, res.ID)
				switch {
				case errors.Is(err, proxmox.ErrNoAgent):
					g.AddressesNote = "its guest agent does not answer"
				case err != nil:
					g.AddressesNote = "its addresses could not be read: " + err.Error()
				default:
					g.Interfaces = ifaces
				}
			}
			r.guests[i] = g
		})
	}
	wg.Wait()
	<-storageRead
	return r, ctx.Err()
}

// settledGuests corrects the cluster's list of guests, which lags up to ten
// seconds behind its members, by each member's own list: a guest the record
// holds that the cluster does not list yet is there while its member lists
// it, as one just created; a guest the record does not hold that the cluster
// lists still is gone when its member does not list it, as one just
// deleted. A member that does not answer leaves the cluster's list as it is.
func settledGuests(ctx context.Context, client *proxmox.Client, listed []proxmox.GuestResources, held map[int]Guest) []proxmox.GuestResources {
	lists := map[string][]proxmox.GuestResources{}
	onMember := func(node, kind string, id int) (proxmox.GuestResources, bool, bool) {
		key := node + "/" + kind
		list, ok := lists[key]
		if !ok {
			var err error
			if list, err = client.NodeGuests(ctx, node, kind); err != nil {
				return proxmox.GuestResources{}, false, false
			}
			lists[key] = list
		}
		for _, res := range list {
			if res.ID == id {
				return res, true, true
			}
		}
		return proxmox.GuestResources{}, false, true
	}
	seen := map[int]bool{}
	guests := make([]proxmox.GuestResources, 0, len(listed))
	for _, res := range listed {
		seen[res.ID] = true
		h, kept := held[res.ID]
		switch {
		case !kept:
			if _, found, answered := onMember(res.Node, res.Kind, res.ID); answered && !found {
				continue
			}
		case h.Node != "" && h.Node != res.Node:
			// Lanvoy moved it, and the list has not caught up: the member the
			// record names holds it now, unless it moved on.
			if now, found, _ := onMember(h.Node, res.Kind, res.ID); found {
				res.Node, res.State = now.Node, now.State
			}
		}
		guests = append(guests, res)
	}
	for id, h := range held {
		if seen[id] || h.Node == "" {
			continue
		}
		if res, found, _ := onMember(h.Node, h.Kind, id); found {
			res.UID, res.CPUs, res.Memory, res.Template = h.UID, h.CPUs, h.Memory, h.Template
			guests = append(guests, res)
		}
	}
	slices.SortFunc(guests, func(a, b proxmox.GuestResources) int { return a.ID - b.ID })
	return guests
}

// observeCluster reads one cluster and records the result: its status, its
// members and its guests, or one more missed read.
func (s *Service) observeCluster(ctx context.Context, id int64) error {
	c, err := s.Cluster(ctx, id)
	if err != nil {
		return err
	}
	client, err := s.clusterClient(ctx, id)
	if errors.Is(err, errNoToken) {
		return nil
	}
	if err != nil {
		return err
	}
	defer client.Close()
	held, err := s.heldGuests(ctx, id)
	if err != nil {
		return err
	}
	heldFacts := map[int]Guest{}
	for _, h := range held {
		heldFacts[h.guest.ID] = h.guest
	}
	read, readErr := s.readCluster(ctx, client, c, heldFacts)
	if ctx.Err() != nil {
		// Lanvoy is stopping: that is no missed read.
		return nil
	}
	var touched []int64
	if readErr != nil {
		reachable := false
		err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			var was bool
			var missed int
			if err := tx.QueryRow(ctx, "SELECT reachable, missed_reads FROM live.clusters WHERE id = $1 FOR UPDATE", id).Scan(&was, &missed); err != nil {
				return err
			}
			missed++
			reachable = was && missed < MissedReadsAllowed
			if _, err := tx.Exec(ctx, "UPDATE live.clusters SET missed_reads = $2, reachable = $3, read_error = $4 WHERE id = $1",
				id, missed, reachable, readErr.Error()); err != nil {
				return err
			}
			if was && !reachable {
				_, err := tx.Exec(ctx, "INSERT INTO history.cluster_reachability (cluster_id, event, reason) VALUES ($1, 'lost', $2)", id, readErr.Error())
				return err
			}
			return nil
		})
		if err == nil {
			s.flagCluster(ctx, id)
			s.notifyCluster(id)
		}
		return err
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var was bool
		if err := tx.QueryRow(ctx, "SELECT reachable FROM live.clusters WHERE id = $1 FOR UPDATE", id).Scan(&was); err != nil {
			return err
		}
		members, err := s.linkMembers(ctx, tx, id, read.status)
		if err != nil {
			return err
		}
		status := clusterStatus(read, c.Status)
		if _, err := tx.Exec(ctx, `
			UPDATE live.clusters SET name = $2, status = $3, read_at = $4, reachable = true, missed_reads = 0, read_error = ''
			WHERE id = $1`, id, clusterLabel(read.status), status, s.now()); err != nil {
			return err
		}
		if !was {
			if _, err := tx.Exec(ctx, "INSERT INTO history.cluster_reachability (cluster_id, event) VALUES ($1, 'regained')", id); err != nil {
				return err
			}
		}
		for _, m := range members {
			touched = append(touched, m)
		}
		guests, err := s.recordGuests(ctx, tx, c, read, held, members)
		touched = append(touched, guests...)
		return err
	})
	if err != nil {
		return err
	}
	s.flagCluster(ctx, id)
	// A backup server's machine may have moved onto the cluster.
	s.flagBackupAttachments(ctx, "a.cluster_id = $1", id)
	s.observeBackups(ctx, client, id, read)
	for _, m := range touched {
		s.notify(m)
	}
	s.notifyCluster(id)
	return nil
}

// clusterStatus is what the record keeps of a cluster's read, given what it
// kept of the one before.
func clusterStatus(r clusterRead, before *ClusterStatus) ClusterStatus {
	st := ClusterStatus{Standalone: r.status.Standalone, Majority: r.status.Quorate, Version: r.version, Storage: r.resources.Storage,
		Definitions: r.definitions, BackupJobs: r.backupJobs}
	if !r.jobsRead && before != nil {
		st.BackupJobs = before.BackupJobs
	}
	st.MemberStorage, st.Ceph = keptStorage(r.storage, r.ceph, before)
	for _, m := range r.status.Members {
		ms := MemberStatus{Name: m.Name, Address: m.Address, Online: m.Online}
		for _, res := range r.resources.Members {
			if res.Name == m.Name {
				ms.CPUs, ms.CPUUsed, ms.Memory, ms.MemoryUsed, ms.Disk, ms.DiskUsed =
					res.CPUs, res.CPUUsed, res.Memory, res.MemoryUsed, res.Disk, res.DiskUsed
			}
		}
		st.Members = append(st.Members, ms)
	}
	if st.Storage == nil {
		st.Storage = []proxmox.Storage{}
	}
	return st
}

// linkMembers makes each machine Lanvoy reaches as one of the cluster's
// members a member, and takes out the machines that no longer are. It
// returns the members' machines, by name, and touches every machine it
// changed.
func (s *Service) linkMembers(ctx context.Context, tx pgx.Tx, id int64, status proxmox.Status) (map[string]int64, error) {
	members := map[string]int64{}
	var keep []int64
	for _, member := range status.Members {
		m, err := s.memberMachine(ctx, member)
		if err != nil {
			return nil, err
		}
		if m == nil {
			continue
		}
		members[member.Name] = m.ID
		keep = append(keep, m.ID)
		if _, err := tx.Exec(ctx, `
			UPDATE live.machines SET cluster_id = $1, member_name = $2
			WHERE id = $3 AND (cluster_id, member_name) IS DISTINCT FROM ($1, $2)`, id, member.Name, m.ID); err != nil {
			return nil, err
		}
	}
	// A machine that is no member any more is in no maintenance either.
	_, err := tx.Exec(ctx, `
		WITH gone AS (
			UPDATE live.machines SET cluster_id = NULL, member_name = NULL, maintenance_since = NULL, maintenance_change = NULL
			WHERE cluster_id = $1 AND member_name IS NOT NULL AND NOT (id = ANY($2))
			RETURNING id)
		DELETE FROM live.maintenance_guests WHERE member_id IN (SELECT id FROM gone)`, id, keep)
	return members, err
}

// heldGuest is a guest as the record holds it.
type heldGuest struct {
	machine int64
	uuid    string
	guest   Guest
	host    int64
}

// heldGuests reads the guests the record holds for a cluster, by ID.
func (s *Service) heldGuests(ctx context.Context, cluster int64) (map[int]heldGuest, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, coalesce(system_uuid::text, ''), guest, coalesce(host_id, 0) FROM live.machines
		WHERE cluster_id = $1 AND guest_id IS NOT NULL AND gone_at IS NULL`, cluster)
	if err != nil {
		return nil, fmt.Errorf("read the cluster's guests: %w", err)
	}
	defer rows.Close()
	held := map[int]heldGuest{}
	for rows.Next() {
		var h heldGuest
		if err := rows.Scan(&h.machine, &h.uuid, &h.guest, &h.host); err != nil {
			return nil, err
		}
		held[h.guest.ID] = h
	}
	return held, rows.Err()
}

// sameGuest reports whether a guest read now is the one the record holds
// under its ID, and not one created anew under it: the identifier Proxmox VE
// gives a guest at its creation tells, where both reads have it; failing
// that, a virtual machine keeps its system UUID, a container the MAC
// addresses of its cards.
func sameGuest(h heldGuest, g Guest, uuid string) bool {
	if h.guest.Kind != g.Kind {
		return false
	}
	if h.guest.UID != "" && g.UID != "" {
		return h.guest.UID == g.UID
	}
	if g.Kind == proxmox.VirtualMachine {
		return h.uuid == "" || uuid == "" || strings.EqualFold(h.uuid, uuid)
	}
	before, after := h.guest.MACs(), g.MACs()
	return len(before) == 0 || len(after) == 0 || slices.ContainsFunc(after, func(mac string) bool { return slices.Contains(before, mac) })
}

// guestLabel is how a guest's history names it.
func guestLabel(g Guest) string {
	return fmt.Sprintf("%s %s, ID %d", g.KindName(), g.Name, g.ID)
}

// recordGuests records the guests a read found: those already held, with
// what changed outside Lanvoy as outside changes; the new ones, as observed
// machines; and the ones gone, deleted. It returns the machines it touched.
func (s *Service) recordGuests(ctx context.Context, tx pgx.Tx, c Cluster, r clusterRead, held map[int]heldGuest, members map[string]int64) ([]int64, error) {
	var touched []int64
	now := s.now()
	// The first read after connecting discovers the guests; later ones see
	// what changed.
	discovering := c.ReadAt.IsZero()
	var clusterBusy bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM engine.locks WHERE target = $1)", clusterTarget(c.ID)).Scan(&clusterBusy); err != nil {
		return nil, err
	}
	outside := func(machine int64, fact, before, after string) error {
		_, err := tx.Exec(ctx, "INSERT INTO history.outside_changes (machine_id, fact, before, after) VALUES ($1, $2, $3, $4)",
			machine, fact, before, after)
		return err
	}
	seen := map[int]bool{}
	for _, g := range r.guests {
		seen[g.ID] = true
		uuid := r.uuids[g.ID]
		var host *int64
		if m, ok := members[g.Node]; ok {
			host = &m
		}
		h, kept := held[g.ID]
		if kept && sameGuest(h, g, uuid) {
			var busy bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM engine.locks WHERE target = $1)", machineTarget(h.machine)).Scan(&busy); err != nil {
				return nil, err
			}
			if !busy && !clusterBusy {
				for _, d := range guestDifferences(h.guest, g) {
					if err := outside(h.machine, d.fact, d.before, d.after); err != nil {
						return nil, err
					}
				}
			}
			// A machine whose system Lanvoy reaches keeps the name its
			// system reads.
			if _, err := tx.Exec(ctx, `
				UPDATE live.machines
				SET guest = $2, host_id = $3, system_uuid = coalesce(system_uuid, $4),
				    host_name = CASE WHEN EXISTS (SELECT FROM live.machine_access a WHERE a.machine_id = live.machines.id) THEN host_name ELSE $5 END
				WHERE id = $1`, h.machine, g, host, s.freeUUID(ctx, tx, uuid, h.machine), g.Name); err != nil {
				return nil, err
			}
			touched = append(touched, h.machine)
			continue
		}
		if kept {
			// The ID came back on a guest created anew: the one before was
			// deleted.
			if err := s.guestGone(ctx, tx, h, now); err != nil {
				return nil, err
			}
			touched = append(touched, h.machine)
		}
		id, err := s.addGuest(ctx, tx, c.ID, g, uuid, host, now)
		if err != nil {
			return nil, err
		}
		// While a change of Lanvoy's holds the cluster, a new guest is that
		// change's, as one Lanvoy creates is.
		if !discovering && !clusterBusy {
			where := ""
			if g.Node != "" {
				where = " on " + g.Node
			}
			if err := outside(id, "guest", "none", guestLabel(g)+where); err != nil {
				return nil, err
			}
		}
		touched = append(touched, id)
	}
	for gid, h := range held {
		if seen[gid] {
			continue
		}
		// A guest a change of Lanvoy's holds goes as that change deletes
		// it, which records it.
		var busy bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM engine.locks WHERE target = $1)", machineTarget(h.machine)).Scan(&busy); err != nil {
			return nil, err
		}
		if busy {
			continue
		}
		if err := s.guestGone(ctx, tx, h, now); err != nil {
			return nil, err
		}
		touched = append(touched, h.machine)
	}
	return touched, nil
}

// freeUUID returns uuid when it is a usable system UUID no machine but
// machine has; nil otherwise, as for a copy of a virtual machine restored
// in another cluster.
func (s *Service) freeUUID(ctx context.Context, tx pgx.Tx, uuid string, machine int64) *string {
	if !usableUUID(uuid) {
		return nil
	}
	var taken bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM live.machines WHERE system_uuid = $1 AND id <> $2)", uuid, machine).Scan(&taken); err != nil || taken {
		return nil
	}
	return &uuid
}

// addGuest records a guest the cluster holds as a machine, observed: or,
// for a virtual machine Lanvoy reached over SSH before it knew its cluster,
// makes that machine the guest.
func (s *Service) addGuest(ctx context.Context, tx pgx.Tx, cluster int64, g Guest, uuid string, host *int64, now time.Time) (int64, error) {
	if usableUUID(uuid) {
		var id int64
		err := tx.QueryRow(ctx, `
			UPDATE live.machines SET cluster_id = $2, guest_id = $3, guest_kind = $4, guest = $5, host_id = $6
			WHERE system_uuid = $1 AND cluster_id IS NULL AND gone_at IS NULL RETURNING id`,
			uuid, cluster, g.ID, g.Kind, g, host).Scan(&id)
		if err == nil {
			return id, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
	}
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, host_name, distribution, version, kernel, time_zone,
		                           cluster_id, guest_id, guest_kind, guest, host_id)
		VALUES ($1, '', $2, $3, $4, '', '', '', '', $5, $6, $7, $8, $9) RETURNING id`,
		s.freeUUID(ctx, tx, uuid, 0), Observed, now, g.Name, cluster, g.ID, g.Kind, g, host).Scan(&id)
	return id, err
}

// guestGone records that a guest left its cluster outside Lanvoy: it is
// gone, and its scopes with it, as design/concepts/model.md says. Its system
// UUID goes too, for a guest created again with it, as a restored copy is,
// is a new machine.
func (s *Service) guestGone(ctx context.Context, tx pgx.Tx, h heldGuest, now time.Time) error {
	if _, err := tx.Exec(ctx, "UPDATE live.machines SET gone_at = $2, host_id = NULL, system_uuid = NULL WHERE id = $1", h.machine, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM accounts.scopes WHERE machine_id = $1", h.machine); err != nil {
		return err
	}
	// Its services' and containers' flags go with it.
	if _, err := tx.Exec(ctx, "DELETE FROM live.flags WHERE subject LIKE $1 OR subject LIKE $2 OR subject = $3",
		fmt.Sprintf("service:%d:%%", h.machine), fmt.Sprintf("container:%d:%%", h.machine), dockerFlag(h.machine)); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "INSERT INTO history.outside_changes (machine_id, fact, before, after) VALUES ($1, 'guest', $2, 'deleted')",
		h.machine, guestLabel(h.guest))
	return err
}

// guestDifferences lists what changed in a guest between two reads.
func guestDifferences(before, after Guest) []difference {
	var found []difference
	compare := func(fact, b, a string) {
		if b != a {
			found = append(found, difference{fact, b, a})
		}
	}
	compare("state", before.State, after.State)
	compare("host", before.Node, after.Node)
	compare("processors", strconv.Itoa(before.CPUs), strconv.Itoa(after.CPUs))
	compare("memory", sizeText(before.Memory), sizeText(after.Memory))
	compare("name", before.Name, after.Name)
	return found
}

// sizeText writes bytes as people read them.
func sizeText(n int64) string {
	switch {
	case n >= 1<<30 && n%(1<<30) == 0:
		return strconv.FormatInt(n>>30, 10) + " GiB"
	case n >= 1<<20:
		return strconv.FormatInt(n>>20, 10) + " MiB"
	}
	return strconv.FormatInt(n, 10) + " bytes"
}

// The flags a cluster raises.
func majorityFlag(cluster int64) string    { return fmt.Sprintf("cluster majority:%d", cluster) }
func twoMembersFlag(cluster int64) string  { return fmt.Sprintf("cluster of two:%d", cluster) }
func clusterLostFlag(cluster int64) string { return fmt.Sprintf("cluster unreachable:%d", cluster) }

// flagCluster raises or clears a cluster's flags, as design/concepts/record.md
// lists them: one that cannot be reached, or has lost its majority, to act
// on now; one of two members, for attention; then those of its members, its
// storage and its room, which it reckons again when due. It runs after each
// read, and as each change on the cluster ends.
func (s *Service) flagCluster(ctx context.Context, id int64) {
	if s.flags == nil {
		return
	}
	c, err := s.Cluster(ctx, id)
	if err != nil {
		return
	}
	if !c.Reachable {
		_ = s.flags.Raise(ctx, clusterLostFlag(id), flags.ActNow, fmt.Sprintf(
			"The cluster %s has not answered since %s: %s", c.Name, c.ReadAt.UTC().Format(time.RFC3339), c.ReadError))
	} else {
		_ = s.flags.Clear(ctx, clusterLostFlag(id))
	}
	if c.Status == nil {
		return
	}
	online := 0
	for _, m := range c.Status.Members {
		if m.Online {
			online++
		}
	}
	if !c.Status.Majority {
		_ = s.flags.Raise(ctx, majorityFlag(id), flags.ActNow, fmt.Sprintf(
			"The cluster %s has lost its majority: %d of its %d members answer, so it refuses every change until most of them do.",
			c.Name, online, len(c.Status.Members)))
	} else {
		_ = s.flags.Clear(ctx, majorityFlag(id))
	}
	if len(c.Status.Members) == 2 {
		_ = s.flags.Raise(ctx, twoMembersFlag(id), flags.Attention, fmt.Sprintf(
			"The cluster %s has two members, so it stops when either goes down: neither holds a majority alone.", c.Name))
	} else {
		_ = s.flags.Clear(ctx, twoMembersFlag(id))
	}
	held, err := s.heldGuests(ctx, id)
	if err != nil {
		return
	}
	for _, m := range c.Status.Members {
		s.flagMaintenance(ctx, m, held)
	}
	s.flagStorage(ctx, c, storageView(c, held))
	s.reckonIfDue(ctx, id)
}
