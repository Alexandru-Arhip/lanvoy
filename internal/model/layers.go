package model

import (
	"cmp"
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/plan"
)

// The layers, from the top, as design/features/dashboard.md shows them.
const (
	ServicesLayer   = "services"
	ContainersLayer = "containers"
	GuestsLayer     = "guests"
	SystemsLayer    = "systems"
	MetalLayer      = "metal"
	NetworkLayer    = "network"
)

// Layers lists the layers, from the top.
var Layers = []string{ServicesLayer, ContainersLayer, GuestsLayer, SystemsLayer, MetalLayer, NetworkLayer}

// Row is one thing of a layer: what it is, its state in words and its level,
// where it runs, and the facts that tell it apart.
type Row struct {
	Thing   string
	Name    string
	Kind    string
	State   string
	Level   Level
	On      *Ref
	Details []string
	// Noted says the thing has a note.
	Noted bool
}

// Group is the rows of one cluster, of the machines in no cluster, or of one
// VLAN, those that need attention first.
type Group struct {
	// Thing is the cluster's; empty for the machines in no cluster or a
	// VLAN.
	Thing string
	Name  string
	Rows  []Row
}

// Layer lists a layer's things, grouped.
func (s *Service) Layer(ctx context.Context, layer string) ([]Group, error) {
	sn, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	var groups []Group
	switch layer {
	case ServicesLayer:
		groups = sn.services()
	case ContainersLayer:
		groups = sn.containers()
	case GuestsLayer:
		groups = sn.guests()
	case SystemsLayer:
		groups = sn.systems()
	case MetalLayer:
		groups = sn.metal()
	case NetworkLayer:
		groups = sn.network()
	default:
		return nil, fmt.Errorf("no layer %q", layer)
	}
	for i := range groups {
		for j := range groups[i].Rows {
			groups[i].Rows[j].Noted = sn.noted[groups[i].Rows[j].Thing]
		}
		slices.SortStableFunc(groups[i].Rows, func(a, b Row) int {
			if a.Level.rank() != b.Level.rank() {
				return cmp.Compare(a.Level.rank(), b.Level.rank())
			}
			return 0
		})
	}
	return groups, nil
}

// grouper gathers rows by the cluster of their machine, Kubernetes clusters
// first, then Proxmox VE clusters, then the machines in no cluster.
type grouper struct {
	order  []string
	groups map[string]*Group
}

func newGrouper() *grouper { return &grouper{groups: map[string]*Group{}} }

func (g *grouper) add(key, thing, name string, r Row) {
	group, ok := g.groups[key]
	if !ok {
		group = &Group{Thing: thing, Name: name}
		g.groups[key] = group
		g.order = append(g.order, key)
	}
	group.Rows = append(group.Rows, r)
}

func (g *grouper) addOnMachine(m *machines.Machine, r Row) {
	if m.Cluster != nil {
		g.add("1 "+m.Cluster.Name, thing(ClusterKind, m.Cluster.ID), "Proxmox VE cluster "+m.Cluster.Name, r)
		return
	}
	g.add("2", "", "Machines in no cluster", r)
}

func (g *grouper) list() []Group {
	slices.Sort(g.order)
	out := make([]Group, 0, len(g.order))
	for _, key := range g.order {
		out = append(out, *g.groups[key])
	}
	return out
}

func onMachine(m *machines.Machine) *Ref {
	return &Ref{Thing: thing(MachineKind, m.ID), Name: m.HostName}
}

// services lists the workloads people use: Kubernetes workloads, Docker's
// Compose stacks and the containers outside any, and system services.
func (sn *snapshot) services() []Group {
	g := newGrouper()
	for i := range sn.kubernetes {
		k := &sn.kubernetes[i]
		if k.Read == nil {
			continue
		}
		for _, w := range k.Read.Workloads {
			state, level := workloadState(&w)
			g.add("0 "+k.Name, thing(KubernetesKind, k.ID), "Kubernetes cluster "+k.Name, Row{
				Thing: thing(WorkloadKind, k.ID, w.Namespace, w.Kind, w.Name), Name: w.Namespace + "/" + w.Name,
				Kind: strings.ToLower(w.Kind), State: state, Level: level,
				On:      &Ref{Thing: thing(KubernetesKind, k.ID), Name: k.Name},
				Details: []string{count(len(w.Pods), "pod")},
			})
		}
	}
	for i := range sn.machines {
		m := &sn.machines[i]
		if m.Docker != nil {
			for _, st := range m.Docker.Stacks() {
				level, running := OK, 0
				for _, c := range st.Containers {
					level = worse(level, sn.containerLevel(m.ID, c))
					if c.Status == "running" {
						running++
					}
				}
				g.addOnMachine(m, Row{
					Thing: thing(StackKind, m.ID, st.Project), Name: st.Project, Kind: "Compose stack",
					State: fmt.Sprintf("%d of %d running", running, len(st.Containers)), Level: level, On: onMachine(m),
				})
			}
			for _, c := range m.Docker.Alone() {
				g.addOnMachine(m, Row{
					Thing: thing(ContainerKind, m.ID, c.Name), Name: c.Name, Kind: "Docker container",
					State: c.State(), Level: sn.containerLevel(m.ID, c), On: onMachine(m), Details: []string{c.Image},
				})
			}
		}
		if m.Services != nil {
			for _, u := range m.Services.Units {
				g.addOnMachine(m, Row{
					Thing: thing(ServiceKind, m.ID, u.Unit), Name: u.Unit, Kind: "system service",
					State: u.State(), Level: sn.serviceLevel(m.ID, u), On: onMachine(m), Details: []string{u.Description},
				})
			}
		}
	}
	return g.list()
}

