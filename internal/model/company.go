package model

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/plan"
)

func hardwareOf(m *machines.Machine) *management.Hardware {
	return m.Hardware
}

// overviewPage is the company's first page: what the model holds, the
// flags, and the index.
func (sn *snapshot) overviewPage(servers map[int64]bool, raised []flags.Flag) Page {
	physical, virtual, guests := 0, 0, 0
	for i := range sn.machines {
		m := &sn.machines[i]
		switch {
		case guestOf(m) != nil:
			guests++
		case m.Physical():
			physical++
		default:
			virtual++
		}
	}
	actNow, attention := 0, 0
	for _, f := range raised {
		if f.Level == flags.ActNow {
			actNow++
		} else {
			attention++
		}
	}
	level := OK
	switch {
	case actNow > 0:
		level = ActNow
	case attention > 0:
		level = Attention
	}
	facts := []Fact{
		{Name: "Machines", Value: fmt.Sprintf("%d: %d physical, %d virtual, %d guests", len(sn.machines), physical, virtual, guests)},
		{Name: "Proxmox VE clusters", Value: strconv.Itoa(len(sn.clusters)), Link: ClustersPage},
		{Name: "Kubernetes clusters", Value: strconv.Itoa(len(sn.kubernetes)), Link: ClustersPage},
		{Name: "Backup servers", Value: strconv.Itoa(len(servers))},
		{Name: "Subnets", Value: strconv.Itoa(len(sn.plan.Subnets)), Link: PlanPage},
		{Name: "Assets", Value: strconv.Itoa(len(sn.assets)), Link: LocationsPage},
		{Name: "Flags", Value: fmt.Sprintf("%d to act on now, %d for attention", actNow, attention), Link: FlagsPage},
	}
	return Page{Title: "Overview", Kind: "the company", State: fmt.Sprintf("%d act now, %d attention", actNow, attention), Level: level,
		Sections: []Section{{Title: "What the model holds", Facts: facts}}, Index: sn.index(servers)}
}

// planPage is the address plan: its VLANs and subnets, with the network
// diagram.
func (sn *snapshot) planPage() Page {
	vlans := Table{Title: "VLANs", Columns: []string{"VLAN", "Name", "Subnets"}, Empty: "No VLAN is in the plan."}
	for _, v := range sn.plan.VLANs {
		var on []string
		for _, s := range sn.plan.Subnets {
			if s.VLAN != nil && s.VLAN.ID == v.ID {
				on = append(on, s.Network.String())
			}
		}
		vlans.Rows = append(vlans.Rows, []Cell{{Text: strconv.Itoa(v.VLANID)}, {Text: v.Name}, {Text: strings.Join(on, ", ")}})
	}
	subnets := Table{Title: "Subnets", Columns: []string{"Subnet", "VLAN", "Purpose", "Gateway", "Use"}, Empty: "No subnet is in the plan."}
	for i := range sn.plan.Subnets {
		s := &sn.plan.Subnets[i]
		vlan, gateway := "none", "none"
		if s.VLAN != nil {
			vlan = strconv.Itoa(s.VLAN.VLANID)
		}
		if s.Gateway.IsValid() {
			gateway = s.Gateway.String()
		}
		subnets.Rows = append(subnets.Rows, []Cell{{Text: s.Network.String(), Link: pageOf(thing(SubnetKind, s.ID))}, {Text: vlan},
			{Text: s.Purpose}, {Text: gateway}, {Text: plan.UsageText(plan.UsageOf(*s)), Level: sn.flaggedAs(thing(SubnetKind, s.ID))}})
	}
	d := sn.networkDiagram()
	return Page{Title: "Address plan", Kind: "the company's", State: count(len(sn.plan.Subnets), "subnet"), Level: OK,
		Sections: []Section{{Title: "VLANs and subnets", Tables: []Table{vlans, subnets}}}, Network: &d}
}

// networkDiagram draws each VLAN with its subnets, and the machines with
// addresses in each.
func (sn *snapshot) networkDiagram() NetworkDiagram {
	var d NetworkDiagram
	column := func(name string) *NetworkColumn {
		for i := range d.Columns {
			if d.Columns[i].Name == name {
				return &d.Columns[i]
			}
		}
		d.Columns = append(d.Columns, NetworkColumn{Name: name})
		return &d.Columns[len(d.Columns)-1]
	}
	for _, v := range sn.plan.VLANs {
		column(fmt.Sprintf("VLAN %d, %s", v.VLANID, v.Name))
	}
	for i := range sn.plan.Subnets {
		s := &sn.plan.Subnets[i]
		name := "No VLAN"
		if s.VLAN != nil {
			name = fmt.Sprintf("VLAN %d, %s", s.VLAN.VLANID, s.VLAN.Name)
		}
		box := NetworkSubnet{DiagramItem: DiagramItem{Name: s.Network.String(), Detail: s.Purpose, State: plan.UsageText(plan.UsageOf(*s)),
			Link: pageOf(thing(SubnetKind, s.ID)), Level: sn.flaggedAs(thing(SubnetKind, s.ID))}}
		for j := range sn.machines {
			m := &sn.machines[j]
			var in []string
			for _, addr := range addresses(m) {
				if at := sn.subnetOf(addr); at != nil && at.ID == s.ID {
					addr, _, _ = strings.Cut(addr, "/")
					if !slices.Contains(in, addr) {
						in = append(in, addr)
					}
				}
			}
			if len(in) > 0 {
				b := sn.machineBox(m)
				box.Machines = append(box.Machines, DiagramItem{Name: b.Name, Detail: strings.Join(in, ", "), State: b.State, Level: b.Level,
					Link: pageOf(b.Thing)})
			}
		}
		c := column(name)
		c.Subnets = append(c.Subnets, box)
	}
	// VLANs without a subnet still show, as the plan holds them.
	return d
}

