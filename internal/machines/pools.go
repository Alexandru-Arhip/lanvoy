package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// The changes of design/features/storage-and-backups.md that create a ZFS
// pool on a member, add one to its cluster, replace one of its disks and
// destroy one.
const (
	CreatePoolKind  = "create-pool"
	AddPoolKind     = "add-pool"
	ReplaceDiskKind = "replace-pool-disk"
	DestroyPoolKind = "destroy-pool"
)

// How a member's disk can serve a new pool.
const (
	DiskEmpty     = "empty"
	DiskHoldsData = "holds-data" // Wiped first, once the engineer approves.
	DiskInUse     = "in-use"
)

// MemberDisk is one disk of a member, as a pool's form offers it: Use says
// how it can serve, Holds what a disk holding data holds, and Why what
// keeps a disk in use from serving.
type MemberDisk struct {
	proxmox.NodeDisk
	Use   string
	Holds string
	Why   string
}

// Text names the disk as an engineer recognizes it in the server.
func (d MemberDisk) Text() string {
	return memberDiskText(d.NodeDisk)
}

func memberDiskText(d proxmox.NodeDisk) string {
	var parts []string
	if d.Model != "" {
		parts = append(parts, d.Model)
	}
	size := strconv.FormatFloat(float64(d.Size)/1e9, 'f', 0, 64) + " GB"
	if kind := diskKind(d.Kind); kind != "" {
		size += " " + kind
	}
	parts = append(parts, size)
	if d.Serial != "" {
		parts = append(parts, "serial number "+d.Serial)
	}
	return fmt.Sprintf("%s (%s)", d.Path, strings.Join(parts, ", "))
}

func diskKind(kind string) string {
	switch kind {
	case "nvme":
		return "NVMe"
	case "hdd", "ssd", "usb":
		return strings.ToUpper(kind)
	}
	return ""
}

// classifyDisk says how a disk can serve a new pool, from what Proxmox VE
// says of it and its partitions, and the pools named by their disks.
func classifyDisk(d proxmox.NodeDisk, pools []proxmox.Pool) MemberDisk {
	out := MemberDisk{NodeDisk: d, Use: DiskInUse}
	poolOf := func(path string) string {
		for _, p := range pools {
			if slices.ContainsFunc(disks(p.Devices), func(dev proxmox.Device) bool { return dev.Name == path }) {
				return p.Name
			}
		}
		return ""
	}
	uses := []struct{ path, used string }{{d.Path, d.Used}}
	for _, p := range d.Partitions {
		uses = append(uses, struct{ path, used string }{p.Path, p.Used})
	}
	switch {
	case d.OSD:
		out.Why = "Ceph uses it"
		return out
	case d.Mounted || d.Used == "mounted":
		out.Why = "it is mounted"
		return out
	}
	for _, p := range d.Partitions {
		if p.Mounted {
			out.Why = "its partition " + p.Path + " is mounted"
			return out
		}
	}
	for _, u := range uses {
		switch u.used {
		case "ZFS":
			if pool := poolOf(u.path); pool != "" {
				out.Why = "the pool " + pool + " uses it"
			} else {
				out.Why = "a ZFS pool uses it"
			}
			return out
		case "LVM":
			out.Why = "LVM uses it"
			return out
		case "Device Mapper":
			out.Why = "a device mapper holds it"
			return out
		}
	}
	if d.Used == "" && len(d.Partitions) == 0 {
		out.Use = DiskEmpty
		return out
	}
	out.Use = DiskHoldsData
	var held []string
	for _, p := range d.Partitions {
		if p.Used != "" && !slices.Contains(held, p.Used) {
			held = append(held, p.Used)
		}
	}
	switch {
	case len(d.Partitions) > 0 && len(held) > 0:
		out.Holds = plural(len(d.Partitions), "a partition", strconv.Itoa(len(d.Partitions))+" partitions") + ": " + joinAnd(held)
	case len(d.Partitions) > 0:
		out.Holds = plural(len(d.Partitions), "a partition", strconv.Itoa(len(d.Partitions))+" partitions")
	default:
		out.Holds = d.Used
	}
	return out
}

// memberDisks reads a member's disks and says how each can serve a new
// pool.
func memberDisks(ctx context.Context, client *proxmox.Client, member string) ([]MemberDisk, error) {
	read, err := client.Disks(ctx, member)
	if err != nil {
		return nil, fmt.Errorf("read the disks of %s: %w", member, err)
	}
	pools, err := client.Pools(ctx, member)
	if err != nil {
		return nil, fmt.Errorf("read the pools of %s: %w", member, err)
	}
	out := make([]MemberDisk, len(read))
	for i, d := range read {
		out[i] = classifyDisk(d, pools)
	}
	return out, nil
}

// MemberDisks lists a member's disks as a pool's form offers them.
func (s *Service) MemberDisks(ctx context.Context, cluster, machine int64) ([]MemberDisk, error) {
	_, member, err := s.memberOf(ctx, cluster, machine)
	if err != nil {
		return nil, err
	}
	if !member.Online {
		return nil, fmt.Errorf("%s is offline", member.Name)
	}
	client, err := s.clusterClient(ctx, cluster)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	return memberDisks(ctx, client, member.Name)
}

// The reasons shown next to each layout.
const (
	MirrorReason = "Mirrors serve random access quickly and rebuild fast after a failure, which suits guests' disks."
	RAIDZNote    = "RAIDZ keeps more of the disks' space, for backups and bulk storage; random access is slower and a rebuild takes longer."
)

// layoutNames are the layouts a pool can take, as an engineer reads them.
var layoutNames = map[string]string{
	proxmox.Mirror: "a mirror", proxmox.StripedMirrors: "striped mirrors", proxmox.RAIDZ: "RAIDZ",
	proxmox.RAIDZ2: "RAIDZ2", proxmox.RAIDZ3: "RAIDZ3",
}

