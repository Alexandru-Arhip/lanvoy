package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// The changes of design/features/virtual-machines.md that copy a guest,
// record its disks, return them or let go of that record, and move it to
// another member.
const (
	CloneGuestKind     = "clone-guest"
	SnapshotGuestKind  = "snapshot-guest"
	RollbackGuestKind  = "rollback-guest"
	DeleteSnapshotKind = "delete-snapshot"
	MigrateGuestKind   = "migrate-guest"
)

// guestNeeds is what a guest, or a copy of it, needs of the member that
// holds it: its memory, its disks on the storage of its first, and the
// bridge of its first card.
func guestNeeds(g Guest) GuestNeeds {
	needs := GuestNeeds{Kind: g.Kind, Memory: g.Memory}
	for _, d := range g.Disks {
		needs.Disk += d.Size
	}
	if d, ok := firstDisk(g); ok {
		needs.Storage = d.Storage
	}
	if len(g.Cards) > 0 {
		needs.Bridge = g.Cards[0].Bridge
	}
	return needs
}

// storages names the storages a guest's disks are on.
func storages(g Guest) string {
	var names []string
	for _, d := range g.Disks {
		if !slices.Contains(names, d.Storage) {
			names = append(names, d.Storage)
		}
	}
	return joinAnd(names)
}

// disksWord says a guest's disks, or its one disk.
func disksWord(g Guest) string {
	if len(g.Disks) == 1 {
		return "its disk"
	}
	return "its disks"
}

// shortText says that a member holds a guest with less free memory than
// the guest is given; empty when it has the room.
func shortText(room MemberRoom, memory int64, what string) string {
	if !room.Short {
		return ""
	}
	return fmt.Sprintf("; %s has %s not given to running guests, less than the %s %s, which Proxmox VE allows",
		room.Member, sizeText(room.Free), sizeText(memory), what)
}

// CloneGuestParameters are a copy of a guest to make: the original, the
// copy's name, and its address from a plan subnet. The copy stays on the
// original's member and storage, with its resources.
type CloneGuestParameters struct {
	Machine     int64      `json:"machine"`
	Cluster     int64      `json:"cluster"`
	Name        string     `json:"name"`
	Subnet      int64      `json:"subnet"`
	Address     netip.Addr `json:"address"`
	RequestedBy int64      `json:"requestedBy"`
}

// CloneGuestParametersFor checks a copy of a guest, and takes the next free
// address of its subnet.
func (s *Service) CloneGuestParametersFor(ctx context.Context, person, machine int64, name string, subnet int64) (CloneGuestParameters, error) {
	if s.addresses == nil {
		return CloneGuestParameters{}, errors.New("this Lanvoy keeps no address plan")
	}
	m, g, err := s.guestOf(ctx, machine)
	if err != nil {
		return CloneGuestParameters{}, err
	}
	p := CloneGuestParameters{Machine: machine, Cluster: m.Cluster.ID, Name: name, Subnet: subnet, RequestedBy: person}
	if _, _, err := s.checkClone(ctx, m, g, p); err != nil {
		return p, err
	}
	if p.Address, err = s.addresses.Offer(ctx, subnet); err != nil {
		return p, err
	}
	return p, nil
}

// checkClone checks that a guest can be copied as p asks, now, and returns
// it as its member holds it, with that member's room for the copy. Lanvoy
// copies only the guests it built: their systems take a new identity from
// it, through cloud-init or its setup.
func (s *Service) checkClone(ctx context.Context, m Machine, g Guest, p CloneGuestParameters) (proxmox.GuestResources, MemberRoom, error) {
	var res proxmox.GuestResources
	switch {
	case !hostNamePattern.MatchString(p.Name):
		return res, MemberRoom{}, fmt.Errorf("%q is no host name: small letters, digits and hyphens, at most 63", p.Name)
	case p.Subnet == 0:
		return res, MemberRoom{}, errors.New("a copy needs a subnet of the plan for its address")
	case m.State != Built:
		return res, MemberRoom{}, fmt.Errorf("Lanvoy copies only the guests it built, whose systems take a new identity from it; %s is not one", m.HostName) //nolint:staticcheck // Lanvoy is a name.
	case len(g.Disks) == 0:
		return res, MemberRoom{}, fmt.Errorf("%s has no disk to copy", m.HostName)
	case len(g.Cards) == 0:
		return res, MemberRoom{}, fmt.Errorf("%s has no network card for the copy's address", m.HostName)
	}
	// A guest of that name at the address this copy was given is the
	// change's own, made by an earlier attempt.
	if taken, err := s.guestNamed(ctx, m.Cluster.ID, p.Name); err != nil {
		return res, MemberRoom{}, err
	} else if taken != 0 {
		if held, err := s.Machine(ctx, taken); err != nil || !p.Address.IsValid() || held.Address != p.Address.String() {
			return res, MemberRoom{}, fmt.Errorf("the cluster %s already has a guest called %s", m.Cluster.Name, p.Name)
		}
	}
	client, err := s.clusterClient(ctx, m.Cluster.ID)
	if err != nil {
		return res, MemberRoom{}, err
	}
	defer client.Close()
	if res, err = guestNow(ctx, client, g); err != nil {
		return res, MemberRoom{}, err
	}
	feature := proxmox.FeatureCopy
	if g.Kind == proxmox.Container && res.State == "running" {
		feature = proxmox.FeatureSnapshot
	}
	ok, err := client.HasFeature(ctx, res.Node, g.Kind, g.ID, feature)
	switch {
	case err != nil:
		return res, MemberRoom{}, err
	case !ok && feature == proxmox.FeatureSnapshot:
		return res, MemberRoom{}, fmt.Errorf("%s runs, and Proxmox VE copies a running container through a snapshot, which %s does not take; shut it down first", m.HostName, storages(g))
	case !ok:
		return res, MemberRoom{}, fmt.Errorf("Proxmox VE cannot copy %s's disks, on %s", m.HostName, storages(g)) //nolint:staticcheck // Proxmox is a name.
	}
	rooms, _, _, err := s.Room(ctx, m.Cluster.ID, guestNeeds(g))
	if err != nil {
		return res, MemberRoom{}, err
	}
	i := slices.IndexFunc(rooms, func(r MemberRoom) bool { return r.Member == res.Node })
	switch {
	case i < 0:
		return res, MemberRoom{}, fmt.Errorf("the cluster %s has no member %s", m.Cluster.Name, res.Node)
	case !rooms[i].Holds:
		return res, MemberRoom{}, fmt.Errorf("%s cannot hold the copy: %s", res.Node, rooms[i].Why)
	}
	return res, rooms[i], nil
}

