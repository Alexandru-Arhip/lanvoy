package model

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/plan"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// ErrNoThing means the model holds no such thing.
var ErrNoThing = errors.New("the model holds no such thing")

// Box is one thing in a trace.
type Box struct {
	Thing   string
	Name    string
	Kind    string
	State   string
	Level   Level
	Details []string
	// Noted says the thing has a note.
	Noted bool
}

// Tier is one level of a trace: what runs on the thing, the thing itself, or
// what it runs on.
type Tier struct {
	Name  string
	This  bool
	Boxes []Box
}

// Trace is a chain from what runs on a thing, at the top, through the thing,
// down to its hardware, its storage and its network, as
// design/concepts/interface.md lays it out.
type Trace struct {
	Thing Ref
	Tiers []Tier
}

// Trace follows the model's runs-on and uses relations from a thing.
func (s *Service) Trace(ctx context.Context, name string) (Trace, error) {
	t, err := ParseThing(name)
	if err != nil {
		return Trace{}, err
	}
	sn, err := s.snapshot(ctx)
	if err != nil {
		return Trace{}, err
	}
	return sn.trace(t)
}

// trace follows a thing's relations in the snapshot, marking the things
// with notes.
func (sn *snapshot) trace(t Thing) (Trace, error) {
	tr, err := sn.chainOf(t)
	for i := range tr.Tiers {
		for j := range tr.Tiers[i].Boxes {
			tr.Tiers[i].Boxes[j].Noted = sn.noted[tr.Tiers[i].Boxes[j].Thing]
		}
	}
	return tr, err
}

func (sn *snapshot) chainOf(t Thing) (Trace, error) {
	switch t.Kind {
	case MachineKind:
		return sn.traceMachine(t)
	case ClusterKind:
		return sn.traceCluster(t)
	case KubernetesKind:
		return sn.traceKubernetes(t)
	case WorkloadKind:
		return sn.traceWorkload(t)
	case PodKind:
		return sn.tracePod(t)
	case StackKind, ContainerKind, ServiceKind:
		return sn.traceOnMachine(t)
	case AssetKind:
		return sn.traceAsset(t)
	case SubnetKind:
		return sn.traceSubnet(t)
	case VLANKind:
		return sn.traceVLAN(t)
	case PlaceKind:
		return sn.tracePlace(t)
	}
	return Trace{}, ErrNoThing
}

// chain puts a trace together, dropping empty tiers.
func chain(this Box, above, below []Tier) Trace {
	out := Trace{Thing: Ref{Thing: this.Thing, Name: this.Name}}
	for _, t := range above {
		if len(t.Boxes) > 0 {
			out.Tiers = append(out.Tiers, t)
		}
	}
	out.Tiers = append(out.Tiers, Tier{Name: "This", This: true, Boxes: []Box{this}})
	for _, t := range below {
		if len(t.Boxes) > 0 {
			out.Tiers = append(out.Tiers, t)
		}
	}
	return out
}

func (sn *snapshot) machineBox(m *machines.Machine) Box {
	b := Box{Thing: thing(MachineKind, m.ID), Name: m.HostName, Kind: kindOf(m), State: machineState(m), Level: sn.machineLevel(m)}
	if g := guestOf(m); g != nil {
		b.Name = g.Name
		b.Details = append(b.Details, fmt.Sprintf("%d processors, %s", g.CPUs, sizeText(g.Memory)))
	}
	if m.OSReached {
		b.Details = append(b.Details, strings.TrimSpace(m.Distribution+" "+m.Version))
	}
	return b
}

// add appends a box to a tier, once.
func add(t *Tier, b Box) {
	if !slices.ContainsFunc(t.Boxes, func(o Box) bool { return o.Thing != "" && o.Thing == b.Thing }) {
		t.Boxes = append(t.Boxes, b)
	}
}