// SuggestLayout suggests a layout for a pool of n disks, for guests'
// disks: a mirror for two or three, striped mirrors for an even number
// from four. An odd number from five has none.
func SuggestLayout(n int) (string, error) {
	switch {
	case n < 2:
		return "", errors.New("a pool needs two disks at least, so it survives a failed one")
	case n <= 3:
		return proxmox.Mirror, nil
	case n%2 == 0:
		return proxmox.StripedMirrors, nil
	}
	return "", fmt.Errorf("striped mirrors pair the disks, and %d is odd: leave one out, or choose RAIDZ", n)
}

// layoutFits refuses a layout the number of disks does not fit.
func layoutFits(layout string, n int) error {
	need := map[string]int{proxmox.Mirror: 2, proxmox.StripedMirrors: 4, proxmox.RAIDZ: 3, proxmox.RAIDZ2: 4, proxmox.RAIDZ3: 5}
	least, ok := need[layout]
	switch {
	case !ok:
		return fmt.Errorf("%q is no layout Lanvoy creates: choose a mirror, striped mirrors, RAIDZ, RAIDZ2 or RAIDZ3", layout)
	case n < least:
		return fmt.Errorf("%s needs %d disks at least, and %d are chosen", layoutNames[layout], least, n)
	case layout == proxmox.StripedMirrors && n%2 != 0:
		return fmt.Errorf("striped mirrors pair the disks, and %d is odd", n)
	}
	return nil
}