func (s *Service) cloneGuestAction(raw json.RawMessage) (changes.Action, error) {
	var p CloneGuestParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Machine == 0 || p.Cluster == 0 || p.Name == "" || !p.Address.IsValid() {
		return nil, errors.New("copying a guest needs the original, its cluster, the copy's name and its address")
	}
	return &cloneGuest{s: s, p: p}, nil
}

type cloneGuest struct {
	s *Service
	p CloneGuestParameters
}

// Targets: the cluster, so its reads take the copy as Lanvoy's own, and the
// original.
func (a *cloneGuest) Targets() []string {
	return []string{clusterTarget(a.p.Cluster), machineTarget(a.p.Machine)}
}

func (a *cloneGuest) Access() bool { return false }

// Steps: the copy is made, then built as a new guest is, with a new
// identity in place of a first boot's settings.
func (a *cloneGuest) Steps(ctx context.Context) ([]changes.Step, error) {
	s, p := a.s, a.p
	m, g, err := s.guestOf(ctx, p.Machine)
	if err != nil {
		return nil, err
	}
	res, room, err := s.checkClone(ctx, m, g, p)
	if err != nil {
		return nil, err
	}
	c, err := s.operableCluster(ctx, p.Cluster)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(c.Status.Members, func(ms MemberStatus) bool { return ms.Name == res.Node })
	if i < 0 || c.Status.Members[i].Machine == 0 {
		return nil, fmt.Errorf("Lanvoy does not reach %s's system, which copying a guest needs", res.Node) //nolint:staticcheck // Lanvoy is a name.
	}
	member, err := s.Machine(ctx, c.Status.Members[i].Machine)
	if err != nil {
		return nil, err
	}
	if !member.OSReached || !member.Reachable {
		return nil, fmt.Errorf("Lanvoy does not reach %s's system, which copying a guest needs", res.Node) //nolint:staticcheck // Lanvoy is a name.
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
		return nil, errors.New("the company's emergency keys must be registered before Lanvoy copies a guest")
	}
	d, _ := firstDisk(g)
	gp := &guestPlan{s: s, cluster: c.Name, member: memberRef{id: member.ID, name: res.Node}, subnet: subnet, keys: keys, original: &m,
		p: CreateGuestParameters{
			Cluster: p.Cluster, Kind: g.Kind, Name: p.Name, Member: res.Node, CPUs: g.CPUs, Memory: g.Memory, Disk: d.Size,
			Storage: d.Storage, Bridge: g.Cards[0].Bridge, Subnet: p.Subnet, Address: p.Address, RequestedBy: p.RequestedBy,
		}}
	rest, err := gp.buildSteps(ctx)
	if err != nil {
		return nil, err
	}
	return append([]changes.Step{&cloneGuestStep{g: gp, original: g, running: res.State == "running", room: room}}, rest...), nil
}

// cloneGuestStep copies the original whole, on its member and storage, as a
// stopped guest with cards of new MAC addresses, gives the copy's card its
// address, and records it at once, so the cluster's reads find it Lanvoy's.
type cloneGuestStep struct {
	g        *guestPlan
	original Guest
	running  bool
	room     MemberRoom
}

func (st *cloneGuestStep) Name() string {
	g := st.g
	vlan := ""
	if g.subnet.VLAN != 0 {
		vlan = fmt.Sprintf(" in VLAN %d", g.subnet.VLAN)
	}
	how := fmt.Sprintf("while it is stopped: %s onto %s", disksWord(st.original), g.p.Storage)
	switch {
	case st.running && g.p.Kind == proxmox.VirtualMachine:
		how = fmt.Sprintf("while it runs: %s onto %s, with its filesystems frozen through its guest agent as the copy completes", disksWord(st.original), g.p.Storage)
	case st.running:
		how = fmt.Sprintf("while it runs: %s onto %s, from a snapshot Lanvoy takes and deletes", disksWord(st.original), g.p.Storage)
	}
	return fmt.Sprintf("Copy the %s %s whole as %s on %s, %s; the copy's card, on %s%s, gets a new MAC address and %s",
		g.kindName(), g.original.HostName, g.p.Name, g.p.Member, how, g.p.Bridge, vlan, g.prefix()) +
		shortText(st.room, g.p.Memory, "the copy is given")
}

