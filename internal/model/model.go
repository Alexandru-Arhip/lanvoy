// Package model shows the model as design/concepts/model.md describes it,
// across every layer: the layers view, the trace that follows its runs-on
// and uses relations from anything down to its hardware and up to the
// services, and the search across it, as design/features/dashboard.md
// describes them.
package model

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/notes"
	"github.com/Alexandru-Arhip/lanvoy/internal/plan"
)

// Level is how a thing is doing, as its color says: well, off, or flagged
// for attention or to act on now.
type Level string

// The levels, from the worst.
const (
	ActNow    Level = "act now"
	Attention Level = "attention"
	Off       Level = "off"
	OK        Level = "ok"
)

// rank orders levels, the worst first.
func (l Level) rank() int {
	switch l {
	case ActNow:
		return 0
	case Attention:
		return 1
	case Off:
		return 2
	case OK:
		return 3
	}
	return 3
}

// worse returns the worse of two levels.
func worse(a, b Level) Level {
	if b.rank() < a.rank() {
		return b
	}
	return a
}

// The kinds of things, as a thing's name starts: kind, then what names it
// within its machine or cluster, such as pod:3:shop:web-1.
const (
	MachineKind    = "machine"
	ClusterKind    = "cluster"
	KubernetesKind = "kubernetes"
	WorkloadKind   = "workload"
	PodKind        = "pod"
	StackKind      = "stack"
	ContainerKind  = "container"
	ServiceKind    = "service"
	AssetKind      = "asset"
	SubnetKind     = "subnet"
	VLANKind       = "vlan"
	PlaceKind      = "place"
	// CompanyKind is the company as a whole, a thing named company alone.
	CompanyKind = "company"
)

// Thing names a thing of the model, as kind:id[:part…]: machine:6,
// cluster:2, kubernetes:1, workload:1:shop:Deployment:web, pod:1:shop:web-1,
// stack:6:lab, container:6:web, service:6:ssh.service, asset:4, subnet:1,
// vlan:2, place:5; and company, the company as a whole.
type Thing struct {
	Kind  string
	ID    int64
	Parts []string
}

// parts is how many parts each kind takes after its id.
var parts = map[string]int{
	MachineKind: 0, ClusterKind: 0, KubernetesKind: 0, AssetKind: 0, SubnetKind: 0, VLANKind: 0, PlaceKind: 0,
	WorkloadKind: 3, PodKind: 2, StackKind: 1, ContainerKind: 1, ServiceKind: 1,
}

// ParseThing reads a thing's name.
func ParseThing(name string) (Thing, error) {
	if name == CompanyKind {
		return Thing{Kind: CompanyKind}, nil
	}
	kind, rest, _ := strings.Cut(name, ":")
	n, ok := parts[kind]
	if !ok {
		return Thing{}, fmt.Errorf("%q names no kind of thing Lanvoy knows", name)
	}
	fields := strings.SplitN(rest, ":", n+1)
	id, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || id <= 0 || len(fields) != n+1 {
		return Thing{}, fmt.Errorf("%q is not a thing's name, such as machine:6 or pod:1:shop:web-1", name)
	}
	for _, p := range fields[1:] {
		if p == "" {
			return Thing{}, fmt.Errorf("%q is not a thing's name, such as machine:6 or pod:1:shop:web-1", name)
		}
	}
	return Thing{Kind: kind, ID: id, Parts: fields[1:]}, nil
}

// String writes a thing's name.
func (t Thing) String() string {
	if t.Kind == CompanyKind {
		return CompanyKind
	}
	return strings.Join(append([]string{t.Kind, strconv.FormatInt(t.ID, 10)}, t.Parts...), ":")
}

func thing(kind string, id int64, parts ...string) string {
	return Thing{Kind: kind, ID: id, Parts: parts}.String()
}

// Ref names a thing and how people call it.
type Ref struct {
	Thing string
	Name  string
}

// Service reads the model across the services that keep it.
type Service struct {
	db       *pgxpool.Pool
	machines *machines.Service
	plan     *plan.Service
	assets   *inventory.Service
	flags    *flags.Service
	notes    *notes.Service
}

// New returns a Service over the core's services, reading the record through
// db, connected as the core's role.
func New(db *pgxpool.Pool, m *machines.Service, p *plan.Service, a *inventory.Service, f *flags.Service, n *notes.Service) *Service {
	return &Service{db: db, machines: m, plan: p, assets: a, flags: f, notes: n}
}