// poolName is a name Proxmox VE takes for a pool and its storage.
var poolName = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,62}[a-z0-9]$`)

// reservedPoolName reports whether ZFS keeps a name for itself.
func reservedPoolName(name string) bool {
	for _, word := range []string{"mirror", "raidz", "draid", "spare", "log", "cache", "special", "dedup"} {
		if strings.HasPrefix(name, word) {
			return true
		}
	}
	return regexp.MustCompile(`^c[0-9]`).MatchString(name)
}

// ChosenDisk is a disk chosen for a pool, as previewed: what it holds,
// empty for an empty one.
type ChosenDisk struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Text  string `json:"text"`
	Holds string `json:"holds,omitempty"`
}

// chooseDisks finds the disks chosen among a member's, refusing one in use
// or chosen twice.
func chooseDisks(member string, offered []MemberDisk, paths []string) ([]ChosenDisk, error) {
	var out []ChosenDisk
	for _, path := range paths {
		i := slices.IndexFunc(offered, func(d MemberDisk) bool { return d.Path == path })
		switch {
		case i < 0:
			return nil, fmt.Errorf("%s has no disk %s", member, path)
		case slices.ContainsFunc(out, func(c ChosenDisk) bool { return c.Path == path }):
			return nil, fmt.Errorf("the disk %s is chosen twice", path)
		case offered[i].Use == DiskInUse:
			return nil, fmt.Errorf("%s's disk %s cannot serve: %s", member, offered[i].Text(), offered[i].Why)
		}
		out = append(out, ChosenDisk{Path: path, Size: offered[i].Size, Text: offered[i].Text(), Holds: offered[i].Holds})
	}
	return out, nil
}

// poolTarget names a member's pool for the engine's locks.
func poolTarget(cluster int64, member, pool string) string {
	return fmt.Sprintf("pool:%d:%s:%s", cluster, member, pool)
}

// onlineMember returns a cluster a change can act on now and one of its
// members that is online.
func (s *Service) onlineMember(ctx context.Context, cluster, machine int64) (Cluster, MemberStatus, error) {
	c, member, err := s.memberOf(ctx, cluster, machine)
	if err != nil {
		return c, member, err
	}
	if !member.Online {
		return c, member, fmt.Errorf("%s is offline", member.Name)
	}
	return c, member, nil
}

// CreatePoolParameters create a ZFS pool on a member's disks, as previewed:
// the layout, Lanvoy's suggestion when Suggested, and whether the pool is
// added to the cluster.
type CreatePoolParameters struct {
	Cluster     int64        `json:"cluster"`
	Machine     int64        `json:"machine"`
	Member      string       `json:"member"`
	Name        string       `json:"name"`
	Layout      string       `json:"layout"`
	Suggested   bool         `json:"suggested"`
	Disks       []ChosenDisk `json:"disks"`
	Add         bool         `json:"add"`
	RequestedBy int64        `json:"requestedBy,omitempty"`
}

// CreatePoolParametersFor checks a new pool against the member as it is
// now. An empty layout takes Lanvoy's suggestion.
func (s *Service) CreatePoolParametersFor(ctx context.Context, cluster, machine int64, name, layout string, paths []string, add bool) (CreatePoolParameters, error) {
	p := CreatePoolParameters{Cluster: cluster, Machine: machine, Name: name, Layout: layout, Add: add}
	c, member, err := s.onlineMember(ctx, cluster, machine)
	if err != nil {
		return p, err
	}
	p.Member = member.Name
	switch {
	case !poolName.MatchString(name):
		return p, fmt.Errorf("%q is no pool name: small letters, digits, hyphens, underscores and dots, from a letter to a letter or digit", name)
	case reservedPoolName(name):
		return p, fmt.Errorf("ZFS keeps the name %q for itself", name)
	}
	client, err := s.clusterClient(ctx, cluster)
	if err != nil {
		return p, err
	}
	defer client.Close()
	pools, err := client.Pools(ctx, member.Name)
	if err != nil {
		return p, fmt.Errorf("read the pools of %s: %w", member.Name, err)
	}
	if slices.ContainsFunc(pools, func(pl proxmox.Pool) bool { return pl.Name == name }) {
		return p, fmt.Errorf("%s has a pool %s already", member.Name, name)
	}
	if add {
		if err := storageTakes(c, name, member.Name); err != nil {
			return p, err
		}
	}
	offered, err := memberDisks(ctx, client, member.Name)
	if err != nil {
		return p, err
	}
	if p.Disks, err = chooseDisks(member.Name, offered, paths); err != nil {
		return p, err
	}
	if layout == "" {
		if p.Layout, err = SuggestLayout(len(p.Disks)); err != nil {
			return p, err
		}
		p.Suggested = true
	}
	if err := layoutFits(p.Layout, len(p.Disks)); err != nil {
		return p, err
	}
	return p, nil
}

// storageTakes refuses to add a member's pool to the cluster when another
// storage has its name, or the member is on that storage already.
func storageTakes(c Cluster, name, member string) error {
	i := slices.IndexFunc(c.Status.Definitions, func(d proxmox.StorageDefinition) bool { return d.Name == name })
	if i < 0 {
		return nil
	}
	d := c.Status.Definitions[i]
	switch {
	case d.Type != proxmox.ZFSPool || d.Pool != name:
		return fmt.Errorf("the storage %s exists already, and does not use the pool %s: choose another name, or do not add the pool to the cluster", name, name)
	case len(d.Nodes) == 0 || slices.Contains(d.Nodes, member):
		return fmt.Errorf("the storage %s takes %s's pool %s already", name, member, name)
	}
	return nil
}

func (s *Service) createPoolAction(raw json.RawMessage) (changes.Action, error) {
	var p CreatePoolParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cluster == 0 || p.Machine == 0 || p.Member == "" || p.Name == "" || layoutFits(p.Layout, len(p.Disks)) != nil {
		return nil, errors.New("creating a pool needs the cluster, its member, the pool's name, a layout and its disks")
	}
	return &createPool{s: s, p: p}, nil
}

type createPool struct {
	s *Service
	p CreatePoolParameters
}

// Targets: the cluster, whose storage the pool joins.
func (a *createPool) Targets() []string { return []string{clusterTarget(a.p.Cluster)} }

// ScopeTargets: the member, whose disks the pool takes.
func (a *createPool) ScopeTargets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *createPool) Access() bool { return false }

func (a *createPool) Steps(ctx context.Context) ([]changes.Step, error) {
	_, member, err := a.s.onlineMember(ctx, a.p.Cluster, a.p.Machine)
	if err != nil {
		return nil, err
	}
	m, err := a.s.Machine(ctx, member.Machine)
	if err != nil {
		return nil, err
	}
	var steps []changes.Step
	for _, d := range a.p.Disks {
		if d.Holds != "" {
			steps = append(steps, &wipeDiskStep{s: a.s, cluster: a.p.Cluster, member: a.p.Member, m: m, disk: d})
		}
	}
	return append(steps, &createPoolStep{s: a.s, p: a.p}), nil
}

// wipeScript wipes a disk with Proxmox VE's own wipe, which refuses a disk
// that is mounted or held, through pvesh as root, since the API serves it
// to root@pam alone; the member's name and the disk come from its input.
// pvesh runs the wipe's task to its end and prints its ID last, which the
// script prints; it exits 0 when the task fails, which the task's status
// says.
const wipeScript = `set -eu
read -r node
read -r disk
log=$(pvesh set "/nodes/$node/disks/wipedisk" --disk "$disk")
printf "%s\n" "$log" | tail -n 1`

// wipeDiskStep wipes a disk chosen for a pool that holds data, once the
// engineer approved its loss. A disk in use since the preview fails it.
type wipeDiskStep struct {
	s       *Service
	cluster int64
	member  string
	m       Machine
	disk    ChosenDisk
}

func (st *wipeDiskStep) Name() string {
	return fmt.Sprintf("Wipe %s's disk %s, which holds %s, with Proxmox VE's wipe over SSH", st.member, st.disk.Text, st.disk.Holds)
}

func (st *wipeDiskStep) Effects() changes.Effects {
	return changes.Effects{Destroys: []string{fmt.Sprintf("everything on %s's disk %s", st.member, st.disk.Text)}}
}

// read returns the disk as the member says it is now.
func (st *wipeDiskStep) read(ctx context.Context) (MemberDisk, error) {
	return readDisk(ctx, st.s, st.cluster, st.member, st.disk.Path)
}

func readDisk(ctx context.Context, s *Service, cluster int64, member, path string) (MemberDisk, error) {
	client, err := s.clusterClient(ctx, cluster)
	if err != nil {
		return MemberDisk{}, err
	}
	defer client.Close()
	offered, err := memberDisks(ctx, client, member)
	if err != nil {
		return MemberDisk{}, err
	}
	i := slices.IndexFunc(offered, func(d MemberDisk) bool { return d.Path == path })
	if i < 0 {
		return MemberDisk{}, fmt.Errorf("%s has no disk %s any more", member, path)
	}
	return offered[i], nil
}

func (st *wipeDiskStep) Done(ctx context.Context) (bool, error) {
	d, err := st.read(ctx)
	if err != nil {
		return false, err
	}
	return d.Use == DiskEmpty, nil
}

func (st *wipeDiskStep) Do(ctx context.Context) error {
	d, err := st.read(ctx)
	if err != nil {
		return err
	}
	if d.Use == DiskInUse {
		return fmt.Errorf("%s's disk %s is in use now: %s", st.member, st.disk.Text, d.Why)
	}
	out, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, wipeScript), []byte(st.member+"\n"+st.disk.Path+"\n"))
	if err != nil {
		return fmt.Errorf("wipe %s's disk %s: %w", st.member, st.disk.Path, err)
	}
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	return client.WaitTask(ctx, strings.TrimSpace(string(out)))
}

func (st *wipeDiskStep) Check(ctx context.Context) error {
	d, err := st.read(ctx)
	if err != nil {
		return err
	}
	if d.Use != DiskEmpty {
		return fmt.Errorf("%s's disk %s still holds %s", st.member, st.disk.Text, d.Holds)
	}
	return nil
}

// createPoolStep creates the pool, adds it to the cluster when chosen, and
// checks its health.
type createPoolStep struct {
	s *Service
	p CreatePoolParameters
}

func (st *createPoolStep) Name() string {
	texts := make([]string, len(st.p.Disks))
	for i, d := range st.p.Disks {
		texts[i] = d.Text
	}
	of := " of "
	if st.p.Layout == proxmox.StripedMirrors {
		of = ", in pairs, of "
	}
	name := fmt.Sprintf("Create the ZFS pool %s on %s: %s%s%s", st.p.Name, st.p.Member, layoutNames[st.p.Layout], of, joinAnd(texts))
	switch {
	case st.p.Suggested:
		name += ", which Lanvoy suggests: " + strings.TrimSuffix(MirrorReason, ".")
	case st.p.Layout == proxmox.RAIDZ || st.p.Layout == proxmox.RAIDZ2 || st.p.Layout == proxmox.RAIDZ3:
		name += "; " + strings.TrimSuffix(RAIDZNote, ".")
	}
	name += "; then check its health"
	if st.p.Add {
		name += ", add it to the cluster as the storage " + st.p.Name + ", for guests' disks and containers, and check that " + st.p.Member + " can use it"
	}
	return name
}

func (st *createPoolStep) Effects() changes.Effects { return changes.Effects{} }

// pool reads the member's pool; nil when it has none of the name.
func memberPool(ctx context.Context, client *proxmox.Client, member, name string) (*proxmox.Pool, error) {
	pools, err := client.Pools(ctx, member)
	if err != nil {
		return nil, fmt.Errorf("read the pools of %s: %w", member, err)
	}
	if i := slices.IndexFunc(pools, func(p proxmox.Pool) bool { return p.Name == name }); i >= 0 {
		return &pools[i], nil
	}
	return nil, nil
}

// onStorage reports whether the cluster's storage of a pool's name takes
// the member.
func onStorage(ctx context.Context, client *proxmox.Client, name, member string) (bool, error) {
	defs, err := client.StorageDefinitions(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(defs, func(d proxmox.StorageDefinition) bool {
		return d.Name == name && d.Type == proxmox.ZFSPool && d.Pool == name && (len(d.Nodes) == 0 || slices.Contains(d.Nodes, member))
	}), nil
}

func (st *createPoolStep) Done(ctx context.Context) (bool, error) {
	client, err := st.s.clusterClient(ctx, st.p.Cluster)
	if err != nil {
		return false, err
	}
	defer client.Close()
	pool, err := memberPool(ctx, client, st.p.Member, st.p.Name)
	if err != nil || pool == nil {
		return false, err
	}
	if !st.p.Add {
		return true, nil
	}
	return onStorage(ctx, client, st.p.Name, st.p.Member)
}

func (st *createPoolStep) Do(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	// A pool created by a run that stopped before adding it needs only
	// adding.
	if pool, err := memberPool(ctx, client, st.p.Member, st.p.Name); err != nil {
		return err
	} else if pool != nil {
		return client.AddPoolStorage(ctx, st.p.Member, st.p.Name)
	}
	offered, err := memberDisks(ctx, client, st.p.Member)
	if err != nil {
		return err
	}
	paths := make([]string, len(st.p.Disks))
	for i, chosen := range st.p.Disks {
		paths[i] = chosen.Path
		j := slices.IndexFunc(offered, func(d MemberDisk) bool { return d.Path == chosen.Path })
		switch {
		case j < 0:
			return fmt.Errorf("%s has no disk %s any more", st.p.Member, chosen.Path)
		case offered[j].Use == DiskInUse:
			return fmt.Errorf("%s's disk %s is in use now: %s", st.p.Member, chosen.Text, offered[j].Why)
		case offered[j].Use != DiskEmpty:
			return fmt.Errorf("%s's disk %s holds %s now, though it was empty when previewed; preview the pool again", st.p.Member, chosen.Text, offered[j].Holds)
		}
	}
	return client.CreatePool(ctx, st.p.Member, st.p.Name, st.p.Layout, paths, st.p.Add)
}

func (st *createPoolStep) Check(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	pool, err := memberPool(ctx, client, st.p.Member, st.p.Name)
	switch {
	case err != nil:
		return err
	case pool == nil:
		return fmt.Errorf("%s lists no pool %s", st.p.Member, st.p.Name)
	case pool.Health != "ONLINE":
		return fmt.Errorf("the new pool %s on %s is %s", st.p.Name, st.p.Member, pool.Health)
	}
	if st.p.Add {
		if err := st.s.waitUsable(ctx, client, st.p.Name, st.p.Member); err != nil {
			return err
		}
	}
	return st.s.observeCluster(ctx, st.p.Cluster)
}

// waitUsable waits until a member reports a storage active and the cluster
// lists its space there, which guests are placed by, up to the time the
// service allows. Proxmox VE lists a storage's space once the member's status
// daemon, which runs every 10 seconds, has sent it; the member can use the
// storage before that.
func (s *Service) waitUsable(ctx context.Context, client *proxmox.Client, storage, member string) error {
	deadline := time.Now().Add(s.storageWait)
	for {
		active, listed := false, false
		states, err := client.StorageStates(ctx, member)
		if err == nil {
			active = slices.ContainsFunc(states, func(st proxmox.StorageState) bool { return st.Name == storage && st.Active })
		}
		if active {
			r, err := client.Resources(ctx)
			listed = err == nil && slices.ContainsFunc(r.Storage, func(st proxmox.Storage) bool {
				return st.Name == storage && st.Node == member && st.Size > 0
			})
		}
		switch {
		case listed:
			return nil
		case time.Now().Before(deadline):
		case active:
			return fmt.Errorf("the cluster lists no space for %s's storage %s after %s", member, storage, s.storageWait)
		default:
			return fmt.Errorf("%s does not report the storage %s active after %s", member, storage, s.storageWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.joinPoll):
		}
	}
}

// AddPoolParameters add a member's pool to its cluster as storage.
type AddPoolParameters struct {
	Cluster     int64  `json:"cluster"`
	Machine     int64  `json:"machine"`
	Member      string `json:"member"`
	Pool        string `json:"pool"`
	Joins       bool   `json:"joins"` // The storage exists, on other members.
	RequestedBy int64  `json:"requestedBy,omitempty"`
}

// AddPoolParametersFor checks that a member's pool can be added to its
// cluster.
func (s *Service) AddPoolParametersFor(ctx context.Context, cluster, machine int64, pool string) (AddPoolParameters, error) {
	p := AddPoolParameters{Cluster: cluster, Machine: machine, Pool: pool}
	c, member, err := s.onlineMember(ctx, cluster, machine)
	if err != nil {
		return p, err
	}
	p.Member = member.Name
	client, err := s.clusterClient(ctx, cluster)
	if err != nil {
		return p, err
	}
	defer client.Close()
	if found, err := memberPool(ctx, client, member.Name, pool); err != nil {
		return p, err
	} else if found == nil {
		return p, fmt.Errorf("%s has no pool %s", member.Name, pool)
	}
	if err := storageTakes(c, pool, member.Name); err != nil {
		return p, err
	}
	p.Joins = slices.ContainsFunc(c.Status.Definitions, func(d proxmox.StorageDefinition) bool { return d.Name == pool })
	return p, nil
}

func (s *Service) addPoolAction(raw json.RawMessage) (changes.Action, error) {
	var p AddPoolParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cluster == 0 || p.Machine == 0 || p.Member == "" || p.Pool == "" {
		return nil, errors.New("adding a pool needs the cluster, its member and the pool")
	}
	return &addPool{s: s, p: p}, nil
}

type addPool struct {
	s *Service
	p AddPoolParameters
}

// Targets: the cluster, whose storage the pool joins.
func (a *addPool) Targets() []string { return []string{clusterTarget(a.p.Cluster)} }

// ScopeTargets: the member, whose pool it is.
func (a *addPool) ScopeTargets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *addPool) Access() bool { return false }

func (a *addPool) Steps(ctx context.Context) ([]changes.Step, error) {
	if _, _, err := a.s.onlineMember(ctx, a.p.Cluster, a.p.Machine); err != nil {
		return nil, err
	}
	return []changes.Step{&addPoolStep{s: a.s, p: a.p}}, nil
}

type addPoolStep struct {
	s *Service
	p AddPoolParameters
}

func (st *addPoolStep) Name() string {
	if st.p.Joins {
		return fmt.Sprintf("Add %s to the storage %s, which uses the pool %s on other members, so guests on it can move between them, "+
			"and check that %s can use it", st.p.Member, st.p.Pool, st.p.Pool, st.p.Member)
	}
	return fmt.Sprintf("Add %s's pool %s to the cluster as the storage %s, for guests' disks and containers, and check that %s can use it",
		st.p.Member, st.p.Pool, st.p.Pool, st.p.Member)
}

func (st *addPoolStep) Effects() changes.Effects { return changes.Effects{} }

func (st *addPoolStep) Done(ctx context.Context) (bool, error) {
	client, err := st.s.clusterClient(ctx, st.p.Cluster)
	if err != nil {
		return false, err
	}
	defer client.Close()
	return onStorage(ctx, client, st.p.Pool, st.p.Member)
}

func (st *addPoolStep) Do(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	return client.AddPoolStorage(ctx, st.p.Member, st.p.Pool)
}

func (st *addPoolStep) Check(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	if err := st.s.waitUsable(ctx, client, st.p.Pool, st.p.Member); err != nil {
		return err
	}
	return st.s.observeCluster(ctx, st.p.Cluster)
}

// rootScript prints the type and source of the filesystem the machine runs
// from, as "zfs rpool/ROOT/pve-1".
const rootScript = `findmnt -n -o FSTYPE,SOURCE /`

// rootPool returns the ZFS pool a member runs from; empty when its system
// is not on ZFS. A member Lanvoy does not reach over SSH is taken to run
// from the pool Proxmox VE's installer names rpool.
func (s *Service) rootPool(ctx context.Context, member MemberStatus) (string, error) {
	if member.Machine == 0 {
		return "rpool", nil
	}
	m, err := s.Machine(ctx, member.Machine)
	if err != nil {
		return "", err
	}
	out, err := s.runAsLanvoy(ctx, m, rootScript, nil)
	if err != nil {
		return "", fmt.Errorf("read what %s runs from: %w", member.Name, err)
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 || fields[0] != "zfs" {
		return "", nil
	}
	pool, _, _ := strings.Cut(fields[1], "/")
	return pool, nil
}

// ReplaceDiskParameters replace one disk of a member's pool with another
// of its disks, as previewed. For the system pool, Source is the healthy
// disk whose partitions the new one copies.
type ReplaceDiskParameters struct {
	Cluster     int64      `json:"cluster"`
	Machine     int64      `json:"machine"`
	Member      string     `json:"member"`
	Pool        string     `json:"pool"`
	Old         string     `json:"old"`
	New         ChosenDisk `json:"new"`
	System      bool       `json:"system"`
	Source      string     `json:"source,omitempty"`
	RequestedBy int64      `json:"requestedBy,omitempty"`
}

// partitionSuffix matches the number of a partition at the end of a
// device's name, as in sda3, nvme0n1p3 and ata-X-part3.
var partitionSuffix = regexp.MustCompile(`^(.*?)(-part|p)?([0-9]+)$`)

// wholeDisk returns the disk a partition is on, and the partition's
// number; false when the name ends in no partition number.
func wholeDisk(device string) (string, int, bool) {
	m := partitionSuffix.FindStringSubmatch(device)
	if m == nil {
		return "", 0, false
	}
	n, _ := strconv.Atoi(m[3])
	disk := m[1]
	switch {
	case m[2] == "-part":
	case m[2] == "p" && regexp.MustCompile(`[0-9]$`).MatchString(m[1]):
	case m[2] == "" && !regexp.MustCompile(`[0-9]$`).MatchString(m[1]):
	case m[2] == "p":
		// As in /dev/sdp3: the p is the disk's own.
		disk = m[1] + "p"
	default:
		return "", 0, false
	}
	return disk, n, true
}

// ReplaceDiskParametersFor checks the replacement of a pool's disk against
// the member as it is now.
func (s *Service) ReplaceDiskParametersFor(ctx context.Context, cluster, machine int64, pool, old, newDisk string) (ReplaceDiskParameters, error) {
	p := ReplaceDiskParameters{Cluster: cluster, Machine: machine, Pool: pool, Old: old}
	_, member, err := s.onlineMember(ctx, cluster, machine)
	if err != nil {
		return p, err
	}
	p.Member = member.Name
	if member.Machine == 0 {
		return p, fmt.Errorf("Lanvoy does not reach %s over SSH, which replacing a disk needs", member.Name) //nolint:staticcheck // Lanvoy is a name.
	}
	client, err := s.clusterClient(ctx, cluster)
	if err != nil {
		return p, err
	}
	defer client.Close()
	found, err := memberPool(ctx, client, member.Name, pool)
	if err != nil {
		return p, err
	}
	if found == nil {
		return p, fmt.Errorf("%s has no pool %s", member.Name, pool)
	}
	poolDisks := disks(found.Devices)
	if !slices.ContainsFunc(poolDisks, func(d proxmox.Device) bool { return d.Name == old }) {
		return p, fmt.Errorf("the pool %s on %s has no disk %s", pool, member.Name, old)
	}
	offered, err := memberDisks(ctx, client, member.Name)
	if err != nil {
		return p, err
	}
	chosen, err := chooseDisks(member.Name, offered, []string{newDisk})
	if err != nil {
		return p, err
	}
	p.New = chosen[0]
	// The new disk must hold what each of the pool's other disks holds.
	for _, d := range poolDisks {
		if d.Name == old {
			continue
		}
		for _, o := range offered {
			if (o.Path == d.Name || slices.ContainsFunc(o.Partitions, func(pt proxmox.DiskPartition) bool { return pt.Path == d.Name })) && o.Size > p.New.Size {
				return p, fmt.Errorf("%s's disk %s is smaller than %s, which the pool %s holds", member.Name, p.New.Text, o.Text(), pool)
			}
		}
	}
	root, err := s.rootPool(ctx, member)
	if err != nil {
		return p, err
	}
	if root != pool {
		return p, nil
	}
	p.System = true
	for _, d := range poolDisks {
		if d.Name == old || d.State != "ONLINE" {
			continue
		}
		disk, n, ok := wholeDisk(d.Name)
		if !ok || n != 3 {
			return p, fmt.Errorf("the system pool's disk %s is not laid out as Proxmox VE's installer lays it out, with the pool on its third partition; replace it by hand", d.Name)
		}
		p.Source = disk
		return p, nil
	}
	return p, fmt.Errorf("the system pool %s on %s has no other healthy disk to copy the boot partitions from", pool, member.Name)
}

func (s *Service) replaceDiskAction(raw json.RawMessage) (changes.Action, error) {
	var p ReplaceDiskParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cluster == 0 || p.Machine == 0 || p.Member == "" || p.Pool == "" || p.Old == "" || p.New.Path == "" || (p.System && p.Source == "") {
		return nil, errors.New("replacing a disk needs the cluster, its member, the pool, its old disk and the new one")
	}
	return &replaceDisk{s: s, p: p}, nil
}

type replaceDisk struct {
	s *Service
	p ReplaceDiskParameters
}

// Targets: the pool alone, so the cluster's other changes go on during a
// rebuild that may take hours.
func (a *replaceDisk) Targets() []string {
	return []string{poolTarget(a.p.Cluster, a.p.Member, a.p.Pool)}
}

// ScopeTargets: the member, whose disks change.
func (a *replaceDisk) ScopeTargets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *replaceDisk) Access() bool { return false }

func (a *replaceDisk) Steps(ctx context.Context) ([]changes.Step, error) {
	_, member, err := a.s.onlineMember(ctx, a.p.Cluster, a.p.Machine)
	if err != nil {
		return nil, err
	}
	m, err := a.s.Machine(ctx, member.Machine)
	if err != nil {
		return nil, err
	}
	var steps []changes.Step
	if a.p.New.Holds != "" {
		steps = append(steps, &wipeDiskStep{s: a.s, cluster: a.p.Cluster, member: a.p.Member, m: m, disk: a.p.New})
	}
	return append(steps, &replaceStep{s: a.s, p: a.p, m: m}, &rebuildStep{s: a.s, p: a.p}), nil
}

// replaceScript replaces a pool's disk with a new one, read from its input:
// the pool, the old disk as the pool names it, the new disk, and, for the
// system pool, the healthy disk whose partitions the new one copies. For
// the system pool, the new disk takes the healthy one's partitions, the
// pool its third, and proxmox-boot-tool its second, as Proxmox VE's guide
// says; proxmox-boot-tool then forgets the boot partitions that are gone.
// Its init reads the file system udev records, so the script waits until
// udev has recorded the one format made.
const replaceScript = `set -eu
read -r pool
read -r old
read -r new
read -r source || true
if [ -z "$source" ]; then
	zpool replace -f "$pool" "$old" "$new"
	exit 0