func (st *cloneGuestStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

// card returns the copy's card setting with the VLAN of its subnet and, for
// a container, its address, which Proxmox VE gives it at its start.
func (g *guestPlan) card(value string) string {
	var kept []string
	for _, part := range strings.Split(value, ",") {
		k, _, _ := strings.Cut(part, "=")
		switch k {
		case "tag", "ip", "gw", "ip6", "gw6":
			continue
		}
		kept = append(kept, part)
	}
	if g.subnet.VLAN != 0 {
		kept = append(kept, "tag="+strconv.Itoa(g.subnet.VLAN))
	}
	if g.p.Kind == proxmox.Container {
		kept = append(kept, "ip="+g.prefix().String())
		if g.subnet.Gateway.IsValid() {
			kept = append(kept, "gw="+g.subnet.Gateway.String())
		}
	}
	return strings.Join(kept, ",")
}

// cardSet reports whether a card's setting has the copy's VLAN and address.
func (g *guestPlan) cardSet(value string) bool {
	opts := map[string]string{}
	for _, part := range strings.Split(value, ",") {
		if k, v, ok := strings.Cut(part, "="); ok {
			opts[k] = v
		}
	}
	tag := ""
	if g.subnet.VLAN != 0 {
		tag = strconv.Itoa(g.subnet.VLAN)
	}
	if opts["tag"] != tag {
		return false
	}
	if g.p.Kind != proxmox.Container {
		return true
	}
	gw := ""
	if g.subnet.Gateway.IsValid() {
		gw = g.subnet.Gateway.String()
	}
	return opts["ip"] == g.prefix().String() && opts["gw"] == gw
}

// copied returns the copy on its member, and whether its card is set; false
// when it does not exist.
func (st *cloneGuestStep) copied(ctx context.Context, client *proxmox.Client) (proxmox.GuestResources, bool, bool, error) {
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

func (st *cloneGuestStep) Done(ctx context.Context) (bool, error) {
	client, err := st.g.s.clusterClient(ctx, st.g.p.Cluster)
	if err != nil {
		return false, err
	}
	defer client.Close()
	_, found, set, err := st.copied(ctx, client)
	return found && set, err
}

func (st *cloneGuestStep) Do(ctx context.Context) error {
	s, g := st.g.s, st.g
	client, err := s.clusterClient(ctx, g.p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	res, found, _, err := st.copied(ctx, client)
	if err != nil {
		return err
	}
	if !found {
		if held, err := s.addresses.Holds(ctx, g.p.Address, g.holder()); err != nil {
			return err
		} else if !held {
			if err := s.addresses.Hold(ctx, g.p.RequestedBy, g.p.Address, g.holder(), "the address of "+g.p.Name+", a copy Lanvoy makes of "+g.original.HostName); err != nil {
				return err
			}
		}
		id, err := client.NextID(ctx)
		if err != nil {
			return err
		}
		if err := st.clone(ctx, client, id); err != nil {
			// Nothing holds the address yet but the plan.
			_ = s.addresses.Release(context.WithoutCancel(ctx), g.p.RequestedBy, g.p.Address, g.holder())
			return fmt.Errorf("copy %s: %w", g.original.HostName, err)
		}
		res.ID = id
	}
	if err := g.setCopyCard(ctx, client, res.ID); err != nil {
		return err
	}
	return s.recordNewGuest(ctx, client, g, res.ID)
}

// setCopyCard gives a copy's card its own address, with its subnet's VLAN,
// and a container its subnet's DNS servers and domain, before it ever
// starts.
func (g *guestPlan) setCopyCard(ctx context.Context, client *proxmox.Client, id int) error {
	raw, err := client.RawConfig(ctx, g.p.Member, g.p.Kind, id)
	if err != nil {
		return err
	}
	settings := url.Values{"net0": {g.card(raw["net0"])}}
	if g.p.Kind == proxmox.Container {
		var deleted []string
		if len(g.subnet.DNSServers) > 0 {
			var servers []string
			for _, a := range g.subnet.DNSServers {
				servers = append(servers, a.String())
			}
			settings.Set("nameserver", strings.Join(servers, " "))
		} else if raw["nameserver"] != "" {
			deleted = append(deleted, "nameserver")
		}
		if g.subnet.Domain != "" {
			settings.Set("searchdomain", g.subnet.Domain)
		} else if raw["searchdomain"] != "" {
			deleted = append(deleted, "searchdomain")
		}
		if len(deleted) > 0 {
			settings.Set("delete", strings.Join(deleted, ","))
		}
	}
	if err := client.SetConfig(ctx, g.p.Member, g.p.Kind, id, settings); err != nil {
		return fmt.Errorf("give %s's card its address: %w", g.p.Name, err)
	}
	return nil
}

// clone copies the original as id: a running container from a snapshot
// Lanvoy takes for it and deletes once the copy is made, or fails, since
// Proxmox VE copies a running container only from one.
func (st *cloneGuestStep) clone(ctx context.Context, client *proxmox.Client, id int) error {
	g := st.g
	res, err := guestNow(ctx, client, st.original)
	if err != nil {
		return err
	}
	if res.Kind != proxmox.Container || res.State != "running" {
		return client.Clone(ctx, res.Node, res.Kind, res.ID, id, g.p.Name, g.p.Storage, "")
	}
	snapshot := fmt.Sprintf("lanvoy-copy-%d", id)
	if err := client.Snapshot(ctx, res.Node, res.Kind, res.ID, snapshot, "Lanvoy copies "+g.original.HostName+" as "+g.p.Name+" from it, then deletes it"); err != nil {
		return fmt.Errorf("take the snapshot %s to copy it from: %w", snapshot, err)
	}
	cloneErr := client.Clone(ctx, res.Node, res.Kind, res.ID, id, g.p.Name, g.p.Storage, snapshot)
	if err := client.DeleteSnapshot(context.WithoutCancel(ctx), res.Node, res.Kind, res.ID, snapshot); err != nil {
		return errors.Join(cloneErr, fmt.Errorf("delete the snapshot %s, which the copy was made from: %w", snapshot, err))
	}
	return cloneErr
}

func (st *cloneGuestStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the cluster %s has no %s %s with its own address", st.g.cluster, st.g.kindName(), st.g.p.Name)
	}
	return err
}

// cloneName names the step that builds a copy: a new identity, in place of
// a first boot's settings.
func (st *buildGuestStep) cloneName() string {
	g := st.g
	if g.p.Kind == proxmox.VirtualMachine {
		return fmt.Sprintf("Give %s a new identity through cloud-init, from a seed Lanvoy makes: its name, %s, Lanvoy's own key, a host key Lanvoy makes "+
			"and a new machine ID; start it, holding its console, and wait up to %s until Lanvoy signs in with that host key and cloud-init has finished",
			g.p.Name, g.prefix(), durationWords(g.s.guestTimeout))
	}
	return fmt.Sprintf("Start %s, with its name and %s from Proxmox VE, then give it Lanvoy's own key, a host key Lanvoy makes and a new machine ID "+
		"through the setup Lanvoy runs inside it from %s, and wait up to %s until Lanvoy signs in with that host key",
		g.p.Name, g.prefix(), g.p.Member, durationWords(g.s.guestTimeout))
}

// snapshotName is a name Proxmox VE takes for a snapshot.
var snapshotName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{1,39}$`)

// maxDescription bounds a snapshot's description.
const maxDescription = 1000

// SnapshotParameters are a snapshot to take of a guest's disks, with its
// name and an optional description.
type SnapshotParameters struct {
	Machine     int64  `json:"machine"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// SnapshotParametersFor checks a snapshot to take: its name, and that the
// guest's disks are on storage that takes snapshots, as Proxmox VE reports.
func (s *Service) SnapshotParametersFor(ctx context.Context, machine int64, name, description string) (SnapshotParameters, error) {
	p := SnapshotParameters{Machine: machine, Name: name, Description: strings.TrimSpace(description)}
	m, g, err := s.guestOf(ctx, machine)
	if err != nil {
		return p, err
	}
	switch {
	case !snapshotName.MatchString(name) || strings.EqualFold(name, "current"):
		return p, errors.New(`a snapshot's name starts with a letter, then has 1 to 39 letters, digits, hyphens or underscores, and is not "current"`)
	case len(p.Description) > maxDescription:
		return p, fmt.Errorf("a snapshot's description holds at most %d characters", maxDescription)
	case slices.ContainsFunc(g.Snapshots, func(sn proxmox.Snapshot) bool { return sn.Name == name }):
		return p, fmt.Errorf("%s has a snapshot called %s already", m.HostName, name)
	}
	client, err := s.clusterClient(ctx, m.Cluster.ID)
	if err != nil {
		return p, err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, g)
	if err != nil {
		return p, err
	}
	ok, err := client.HasFeature(ctx, res.Node, g.Kind, g.ID, proxmox.FeatureSnapshot)
	if err != nil {
		return p, err
	}
	if !ok {
		verb := "are"
		if len(g.Disks) == 1 {
			verb = "is"
		}
		return p, fmt.Errorf("%s's %s %s on %s, which takes no snapshots, as Proxmox VE reports", m.HostName, strings.TrimPrefix(disksWord(g), "its "), verb, storages(g))
	}
	return p, nil
}

func (s *Service) snapshotGuestAction(raw json.RawMessage) (changes.Action, error) {
	var p SnapshotParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Machine == 0 || !snapshotName.MatchString(p.Name) {
		return nil, errors.New("taking a snapshot needs the guest and the snapshot's name")
	}
	return &snapshotGuest{s: s, p: p}, nil
}

type snapshotGuest struct {
	s *Service
	p SnapshotParameters
}

func (a *snapshotGuest) Targets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *snapshotGuest) Access() bool { return false }

func (a *snapshotGuest) Steps(ctx context.Context) ([]changes.Step, error) {
	m, g, err := a.s.guestOf(ctx, a.p.Machine)
	if err != nil {
		return nil, err
	}
	return []changes.Step{&snapshotStep{s: a.s, m: m, guest: g, cluster: m.Cluster.ID, name: a.p.Name, description: a.p.Description}}, nil
}

// snapshotStep takes a snapshot of a guest's disks: a running virtual
// machine's filesystems are frozen through its guest agent while it is
// taken, and a running container is frozen.
type snapshotStep struct {
	s           *Service
	m           Machine
	guest       Guest
	cluster     int64
	name        string
	description string
}

func (st *snapshotStep) Name() string {
	how := ""
	switch {
	case st.guest.State == "running" && st.guest.Kind == proxmox.VirtualMachine:
		how = ", with its filesystems frozen through its guest agent while it is taken"
	case st.guest.State == "running":
		how = ", with the container frozen while it is taken"
	}
	described := ""
	if st.description != "" {
		described = fmt.Sprintf(", described as %q", st.description)
	}
	return fmt.Sprintf("Take the snapshot %s of the %s %s: %s, without its memory%s%s",
		st.name, kindWord(st.guest.Kind), st.m.HostName, disksWord(st.guest), how, described)
}

func (st *snapshotStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

// snapshots returns the guest as its member holds it, with its snapshots.
func (s *Service) snapshots(ctx context.Context, cluster int64, g Guest) (proxmox.GuestResources, []proxmox.Snapshot, error) {
	client, err := s.clusterClient(ctx, cluster)
	if err != nil {
		return proxmox.GuestResources{}, nil, err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, g)
	if err != nil {
		return res, nil, err
	}
	snaps, err := client.Snapshots(ctx, res.Node, res.Kind, res.ID)
	return res, snaps, err
}

func hasSnapshot(snaps []proxmox.Snapshot, name string) bool {
	return slices.ContainsFunc(snaps, func(sn proxmox.Snapshot) bool { return sn.Name == name })
}

func (st *snapshotStep) Done(ctx context.Context) (bool, error) {
	_, snaps, err := st.s.snapshots(ctx, st.cluster, st.guest)
	return err == nil && hasSnapshot(snaps, st.name), err
}

func (st *snapshotStep) Do(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if err != nil {
		return err
	}
	if err := client.Snapshot(ctx, res.Node, res.Kind, res.ID, st.name, st.description); err != nil {
		return fmt.Errorf("take the snapshot %s of %s: %w", st.name, st.m.HostName, err)
	}
	return nil
}

// Check reads the cluster again, so the record holds the snapshot.
func (st *snapshotStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s has no snapshot %s", st.m.HostName, st.name)
	}
	if err != nil {
		return err
	}
	return st.s.observeCluster(ctx, st.cluster)
}

// SnapshotChoice names a snapshot of a guest: the guest, and its name.
type SnapshotChoice struct {
	Machine  int64  `json:"machine"`
	Snapshot string `json:"snapshot"`
}

// snapshotOf returns a guest's snapshot as the record holds it.
func (s *Service) snapshotOf(ctx context.Context, p SnapshotChoice) (Machine, Guest, proxmox.Snapshot, error) {
	m, g, err := s.guestOf(ctx, p.Machine)
	if err != nil {
		return m, g, proxmox.Snapshot{}, err
	}
	i := slices.IndexFunc(g.Snapshots, func(sn proxmox.Snapshot) bool { return sn.Name == p.Snapshot })
	if i < 0 {
		return m, g, proxmox.Snapshot{}, fmt.Errorf("%s has no snapshot called %s", m.HostName, p.Snapshot)
	}
	return m, g, g.Snapshots[i], nil
}

// SnapshotChoiceFor checks that a guest has a snapshot of that name.
func (s *Service) SnapshotChoiceFor(ctx context.Context, machine int64, snapshot string) (SnapshotChoice, error) {
	p := SnapshotChoice{Machine: machine, Snapshot: snapshot}
	_, _, _, err := s.snapshotOf(ctx, p)
	return p, err
}

func snapshotChoice(raw json.RawMessage) (SnapshotChoice, error) {
	var p SnapshotChoice
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, err
	}
	if p.Machine == 0 || p.Snapshot == "" {
		return p, errors.New("acting on a snapshot needs the guest and the snapshot's name")
	}
	return p, nil
}

