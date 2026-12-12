package model

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/history"
	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/plan"
)

// The company's pages, by name; a thing's page is named for its kind and
// number, such as machine-3.
const (
	OverviewPage  = "overview"
	PlanPage      = "plan"
	ClustersPage  = "clusters"
	LocationsPage = "locations"
	FlagsPage     = "flags"
)

// PageHistory is how many of a thing's latest history entries its page
// holds.
const PageHistory = 20

// ErrNoPage means the documentation has no such page.
var ErrNoPage = errors.New("the documentation has no such page")

// Fact is one fact of a page, its value linking to Link, a page's name,
// when it has one.
type Fact struct {
	Name, Value, Link string
}

// Cell is one cell of a table, linking to a page when Link names one, with
// a level when it states a thing's state.
type Cell struct {
	Text, Link string
	Level      Level
}

// Table is a table of a page; Empty says what an empty one means.
type Table struct {
	Title   string
	Columns []string
	Rows    [][]Cell
	Empty   string
}

// Section is one part of a page: its facts, then its tables.
type Section struct {
	Title  string
	Facts  []Fact
	Tables []Table
}

// PageFlag is a flag on a page's thing, as it stands when generated.
type PageFlag struct {
	Level   Level
	Message string
}

// PageNote is a thing's note, as a page shows it.
type PageNote struct {
	Text    string
	Version int
	By      string
	At      time.Time
}

// PageRef names a page in the index.
type PageRef struct {
	Page, Title, Kind string
}

// PageGroup is one group of the index.
type PageGroup struct {
	Name  string
	Pages []PageRef
}

// DiagramItem is one thing a diagram draws, with its state in words.
type DiagramItem struct {
	Name, Detail, State, Link string
	Level                     Level
}

// NetworkColumn is one VLAN of the network diagram, or the subnets on none.
type NetworkColumn struct {
	Name    string
	Subnets []NetworkSubnet
}

// NetworkSubnet is a subnet of the network diagram, with the machines that
// have addresses in it.
type NetworkSubnet struct {
	DiagramItem
	Machines []DiagramItem
}

// ClusterDiagram is a cluster's members, each with its guests, under which
// the workloads with pods on them, and the cluster's shared storage.
type ClusterDiagram struct {
	Name    string
	Members []ClusterMember
	Storage []string
}

// ClusterMember is one member of a cluster diagram.
type ClusterMember struct {
	DiagramItem
	Guests []ClusterGuest
}

// ClusterGuest is one guest of a cluster diagram, with the workloads that
// have pods on it.
type ClusterGuest struct {
	DiagramItem
	Workloads []string
}

// RackDiagram is a rack, its units numbered from 1 at the bottom, with the
// assets at their positions and those in it without one.
type RackDiagram struct {
	Name, Link string
	Height     int
	Assets     []RackAsset
	Unplaced   []DiagramItem
}

// RackAsset is an asset across its units, from the lowest.
type RackAsset struct {
	DiagramItem
	Unit, Units int
}

// Page is one page of the documentation, as the model holds it when
// generated: its thing's state, what Lanvoy read and what was entered, what
// it runs on and what runs on it, its note and its recent history.
type Page struct {
	Name, Title, Kind, State string
	Level                    Level
	// Thing is the page's thing, such as machine:3; empty for the
	// company's pages.
	Thing       string
	GeneratedAt time.Time
	Flags       []PageFlag
	Sections    []Section
	// Above and Below are the page's thing's trace, around it.
	Above, Below []Tier
	Note         *PageNote
	History      []history.Entry
	// NoHistory says why a page shows no history, when its thing has none
	// to show.
	NoHistory string
	Network   *NetworkDiagram
	Clusters  []ClusterDiagram
	Racks     []RackDiagram
	// Index is the whole index, on the overview.
	Index []PageGroup
}

// NetworkDiagram is the VLANs and subnets, with the machines on each.
type NetworkDiagram struct {
	Columns []NetworkColumn
}

// pageOf names a thing's page, or none for a thing without one.
func pageOf(name string) string {
	t, err := ParseThing(name)
	if err != nil {
		return ""
	}
	switch t.Kind {
	case ClusterKind, KubernetesKind, MachineKind, SubnetKind, AssetKind:
		return fmt.Sprintf("%s-%d", t.Kind, t.ID)
	}
	return ""
}