// clustersPage lists the Proxmox VE and Kubernetes clusters, each
// Proxmox VE cluster with its diagram.
func (sn *snapshot) clustersPage() Page {
	proxmox := Table{Title: "Proxmox VE clusters", Columns: []string{"Cluster", "Members", "Guests", "Majority"}, Empty: "None is connected."}
	var diagrams []ClusterDiagram
	for i := range sn.clusters {
		c := &sn.clusters[i]
		members, majority := "", "not read yet"
		if c.Status != nil {
			members, majority = strconv.Itoa(len(c.Status.Members)), yesNo(c.Status.Majority)
		}
		guests := 0
		for j := range sn.machines {
			if g := guestOf(&sn.machines[j]); g != nil && sn.machines[j].Cluster.ID == c.ID {
				guests++
			}
		}
		proxmox.Rows = append(proxmox.Rows, []Cell{{Text: c.Name, Link: pageOf(thing(ClusterKind, c.ID)), Level: sn.flaggedAs(thing(ClusterKind, c.ID))},
			{Text: members}, {Text: strconv.Itoa(guests)}, {Text: majority}})
		diagrams = append(diagrams, sn.clusterDiagram(c))
	}
	kubernetes := Table{Title: "Kubernetes clusters", Columns: []string{"Cluster", "Kubernetes", "Nodes", "Workloads"}, Empty: "None is connected."}
	for i := range sn.kubernetes {
		k := &sn.kubernetes[i]
		version, nodes, workloads := "not read yet", "", ""
		if k.Read != nil {
			version, nodes, workloads = k.Read.Version, strconv.Itoa(len(k.Read.Nodes)), strconv.Itoa(len(k.Read.Workloads))
		}
		kubernetes.Rows = append(kubernetes.Rows, []Cell{{Text: k.Name, Link: pageOf(thing(KubernetesKind, k.ID)),
			Level: sn.flaggedAs(thing(KubernetesKind, k.ID))}, {Text: version}, {Text: nodes}, {Text: workloads}})
	}
	return Page{Title: "Clusters", Kind: "the company's", State: count(len(sn.clusters)+len(sn.kubernetes), "cluster"), Level: OK,
		Sections: []Section{{Title: "Clusters", Tables: []Table{proxmox, kubernetes}}}, Clusters: diagrams}
}

// clusterDiagram draws a Proxmox VE cluster: its members, each with its
// guests, each guest with the workloads that have pods on it, and its
// shared storage.
func (sn *snapshot) clusterDiagram(c *machines.Cluster) ClusterDiagram {
	d := ClusterDiagram{Name: c.Name}
	byMember := map[string]*ClusterMember{}
	for i := range sn.machines {
		m := &sn.machines[i]
		if m.Cluster == nil || m.Cluster.ID != c.ID || m.Cluster.Member == "" {
			continue
		}
		b := sn.machineBox(m)
		d.Members = append(d.Members, ClusterMember{DiagramItem: DiagramItem{Name: m.Cluster.Member, Detail: b.Kind, State: b.State, Level: b.Level,
			Link: pageOf(b.Thing)}})
	}
	slices.SortFunc(d.Members, func(a, b ClusterMember) int { return strings.Compare(a.Name, b.Name) })
	for i := range d.Members {
		byMember[d.Members[i].Name] = &d.Members[i]
	}
	for i := range sn.machines {
		m := &sn.machines[i]
		g := guestOf(m)
		if g == nil || m.Cluster.ID != c.ID {
			continue
		}
		member := byMember[g.Node]
		if member == nil {
			d.Members = append(d.Members, ClusterMember{DiagramItem: DiagramItem{Name: g.Node, State: "not read", Level: Off}})
			member = &d.Members[len(d.Members)-1]
			byMember[g.Node] = member
		}
		guest := ClusterGuest{DiagramItem: DiagramItem{Name: g.Name, Detail: g.KindName(), State: g.State, Level: sn.machineLevel(m),
			Link: pageOf(thing(MachineKind, m.ID))}}
		for ki := range sn.kubernetes {
			k := &sn.kubernetes[ki]
			if k.Read == nil {
				continue
			}
			for wi := range k.Read.Workloads {
				w := &k.Read.Workloads[wi]
				for _, p := range w.Pods {
					if tr, ok := k.nodes[p.Node]; ok && tr.Machine == m.ID {
						name := w.Namespace + "/" + w.Name
						if !slices.Contains(guest.Workloads, name) {
							guest.Workloads = append(guest.Workloads, name)
						}
					}
				}
			}
		}
		member.Guests = append(member.Guests, guest)
	}
	if c.Status != nil {
		for _, s := range c.Status.Storage {
			if s.Shared && !slices.Contains(d.Storage, s.Name) {
				d.Storage = append(d.Storage, s.Name)
			}
		}
	}
	return d
}