// takenText says when a snapshot was taken.
func takenText(sn proxmox.Snapshot) string {
	return sn.Taken.UTC().Format("2006-01-02 15:04 UTC")
}

func (s *Service) rollbackGuestAction(raw json.RawMessage) (changes.Action, error) {
	p, err := snapshotChoice(raw)
	if err != nil {
		return nil, err
	}
	return &rollbackGuest{s: s, p: p}, nil
}

type rollbackGuest struct {
	s *Service
	p SnapshotChoice
}

func (a *rollbackGuest) Targets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *rollbackGuest) Access() bool { return false }

// Steps: the guest's disks return to the snapshot; a guest that ran starts
// again from it; then its accounts are brought in line with access as it
// stands, since the snapshot holds them as they were.
func (a *rollbackGuest) Steps(ctx context.Context) ([]changes.Step, error) {
	s := a.s
	m, g, sn, err := s.snapshotOf(ctx, a.p)
	if err != nil {
		return nil, err
	}
	running := g.State == "running"
	steps := []changes.Step{&rollbackStep{s: s, m: m, guest: g, cluster: m.Cluster.ID, snapshot: sn, running: running}}
	if running {
		steps = append(steps, &guestPowerStep{s: s, m: m, guest: g, cluster: m.Cluster.ID, action: proxmox.Start, why: " from the snapshot " + sn.Name})
	}
	if m.OSReached {
		steps = append(steps, &accountsInLineStep{s: s, m: m, from: "the snapshot " + sn.Name, what: "rollback", running: running})
	}
	return steps, nil
}

