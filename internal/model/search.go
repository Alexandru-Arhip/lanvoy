package model

import (
	"context"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/history"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// SearchLimit is how many results each group gives at most.
const SearchLimit = 8

// SearchMin is the shortest text searched for.
const SearchMin = 2

// Result is a thing a search found, and what of it matched.
type Result struct {
	Thing  string
	Name   string
	Kind   string
	Detail string
}

// ResultGroup is the results of one kind.
type ResultGroup struct {
	Name    string
	Results []Result
}

// Found is what a search found: things by kind, then the history.
type Found struct {
	Groups  []ResultGroup
	History []history.Entry
}

// matcher matches text, whatever its case, anywhere.
type matcher string

func (q matcher) in(texts ...string) (string, bool) {
	for _, t := range texts {
		if t != "" && strings.Contains(strings.ToLower(t), string(q)) {
			return t, true
		}
	}
	return "", false
}

// results gathers a group's results, up to SearchLimit.
type results struct {
	order  []string
	groups map[string]*ResultGroup
}

func (r *results) add(group string, res Result) {
	if r.groups == nil {
		r.groups = map[string]*ResultGroup{}
	}
	g, ok := r.groups[group]
	if !ok {
		g = &ResultGroup{Name: group}
		r.groups[group] = g
		r.order = append(r.order, group)
	}
	if len(g.Results) < SearchLimit {
		g.Results = append(g.Results, res)
	}
}

// Search finds things by name, address, serial number, system UUID or tag,
// whatever the case, and the latest history entries whose text holds q.
func (s *Service) Search(ctx context.Context, q string) (Found, error) {
	q = strings.TrimSpace(q)
	if len([]rune(q)) < SearchMin {
		return Found{}, nil
	}
	sn, err := s.snapshot(ctx)
	if err != nil {
		return Found{}, err
	}
	m := matcher(strings.ToLower(q))
	var r results
	for i := range sn.machines {
		mc := &sn.machines[i]
		name := mc.HostName
		if g := guestOf(mc); g != nil {
			name = g.Name
		}
		if hit, ok := m.in(append([]string{name, mc.HostName, serialOf(mc), mc.SystemUUID}, addresses(mc)...)...); ok {
			r.add("Machines", Result{Thing: thing(MachineKind, mc.ID), Name: name, Kind: kindOf(mc), Detail: hit})
		}
	}
	for _, c := range sn.clusters {
		if _, ok := m.in(c.Name); ok {
			r.add("Clusters", Result{Thing: thing(ClusterKind, c.ID), Name: c.Name, Kind: "Proxmox VE cluster"})
		}
	}
	for i := range sn.kubernetes {
		k := &sn.kubernetes[i]
		if _, ok := m.in(k.Name); ok {
			r.add("Clusters", Result{Thing: thing(KubernetesKind, k.ID), Name: k.Name, Kind: "Kubernetes cluster"})
		}
		if k.Read == nil {
			continue
		}
		for _, w := range k.Read.Workloads {
			if _, ok := m.in(w.Name, w.Namespace+"/"+w.Name); ok {
				r.add("Workloads", Result{Thing: thing(WorkloadKind, k.ID, w.Namespace, w.Kind, w.Name), Name: w.Namespace + "/" + w.Name,
					Kind: strings.ToLower(w.Kind) + " on " + k.Name})
			}
			for _, p := range w.Pods {
				if _, ok := m.in(p.Name, w.Namespace+"/"+p.Name); ok {
					r.add("Pods", Result{Thing: thing(PodKind, k.ID, w.Namespace, p.Name), Name: w.Namespace + "/" + p.Name, Kind: "pod on " + k.Name})
				}
			}
		}
	}
	for i := range sn.machines {
		mc := &sn.machines[i]
		searchMachine(&r, m, mc)
	}
	for _, a := range sn.assets {
		if hit, ok := m.in(a.Name, a.Tag, a.SerialNumber); ok {
			r.add("Assets", Result{Thing: thing(AssetKind, a.ID), Name: a.Name, Kind: "asset, " + a.Kind, Detail: hit})
		}
	}
	for _, sub := range sn.plan.Subnets {
		if _, ok := m.in(sub.Network.String(), sub.Purpose); ok {
			r.add("Network", Result{Thing: thing(SubnetKind, sub.ID), Name: sub.Network.String(), Kind: "subnet"})
		}
		for _, a := range sub.Assignments {
			if hit, ok := m.in(a.Address.String(), a.Device); ok && a.Machine == 0 {
				r.add("Network", Result{Thing: thing(SubnetKind, sub.ID), Name: a.Address.String(), Kind: "address of " + a.Device, Detail: hit})
			}
		}
	}
	if err := s.searchNotes(ctx, sn, &r, q); err != nil {
		return Found{}, err
	}
	out := Found{}
	for _, name := range []string{"Machines", "Clusters", "Workloads", "Pods", "Containers", "System services", "Assets", "Network", "Notes"} {
		if g, ok := r.groups[name]; ok {
			out.Groups = append(out.Groups, *g)
		}
	}
	if out.History, err = history.List(ctx, s.db, history.Filter{Text: q, Limit: SearchLimit}); err != nil {
		return Found{}, err
	}
	return out, nil
}

// searchMachine finds a machine's Docker stacks and containers and its
// system services.
func searchMachine(r *results, m matcher, mc *machines.Machine) {
	if mc.Docker != nil {
		for _, st := range mc.Docker.Stacks() {
			if _, ok := m.in(st.Project); ok {
				r.add("Containers", Result{Thing: thing(StackKind, mc.ID, st.Project), Name: st.Project, Kind: "Compose stack on " + mc.HostName})
			}
		}
		for _, c := range mc.Docker.Containers {
			if hit, ok := m.in(c.Name, c.Image); ok {
				r.add("Containers", Result{Thing: thing(ContainerKind, mc.ID, c.Name), Name: c.Name, Kind: "Docker container on " + mc.HostName, Detail: hit})
			}
		}
	}
	if mc.Services != nil {
		for _, u := range mc.Services.Units {
			if _, ok := m.in(u.Unit); ok {
				r.add("System services", Result{Thing: thing(ServiceKind, mc.ID, u.Unit), Name: u.Unit, Kind: "system service on " + mc.HostName})
			}
		}
	}
}