// thingOfPage reads the thing a thing's page is about, such as machine:3
// from machine-3.
func thingOfPage(page string) (Thing, bool) {
	kind, id, ok := strings.Cut(page, "-")
	n, err := strconv.ParseInt(id, 10, 64)
	if !ok || err != nil || n <= 0 || strconv.FormatInt(n, 10) != id {
		return Thing{}, false
	}
	switch kind {
	case ClusterKind, KubernetesKind, MachineKind, SubnetKind, AssetKind:
		return Thing{Kind: kind, ID: n}, true
	}
	return Thing{}, false
}

// PageOf names the page of a thing, such as machine-3 for machine:3, or
// returns "" for a thing without a page of its own.
func PageOf(thing string) string {
	return pageOf(thing)
}

// Index lists the documentation's pages, grouped: the company's, then the
// clusters, the machines by cluster, the backup servers, the subnets and
// the assets, each group by name.
func (s *Service) Index(ctx context.Context) ([]PageGroup, error) {
	sn, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	servers, err := s.backupServers(ctx)
	if err != nil {
		return nil, err
	}
	return sn.index(servers), nil
}

func (s *Service) backupServers(ctx context.Context) (map[int64]bool, error) {
	rows, err := s.db.Query(ctx, "SELECT b.machine_id FROM live.backup_servers b JOIN live.machines m ON m.id = b.machine_id WHERE m.gone_at IS NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func byTitle(refs []PageRef) []PageRef {
	slices.SortStableFunc(refs, func(a, b PageRef) int { return cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)) })
	return refs
}

func (sn *snapshot) index(servers map[int64]bool) []PageGroup {
	out := []PageGroup{{Name: "Company", Pages: []PageRef{
		{Page: OverviewPage, Title: "Overview"},
		{Page: PlanPage, Title: "Address plan"},
		{Page: ClustersPage, Title: "Clusters"},
		{Page: LocationsPage, Title: "Locations"},
		{Page: FlagsPage, Title: "Flags"},
	}}}
	var clusters []PageRef
	for _, c := range sn.clusters {
		clusters = append(clusters, PageRef{Page: pageOf(thing(ClusterKind, c.ID)), Title: c.Name, Kind: "Proxmox VE cluster"})
	}
	for _, k := range sn.kubernetes {
		clusters = append(clusters, PageRef{Page: pageOf(thing(KubernetesKind, k.ID)), Title: k.Name, Kind: "Kubernetes cluster"})
	}
	if len(clusters) > 0 {
		out = append(out, PageGroup{Name: "Clusters", Pages: byTitle(clusters)})
	}
	inCluster := map[int64][]PageRef{}
	var alone, backups []PageRef
	for i := range sn.machines {
		m := &sn.machines[i]
		b := sn.machineBox(m)
		ref := PageRef{Page: pageOf(b.Thing), Title: b.Name, Kind: b.Kind}
		if m.Cluster != nil {
			inCluster[m.Cluster.ID] = append(inCluster[m.Cluster.ID], ref)
		} else {
			alone = append(alone, ref)
		}
		if servers[m.ID] {
			backups = append(backups, ref)
		}
	}
	for _, c := range sn.clusters {
		if refs := inCluster[c.ID]; len(refs) > 0 {
			out = append(out, PageGroup{Name: "Machines in the cluster " + c.Name, Pages: byTitle(refs)})
		}
	}
	if len(alone) > 0 {
		out = append(out, PageGroup{Name: "Machines in no cluster", Pages: byTitle(alone)})
	}
	if len(backups) > 0 {
		out = append(out, PageGroup{Name: "Backup servers", Pages: byTitle(backups)})
	}
	var subnets []PageRef
	for _, s := range sn.plan.Subnets {
		subnets = append(subnets, PageRef{Page: pageOf(thing(SubnetKind, s.ID)), Title: s.Network.String(), Kind: "subnet"})
	}
	if len(subnets) > 0 {
		out = append(out, PageGroup{Name: "Subnets", Pages: subnets})
	}
	var assets []PageRef
	for _, a := range sn.assets {
		assets = append(assets, PageRef{Page: pageOf(thing(AssetKind, a.ID)), Title: a.Name, Kind: a.Kind})
	}
	if len(assets) > 0 {
		out = append(out, PageGroup{Name: "Assets", Pages: byTitle(assets)})
	}
	return out
}

