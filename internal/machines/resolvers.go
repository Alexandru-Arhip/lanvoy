package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// ResolversKind gives machines their subnet's DNS servers, or gives them
// back their own, as design/features/operating-systems.md describes. Undoing
// it gives back what each had.
const ResolversKind = "set-resolvers"

// Resolvers are the DNS servers Lanvoy set on a machine. On netplan they sit
// on the interface holding the address Lanvoy reaches the machine on, whose
// DHCP stops giving others; on Proxmox, in /etc/resolv.conf.
type Resolvers struct {
	Interface string   `json:"interface,omitempty"`
	Servers   []string `json:"servers"`
	DHCP4     bool     `json:"dhcp4,omitempty"`
	DHCP6     bool     `json:"dhcp6,omitempty"`
}

func (r *Resolvers) servers() []string {
	if r == nil {
		return nil
	}
	return r.Servers
}

// MachineResolvers are the DNS servers Lanvoy sets on one machine; none
// means the machine's own.
type MachineResolvers struct {
	Machine int64    `json:"machine"`
	Servers []string `json:"servers"`
}

// ResolversParameters name the DNS servers each machine gets and those
// Lanvoy had set there. Undoing swaps the two.
type ResolversParameters struct {
	Resolvers []MachineResolvers `json:"resolvers"`
	Before    []MachineResolvers `json:"before"`
}

// sameServers reports whether two lists hold the same servers, in any order.
func sameServers(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// ResolversParametersFor returns the parameters that give machines their
// subnet's DNS servers, on, or give them back their own.
func (s *Service) ResolversParametersFor(ctx context.Context, machines []int64, on bool) (ResolversParameters, error) {
	if len(machines) == 0 {
		return ResolversParameters{}, errors.New("choose at least one machine")
	}
	var p ResolversParameters
	for _, id := range machines {
		m, err := s.operable(ctx, id, true)
		if err != nil {
			return ResolversParameters{}, err
		}
		st, err := s.netStateOf(ctx, m, nil)
		if err != nil {
			return ResolversParameters{}, err
		}
		if err := changeableTool(m, st); err != nil {
			return ResolversParameters{}, err
		}
		var servers []string
		if on {
			if servers, err = s.subnetServers(ctx, m); err != nil {
				return ResolversParameters{}, err
			}
		}
		p.Resolvers = append(p.Resolvers, MachineResolvers{Machine: id, Servers: servers})
		p.Before = append(p.Before, MachineResolvers{Machine: id, Servers: st.Resolvers.servers()})
	}
	return p, nil
}

// subnetServers returns the DNS servers the plan gives the subnet of the
// address Lanvoy reaches m on.
func (s *Service) subnetServers(ctx context.Context, m Machine) ([]string, error) {
	if s.dns == nil {
		return nil, errors.New("the address plan is not set up")
	}
	address, err := netip.ParseAddr(m.Address)
	if err != nil {
		return nil, fmt.Errorf("%s's address %q is no IP address", m.HostName, m.Address)
	}
	subnet, servers, err := s.dns.SubnetServers(ctx, address)
	if err != nil {
		return nil, err
	}
	if !subnet.IsValid() {
		return nil, fmt.Errorf("%s's address %s lies in none of the plan's subnets; add its subnet first", m.HostName, address)
	}
	if len(servers) == 0 {
		return nil, fmt.Errorf("the plan names no DNS servers for %s, %s's subnet; enter them first", subnet, m.HostName)
	}
	list := make([]string, len(servers))
	for k, a := range servers {
		list[k] = a.String()
	}
	return list, nil
}

func (s *Service) resolversAction(raw json.RawMessage) (changes.Action, error) {
	var p ResolversParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if len(p.Resolvers) == 0 || len(p.Resolvers) != len(p.Before) {
		return nil, errors.New("setting DNS servers needs at least one machine, and what each had")
	}
	for _, r := range append(slices.Clone(p.Resolvers), p.Before...) {
		for _, server := range r.Servers {
			if a, err := netip.ParseAddr(server); err != nil || !a.Is4() {
				return nil, fmt.Errorf("the DNS server %q is not an IPv4 address", server)
			}
		}
	}
	return &setResolvers{s: s, p: p}, nil
}

type setResolvers struct {
	s *Service
	p ResolversParameters
}

func (a *setResolvers) Targets() []string {
	ids := make([]int64, len(a.p.Resolvers))
	for k, r := range a.p.Resolvers {
		ids[k] = r.Machine
	}
	return machineTargets(ids)
}

func (a *setResolvers) Access() bool { return false }

func (a *setResolvers) Undo() (string, any) {
	return ResolversKind, ResolversParameters{Resolvers: a.p.Before, Before: a.p.Resolvers}
}

func (a *setResolvers) Steps(ctx context.Context) ([]changes.Step, error) {
	var steps []changes.Step
	for k, r := range a.p.Resolvers {
		m, err := a.s.operable(ctx, r.Machine, true)
		if err != nil {
			return nil, err
		}
		live, err := a.s.readNetworkNow(ctx, m)
		if err != nil {
			return nil, err
		}
		iface := ""
		for _, i := range live.Interfaces {
			if i.has(m.Address) {
				iface = i.Name
			}
		}
		st, err := a.s.netStateOf(ctx, m, []string{iface})
		if err != nil {
			return nil, err
		}
		before := a.p.Before[k].Servers
		step := &resolversStep{s: a.s, m: m, tool: st.Tool, iface: iface, servers: r.Servers}
		if sameServers(st.Resolvers.servers(), r.Servers) && !st.Pending {
			steps = append(steps, step)
			continue
		}
		if err := changeableTool(m, st); err != nil {
			return nil, err
		}
		if !sameServers(st.Resolvers.servers(), before) {
			return nil, fmt.Errorf("the DNS servers Lanvoy set on %s changed since the preview; preview the change again", m.HostName)
		}
		if st.Tool == "netplan" {
			if iface == "" {
				return nil, fmt.Errorf("no interface of %s holds %s, the address Lanvoy reaches it on", m.HostName, m.Address)
			}
			if _, own := findInterface(st.Lanvoy, iface); !own && st.Cards[iface].Nameservers && len(r.Servers) > 0 {
				return nil, fmt.Errorf("%s's DNS servers are set in a netplan file of another's, which Lanvoy does not edit; a later file could only add to them", iface)
			}
		}
		steps = append(steps, step)
	}
	return steps, nil
}

// resolversStep writes a machine's DNS servers, applies them and reads them
// back: under the network timer on netplan, in /etc/resolv.conf on Proxmox.
type resolversStep struct {
	s       *Service
	m       Machine
	tool    string
	iface   string
	servers []string
}

func (st *resolversStep) Name() string {
	switch {
	case len(st.servers) > 0 && st.tool == "netplan":
		return fmt.Sprintf("Give %s the DNS servers %s, on %s, under a %s timer", st.m.HostName, joinAnd(st.servers), st.iface, durationText(st.s.netTimer))
	case len(st.servers) > 0:
		return fmt.Sprintf("Give %s the DNS servers %s, in /etc/resolv.conf", st.m.HostName, joinAnd(st.servers))
	case st.tool == "netplan":
		return fmt.Sprintf("Give %s back the DNS servers DHCP gives %s, under a %s timer", st.m.HostName, st.iface, durationText(st.s.netTimer))
	}
	return fmt.Sprintf("Give %s back its own DNS servers, in /etc/resolv.conf", st.m.HostName)
}

func (st *resolversStep) Effects() changes.Effects {
	return changes.Effects{Undoable: true, Reverts: st.tool == "netplan"}
}

func (st *resolversStep) Done(ctx context.Context) (bool, error) {
	state, err := st.s.netStateOf(ctx, st.m, nil)
	if err != nil {
		return false, err
	}
	return !state.Pending && sameServers(state.Resolvers.servers(), st.servers), nil
}

// inEffect reads the DNS servers the machine uses now.
func (st *resolversStep) inEffect(ctx context.Context) ([]string, error) {
	out, err := st.s.runAsLanvoy(ctx, st.m, readResolversShell, nil)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(out), "\n") {
		if value, ok := strings.CutPrefix(line, "resolvers="); ok {
			return strings.Fields(value), nil
		}
	}
	return nil, fmt.Errorf("read the DNS servers of %s: the machine said nothing", st.m.HostName)
}