// below is what machines run on: the members that host the guests among
// them, the hardware under the physical ones, the storage the guests' disks
// are on, and the subnets of their addresses.
func (sn *snapshot) below(ms []*machines.Machine) []Tier {
	hosts := Tier{Name: "Members"}
	hardware := Tier{Name: "Hardware"}
	storage := Tier{Name: "Storage"}
	network := Tier{Name: "Network"}
	physical := func(m *machines.Machine) {
		if !m.Physical() {
			return
		}
		b := Box{Thing: thing(MachineKind, m.ID), Name: m.HostName, Kind: "physical machine", State: machineState(m), Level: sn.machineLevel(m)}
		if a := sn.assetOf[m.ID]; a != nil {
			b = Box{Thing: thing(AssetKind, a.ID), Name: a.Name, Kind: "asset of " + m.HostName, State: a.State, Level: sn.flaggedAs(thing(AssetKind, a.ID))}
			if a.PlacePath != "" {
				b.Details = append(b.Details, a.PlacePath)
			}
			if a.Warranty != "" {
				b.Details = append(b.Details, "warranty "+a.Warranty)
			}
		}
		add(&hardware, b)
	}
	for _, m := range ms {
		if m.Cluster != nil && m.Cluster.Guest != nil {
			if host := sn.byMachine[m.Cluster.Host]; host != nil {
				add(&hosts, sn.machineBox(host))
				physical(host)
			}
			sn.guestStorage(&storage, m)
		}
		physical(m)
		for _, addr := range addresses(m) {
			if s := sn.subnetOf(addr); s != nil {
				b := Box{Thing: thing(SubnetKind, s.ID), Name: s.Network.String(), Kind: "subnet", State: "", Level: sn.flaggedAs(thing(SubnetKind, s.ID))}
				if s.VLAN != nil {
					b.Details = append(b.Details, fmt.Sprintf("VLAN %d", s.VLAN.VLANID))
				}
				add(&network, b)
			}
		}
	}
	return []Tier{hosts, hardware, storage, network}
}

// guestStorage adds the storage a guest's disks are on, on its member.
func (sn *snapshot) guestStorage(t *Tier, m *machines.Machine) {
	c := sn.byCluster[m.Cluster.ID]
	if c == nil || c.Status == nil {
		return
	}
	g := m.Cluster.Guest
	for _, d := range g.Disks {
		i := slices.IndexFunc(c.Status.Storage, func(st proxmox.Storage) bool {
			return st.Name == d.Storage && (st.Node == g.Node || st.Shared)
		})
		if i < 0 {
			continue
		}
		st := c.Status.Storage[i]
		b := Box{Thing: "", Name: st.Name, Kind: "storage on " + st.Node, Level: sn.subject(fmt.Sprintf("storage unavailable:%d:%s:%s", c.ID, st.Node, st.Name))}
		if st.Size > 0 {
			b.State = fmt.Sprintf("%d%% used", st.Used*100/st.Size)
		}
		if !slices.ContainsFunc(t.Boxes, func(o Box) bool { return o.Name == b.Name && o.Kind == b.Kind }) {
			t.Boxes = append(t.Boxes, b)
		}
	}
}

// addresses are a machine's IPv4 addresses, as read, or as its cluster
// reports a guest's.
func addresses(m *machines.Machine) []string {
	var out []string
	if m.Network != nil {
		for _, in := range m.Network.Interfaces {
			out = append(out, in.Addresses...)
		}
	}
	if g := guestOf(m); g != nil {
		for _, in := range g.Interfaces {
			out = append(out, in.Addresses...)
		}
	}
	if len(out) == 0 && m.Address != "" {
		out = append(out, m.Address)
	}
	return out
}