// rollbackStep returns a guest's disks to a snapshot; Proxmox VE stops a
// running guest first, and leaves it stopped.
type rollbackStep struct {
	s        *Service
	m        Machine
	guest    Guest
	cluster  int64
	snapshot proxmox.Snapshot
	running  bool
}

func (st *rollbackStep) Name() string {
	verb := "return"
	if len(st.guest.Disks) == 1 {
		verb = "returns"
	}
	name := fmt.Sprintf("Roll the %s %s back to its snapshot %s, taken %s: %s %s to that moment",
		kindWord(st.guest.Kind), st.m.HostName, st.snapshot.Name, takenText(st.snapshot), disksWord(st.guest), verb)
	if st.running {
		name += "; Proxmox VE stops it first"
	}
	return name
}

func (st *rollbackStep) Effects() changes.Effects {
	e := changes.Effects{Destroys: []string{fmt.Sprintf("everything %s's disks took since the snapshot %s; it cannot be undone", st.m.HostName, st.snapshot.Name)}}
	if st.running {
		e.Stops = []string{"everything running on " + st.m.HostName + ", until it starts again from the snapshot"}
	}
	return e
}

// Done: a rollback leaves nothing to tell it by, so it runs again on a
// retry, losing only what the guest wrote since the first.
func (st *rollbackStep) Done(context.Context) (bool, error) { return false, nil }