// snapshot is the model as the record holds it now, read once for a view.
type snapshot struct {
	machines   []machines.Machine
	byMachine  map[int64]*machines.Machine
	clusters   []machines.Cluster
	byCluster  map[int64]*machines.Cluster
	kubernetes []kubernetesCluster
	assets     []inventory.Asset
	assetOf    map[int64]*inventory.Asset // By machine.
	places     []inventory.Place
	byPlace    map[int64]*inventory.Place
	plan       plan.Plan
	// noted holds the things whose notes hold text, by their names.
	noted map[string]bool
	// flagged is the worst level of the flags on each thing, by its name,
	// and bySubject each flag's level by its subject.
	flagged   map[string]Level
	bySubject map[string]Level
}

// kubernetesCluster is a Kubernetes cluster with where each node runs.
type kubernetesCluster struct {
	machines.KubernetesCluster
	nodes map[string]machines.NodeTrace // By node name.
}

func (s *Service) snapshot(ctx context.Context) (*snapshot, error) {
	sn := &snapshot{byMachine: map[int64]*machines.Machine{}, byCluster: map[int64]*machines.Cluster{},
		assetOf: map[int64]*inventory.Asset{}, byPlace: map[int64]*inventory.Place{}, flagged: map[string]Level{},
		bySubject: map[string]Level{}}
	var err error
	if sn.machines, err = s.machines.Machines(ctx); err != nil {
		return nil, err
	}
	for i := range sn.machines {
		sn.byMachine[sn.machines[i].ID] = &sn.machines[i]
	}
	if sn.clusters, err = s.machines.Clusters(ctx); err != nil {
		return nil, err
	}
	for i := range sn.clusters {
		sn.byCluster[sn.clusters[i].ID] = &sn.clusters[i]
	}
	kcs, err := s.machines.KubernetesClusters(ctx)
	if err != nil {
		return nil, err
	}
	for _, kc := range kcs {
		k := kubernetesCluster{KubernetesCluster: kc, nodes: map[string]machines.NodeTrace{}}
		if kc.Read != nil {
			traces, err := s.machines.TraceNodes(ctx, kc.Read.Nodes)
			if err != nil {
				return nil, err
			}
			for i, n := range kc.Read.Nodes {
				k.nodes[n.Name] = traces[i]
			}
		}
		sn.kubernetes = append(sn.kubernetes, k)
	}
	if sn.assets, err = s.assets.Assets(ctx, inventory.Filter{}); err != nil {
		return nil, err
	}
	for i := range sn.assets {
		if sn.assets[i].Machine != 0 {
			sn.assetOf[sn.assets[i].Machine] = &sn.assets[i]
		}
	}
	if sn.places, err = s.assets.Places(ctx); err != nil {
		return nil, err
	}
	for i := range sn.places {
		sn.byPlace[sn.places[i].ID] = &sn.places[i]
	}
	if sn.plan, err = s.plan.Plan(ctx); err != nil {
		return nil, err
	}
	if sn.noted, err = notes.Noted(ctx, s.db); err != nil {
		return nil, err
	}
	raised, err := s.flags.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range raised {
		level := Attention
		if f.Level == flags.ActNow {
			level = ActNow
		}
		sn.bySubject[f.Subject] = level
		// A service's or a container's flag is on its own row and box, not
		// on its machine's.
		if f.Thing.Kind == "" || f.Kind() == ServiceKind || f.Kind() == ContainerKind {
			continue
		}
		name := thing(flagThingKind(f.Thing.Kind), f.Thing.ID)
		if current, ok := sn.flagged[name]; !ok || level.rank() < current.rank() {
			sn.flagged[name] = level
		}
	}
	return sn, nil
}

// flagThingKind names a flag's thing as the model does.
func flagThingKind(kind flags.ThingKind) string {
	if kind == flags.KubernetesThing {
		return KubernetesKind
	}
	return string(kind)
}

// flaggedAs is the worst level of a thing's flags, or OK.
func (sn *snapshot) flaggedAs(name string) Level {
	if level, ok := sn.flagged[name]; ok {
		return level
	}
	return OK
}