fi
case "$new" in
*[0-9]) part="${new}p" ;;
*) part="$new" ;;
esac
sgdisk "$source" -R "$new" >/dev/null
sgdisk -G "$new" >/dev/null
udevadm settle
zpool replace -f "$pool" "$old" "${part}3"
proxmox-boot-tool format "${part}2" --force >/dev/null
udevadm trigger --action=change --settle "${part}2"
if [ -d /sys/firmware/efi ]; then
	proxmox-boot-tool init "${part}2" >/dev/null
else
	proxmox-boot-tool init "${part}2" grub >/dev/null
fi
proxmox-boot-tool clean >/dev/null`

// replaceStep starts the replacement over SSH, since Proxmox VE's API has
// none.
type replaceStep struct {
	s *Service
	p ReplaceDiskParameters
	m Machine
}

func (st *replaceStep) Name() string {
	name := fmt.Sprintf("Replace %s in %s's pool %s with its disk %s, over SSH", st.p.Old, st.p.Member, st.p.Pool, st.p.New.Text)
	if st.p.System {
		name += fmt.Sprintf(", first copying the partitions of %s to it, then making it bootable with proxmox-boot-tool", st.p.Source)
	}
	return name
}

func (st *replaceStep) Effects() changes.Effects { return changes.Effects{} }

// inPool reports whether a pool holds the new disk, or one of its
// partitions.
func inPool(pool *proxmox.Pool, disk string) bool {
	return pool != nil && slices.ContainsFunc(disks(pool.Devices), func(d proxmox.Device) bool {
		return d.Name == disk || (strings.HasPrefix(d.Name, disk) && regexp.MustCompile(`^(p|-part)?[0-9]+$`).MatchString(strings.TrimPrefix(d.Name, disk)))
	})
}

func (st *replaceStep) read(ctx context.Context) (*proxmox.Pool, error) {
	client, err := st.s.clusterClient(ctx, st.p.Cluster)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	pool, err := memberPool(ctx, client, st.p.Member, st.p.Pool)
	if err == nil && pool == nil {
		err = fmt.Errorf("%s lists no pool %s", st.p.Member, st.p.Pool)
	}
	return pool, err
}

func (st *replaceStep) Done(ctx context.Context) (bool, error) {
	pool, err := st.read(ctx)
	if err != nil {
		return false, err
	}
	return inPool(pool, st.p.New.Path), nil
}

func (st *replaceStep) Do(ctx context.Context) error {
	d, err := readDisk(ctx, st.s, st.p.Cluster, st.p.Member, st.p.New.Path)
	if err != nil {
		return err
	}
	if d.Use != DiskEmpty {
		return fmt.Errorf("%s's disk %s is not empty now: %s", st.p.Member, st.p.New.Text, cmpOr(d.Why, d.Holds))
	}
	input := st.p.Pool + "\n" + st.p.Old + "\n" + st.p.New.Path + "\n" + st.p.Source + "\n"
	if _, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, replaceScript), []byte(input)); err != nil {
		return fmt.Errorf("replace %s in the pool %s: %w", st.p.Old, st.p.Pool, err)
	}
	return nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (st *replaceStep) Check(ctx context.Context) error {
	pool, err := st.read(ctx)
	if err != nil {
		return err
	}
	if !inPool(pool, st.p.New.Path) {
		return fmt.Errorf("the pool %s on %s does not hold %s", st.p.Pool, st.p.Member, st.p.New.Path)
	}
	return nil
}

// rebuildStep waits as long as the rebuild advances, then checks the
// pool's health. A rebuild that ends with the pool not healthy fails it;
// the pool stays flagged.
type rebuildStep struct {
	s *Service
	p ReplaceDiskParameters
}

func (st *rebuildStep) Name() string {
	return fmt.Sprintf("Wait until %s's pool %s is rebuilt onto %s, which slows the pool meanwhile, as long as the rebuild advances; then check its health",
		st.p.Member, st.p.Pool, st.p.New.Path)
}

func (st *rebuildStep) Effects() changes.Effects { return changes.Effects{} }

func (st *rebuildStep) read(ctx context.Context) (*proxmox.Pool, error) {
	return (&replaceStep{s: st.s, p: st.p}).read(ctx)
}

// rebuilding reports whether a pool is rebuilding.
func rebuilding(pool *proxmox.Pool) bool {
	return strings.Contains(pool.Scan, "resilver in progress")
}

func (st *rebuildStep) Done(ctx context.Context) (bool, error) {
	pool, err := st.read(ctx)
	if err != nil {
		return false, err
	}
	return !rebuilding(pool) && pool.Health == "ONLINE" && inPool(pool, st.p.New.Path) &&
		!slices.ContainsFunc(disks(pool.Devices), func(d proxmox.Device) bool { return d.Name == st.p.Old }), nil
}

func (st *rebuildStep) Do(ctx context.Context) error {
	var last string
	advanced := time.Now()
	for {
		pool, err := st.read(ctx)
		switch {
		case err == nil && !rebuilding(pool):
			return nil
		case err == nil && pool.Scan != last:
			last, advanced = pool.Scan, time.Now()
		}
		if time.Since(advanced) > st.s.rebuildStall {
			return fmt.Errorf("the rebuild of the pool %s on %s has not advanced for %s: %s", st.p.Pool, st.p.Member, st.s.rebuildStall, cmpOr(last, "it could not be read"))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(st.s.rebuildPoll):
		}
	}
}

func (st *rebuildStep) Check(ctx context.Context) error {
	pool, err := st.read(ctx)
	if err != nil {
		return err
	}
	// The cluster's read raises or clears the pool's flags.
	if err := st.s.observeCluster(ctx, st.p.Cluster); err != nil {
		return err
	}
	if pool.Health != "ONLINE" {
		var failing []string
		for _, d := range disks(pool.Devices) {
			if d.State != "ONLINE" {
				failing = append(failing, diskName(d)+" "+d.State)
			}
		}
		return fmt.Errorf("the rebuild ended with the pool %s on %s %s, with %s", st.p.Pool, st.p.Member, pool.Health, joinAnd(failing))
	}
	return nil
}

// DestroyPoolParameters destroy a member's pool, as previewed: the storage
// that uses it, the volumes on it no guest uses, and its disks.
type DestroyPoolParameters struct {
	Cluster     int64    `json:"cluster"`
	Machine     int64    `json:"machine"`
	Member      string   `json:"member"`
	Pool        string   `json:"pool"`
	Storage     []string `json:"storage"`
	Alone       []string `json:"alone"` // The storage no other member uses, removed with it.
	Volumes     []string `json:"volumes"`
	Disks       []string `json:"disks"`
	RequestedBy int64    `json:"requestedBy,omitempty"`
}

// DestroyPoolParametersFor checks that a member's pool can be destroyed:
// not the system pool, and no guest with a disk on it.
func (s *Service) DestroyPoolParametersFor(ctx context.Context, cluster, machine int64, pool string) (DestroyPoolParameters, error) {
	p := DestroyPoolParameters{Cluster: cluster, Machine: machine, Pool: pool}
	if _, _, err := s.onlineMember(ctx, cluster, machine); err != nil {
		return p, err
	}
	if err := s.observeCluster(ctx, cluster); err != nil {
		return p, err
	}
	c, member, err := s.onlineMember(ctx, cluster, machine)
	if err != nil {
		return p, err
	}
	p.Member = member.Name
	entry, err := s.poolEntry(ctx, c, member.Name, pool)
	if err != nil {
		return p, err
	}
	if root, err := s.rootPool(ctx, member); err != nil {
		return p, err
	} else if root == pool {
		return p, fmt.Errorf("%s runs from the pool %s, which is never destroyed", member.Name, pool)
	}
	if err := guestsRefuse(entry); err != nil {
		return p, err
	}
	p.Storage = entry.Storage
	for _, name := range entry.Storage {
		d := c.Status.Definitions[slices.IndexFunc(c.Status.Definitions, func(d proxmox.StorageDefinition) bool { return d.Name == name })]
		if slices.Equal(d.Nodes, []string{member.Name}) {
			p.Alone = append(p.Alone, name)
		}
	}
	client, err := s.clusterClient(ctx, cluster)
	if err != nil {
		return p, err
	}
	defer client.Close()
	for _, name := range entry.Storage {
		for _, content := range proxmox.PoolContent {
			volumes, err := client.Volumes(ctx, member.Name, name, content)
			if err != nil {
				return p, fmt.Errorf("read what the storage %s holds on %s: %w", name, member.Name, err)
			}
			for _, v := range volumes {
				if !slices.Contains(p.Volumes, v.ID) {
					p.Volumes = append(p.Volumes, v.ID)
				}
			}
		}
	}
	for _, d := range disks(entry.Devices) {
		p.Disks = append(p.Disks, d.Name)
	}
	return p, nil
}

// poolEntry returns a member's pool from the cluster's storage view.
func (s *Service) poolEntry(ctx context.Context, c Cluster, member, pool string) (PoolEntry, error) {
	v, err := s.ClusterStorage(ctx, c)
	if err != nil {
		return PoolEntry{}, err
	}
	i := slices.IndexFunc(v.Pools, func(e PoolEntry) bool { return e.Member == member && e.Name == pool })
	if i < 0 {
		return PoolEntry{}, fmt.Errorf("%s has no pool %s", member, pool)
	}
	return v.Pools[i], nil
}

// guestsRefuse refuses to destroy a pool while a guest has a disk on it.
func guestsRefuse(e PoolEntry) error {
	if len(e.Guests) == 0 {
		return nil
	}
	names := make([]string, len(e.Guests))
	for i, g := range e.Guests {
		names[i] = g.Name
	}
	return fmt.Errorf("the pool %s on %s holds disks of %s; delete those guests, or move them off it, first", e.Name, e.Member, joinAnd(names))
}

func (s *Service) destroyPoolAction(raw json.RawMessage) (changes.Action, error) {
	var p DestroyPoolParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cluster == 0 || p.Machine == 0 || p.Member == "" || p.Pool == "" {
		return nil, errors.New("destroying a pool needs the cluster, its member and the pool")
	}
	return &destroyPool{s: s, p: p}, nil
}

type destroyPool struct {
	s *Service
	p DestroyPoolParameters
}

// Targets: the cluster, so no guest is created on the pool meanwhile, and
// the pool, so no replacement runs on it.
func (a *destroyPool) Targets() []string {
	return []string{clusterTarget(a.p.Cluster), poolTarget(a.p.Cluster, a.p.Member, a.p.Pool)}
}

// ScopeTargets: the member, whose pool it is.
func (a *destroyPool) ScopeTargets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *destroyPool) Access() bool { return false }

func (a *destroyPool) Steps(ctx context.Context) ([]changes.Step, error) {
	if _, _, err := a.s.onlineMember(ctx, a.p.Cluster, a.p.Machine); err != nil {
		return nil, err
	}
	return []changes.Step{&destroyPoolStep{s: a.s, p: a.p}}, nil
}

type destroyPoolStep struct {
	s *Service
	p DestroyPoolParameters
}

func (st *destroyPoolStep) Name() string {
	name := fmt.Sprintf("Destroy %s's ZFS pool %s, wiping its disks %s", st.p.Member, st.p.Pool, joinAnd(st.p.Disks))
	var kept []string
	for _, s := range st.p.Storage {
		if !slices.Contains(st.p.Alone, s) {
			kept = append(kept, s)
		}
	}
	switch {
	case len(st.p.Alone) > 0 && len(kept) > 0:
		name += fmt.Sprintf(", after removing the storage %s, which no other member uses, and %s from the storage %s", joinAnd(st.p.Alone), st.p.Member, joinAnd(kept))
	case len(st.p.Alone) > 0:
		name += fmt.Sprintf(", after removing the storage %s, which no other member uses", joinAnd(st.p.Alone))
	case len(kept) > 0:
		name += fmt.Sprintf(", after removing %s from the storage %s", st.p.Member, joinAnd(kept))
	}
	return name
}

func (st *destroyPoolStep) Effects() changes.Effects {
	e := changes.Effects{Destroys: []string{fmt.Sprintf("the pool %s on %s and everything on it", st.p.Pool, st.p.Member)}}
	if len(st.p.Volumes) > 0 {
		e.Destroys = append(e.Destroys, "the volumes on it no guest uses: "+joinAnd(st.p.Volumes))
	}
	return e
}

func (st *destroyPoolStep) Done(ctx context.Context) (bool, error) {
	client, err := st.s.clusterClient(ctx, st.p.Cluster)
	if err != nil {
		return false, err
	}
	defer client.Close()
	pool, err := memberPool(ctx, client, st.p.Member, st.p.Pool)
	return pool == nil && err == nil, err
}

func (st *destroyPoolStep) Do(ctx context.Context) error {
	if err := st.s.observeCluster(ctx, st.p.Cluster); err != nil {
		return err
	}
	c, err := st.s.operableCluster(ctx, st.p.Cluster)
	if err != nil {
		return err
	}
	entry, err := st.s.poolEntry(ctx, c, st.p.Member, st.p.Pool)
	if err != nil {
		return err
	}
	if err := guestsRefuse(entry); err != nil {
		return err
	}
	client, err := st.s.clusterClient(ctx, st.p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	return client.DestroyPool(ctx, st.p.Member, st.p.Pool)
}

func (st *destroyPoolStep) Check(ctx context.Context) error {
	if done, err := st.Done(ctx); err != nil {
		return err
	} else if !done {
		return fmt.Errorf("%s still lists the pool %s", st.p.Member, st.p.Pool)
	}
	return st.s.observeCluster(ctx, st.p.Cluster)
}