func (st *rollbackStep) Do(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if err != nil {
		return err
	}
	if err := client.Rollback(ctx, res.Node, res.Kind, res.ID, st.snapshot.Name); err != nil {
		return fmt.Errorf("roll %s back to %s: %w", st.m.HostName, st.snapshot.Name, err)
	}
	return nil
}

func (st *rollbackStep) Check(ctx context.Context) error {
	_, snaps, err := st.s.snapshots(ctx, st.cluster, st.guest)
	if err == nil && !hasSnapshot(snaps, st.snapshot.Name) {
		err = fmt.Errorf("%s has no snapshot %s any more", st.m.HostName, st.snapshot.Name)
	}
	return err
}

// accountsInLineStep brings a guest's accounts in line with access as it
// stands, after a rollback or a restore, from what holds them as they were:
// every account the record keeps there is owed anew, then put in place,
// with the emergency keys and the terminal's trust; Lanvoy then reads the
// guest, and records what it finds as the change's result. A guest that
// stays stopped owes them until it answers, flagged meanwhile.
type accountsInLineStep struct {
	s       *Service
	m       Machine
	from    string // Such as "the snapshot before-upgrade".
	what    string // Such as "rollback".
	running bool
}

func (st *accountsInLineStep) Name() string {
	if !st.running {
		return fmt.Sprintf("Owe %s its accounts as access stands, since %s holds them as they were then: "+
			"%s stays stopped, so they are put in line when it answers again, and a flag says so meanwhile",
			st.m.HostName, st.from, st.m.HostName)
	}
	return fmt.Sprintf("Bring the accounts on %s in line with access as it stands, since %s holds them as they were then: "+
		"lock those of people who have lost access, put back those given since with the keys of their profiles, "+
		"and set the company's emergency keys; then read %s, and record what it finds as the %s's result",
		st.m.HostName, st.from, st.m.HostName, st.what)
}

func (st *accountsInLineStep) Effects() changes.Effects { return changes.Effects{} }

func (st *accountsInLineStep) Done(context.Context) (bool, error) { return false, nil }

func (st *accountsInLineStep) Do(ctx context.Context) error {
	s := st.s
	if _, err := s.db.Exec(ctx, "UPDATE live.machine_accounts SET owed_since = $2 WHERE machine_id = $1", st.m.ID, s.now()); err != nil {
		return err
	}
	if !st.running {
		return s.flagOwed(ctx, st.m)
	}
	if _, err := s.catchUp(ctx, st.m); err != nil {
		return fmt.Errorf("bring the accounts on %s in line: %w", st.m.HostName, err)
	}
	keys, err := s.EmergencyKeys(ctx)
	if err != nil {
		return err
	}
	if len(keys) > 0 {
		if err := (&emergencyStep{s: s, m: st.m, keys: keys}).Do(ctx); err != nil {
			return err
		}
	}
	if s.terminalAuthority != nil {
		key, err := s.terminalAuthority(ctx)
		if err != nil {
			return fmt.Errorf("read the terminal authority: %w", err)
		}
		if err := (&trustStep{s: s, m: st.m, key: key}).Do(ctx); err != nil {
			return err
		}
	}
	// The change holds the guest, so what differs is recorded as its doing.
	return s.observe(ctx, st.m.ID)
}

func (st *accountsInLineStep) Check(ctx context.Context) error {
	if !st.running {
		return nil
	}
	rows, err := st.s.db.Query(ctx, "SELECT username FROM live.machine_accounts WHERE machine_id = $1 AND owed_since IS NOT NULL ORDER BY username", st.m.ID)
	if err != nil {
		return err
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(owed) > 0 {
		return fmt.Errorf("%s still owes the accounts of %s", st.m.HostName, strings.Join(owed, ", "))
	}
	return nil
}

func (s *Service) deleteSnapshotAction(raw json.RawMessage) (changes.Action, error) {
	p, err := snapshotChoice(raw)
	if err != nil {
		return nil, err
	}
	return &deleteSnapshot{s: s, p: p}, nil
}

type deleteSnapshot struct {
	s *Service
	p SnapshotChoice
}

func (a *deleteSnapshot) Targets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *deleteSnapshot) Access() bool { return false }

func (a *deleteSnapshot) Steps(ctx context.Context) ([]changes.Step, error) {
	m, g, sn, err := a.s.snapshotOf(ctx, a.p)
	if err != nil {
		return nil, err
	}
	return []changes.Step{&deleteSnapshotStep{s: a.s, m: m, guest: g, cluster: m.Cluster.ID, snapshot: sn}}, nil
}

// deleteSnapshotStep deletes a guest's snapshot.
type deleteSnapshotStep struct {
	s        *Service
	m        Machine
	guest    Guest
	cluster  int64
	snapshot proxmox.Snapshot
}

func (st *deleteSnapshotStep) Name() string {
	return fmt.Sprintf("Delete the snapshot %s of the %s %s, taken %s", st.snapshot.Name, kindWord(st.guest.Kind), st.m.HostName, takenText(st.snapshot))
}

func (st *deleteSnapshotStep) Effects() changes.Effects {
	return changes.Effects{Destroys: []string{fmt.Sprintf("the snapshot %s of %s; it cannot be undone", st.snapshot.Name, st.m.HostName)}}
}

func (st *deleteSnapshotStep) Done(ctx context.Context) (bool, error) {
	_, snaps, err := st.s.snapshots(ctx, st.cluster, st.guest)
	return err == nil && !hasSnapshot(snaps, st.snapshot.Name), err
}