// subject is the level of the flag on a subject, or OK.
func (sn *snapshot) subject(subject string) Level {
	if level, ok := sn.bySubject[subject]; ok {
		return level
	}
	return OK
}

// machineLevel is how a machine is doing: unreachable, or flagged.
func (sn *snapshot) machineLevel(m *machines.Machine) Level {
	level := sn.flaggedAs(thing(MachineKind, m.ID))
	if !m.Reachable && m.OSReached {
		level = worse(level, ActNow)
	}
	if g := guestOf(m); g != nil && g.State != "running" {
		level = worse(level, Off)
	}
	return level
}

// machineState says a machine's state in words.
func machineState(m *machines.Machine) string {
	if g := guestOf(m); g != nil && g.State != "running" {
		return g.State
	}
	switch {
	case m.OSReached && m.Reachable:
		return "answering"
	case m.OSReached:
		return "not answering"
	case m.Management != nil && m.Management.Reachable:
		return "power " + strings.ToLower(m.Management.State.Power)
	}
	return "no system reached"
}

func guestOf(m *machines.Machine) *machines.Guest {
	if m.Cluster == nil {
		return nil
	}
	return m.Cluster.Guest
}

// kindOf says what a machine is.
func kindOf(m *machines.Machine) string {
	if g := guestOf(m); g != nil {
		return g.KindName()
	}
	if m.Cluster != nil && m.Cluster.Member != "" {
		return "member"
	}
	if m.Physical() {
		return "physical machine"
	}
	return "virtual machine"
}

// kubernetes returns a Kubernetes cluster of the snapshot, or nil.
func (sn *snapshot) kubernetesCluster(id int64) *kubernetesCluster {
	for i := range sn.kubernetes {
		if sn.kubernetes[i].ID == id {
			return &sn.kubernetes[i]
		}
	}
	return nil
}

// workloadOf returns a Kubernetes workload, or nil.
func workloadOf(k *kubernetesCluster, namespace, kind, name string) *kube.Workload {
	if k == nil || k.Read == nil {
		return nil
	}
	for i, w := range k.Read.Workloads {
		if w.Namespace == namespace && w.Kind == kind && w.Name == name {
			return &k.Read.Workloads[i]
		}
	}
	return nil
}

// podOf returns a pod with its workload, or nils.
func podOf(k *kubernetesCluster, namespace, name string) (*kube.Workload, *kube.Pod) {
	if k == nil || k.Read == nil {
		return nil, nil
	}
	for i, w := range k.Read.Workloads {
		if w.Namespace != namespace {
			continue
		}
		for j, p := range w.Pods {
			if p.Name == name {
				return &k.Read.Workloads[i], &k.Read.Workloads[i].Pods[j]
			}
		}
	}
	return nil, nil
}

// workloadState says how many of a workload's pods are ready, and its level.
func workloadState(w *kube.Workload) (string, Level) {
	if w.Kind == kube.Job {
		state := fmt.Sprintf("%d of %d succeeded", w.Ready, w.Desired)
		if w.Failed > 0 {
			return state + fmt.Sprintf(", %d failed", w.Failed), Attention
		}
		return state, OK
	}
	state := fmt.Sprintf("%d of %d ready", w.Ready, w.Desired)
	if w.Ready < w.Desired {
		return state, Attention
	}
	return state, OK
}

// podState says a pod's state, and its level.
func podState(p *kube.Pod) (string, Level) {
	switch {
	case p.Waiting != "":
		return strings.ToLower(p.Phase) + ", " + p.Waiting, Attention
	case p.Phase == "Succeeded":
		return "succeeded", OK
	case p.Ready:
		return "ready", OK
	}
	return strings.ToLower(p.Phase) + ", not ready", Attention
}

// containerLevel is a Docker container's level: its flag, or off when it does
// not run.
func (sn *snapshot) containerLevel(machine int64, c machines.DockerContainer) Level {
	level := sn.subject(thing(ContainerKind, machine, c.Name))
	if level == OK && c.Status != "running" {
		return Off
	}
	return level
}

// serviceLevel is a system service's level: its flag, or off when it does
// not run.
func (sn *snapshot) serviceLevel(machine int64, u machines.SystemService) Level {
	level := sn.subject(thing(ServiceKind, machine, u.Unit))
	if level == OK && u.State() != machines.ServiceRunning {
		return Off
	}
	return level
}