// above is what runs on machines: the guests their members host, when
// guests is true, then the pods on the nodes they are, and the workloads
// those make up, with Docker's stacks and containers and a count of system
// services, on them and their guests.
func (sn *snapshot) above(ms []*machines.Machine, guests bool) []Tier {
	services := Tier{Name: "Services"}
	pods := Tier{Name: "Pods"}
	guestTier := Tier{Name: "Guests"}
	runners := slices.Clone(ms)
	if guests {
		for i := range sn.machines {
			g := &sn.machines[i]
			if g.Cluster == nil || g.Cluster.Guest == nil {
				continue
			}
			if slices.ContainsFunc(ms, func(m *machines.Machine) bool { return m.ID == g.Cluster.Host }) {
				add(&guestTier, sn.machineBox(g))
				runners = append(runners, g)
			}
		}
	}
	on := map[int64]bool{}
	for _, m := range runners {
		on[m.ID] = true
	}
	for i := range sn.kubernetes {
		k := &sn.kubernetes[i]
		if k.Read == nil {
			continue
		}
		for wi := range k.Read.Workloads {
			w := &k.Read.Workloads[wi]
			runs := false
			for pi := range w.Pods {
				p := &w.Pods[pi]
				if t, ok := k.nodes[p.Node]; ok && on[t.Machine] {
					runs = true
					add(&pods, sn.podBox(k, w, p))
				}
			}
			if runs {
				add(&services, sn.workloadBox(k, w))
			}
		}
	}
	for _, m := range runners {
		sn.onMachine(&services, m)
	}
	return []Tier{services, pods, guestTier}
}

// onMachine adds a machine's Docker stacks, its containers outside any, and
// a count of its system services.
func (sn *snapshot) onMachine(t *Tier, m *machines.Machine) {
	if m.Docker != nil {
		for _, st := range m.Docker.Stacks() {
			add(t, sn.stackBox(m, st))
		}
		for _, c := range m.Docker.Alone() {
			add(t, sn.containerBox(m, c))
		}
	}
	if m.Services != nil && len(m.Services.Units) > 0 {
		level, failed := OK, 0
		for _, u := range m.Services.Units {
			if l := sn.subject(thing(ServiceKind, m.ID, u.Unit)); l != OK {
				level = worse(level, l)
				failed++
			}
		}
		state := count(len(m.Services.Units), "system service")
		if failed > 0 {
			state += fmt.Sprintf(", %d flagged", failed)
		}
		t.Boxes = append(t.Boxes, Box{Name: "System services", Kind: "on " + m.HostName, State: state, Level: level,
			Thing: thing(MachineKind, m.ID)})
	}
}

func (sn *snapshot) workloadBox(k *kubernetesCluster, w *kube.Workload) Box {
	state, level := workloadState(w)
	return Box{Thing: thing(WorkloadKind, k.ID, w.Namespace, w.Kind, w.Name), Name: w.Namespace + "/" + w.Name,
		Kind: strings.ToLower(w.Kind) + " on " + k.Name, State: state, Level: level}
}

func (sn *snapshot) podBox(k *kubernetesCluster, w *kube.Workload, p *kube.Pod) Box {
	state, level := podState(p)
	b := Box{Thing: thing(PodKind, k.ID, w.Namespace, p.Name), Name: p.Name, Kind: "pod", State: state, Level: level}
	if p.Node != "" {
		b.Details = []string{"node " + p.Node}
	}
	return b
}

func (sn *snapshot) stackBox(m *machines.Machine, st machines.Stack) Box {
	level, running := OK, 0
	for _, c := range st.Containers {
		level = worse(level, sn.containerLevel(m.ID, c))
		if c.Status == "running" {
			running++
		}
	}
	return Box{Thing: thing(StackKind, m.ID, st.Project), Name: st.Project, Kind: "Compose stack on " + m.HostName,
		State: fmt.Sprintf("%d of %d running", running, len(st.Containers)), Level: level}
}

func (sn *snapshot) containerBox(m *machines.Machine, c machines.DockerContainer) Box {
	return Box{Thing: thing(ContainerKind, m.ID, c.Name), Name: c.Name, Kind: "Docker container on " + m.HostName,
		State: c.State(), Level: sn.containerLevel(m.ID, c)}
}