func (st *resolversStep) Do(ctx context.Context) error {
	var resolvers *Resolvers
	if st.tool == "ifupdown2" {
		text := ""
		if len(st.servers) > 0 {
			j, _ := json.Marshal(Resolvers{Servers: st.servers})
			text = string(j)
		}
		command := netconfCommand("resolvconf", encoded(strings.Join(st.servers, " ")), encoded(text))
		if out, err := st.s.runAsLanvoy(ctx, st.m, command, []byte(netconfScript)); err != nil {
			return fmt.Errorf("write the DNS servers of %s: %w %s", st.m.HostName, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	state, err := st.s.netStateOf(ctx, st.m, []string{st.iface})
	if err != nil {
		return err
	}
	if err := changeableTool(st.m, state); err != nil {
		return err
	}
	if len(st.servers) > 0 {
		resolvers = &Resolvers{Interface: st.iface, Servers: st.servers}
		if own, ok := findInterface(state.Lanvoy, st.iface); ok {
			if own.Moved != nil {
				resolvers.DHCP4, resolvers.DHCP6 = own.Moved.DHCP4, own.Moved.DHCP6
			}
		} else {
			resolvers.DHCP4, resolvers.DHCP6 = state.Cards[st.iface].DHCP4, state.Cards[st.iface].DHCP6
		}
	}
	config, err := renderNetwork(state.Tool, state.File, state.Lanvoy, state.Lanvoy, resolvers)
	if err != nil {
		return err
	}
	start := time.Now()
	command := st.s.applyCommand(state.Tool, config, state.Lanvoy, resolvers, nil, nil, nil, nil)
	if out, err := st.s.runAsLanvoy(ctx, st.m, command, []byte(netconfScript)); err != nil {
		return fmt.Errorf("write the DNS servers of %s: %w %s", st.m.HostName, err, strings.TrimSpace(string(out)))
	}
	return st.s.confirmUnderTimer(ctx, st.m, start, func(ctx context.Context) (string, error) {
		used, err := st.inEffect(ctx)
		if err != nil {
			return "", err
		}
		switch {
		case len(st.servers) > 0 && !sameServers(used, st.servers):
			return fmt.Sprintf("it uses the DNS servers %s, not %s", joinAnd(used), joinAnd(st.servers)), nil
		case len(st.servers) == 0 && len(used) == 0:
			return "it uses no DNS server yet", nil
		}
		return "", nil
	}, func(context.Context) error { return nil })
}

// Check reads the DNS servers back and records the machine's settings, so
// the next read finds what Lanvoy itself changed.
func (st *resolversStep) Check(ctx context.Context) error {
	used, err := st.inEffect(ctx)
	if err != nil {
		return err
	}
	if len(st.servers) > 0 && !sameServers(used, st.servers) {
		return fmt.Errorf("%s uses the DNS servers %s, not %s", st.m.HostName, joinAnd(used), joinAnd(st.servers))
	}
	facts, err := st.s.readNow(ctx, st.m)
	if err != nil || facts.Settings == nil {
		return err
	}
	return st.s.recordSettings(ctx, st.m, facts.Settings)
}