// Page generates one page of the documentation, at the moment now.
func (s *Service) Page(ctx context.Context, name string, now time.Time) (Page, error) {
	sn, err := s.snapshot(ctx)
	if err != nil {
		return Page{}, err
	}
	raised, err := s.flags.List(ctx)
	if err != nil {
		return Page{}, err
	}
	var p Page
	switch name {
	case OverviewPage:
		servers, err := s.backupServers(ctx)
		if err != nil {
			return Page{}, err
		}
		p = sn.overviewPage(servers, raised)
		note, err := s.pageNote(ctx, CompanyKind)
		if err != nil {
			return Page{}, err
		}
		p.Note = note
	case PlanPage:
		p = sn.planPage()
	case ClustersPage:
		p = sn.clustersPage()
	case LocationsPage:
		p = sn.locationsPage()
	case FlagsPage:
		p = sn.flagsPage(raised)
	default:
		t, ok := thingOfPage(name)
		if !ok {
			return Page{}, ErrNoPage
		}
		if p, err = s.thingPage(ctx, sn, t, raised); err != nil {
			return Page{}, err
		}
	}
	p.Name, p.GeneratedAt = name, now
	return p, nil
}

func (s *Service) pageNote(ctx context.Context, thing string) (*PageNote, error) {
	n, err := s.notes.Note(ctx, thing)
	if err != nil || n.Text == "" {
		return nil, err
	}
	by := n.EditedByName
	if by == "" {
		by = "Lanvoy"
	}
	return &PageNote{Text: n.Text, Version: n.Version, By: by, At: n.EditedAt}, nil
}

// thingPage generates a thing's page: its trace's box and tiers, its
// flags, its facts, its note and its history.
func (s *Service) thingPage(ctx context.Context, sn *snapshot, t Thing, raised []flags.Flag) (Page, error) {
	tr, err := sn.trace(t)
	if errors.Is(err, ErrNoThing) {
		return Page{}, ErrNoPage
	}
	if err != nil {
		return Page{}, err
	}
	var this Box
	p := Page{Thing: t.String()}
	seen := false
	for _, tier := range tr.Tiers {
		switch {
		case tier.This:
			this, seen = tier.Boxes[0], true
		case seen:
			p.Below = append(p.Below, tier)
		default:
			p.Above = append(p.Above, tier)
		}
	}
	p.Title, p.Kind, p.State, p.Level = this.Name, this.Kind, this.State, this.Level
	for _, f := range raised {
		if thing(flagThingKind(f.Thing.Kind), f.Thing.ID) == p.Thing {
			p.Flags = append(p.Flags, PageFlag{Level: levelOf(f.Level), Message: f.Message})
		}
	}
	filter := history.Filter{Limit: PageHistory}
	switch t.Kind {
	case MachineKind:
		m := sn.byMachine[t.ID]
		p.Sections = sn.machineSections(m)
		server, err := s.machines.BackupServer(ctx, m.ID)
		switch {
		case err == nil:
			p.Sections = append(p.Sections, backupServerSection(server))
		case !errors.Is(err, machines.ErrNoBackupServer):
			return Page{}, err
		}
		filter.Thing = history.Thing{Kind: history.MachineThing, ID: t.ID}
	case ClusterKind:
		c := sn.byCluster[t.ID]
		p.Sections = sn.clusterSections(c)
		p.Clusters = []ClusterDiagram{sn.clusterDiagram(c)}
		filter.Thing = history.Thing{Kind: history.ClusterThing, ID: t.ID}
	case KubernetesKind:
		p.Sections = sn.kubernetesSections(sn.kubernetesCluster(t.ID))
		filter.Thing = history.Thing{Kind: history.KubernetesThing, ID: t.ID}
	case SubnetKind:
		i := slices.IndexFunc(sn.plan.Subnets, func(s plan.Subnet) bool { return s.ID == t.ID })
		p.Sections = sn.subnetSections(&sn.plan.Subnets[i])
		p.NoHistory = "The history filters by machine, cluster or asset, not by subnet: its machines' pages hold theirs."
	case AssetKind:
		i := slices.IndexFunc(sn.assets, func(a inventory.Asset) bool { return a.ID == t.ID })
		p.Sections = sn.assetSections(&sn.assets[i])
		filter.Thing = history.Thing{Kind: history.AssetThing, ID: t.ID}
	}
	if filter.Thing.Kind != "" {
		if p.History, err = history.List(ctx, s.db, filter); err != nil {
			return Page{}, err
		}
	}
	if p.Note, err = s.pageNote(ctx, p.Thing); err != nil {
		return Page{}, err
	}
	return p, nil
}