// containers lists the containers platforms run: Kubernetes pods, with the
// node and machine they run on, and Docker containers.
func (sn *snapshot) containers() []Group {
	g := newGrouper()
	for i := range sn.kubernetes {
		k := &sn.kubernetes[i]
		if k.Read == nil {
			continue
		}
		for _, w := range k.Read.Workloads {
			for _, p := range w.Pods {
				state, level := podState(&p)
				r := Row{
					Thing: thing(PodKind, k.ID, w.Namespace, p.Name), Name: w.Namespace + "/" + p.Name, Kind: "pod",
					State: state, Level: level, Details: []string{fmt.Sprintf("of %s %s", strings.ToLower(w.Kind), w.Name)},
				}
				if p.Node != "" {
					r.Details = append(r.Details, "node "+p.Node)
					if t := k.nodes[p.Node]; t.Machine != 0 {
						r.On = &Ref{Thing: thing(MachineKind, t.Machine), Name: t.MachineName}
					}
				}
				g.add("0 "+k.Name, thing(KubernetesKind, k.ID), "Kubernetes cluster "+k.Name, r)
			}
		}
	}
	for i := range sn.machines {
		m := &sn.machines[i]
		if m.Docker == nil {
			continue
		}
		for _, c := range m.Docker.Containers {
			r := Row{
				Thing: thing(ContainerKind, m.ID, c.Name), Name: c.Name, Kind: "Docker container",
				State: c.State(), Level: sn.containerLevel(m.ID, c), On: onMachine(m), Details: []string{c.Image},
			}
			if c.Project != "" {
				r.Details = append(r.Details, "stack "+c.Project)
			}
			g.addOnMachine(m, r)
		}
	}
	return g.list()
}

// guests lists Proxmox VE's virtual machines and system containers.
func (sn *snapshot) guests() []Group {
	g := newGrouper()
	for i := range sn.machines {
		m := &sn.machines[i]
		guest := guestOf(m)
		if guest == nil {
			continue
		}
		r := Row{
			Thing: thing(MachineKind, m.ID), Name: guest.Name, Kind: guest.KindName(), State: guest.State, Level: sn.machineLevel(m),
			Details: []string{fmt.Sprintf("%s %d", map[bool]string{true: "VM", false: "CT"}[guest.Kind != "lxc"], guest.ID),
				fmt.Sprintf("%d processors", guest.CPUs), sizeText(guest.Memory)},
		}
		if host := sn.byMachine[m.Cluster.Host]; host != nil {
			r.On = onMachine(host)
		} else if guest.Node != "" {
			r.On = &Ref{Name: guest.Node}
		}
		var addresses []string
		for _, in := range guest.Interfaces {
			addresses = append(addresses, in.Addresses...)
		}
		if len(addresses) > 0 {
			r.Details = append(r.Details, strings.Join(addresses, ", "))
		}
		g.addOnMachine(m, r)
	}
	return g.list()
}

// systems lists every machine whose system Lanvoy reaches.
func (sn *snapshot) systems() []Group {
	g := newGrouper()
	for i := range sn.machines {
		m := &sn.machines[i]
		if !m.OSReached {
			continue
		}
		r := Row{
			Thing: thing(MachineKind, m.ID), Name: m.HostName, Kind: kindOf(m), State: machineState(m), Level: sn.machineLevel(m),
			Details: []string{strings.TrimSpace(m.Distribution + " " + m.Version), "kernel " + m.Kernel},
		}
		if m.Updates != nil && len(m.Updates.Pending) > 0 {
			r.Details = append(r.Details, fmt.Sprintf("%d updates waiting", len(m.Updates.Pending)))
		}
		if m.Cluster != nil && m.Cluster.Host != 0 {
			if host := sn.byMachine[m.Cluster.Host]; host != nil {
				r.On = onMachine(host)
			}
		}
		g.addOnMachine(m, r)
	}
	return g.list()
}