func (st *deleteSnapshotStep) Do(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if err != nil {
		return err
	}
	if err := client.DeleteSnapshot(ctx, res.Node, res.Kind, res.ID, st.snapshot.Name); err != nil {
		return fmt.Errorf("delete the snapshot %s of %s: %w", st.snapshot.Name, st.m.HostName, err)
	}
	return nil
}

// Check reads the cluster again, so the record lets go of the snapshot.
func (st *deleteSnapshotStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s still has the snapshot %s", st.m.HostName, st.snapshot.Name)
	}
	if err != nil {
		return err
	}
	return st.s.observeCluster(ctx, st.cluster)
}

// MigrationRoom ranks the members a guest can move to by their room for it,
// as creating a guest does, beside the member that holds it now. For a
// virtual machine, Proxmox VE's own check adds the members it refuses, and
// a device of its member's own keeps the guest where it is.
func (s *Service) MigrationRoom(ctx context.Context, machine int64) ([]MemberRoom, string, string, error) {
	m, g, err := s.guestOf(ctx, machine)
	if err != nil {
		return nil, "", "", err
	}
	rooms, _, _, err := s.Room(ctx, m.Cluster.ID, guestNeeds(g))
	if err != nil {
		return nil, "", "", err
	}
	client, err := s.clusterClient(ctx, m.Cluster.ID)
	if err != nil {
		return nil, "", "", err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, g)
	if err != nil {
		return nil, "", "", err
	}
	rooms = slices.DeleteFunc(rooms, func(r MemberRoom) bool { return r.Member == res.Node })
	if g.Kind == proxmox.VirtualMachine {
		check, err := client.CheckMigration(ctx, res.Node, g.ID)
		if err != nil {
			return nil, "", "", err
		}
		if len(check.Local) > 0 {
			return nil, "", "", fmt.Errorf("%s uses %s, which %s alone has, so it cannot move", m.HostName, joinAnd(check.Local), res.Node)
		}
		for i := range rooms {
			if why, refused := check.Refused[rooms[i].Member]; refused && rooms[i].Holds {
				rooms[i].Holds, rooms[i].Short, rooms[i].Why = false, false, why
			}
		}
	}
	rooms, suggested, reason := ranked(rooms)
	return rooms, suggested, reason, nil
}

// MigrateGuestParameters are a guest to move, the member it moves to, and
// why that one.
type MigrateGuestParameters struct {
	Machine int64  `json:"machine"`
	Cluster int64  `json:"cluster"`
	Member  string `json:"member"`
	Reason  string `json:"reason"`
}

// MigrateGuestParametersFor places a guest's move on the member Lanvoy
// suggests, unless one is chosen.
func (s *Service) MigrateGuestParametersFor(ctx context.Context, machine int64, member string) (MigrateGuestParameters, error) {
	m, _, err := s.guestOf(ctx, machine)
	if err != nil {
		return MigrateGuestParameters{}, err
	}
	p := MigrateGuestParameters{Machine: machine, Cluster: m.Cluster.ID}
	if member != "" && member == m.Cluster.Guest.Node {
		return p, fmt.Errorf("%s is on %s already", m.HostName, member)
	}
	rooms, suggested, reason, err := s.MigrationRoom(ctx, machine)
	if err != nil {
		return p, err
	}
	switch {
	case member == "" && suggested == "":
		return p, fmt.Errorf("no other member can hold %s: %s", m.HostName, whyNot(rooms))
	case member == "":
		p.Member, p.Reason = suggested, "which Lanvoy suggests, with the "+reason
	default:
		i := slices.IndexFunc(rooms, func(r MemberRoom) bool { return r.Member == member })
		switch {
		case i < 0:
			return p, fmt.Errorf("the cluster %s has no other member %s", m.Cluster.Name, member)
		case !rooms[i].Holds:
			return p, fmt.Errorf("%s cannot hold %s: %s", member, m.HostName, rooms[i].Why)
		}
		p.Member, p.Reason = member, "which the engineer chose"
		if member != suggested {
			p.Reason += fmt.Sprintf(", where Lanvoy suggests %s, with the %s", suggested, reason)
		}
	}
	return p, nil
}

func (s *Service) migrateGuestAction(raw json.RawMessage) (changes.Action, error) {
	var p MigrateGuestParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Machine == 0 || p.Cluster == 0 || p.Member == "" {
		return nil, errors.New("moving a guest needs the guest, its cluster and the member it moves to")
	}
	return &migrateGuest{s: s, p: p}, nil
}

type migrateGuest struct {
	s *Service
	p MigrateGuestParameters
}

// Targets: the cluster, so no other change fills the member it moves to,
// and the guest.
func (a *migrateGuest) Targets() []string {
	return []string{clusterTarget(a.p.Cluster), machineTarget(a.p.Machine)}
}

func (a *migrateGuest) Access() bool { return false }