func levelOf(l flags.Level) Level {
	if l == flags.ActNow {
		return ActNow
	}
	return Attention
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func dateText(t time.Time) string {
	if t.IsZero() {
		return "none"
	}
	return t.Format("2 January 2006")
}

// machineSections are what Lanvoy read of a machine.
func (sn *snapshot) machineSections(m *machines.Machine) []Section {
	read := Section{Title: "What Lanvoy read"}
	add := func(name, value string) {
		if value != "" {
			read.Facts = append(read.Facts, Fact{Name: name, Value: value})
		}
	}
	add("Address", m.Address)
	var unique []string
	for _, addr := range addresses(m) {
		if !slices.Contains(unique, addr) {
			unique = append(unique, addr)
		}
	}
	add("Addresses", strings.Join(unique, ", "))
	if m.OSReached {
		add("System", strings.TrimSpace(m.Distribution+" "+m.Version))
		add("Kernel", m.Kernel)
		add("Time zone", m.TimeZone)
		if !m.StartedAt.IsZero() {
			add("Started", m.StartedAt.UTC().Format("2 January 2006 at 15:04 MST"))
		}
	}
	add("Maker", m.Maker)
	add("Model", m.Model)
	add("Serial number", serialOf(m))
	add("System UUID", m.SystemUUID)
	if g := guestOf(m); g != nil {
		add("Member", g.Node)
		add("Guest", fmt.Sprintf("%s %d, %s", g.KindName(), g.ID, g.State))
		add("Processors", strconv.Itoa(g.CPUs))
		add("Memory", sizeText(g.Memory))
	} else if h := hardwareOf(m); h != nil {
		cores := 0
		for _, p := range h.Processors {
			cores += p.Cores
		}
		add("Processors", fmt.Sprintf("%d, %d cores", len(h.Processors), cores))
		if h.MemoryGiB > 0 {
			add("Memory", strconv.FormatFloat(h.MemoryGiB, 'f', -1, 64)+" GiB")
		}
	}
	if a := sn.assetOf[m.ID]; a != nil {
		read.Facts = append(read.Facts, Fact{Name: "Asset", Value: a.Name, Link: pageOf(thing(AssetKind, a.ID))})
	}
	out := []Section{read}

	if m.Network != nil && len(m.Network.Interfaces) > 0 {
		cards := Table{Title: "Network interfaces", Columns: []string{"Interface", "Kind", "Addresses", "MAC address", "State"}}
		for _, i := range m.Network.Interfaces {
			state := "down"
			if i.Up {
				state = "up"
			}
			if i.Up && !i.Carrier && i.Kind == "ethernet" {
				state = "up, no link"
			}
			cards.Rows = append(cards.Rows, []Cell{{Text: i.Name}, {Text: i.Kind}, {Text: strings.Join(i.Addresses, ", ")}, {Text: i.MAC}, {Text: state}})
		}
		out = append(out, Section{Title: "Network", Tables: []Table{cards}})
	}
	if g := guestOf(m); g != nil && len(g.Disks) > 0 {
		disks := Table{Title: "Disks", Columns: []string{"Disk", "Storage", "Size"}}
		for _, d := range g.Disks {
			disks.Rows = append(disks.Rows, []Cell{{Text: d.Name}, {Text: d.Storage}, {Text: sizeText(d.Size)}})
		}
		out = append(out, Section{Title: "Storage", Tables: []Table{disks}})
	} else if h := hardwareOf(m); h != nil && len(h.Disks) > 0 {
		disks := Table{Title: "Disks", Columns: []string{"Disk", "Model", "Serial number", "Size"}}
		for _, d := range h.Disks {
			disks.Rows = append(disks.Rows, []Cell{{Text: d.Name}, {Text: d.Model}, {Text: d.SerialNumber}, {Text: sizeText(d.CapacityBytes)}})
		}
		out = append(out, Section{Title: "Storage", Tables: []Table{disks}})
	}
	if m.OSReached {
		system := Section{Title: "Its system"}
		if m.Services != nil {
			var failed []string
			for _, u := range m.Services.Units {
				if u.Active == "failed" {
					failed = append(failed, u.Unit)
				}
			}
			value := count(len(m.Services.Units), "system service")
			if len(failed) > 0 {
				value += ", failed: " + strings.Join(failed, ", ")
			}
			system.Facts = append(system.Facts, Fact{Name: "System services", Value: value})
		}
		if m.Updates != nil {
			security := 0
			for _, u := range m.Updates.Pending {
				if u.Security {
					security++
				}
			}
			value := count(len(m.Updates.Pending), "update") + " waiting"
			if security > 0 {
				value += fmt.Sprintf(", %d for security", security)
			}
			if m.Updates.RestartNeeded {
				value += "; a restart is needed"
			}
			system.Facts = append(system.Facts, Fact{Name: "Updates", Value: value})
		}
		if m.Docker != nil {
			system.Facts = append(system.Facts, Fact{Name: "Docker", Value: count(len(m.Docker.Containers), "container")})
		}
		if len(system.Facts) > 0 {
			out = append(out, system)
		}
	}
	var assigned []Fact
	for _, s := range sn.plan.Subnets {
		for _, a := range s.Assignments {
			if a.Machine == m.ID {
				assigned = append(assigned, Fact{Name: a.Address.String(), Value: strings.TrimSpace(a.Interface + " in " + s.Network.String()),
					Link: pageOf(thing(SubnetKind, s.ID))})
			}
		}
	}
	if len(assigned) > 0 {
		out = append(out, Section{Title: "Its addresses in the plan", Facts: assigned})
	}
	return out
}

func backupServerSection(b machines.BackupServer) Section {
	stores := Table{Title: "Datastores", Columns: []string{"Datastore", "Path", "Used", "Size"}, Empty: "No datastore was read."}
	for _, d := range b.Datastores {
		stores.Rows = append(stores.Rows, []Cell{{Text: d.Name}, {Text: d.Path}, {Text: fmt.Sprintf("%d%%", int(d.Full()*100))}, {Text: sizeText(d.Total)}})
	}
	attached := Table{Title: "Attached to", Columns: []string{"Cluster", "Datastore", "Storage", "Since"}, Empty: "No cluster is attached."}
	for _, a := range b.Attachments {
		attached.Rows = append(attached.Rows, []Cell{{Text: a.ClusterName, Link: pageOf(thing(ClusterKind, a.Cluster))}, {Text: a.Datastore}, {Text: a.Storage},
			{Text: dateText(a.AttachedAt)}})
	}
	return Section{Title: "A backup server", Facts: []Fact{{Name: "Certificate", Value: "SHA-256 " + b.Fingerprint}}, Tables: []Table{stores, attached}}
}

// clusterSections are a cluster's members, storage and guests.
func (sn *snapshot) clusterSections(c *machines.Cluster) []Section {
	state := Section{Title: "What Lanvoy read"}
	state.Facts = append(state.Facts, Fact{Name: "Reachable", Value: yesNo(c.Reachable)})
	members := Table{Title: "Members", Columns: []string{"Member", "State", "Processors", "Memory"}, Empty: "Not read yet."}
	storage := Table{Title: "Storage", Columns: []string{"Storage", "Kind", "On", "Used", "Size"}, Empty: "Not read yet."}
	if st := c.Status; st != nil {
		state.Facts = append(state.Facts, Fact{Name: "Proxmox VE", Value: st.Version}, Fact{Name: "Majority", Value: yesNo(st.Majority)})
		for _, mem := range st.Members {
			online := "offline"
			level := ActNow
			if mem.Online {
				online, level = "online", OK
			}
			members.Rows = append(members.Rows, []Cell{{Text: mem.Name, Link: pageOf(thing(MachineKind, mem.Machine))}, {Text: online, Level: level},
				{Text: strconv.Itoa(mem.CPUs)}, {Text: sizeText(mem.Memory)}})
		}
		for _, s := range st.Storage {
			on := s.Node
			if s.Shared {
				on = "shared"
			}
			used := ""
			if s.Size > 0 {
				used = fmt.Sprintf("%d%%", s.Used*100/s.Size)
			}
			storage.Rows = append(storage.Rows, []Cell{{Text: s.Name}, {Text: s.Type}, {Text: on}, {Text: used}, {Text: sizeText(s.Size)}})
		}
	}
	guests := Table{Columns: []string{"Guest", "Kind", "Member", "State", "Processors", "Memory"}, Empty: "No guests."}
	for i := range sn.machines {
		m := &sn.machines[i]
		if g := guestOf(m); g != nil && m.Cluster.ID == c.ID {
			guests.Rows = append(guests.Rows, []Cell{{Text: g.Name, Link: pageOf(thing(MachineKind, m.ID))}, {Text: g.KindName()}, {Text: g.Node},
				{Text: g.State, Level: sn.machineLevel(m)}, {Text: strconv.Itoa(g.CPUs)}, {Text: sizeText(g.Memory)}})
		}
	}
	return []Section{state, {Title: "Members and storage", Tables: []Table{members, storage}}, {Title: "Guests", Tables: []Table{guests}}}
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// kubernetesSections are a Kubernetes cluster's nodes and workloads.
func (sn *snapshot) kubernetesSections(k *kubernetesCluster) []Section {
	state := Section{Title: "What Lanvoy read", Facts: []Fact{{Name: "Server", Value: k.Server}}}
	nodes := Table{Title: "Nodes", Columns: []string{"Node", "Ready", "Machine"}, Empty: "Not read yet."}
	workloads := Table{Title: "Workloads", Columns: []string{"Workload", "Kind", "Ready"}, Empty: "Not read yet."}
	if k.Read != nil {
		state.Facts = append(state.Facts, Fact{Name: "Kubernetes", Value: k.Read.Version}, Fact{Name: "Namespaces", Value: strings.Join(k.Read.Namespaces, ", ")})
		for _, n := range k.Read.Nodes {
			machine := Cell{Text: "not known to Lanvoy"}
			if tr, ok := k.nodes[n.Name]; ok && tr.Machine != 0 {
				machine = Cell{Text: tr.MachineName, Link: pageOf(thing(MachineKind, tr.Machine))}
			}
			level := OK
			if n.Ready != "True" {
				level = Attention
			}
			nodes.Rows = append(nodes.Rows, []Cell{{Text: n.Name}, {Text: strings.ToLower(n.Ready), Level: level}, machine})
		}
		for wi := range k.Read.Workloads {
			w := &k.Read.Workloads[wi]
			state, level := workloadState(w)
			workloads.Rows = append(workloads.Rows, []Cell{{Text: w.Namespace + "/" + w.Name}, {Text: w.Kind}, {Text: state, Level: level}})
		}
	}
	return []Section{state, {Title: "Nodes and workloads", Tables: []Table{nodes, workloads}}}
}

// subnetSections are a subnet's use, reserved ranges and assignments.
func (sn *snapshot) subnetSections(s *plan.Subnet) []Section {
	facts := []Fact{{Name: "Use", Value: plan.UsageText(plan.UsageOf(*s))}, {Name: "Purpose", Value: orNone(s.Purpose)}}
	if s.VLAN != nil {
		facts = append(facts, Fact{Name: "VLAN", Value: fmt.Sprintf("%d, %s", s.VLAN.VLANID, s.VLAN.Name)})
	}
	gateway := "none"
	if s.Gateway.IsValid() {
		gateway = s.Gateway.String()
	}
	facts = append(facts, Fact{Name: "Gateway", Value: gateway}, Fact{Name: "Domain", Value: orNone(s.Domain)})
	var dns []string
	for _, a := range s.DNSServers {
		dns = append(dns, a.String())
	}
	facts = append(facts, Fact{Name: "DNS servers", Value: orNone(strings.Join(dns, ", "))})
	reserved := Table{Title: "Reserved ranges", Columns: []string{"From", "To", "For"}, Empty: "None."}
	for _, r := range s.Reserved {
		reserved.Rows = append(reserved.Rows, []Cell{{Text: r.First.String()}, {Text: r.Last.String()}, {Text: r.Purpose}})
	}
	assigned := Table{Title: "Assignments", Columns: []string{"Address", "To", "Note"}, Empty: "None."}
	for _, a := range s.Assignments {
		to := Cell{Text: a.Device}
		if a.Machine != 0 {
			to = Cell{Text: strings.TrimSpace(a.HostName + " " + a.Interface), Link: pageOf(thing(MachineKind, a.Machine))}
		}
		assigned.Rows = append(assigned.Rows, []Cell{{Text: a.Address.String()}, to, {Text: a.Note}})
	}
	return []Section{{Title: "The plan", Facts: facts, Tables: []Table{reserved, assigned}}}
}

// assetSections are an asset's entered facts, and the hardware its machine
// reads.
func (sn *snapshot) assetSections(a *inventory.Asset) []Section {
	position := "none"
	if a.RackUnit != 0 {
		position = fmt.Sprintf("units %d to %d", a.RackUnit, a.RackUnit+a.RackUnits-1)
	}
	price := orNone(strings.TrimSpace(a.Price + " " + a.Currency))
	warranty := dateText(a.WarrantyEnds)
	if a.Warranty != "" {
		warranty += ", " + a.Warranty
	}
	entered := Section{Title: "Entered facts", Facts: []Fact{
		{Name: "Asset tag", Value: orNone(a.Tag)}, {Name: "Kind", Value: a.Kind}, {Name: "Maker", Value: orNone(a.Maker)},
		{Name: "Model", Value: orNone(a.Model)}, {Name: "Serial number", Value: orNone(a.SerialNumber)}, {Name: "State", Value: a.State},
		{Name: "Place", Value: orNone(a.PlacePath)}, {Name: "Rack position", Value: position}, {Name: "Owner", Value: orNone(a.Owner)},
		{Name: "Supplier", Value: orNone(a.Supplier)}, {Name: "Purchased", Value: dateText(a.PurchasedOn)}, {Name: "Price", Value: price},
		{Name: "Order reference", Value: orNone(a.OrderReference)}, {Name: "Warranty ends", Value: warranty},
		{Name: "Warranty provider", Value: orNone(a.WarrantyProvider)},
	}}
	out := []Section{entered}
	m := sn.byMachine[a.Machine]
	if m == nil {
		return out
	}
	read := Section{Title: "Its machine", Facts: []Fact{{Name: "Machine", Value: sn.machineBox(m).Name, Link: pageOf(thing(MachineKind, m.ID))}}}
	if h := hardwareOf(m); h != nil {
		cpus := Table{Title: "Processors", Columns: []string{"Processor", "Model", "Cores", "Threads"}}
		for _, p := range h.Processors {
			cpus.Rows = append(cpus.Rows, []Cell{{Text: p.Name}, {Text: p.Model}, {Text: strconv.Itoa(p.Cores)}, {Text: strconv.Itoa(p.Threads)}})
		}
		disks := Table{Title: "Disks", Columns: []string{"Disk", "Model", "Serial number", "Size"}}
		for _, d := range h.Disks {
			disks.Rows = append(disks.Rows, []Cell{{Text: d.Name}, {Text: d.Model}, {Text: d.SerialNumber}, {Text: sizeText(d.CapacityBytes)}})
		}
		if h.MemoryGiB > 0 {
			read.Facts = append(read.Facts, Fact{Name: "Memory", Value: strconv.FormatFloat(h.MemoryGiB, 'f', -1, 64) + " GiB"})
		}
		read.Tables = append(read.Tables, cpus, disks)
	}
	return append(out, read)
}