// metal lists the physical machines, with their hardware, interface and
// asset.
func (sn *snapshot) metal() []Group {
	g := newGrouper()
	for i := range sn.machines {
		m := &sn.machines[i]
		if !m.Physical() {
			continue
		}
		r := Row{
			Thing: thing(MachineKind, m.ID), Name: m.HostName, Kind: "physical machine", State: machineState(m), Level: sn.machineLevel(m),
		}
		if maker := strings.TrimSpace(m.Maker + " " + m.Model); maker != "" {
			r.Details = append(r.Details, maker)
		}
		if serial := serialOf(m); serial != "" {
			r.Details = append(r.Details, "serial number "+serial)
		}
		if mi := m.Management; mi != nil {
			r.Details = append(r.Details, fmt.Sprintf("%s at %s", interfaceName(mi.Protocol), mi.Address))
			if mi.State.Power != "" {
				r.Details = append(r.Details, "power "+strings.ToLower(mi.State.Power))
			}
		}
		if a := sn.assetOf[m.ID]; a != nil {
			r.On = &Ref{Thing: thing(AssetKind, a.ID), Name: a.Name}
			if a.PlacePath != "" {
				r.Details = append(r.Details, a.PlacePath)
			}
		}
		g.addOnMachine(m, r)
	}
	return g.list()
}

func serialOf(m *machines.Machine) string {
	if m.SerialNumber != "" {
		return m.SerialNumber
	}
	if m.Management != nil {
		return m.Management.SerialNumber
	}
	return ""
}

func interfaceName(protocol string) string {
	if protocol == "ipmi" {
		return "IPMI"
	}
	return "Redfish"
}

// network lists the address plan's subnets, by VLAN, each followed by its
// assignments and the addresses in use outside the plan.
func (sn *snapshot) network() []Group {
	var out []Group
	byVLAN := map[string]int{}
	for _, s := range sn.plan.Subnets {
		key, name := "", "No VLAN"
		if s.VLAN != nil {
			key, name = fmt.Sprint(s.VLAN.VLANID), fmt.Sprintf("VLAN %d, %s", s.VLAN.VLANID, s.VLAN.Name)
		}
		i, ok := byVLAN[key]
		if !ok {
			out = append(out, Group{Name: name})
			i = len(out) - 1
			byVLAN[key] = i
		}
		u := plan.UsageOf(s)
		subnet := thing(SubnetKind, s.ID)
		out[i].Rows = append(out[i].Rows, Row{
			Thing: subnet, Name: s.Network.String(), Kind: "subnet", State: plan.UsageText(u), Level: sn.flaggedAs(subnet),
			Details: []string{s.Purpose},
		})
		for _, a := range s.Assignments {
			r := Row{Name: a.Address.String(), Kind: "address", State: "assigned", Level: OK, On: &Ref{Thing: subnet, Name: s.Network.String()}}
			if a.Machine != 0 {
				r.Thing = thing(MachineKind, a.Machine)
				r.Details = []string{a.HostName + " " + a.Interface}
			} else {
				r.Details = []string{a.Device}
			}
			out[i].Rows = append(out[i].Rows, r)
		}
		for _, un := range s.Unknown {
			out[i].Rows = append(out[i].Rows, Row{
				Name: un.Address.String(), Kind: "address", State: "in use outside the plan", Level: Attention,
				On: &Ref{Thing: subnet, Name: s.Network.String()}, Details: []string{un.MAC},
			})
		}
	}
	slices.SortStableFunc(out, func(a, b Group) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// sizeText says a size in binary units.
func sizeText(n int64) string {
	switch {
	case n >= 1<<30 && n%(1<<30) == 0:
		return fmt.Sprintf("%d GiB", n>>30)
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MiB", n>>20)
}

// subnetOf returns the plan's subnet holding an address, or nil.
func (sn *snapshot) subnetOf(address string) *plan.Subnet {
	prefix, err := netip.ParsePrefix(address)
	var addr netip.Addr
	if err == nil {
		addr = prefix.Addr()
	} else if addr, err = netip.ParseAddr(address); err != nil {
		return nil
	}
	for i, s := range sn.plan.Subnets {
		if s.Network.Contains(addr) {
			return &sn.plan.Subnets[i]
		}
	}
	return nil
}

// count is n things, in the singular for one.
func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}