// locationsPage is the tree of places, with a diagram of every rack.
func (sn *snapshot) locationsPage() Page {
	places := Table{Columns: []string{"Place", "Kind", "Assets"}, Empty: "No place is defined."}
	held := map[int64]int{}
	for _, a := range sn.assets {
		held[a.Place]++
	}
	sorted := slices.Clone(sn.places)
	slices.SortFunc(sorted, func(a, b inventory.Place) int { return strings.Compare(a.Path, b.Path) })
	var racks []RackDiagram
	for i := range sorted {
		p := &sorted[i]
		kind := "place"
		if p.Rack {
			kind = fmt.Sprintf("rack of %d units", p.Height)
			racks = append(racks, sn.rackDiagram(p))
		}
		places.Rows = append(places.Rows, []Cell{{Text: p.Path}, {Text: kind}, {Text: strconv.Itoa(held[p.ID])}})
	}
	nowhere := Table{Title: "Assets in no place", Columns: []string{"Asset", "Kind", "State"}, Empty: "None."}
	for _, a := range sn.assets {
		if a.Place == 0 {
			nowhere.Rows = append(nowhere.Rows, []Cell{{Text: a.Name, Link: pageOf(thing(AssetKind, a.ID))}, {Text: a.Kind}, {Text: a.State}})
		}
	}
	return Page{Title: "Locations", Kind: "the company's", State: count(len(sn.places), "place"), Level: OK,
		Sections: []Section{{Title: "Places", Tables: []Table{places, nowhere}}}, Racks: racks}
}

// rackDiagram draws a rack with the assets at their positions.
func (sn *snapshot) rackDiagram(p *inventory.Place) RackDiagram {
	d := RackDiagram{Name: p.Path, Link: pageOf(thing(PlaceKind, p.ID)), Height: p.Height}
	for i := range sn.assets {
		a := &sn.assets[i]
		if a.Place != p.ID {
			continue
		}
		item := DiagramItem{Name: a.Name, Detail: a.Kind, State: a.State, Level: sn.flaggedAs(thing(AssetKind, a.ID)), Link: pageOf(thing(AssetKind, a.ID))}
		if m := sn.byMachine[a.Machine]; m != nil {
			b := sn.machineBox(m)
			item.State, item.Level = b.State, worse(item.Level, b.Level)
		}
		if a.RackUnit == 0 {
			d.Unplaced = append(d.Unplaced, item)
			continue
		}
		d.Assets = append(d.Assets, RackAsset{DiagramItem: item, Unit: a.RackUnit, Units: a.RackUnits})
	}
	slices.SortFunc(d.Assets, func(a, b RackAsset) int { return b.Unit - a.Unit })
	return d
}

// flagsPage lists the flags as they stand when generated.
func (sn *snapshot) flagsPage(raised []flags.Flag) Page {
	list := Table{Columns: []string{"Level", "What", "Raised", "Acknowledged"}, Empty: "Nothing is flagged."}
	actNow, attention := 0, 0
	for _, f := range raised {
		level := levelOf(f.Level)
		if level == ActNow {
			actNow++
		} else {
			attention++
		}
		acked := ""
		if a := f.Acknowledgment; a != nil {
			acked = fmt.Sprintf("by %s: %s", a.PersonName, a.Note)
		}
		list.Rows = append(list.Rows, []Cell{{Text: string(level), Level: level}, {Text: f.Message, Link: pageOf(thing(flagThingKind(f.Thing.Kind), f.Thing.ID))},
			{Text: f.RaisedAt.UTC().Format("2 January 2006 at 15:04 MST")}, {Text: acked}})
	}
	level := OK
	switch {
	case actNow > 0:
		level = ActNow
	case attention > 0:
		level = Attention
	}
	return Page{Title: "Flags", Kind: "the company's", State: fmt.Sprintf("%d act now, %d attention", actNow, attention), Level: level,
		Sections: []Section{{Title: "Flags when generated", Tables: []Table{list}}}}
}