// nodesBelow is the tier of the nodes pods run on, and the machines they are.
func (sn *snapshot) nodesBelow(k *kubernetesCluster, names []string) (Tier, []*machines.Machine) {
	nodes := Tier{Name: "Nodes"}
	var ms []*machines.Machine
	for _, name := range names {
		t := k.nodes[name]
		m := sn.byMachine[t.Machine]
		if m == nil {
			add(&nodes, Box{Name: name, Kind: "node, not traced", State: "its machine is not one Lanvoy knows", Level: Attention})
			continue
		}
		b := sn.machineBox(m)
		b.Kind = "node " + name + ", " + b.Kind
		add(&nodes, b)
		if !slices.Contains(ms, m) {
			ms = append(ms, m)
		}
	}
	return nodes, ms
}

func (sn *snapshot) traceMachine(t Thing) (Trace, error) {
	m := sn.byMachine[t.ID]
	if m == nil {
		return Trace{}, ErrNoThing
	}
	ms := []*machines.Machine{m}
	below := sn.below(ms)
	if guestOf(m) == nil {
		// A machine's own hardware is itself: the asset alone.
		below[1].Boxes = slices.DeleteFunc(below[1].Boxes, func(b Box) bool { return b.Thing == thing(MachineKind, m.ID) })
	}
	return chain(sn.machineBox(m), sn.above(ms, true), below), nil
}

func (sn *snapshot) traceCluster(t Thing) (Trace, error) {
	c := sn.byCluster[t.ID]
	if c == nil {
		return Trace{}, ErrNoThing
	}
	var members []*machines.Machine
	for i := range sn.machines {
		m := &sn.machines[i]
		if m.Cluster != nil && m.Cluster.ID == c.ID && m.Cluster.Member != "" {
			members = append(members, m)
		}
	}
	memberTier := Tier{Name: "Members"}
	for _, m := range members {
		add(&memberTier, sn.machineBox(m))
	}
	below := append([]Tier{memberTier}, sn.below(members)[1:]...)
	b := Box{Thing: thing(ClusterKind, c.ID), Name: c.Name, Kind: "Proxmox VE cluster", Level: sn.flaggedAs(thing(ClusterKind, c.ID))}
	if c.Status != nil {
		b.State = fmt.Sprintf("%d members", len(c.Status.Members))
	}
	return chain(b, sn.above(members, true), below), nil
}

func (sn *snapshot) traceKubernetes(t Thing) (Trace, error) {
	k := sn.kubernetesCluster(t.ID)
	if k == nil {
		return Trace{}, ErrNoThing
	}
	services := Tier{Name: "Services"}
	var names []string
	if k.Read != nil {
		for wi := range k.Read.Workloads {
			add(&services, sn.workloadBox(k, &k.Read.Workloads[wi]))
		}
		for _, n := range k.Read.Nodes {
			names = append(names, n.Name)
		}
	}
	nodes, ms := sn.nodesBelow(k, names)
	b := Box{Thing: thing(KubernetesKind, k.ID), Name: k.Name, Kind: "Kubernetes cluster", Level: sn.flaggedAs(thing(KubernetesKind, k.ID))}
	if k.Read != nil {
		b.State = "Kubernetes " + k.Read.Version
	}
	return chain(b, []Tier{services}, append([]Tier{nodes}, sn.below(ms)...)), nil
}