// Steps: a virtual machine moves while it runs; a running container shuts
// down through its system, moves, and starts on its new member.
func (a *migrateGuest) Steps(ctx context.Context) ([]changes.Step, error) {
	s, p := a.s, a.p
	m, g, err := s.guestOf(ctx, p.Machine)
	if err != nil {
		return nil, err
	}
	rooms, _, _, err := s.MigrationRoom(ctx, p.Machine)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(rooms, func(r MemberRoom) bool { return r.Member == p.Member })
	if i < 0 || !rooms[i].Holds {
		why := "it is the member that holds it"
		if i >= 0 {
			why = rooms[i].Why
		}
		return nil, fmt.Errorf("%s cannot hold %s: %s", p.Member, m.HostName, why)
	}
	client, err := s.clusterClient(ctx, p.Cluster)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, g)
	if err != nil {
		return nil, err
	}
	running := res.State == "running"
	move := &migrateStep{s: s, m: m, guest: g, cluster: p.Cluster, source: res.Node, room: rooms[i], reason: p.Reason, running: running}
	if g.Kind == proxmox.VirtualMachine || !running {
		return []changes.Step{move}, nil
	}
	return []changes.Step{
		&guestPowerStep{s: s, m: m, guest: g, cluster: p.Cluster, action: proxmox.Shutdown, why: " to move it to " + p.Member},
		move,
		&guestPowerStep{s: s, m: m, guest: g, cluster: p.Cluster, action: proxmox.Start, why: " on " + p.Member},
	}, nil
}

// migrateStep moves a guest to another member: a running virtual machine
// while it runs, anything else stopped. A move that fails leaves the guest
// where it was; a container that ran before its move starts again there.
type migrateStep struct {
	s       *Service
	m       Machine
	guest   Guest
	cluster int64
	source  string
	room    MemberRoom
	reason  string
	running bool
	// strict: the member it moves to must still have the room for it when
	// it moves, its memory free for a guest that runs there, as for a move
	// planned well before it runs.
	strict bool
}

func (st *migrateStep) Name() string {
	what, target := fmt.Sprintf("%s on %s", disksWord(st.guest), storages(st.guest)), st.room.Member
	verb := "go"
	if len(st.guest.Disks) == 1 {
		verb = "goes"
	}
	how := fmt.Sprintf("while it is stopped: %s %s across the cluster's network", what, verb)
	failed := "stays on " + st.source
	switch {
	case st.guest.Kind == proxmox.VirtualMachine && st.running:
		how = fmt.Sprintf("while it runs: its memory and %s go across the cluster's network", what)
		failed = "keeps running on " + st.source
	case st.running:
		failed = "starts again on " + st.source
	}
	return fmt.Sprintf("Move the %s %s from %s to %s, %s, %s; if the move fails, %s %s",
		kindWord(st.guest.Kind), st.m.HostName, st.source, target, st.reason, how, st.m.HostName, failed) +
		shortText(st.room, st.guest.Memory, "it is given")
}

func (st *migrateStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *migrateStep) Done(ctx context.Context) (bool, error) {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return false, err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	return err == nil && res.Node == st.room.Member, err
}

func (st *migrateStep) Do(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if err != nil {
		return err
	}
	if res.Node != st.room.Member {
		if st.strict {
			if err := st.s.stillHolds(ctx, st.cluster, st.m, st.guest, st.room.Member, st.running); err != nil {
				return st.failed(ctx, client, err)
			}
		}
		// A container moves stopped. One that runs here was started again
		// after a move that failed, and a retry resumes at the move.
		if st.guest.Kind == proxmox.Container && res.State == "running" {
			if err := (&guestPowerStep{s: st.s, m: st.m, guest: st.guest, cluster: st.cluster, action: proxmox.Shutdown}).Do(ctx); err != nil {
				return err
			}
		}
		online := st.guest.Kind == proxmox.VirtualMachine && res.State == "running"
		if err := client.Migrate(ctx, res.Node, res.Kind, res.ID, st.room.Member, online); err != nil {
			return st.failed(ctx, client, err)
		}
	}
	return st.record(ctx)
}

// failed leaves the guest running where it was, after a move that failed,
// and says so.
func (st *migrateStep) failed(ctx context.Context, client *proxmox.Client, moveErr error) error {
	name, target := st.m.HostName, st.room.Member
	ctx = context.WithoutCancel(ctx)
	now, err := guestNow(ctx, client, st.guest)
	switch {
	case err != nil:
		return fmt.Errorf("move %s to %s: %w; where it is now is not known: %w", name, target, moveErr, err)
	case now.Node != st.source:
		return fmt.Errorf("move %s to %s: %w; it is on %s now", name, target, moveErr, now.Node)
	case st.running && now.State != "running":
		if err := client.Power(ctx, now.Node, now.Kind, now.ID, proxmox.Start, nil); err != nil {
			return fmt.Errorf("move %s to %s: %w; it is stopped on %s, and did not start again: %w", name, target, moveErr, st.source, err)
		}
		return fmt.Errorf("move %s to %s: %w; it started again on %s", name, target, moveErr, st.source)
	case now.State == "running":
		return fmt.Errorf("move %s to %s: %w; it keeps running on %s", name, target, moveErr, st.source)
	}
	return fmt.Errorf("move %s to %s: %w; it stays on %s", name, target, moveErr, st.source)
}

// record has the record name the guest's new member at once, which the
// cluster's list lags behind.
func (st *migrateStep) record(ctx context.Context) error {
	_, err := st.s.db.Exec(ctx, `
		UPDATE live.machines SET guest = jsonb_set(guest, '{node}', to_jsonb($2::text)), host_id = nullif($3, 0)
		WHERE id = $1`, st.m.ID, st.room.Member, st.room.Machine)
	if err != nil {
		return err
	}
	st.s.notify(st.m.ID)
	return nil
}

func (st *migrateStep) Check(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if err != nil {
		return err
	}
	switch {
	case res.Node != st.room.Member:
		return fmt.Errorf("%s is on %s, not %s", st.m.HostName, res.Node, st.room.Member)
	case st.guest.Kind == proxmox.VirtualMachine && st.running && res.State != "running":
		return fmt.Errorf("%s moved, but its cluster reports it %s", st.m.HostName, res.State)
	}
	return st.s.observeCluster(ctx, st.cluster)
}