func (sn *snapshot) traceWorkload(t Thing) (Trace, error) {
	k := sn.kubernetesCluster(t.ID)
	w := workloadOf(k, t.Parts[0], t.Parts[1], t.Parts[2])
	if w == nil {
		return Trace{}, ErrNoThing
	}
	pods := Tier{Name: "Pods"}
	var names []string
	for pi := range w.Pods {
		add(&pods, sn.podBox(k, w, &w.Pods[pi]))
		if n := w.Pods[pi].Node; n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	nodes, ms := sn.nodesBelow(k, names)
	return chain(sn.workloadBox(k, w), nil, append([]Tier{pods, nodes}, sn.below(ms)...)), nil
}

func (sn *snapshot) tracePod(t Thing) (Trace, error) {
	k := sn.kubernetesCluster(t.ID)
	w, p := podOf(k, t.Parts[0], t.Parts[1])
	if p == nil {
		return Trace{}, ErrNoThing
	}
	var names []string
	if p.Node != "" {
		names = append(names, p.Node)
	}
	nodes, ms := sn.nodesBelow(k, names)
	above := []Tier{{Name: "Services", Boxes: []Box{sn.workloadBox(k, w)}}}
	return chain(sn.podBox(k, w, p), above, append([]Tier{nodes}, sn.below(ms)...)), nil
}

func (sn *snapshot) traceOnMachine(t Thing) (Trace, error) {
	m := sn.byMachine[t.ID]
	if m == nil {
		return Trace{}, ErrNoThing
	}
	machineTier := Tier{Name: "Machines", Boxes: []Box{sn.machineBox(m)}}
	below := append([]Tier{machineTier}, sn.below([]*machines.Machine{m})...)
	switch t.Kind {
	case StackKind:
		if m.Docker == nil {
			return Trace{}, ErrNoThing
		}
		st, ok := m.Docker.Stack(t.Parts[0])
		if !ok {
			return Trace{}, ErrNoThing
		}
		containers := Tier{Name: "Containers"}
		for _, c := range st.Containers {
			add(&containers, sn.containerBox(m, c))
		}
		return chain(sn.stackBox(m, st), nil, append([]Tier{containers}, below...)), nil
	case ContainerKind:
		if m.Docker == nil {
			return Trace{}, ErrNoThing
		}
		c, ok := m.Docker.Container(t.Parts[0])
		if !ok {
			return Trace{}, ErrNoThing
		}
		var above []Tier
		if c.Project != "" {
			if st, ok := m.Docker.Stack(c.Project); ok {
				above = []Tier{{Name: "Services", Boxes: []Box{sn.stackBox(m, st)}}}
			}
		}
		return chain(sn.containerBox(m, c), above, below), nil
	}
	u, ok := m.Services.Unit(t.Parts[0])
	if !ok {
		return Trace{}, ErrNoThing
	}
	b := Box{Thing: thing(ServiceKind, m.ID, u.Unit), Name: u.Unit, Kind: "system service on " + m.HostName,
		State: u.State(), Level: sn.serviceLevel(m.ID, u), Details: []string{u.Description}}
	return chain(b, nil, below), nil
}

func (sn *snapshot) traceAsset(t Thing) (Trace, error) {
	i := slices.IndexFunc(sn.assets, func(a inventory.Asset) bool { return a.ID == t.ID })
	if i < 0 {
		return Trace{}, ErrNoThing
	}
	a := &sn.assets[i]
	b := Box{Thing: thing(AssetKind, a.ID), Name: a.Name, Kind: a.Kind, State: a.State, Level: sn.flaggedAs(thing(AssetKind, a.ID))}
	if a.PlacePath != "" {
		b.Details = append(b.Details, a.PlacePath)
	}
	within := sn.placesWithin(a.Place)
	m := sn.byMachine[a.Machine]
	if m == nil {
		return chain(b, nil, []Tier{within}), nil
	}
	above := sn.above([]*machines.Machine{m}, true)
	above = append(above, Tier{Name: "Machines", Boxes: []Box{sn.machineBox(m)}})
	below := sn.below([]*machines.Machine{m})
	return chain(b, above, append([]Tier{within}, below[2:]...)), nil
}

func (sn *snapshot) traceSubnet(t Thing) (Trace, error) {
	i := slices.IndexFunc(sn.plan.Subnets, func(s plan.Subnet) bool { return s.ID == t.ID })
	if i < 0 {
		return Trace{}, ErrNoThing
	}
	s := &sn.plan.Subnets[i]
	machinesTier := Tier{Name: "Machines"}
	for j := range sn.machines {
		m := &sn.machines[j]
		for _, addr := range addresses(m) {
			if in := sn.subnetOf(addr); in != nil && in.ID == s.ID {
				b := sn.machineBox(m)
				b.Details = append(b.Details, addr)
				add(&machinesTier, b)
			}
		}
	}
	b := sn.subnetBox(s)
	vlan := Tier{Name: "VLAN"}
	if s.VLAN != nil {
		vlan.Boxes = append(vlan.Boxes, vlanBox(*s.VLAN))
	}
	return chain(b, []Tier{machinesTier}, []Tier{vlan}), nil
}

func (sn *snapshot) subnetBox(s *plan.Subnet) Box {
	b := Box{Thing: thing(SubnetKind, s.ID), Name: s.Network.String(), Kind: "subnet", State: plan.UsageText(plan.UsageOf(*s)),
		Level: sn.flaggedAs(thing(SubnetKind, s.ID))}
	if s.Purpose != "" {
		b.Details = append(b.Details, s.Purpose)
	}
	if s.VLAN != nil {
		b.Details = append(b.Details, fmt.Sprintf("VLAN %d, %s", s.VLAN.VLANID, s.VLAN.Name))
	}
	return b
}

func vlanBox(v plan.VLAN) Box {
	return Box{Thing: thing(VLANKind, v.ID), Name: fmt.Sprintf("VLAN %d, %s", v.VLANID, v.Name), Kind: "VLAN", Level: OK}
}

// traceVLAN shows a VLAN with the subnets on it.
func (sn *snapshot) traceVLAN(t Thing) (Trace, error) {
	i := slices.IndexFunc(sn.plan.VLANs, func(v plan.VLAN) bool { return v.ID == t.ID })
	if i < 0 {
		return Trace{}, ErrNoThing
	}
	subnets := Tier{Name: "Subnets"}
	for j := range sn.plan.Subnets {
		if s := &sn.plan.Subnets[j]; s.VLAN != nil && s.VLAN.ID == t.ID {
			add(&subnets, sn.subnetBox(s))
		}
	}
	return chain(vlanBox(sn.plan.VLANs[i]), []Tier{subnets}, nil), nil
}

func placeBox(p *inventory.Place) Box {
	kind := "place"
	if p.Rack {
		kind = fmt.Sprintf("rack of %d units", p.Height)
	}
	return Box{Thing: thing(PlaceKind, p.ID), Name: p.Path, Kind: kind, Level: OK}
}

// placesWithin is the places a place is in, from the place itself outward.
func (sn *snapshot) placesWithin(id int64) Tier {
	within := Tier{Name: "Place"}
	for p := sn.byPlace[id]; p != nil; p = sn.byPlace[p.Parent] {
		add(&within, placeBox(p))
	}
	return within
}

// tracePlace shows a place with what is in it, above, and the places it is
// in, below.
func (sn *snapshot) tracePlace(t Thing) (Trace, error) {
	p := sn.byPlace[t.ID]
	if p == nil {
		return Trace{}, ErrNoThing
	}
	inside, assets := Tier{Name: "Places"}, Tier{Name: "Assets"}
	for i := range sn.places {
		if sn.places[i].Parent == p.ID {
			add(&inside, placeBox(&sn.places[i]))
		}
	}
	for i := range sn.assets {
		if a := &sn.assets[i]; a.Place == p.ID {
			b := Box{Thing: thing(AssetKind, a.ID), Name: a.Name, Kind: a.Kind, State: a.State, Level: sn.flaggedAs(thing(AssetKind, a.ID))}
			if a.RackUnit != 0 {
				b.Details = append(b.Details, fmt.Sprintf("units %d to %d", a.RackUnit, a.RackUnit+a.RackUnits-1))
			}
			add(&assets, b)
		}
	}
	within := sn.placesWithin(p.Parent)
	within.Name = "Within"
	return chain(placeBox(p), []Tier{assets, inside}, []Tier{within}), nil
}
