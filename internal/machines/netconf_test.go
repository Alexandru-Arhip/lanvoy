package machines

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// pretendNetconf is what netconf.sh keeps on a pretend machine, and how the
// machine takes new settings.
type pretendNetconf struct {
	tool         string         // netplan when empty.
	applied      []NetInterface // Lanvoy's interfaces, as the machine runs them.
	previous     []NetInterface
	resolvers    *Resolvers // The DNS servers Lanvoy set.
	resolvconf   bool       // Lanvoy wrote them in /etc/resolv.conf.
	previousDNS  *Resolvers
	ownServers   []string // The DNS servers the machine has of its own, such as DHCP's.
	file         string   // ifupdown2's file.
	previousFile string
	config       string // The settings last written.
	pending      bool
	reverted     bool
	cutOff       bool                // The next settings cut Lanvoy off.
	dropCard     string              // A card that does not join its bond.
	cards        map[string]string   // How netplan sets cards up: dhcp4|dhcp6|addresses.
	ports        map[string][]string // Ports beside Lanvoy's on a bridge, such as a guest's.
	guests       map[string][]string
	timer        *time.Timer
}

func (n *pretendNetconf) toolName() string {
	if n.tool == "" {
		return "netplan"
	}
	return n.tool
}

func decodeArg(arg string) string {
	if arg == "-" {
		return ""
	}
	text, _ := base64.StdEncoding.DecodeString(arg)
	return string(text)
}

// netconfRun answers netconf.sh, as the machine's own would.
func (p *pretendMachine) netconfRun(args []string) ([]byte, error) {
	n := &p.netconf
	switch args[0] {
	case "state":
		out := fmt.Appendf(nil, "tool=%s\n", n.toolName())
		if n.pending {
			out = append(out, "pending=yes\n"...)
		}
		if n.reverted {
			out = append(out, "reverted=1\n"...)
		}
		if len(n.applied) > 0 {
			j, _ := json.Marshal(n.applied)
			out = fmt.Appendf(out, "lanvoy=%s\n", base64.StdEncoding.EncodeToString(j))
		}
		if n.resolvers != nil {
			j, _ := json.Marshal(n.resolvers)
			out = fmt.Appendf(out, "resolvers=%s\n", base64.StdEncoding.EncodeToString(j))
		}
		if n.toolName() == "ifupdown2" {
			out = fmt.Appendf(out, "file=%s\n", base64.StdEncoding.EncodeToString([]byte(n.file)))
		}
		if n.toolName() == "netplan" {
			for _, card := range args[1:] {
				answer, ok := n.cards[card]
				if !ok {
					answer = "null|null|null"
				}
				out = fmt.Appendf(out, "card=%s|%s\n", card, answer)
			}
		}
		ports := maps.Clone(n.ports)
		if ports == nil {
			ports = map[string][]string{}
		}
		for _, i := range n.applied {
			if i.Kind == "bridge" && i.Port != "" {
				ports[i.Name] = append(ports[i.Name], i.Port)
			}
		}
		for _, bridge := range slices.Sorted(maps.Keys(ports)) {
			for _, port := range ports[bridge] {
				out = fmt.Appendf(out, "port=%s|%s\n", bridge, port)
			}
		}
		for bridge, guests := range n.guests {
			for _, g := range guests {
				out = fmt.Appendf(out, "guest=%s|%s\n", g, bridge)
			}
		}
		return append(out, "state_read=yes\n"...), nil
	case "apply":
		if n.pending {
			return []byte("an earlier network change waits for its timer\n"), errors.New("exit status 3")
		}
		seconds, _ := strconv.Atoi(args[1])
		n.previous, n.previousFile, n.previousDNS = n.applied, n.file, n.resolvers
		n.resolvers = nil
		if text := decodeArg(args[9]); text != "" {
			_ = json.Unmarshal([]byte(text), &n.resolvers)
		}
		n.config = decodeArg(args[3])
		if args[2] == "ifupdown2" {
			n.file = n.config
		}
		n.applied = nil
		if text := decodeArg(args[4]); text != "" {
			_ = json.Unmarshal([]byte(text), &n.applied)
		}
		n.pending, n.reverted = true, false
		if n.cutOff {
			n.cutOff = false
			p.answers = false
		}
		n.timer = time.AfterFunc(time.Duration(seconds)*time.Second, func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			if n.pending {
				n.restore()
			}
			p.answers = true
		})
		return []byte("applied=yes\n"), nil
	case "confirm":
		if n.timer != nil {
			n.timer.Stop()
		}
		n.pending = false
		return []byte("confirmed=yes\n"), nil
	case "restore":
		if n.timer != nil {
			n.timer.Stop()
		}
		if n.pending {
			n.restore()
		}
		return []byte("restored=yes\n"), nil
	case "resolvconf":
		n.resolvers, n.resolvconf = nil, true
		if text := decodeArg(args[2]); text != "" {
			_ = json.Unmarshal([]byte(text), &n.resolvers)
		}
		return []byte("resolvconf=yes\n"), nil
	}
	return nil, fmt.Errorf("no such mode %s", args[0])
}

func (n *pretendNetconf) restore() {
	n.applied, n.file, n.resolvers = n.previous, n.previousFile, n.previousDNS
	n.pending, n.reverted = false, true
}

// resolversOutput writes the DNS server lines of a read: Lanvoy's, or the
// machine's own.
func (p *pretendMachine) resolversOutput() []byte {
	n := &p.netconf
	used := n.ownServers
	if used == nil {
		used = []string{"192.168.150.1"}
	}
	out := []byte{}
	if n.resolvers != nil {
		used = n.resolvers.Servers
		j, _ := json.Marshal(n.resolvers)
		out = fmt.Appendf(out, "resolvers_lanvoy=%s\n", j)
	}
	return fmt.Appendf(out, "resolvers=%s\n", strings.Join(used, " "))
}

// networkOutput writes the network lines of a read: the machine's own
// network with Lanvoy's interfaces on it.
func (p *pretendMachine) networkOutput() []byte {
	n := &p.netconf
	links := make([]map[string]any, 0, len(p.network.links))
	for _, l := range p.network.links {
		links = append(links, maps.Clone(l))
	}
	addrs := make([]map[string]any, 0, len(p.network.addrs))
	moved := map[string]string{}
	for _, i := range n.applied {
		if i.Moved != nil {
			moved[i.Moved.Card] = i.Name
		}
	}
	for _, a := range p.network.addrs {
		a = maps.Clone(a)
		if to, ok := moved[a["ifname"].(string)]; ok {
			a["ifname"] = to
		}
		addrs = append(addrs, a)
	}
	for _, i := range n.applied {
		l := link(i.Name, i.Kind, true, map[string]any{"address": "52:54:00:00:01:00"})
		if i.Kind == "vlan" {
			l["link"] = i.Parent
			l["linkinfo"] = map[string]any{"info_kind": "vlan", "info_data": map[string]any{"id": i.VLAN}}
		}
		links = append(links, l)
		for _, member := range i.uses() {
			if i.Kind == "vlan" || member == n.dropCard {
				continue
			}
			for _, card := range links {
				if card["ifname"] == member {
					card["master"] = i.Name
				}
			}
		}
		if i.Address != "" {
			prefix := netip.MustParsePrefix(i.Address)
			addrs = append(addrs, map[string]any{"ifname": i.Name, "addr_info": []map[string]any{{"family": "inet", "local": prefix.Addr().String(), "prefixlen": prefix.Bits()}}})
		}
	}
	var out []byte
	for key, v := range map[string]any{"ip_link": links, "ip_addr": addrs, "ip_route": p.network.routes, "ip_neigh": p.network.neighbors} {
		j, _ := json.Marshal(v)
		out = fmt.Appendf(out, "%s=%s\n", key, j)
	}
	out = fmt.Appendf(out, "network_tool=%s\n", n.toolName())
	if len(n.applied) > 0 {
		j, _ := json.Marshal(n.applied)
		out = fmt.Appendf(out, "network_lanvoy=%s\n", j)
	}
	if p.network.lldp != "" {
		out = fmt.Appendf(out, "lldp=%s\n", p.network.lldp)
	}
	return append(out, "network_read=yes\n"...)
}

// fakeAddresses stands for the address plan.
type fakeAddresses struct {
	mu   sync.Mutex
	next netip.Addr
	// nextIn, where it holds a subnet, is the next address offered there,
	// in place of next.
	nextIn   map[int64]netip.Addr
	subnets  map[int64]fakeSubnet
	assigned map[netip.Addr]string // machine/interface
	log      []string
}

type fakeSubnet struct {
	network netip.Prefix
	vlan    int
	gateway netip.Addr
	dns     []netip.Addr
	domain  string
}

func newFakeAddresses() *fakeAddresses {
	return &fakeAddresses{
		next: netip.MustParseAddr("10.20.0.5"),
		subnets: map[int64]fakeSubnet{
			1: {network: netip.MustParsePrefix("10.20.0.0/24"), vlan: 20, gateway: netip.MustParseAddr("10.20.0.1")},
			2: {network: netip.MustParsePrefix("192.168.150.0/24")},
			// Lanvoy's own, where machines in tests take their addresses
			// without a gateway.
			3: {network: netip.MustParsePrefix("127.0.0.0/8"), dns: []netip.Addr{netip.MustParseAddr("127.0.0.53")}, domain: "lab.example"},
		},
		assigned: map[netip.Addr]string{},
	}
}

func (a *fakeAddresses) SubnetForNetwork(_ context.Context, id int64) (netip.Prefix, int, error) {
	sn, ok := a.subnets[id]
	if !ok {
		return netip.Prefix{}, 0, errors.New("the address plan has no such part")
	}
	return sn.network, sn.vlan, nil
}

func (a *fakeAddresses) SubnetFor(_ context.Context, id int64) (SubnetFacts, error) {
	sn, ok := a.subnets[id]
	if !ok {
		return SubnetFacts{}, errors.New("the address plan has no such part")
	}
	return SubnetFacts{Network: sn.network, Gateway: sn.gateway, DNSServers: sn.dns, Domain: sn.domain, VLAN: sn.vlan}, nil
}

func (a *fakeAddresses) Offer(_ context.Context, subnet int64, _ ...netip.Addr) (netip.Addr, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if next, ok := a.nextIn[subnet]; ok {
		a.nextIn[subnet] = next.Next()
		return next, nil
	}
	next := a.next
	a.next = a.next.Next()
	return next, nil
}

func (a *fakeAddresses) Usable(_ context.Context, address netip.Addr, machine int64, iface string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if owner, ok := a.assigned[address]; ok && owner != fmt.Sprintf("%d/%s", machine, iface) {
		return fmt.Errorf("%s is assigned already", address)
	}
	return nil
}

func (a *fakeAddresses) Give(_ context.Context, _ int64, address netip.Addr, machine int64, iface string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.assigned[address] = fmt.Sprintf("%d/%s", machine, iface)
	a.log = append(a.log, fmt.Sprintf("give %s to %s", address, iface))
	return nil
}

func (a *fakeAddresses) TakeBack(_ context.Context, _ int64, address netip.Addr, _ int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.assigned, address)
	a.log = append(a.log, "take back "+address.String())
	return nil
}

func (a *fakeAddresses) Follow(_ context.Context, _, machine int64, from, to string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for address, owner := range a.assigned {
		if owner == fmt.Sprintf("%d/%s", machine, from) {
			a.assigned[address] = fmt.Sprintf("%d/%s", machine, to)
		}
	}
	a.log = append(a.log, fmt.Sprintf("follow %s to %s", from, to))
	return nil
}

func (a *fakeAddresses) TakeBackAll(_ context.Context, _, machine int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for address, owner := range a.assigned {
		if strings.HasPrefix(owner, fmt.Sprintf("%d/", machine)) {
			delete(a.assigned, address)
			a.log = append(a.log, "take back "+address.String())
		}
	}
	return nil
}

func (a *fakeAddresses) Hold(_ context.Context, _ int64, address netip.Addr, holder, _ string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.assigned[address]; ok {
		return fmt.Errorf("%s is assigned already", address)
	}
	a.assigned[address] = "device " + holder
	a.log = append(a.log, fmt.Sprintf("hold %s for %s", address, holder))
	return nil
}

func (a *fakeAddresses) Release(_ context.Context, _ int64, address netip.Addr, holder string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.assigned[address] == "device "+holder {
		delete(a.assigned, address)
		a.log = append(a.log, fmt.Sprintf("release %s from %s", address, holder))
	}
	return nil
}

func (a *fakeAddresses) Holds(_ context.Context, address netip.Addr, holder string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.assigned[address] == "device "+holder, nil
}

func (a *fakeAddresses) Hand(_ context.Context, _ int64, address netip.Addr, holder string, machine int64, iface string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.assigned[address] != "device "+holder {
		return fmt.Errorf("%s is no longer held for %s", address, holder)
	}
	a.assigned[address] = fmt.Sprintf("%d/%s", machine, iface)
	a.log = append(a.log, fmt.Sprintf("hand %s to %s", address, iface))
	return nil
}

func (a *fakeAddresses) entries() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.log)
}

// withDataCards gives lab-1 two free cards, shortens the network timer and
// sets up the plan; it returns lab-1, adopted.
func (f *fixture) withDataCards(t *testing.T) (Machine, *fakeAddresses) {
	t.Helper()
	f.lab1.network.links = append(f.lab1.network.links,
		link("enp6s0", "", false, map[string]any{"address": "52:54:00:00:00:06"}),
		link("enp7s0", "", false, map[string]any{"address": "52:54:00:00:00:07"}))
	s := f.machines
	s.netTimer, s.netSettle, s.netMargin, s.netGrace, s.netPoll, s.netTry = 2*time.Second, 0, 500*time.Millisecond, 2*time.Second, 20*time.Millisecond, time.Second
	plan := newFakeAddresses()
	s.UseAddresses(plan)
	m, _ := f.adopted(t)
	return m, plan
}

func dataSet(bridge string) []InterfaceSpec {
	return []InterfaceSpec{
		{Kind: "bond", Name: "bond0", Cards: []string{"enp6s0", "enp7s0"}},
		{Kind: "bridge", Name: bridge, Port: "bond0"},
		{Kind: "vlan", Name: bridge + ".20", Parent: bridge, VLAN: 20, Subnet: 1},
	}
}

func TestANetworkChangeSetsUpABondABridgeAndAVLANInterfaceUnderTheTimer(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, plan := f.withDataCards(t)
	ctx := t.Context()
	params, err := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, dataSet("br0"))
	if err != nil {
		t.Fatalf("the parameters: %v", err)
	}
	if got := params.After[2].Address; got != "10.20.0.5/24" {
		t.Errorf("the VLAN interface gets %q, want the plan's next free address", got)
	}
	p, err := f.engine.Preview(ctx, f.grace, ConfigureNetworkKind, params)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	want := "On lab-1, under a 2-second timer: set up bond bond0 of enp6s0 and enp7s0, active-backup; bridge br0 over bond0; VLAN interface br0.20, VLAN 20 on br0, with 10.20.0.5/24"
	if step := p.Steps[0]; step.Name != want || !step.Effects.Reverts || !step.Effects.Undoable || len(p.ApprovalReasons) != 0 {
		t.Fatalf("the preview: %q %+v, approval %q", step.Name, step.Effects, p.ApprovalReasons)
	}
	report, err := f.engine.Start(ctx, p.ChangeID, f.grace)
	if err != nil || report.State != changes.Succeeded {
		t.Fatalf("set up: %s, %v %+v", report.State, err, report.Steps)
	}
	if !report.Steps[0].Effects.Reverts {
		t.Error("the report, read from the record, no longer marks the step as reverting on its own")
	}
	f.lab1.mu.Lock()
	config, pending, applied := f.lab1.netconf.config, f.lab1.netconf.pending, f.lab1.netconf.applied
	f.lab1.mu.Unlock()
	if pending || !sameInterfaces(applied, params.After) {
		t.Errorf("the machine keeps %+v, pending %v", applied, pending)
	}
	for _, line := range []string{"    enp6s0: {}", "      interfaces: [enp6s0, enp7s0]", "        primary: enp6s0", "      interfaces: [bond0]", "      id: 20\n      link: br0", `      addresses: ["10.20.0.5/24"]`} {
		if !strings.Contains(config, line) {
			t.Errorf("netplan's file lacks %q:\n%s", line, config)
		}
	}
	if got := plan.entries(); !slices.Equal(got, []string{"give 10.20.0.5 to br0.20"}) {
		t.Errorf("the plan's edits: %q", got)
	}
	f.observeOnce(t)
	if got := f.outsideChanges(t, m.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own interfaces show as outside changes: %q", got)
	}
	if lanvoy := f.machine(t, m.ID).Network.Lanvoy; !sameInterfaces(lanvoy, params.After) {
		t.Errorf("the record shows Lanvoy's interfaces as %+v", lanvoy)
	}

	// Undoing removes them again, giving the address back.
	report = f.undo(t, p.ChangeID)
	if !strings.Contains(report.Steps[0].Name, "remove br0.20, giving back 10.20.0.5/24; br0; bond0") {
		t.Errorf("the undo: %q", report.Steps[0].Name)
	}
	f.lab1.mu.Lock()
	applied, config = f.lab1.netconf.applied, f.lab1.netconf.config
	f.lab1.mu.Unlock()
	if len(applied) != 0 || config != "" {
		t.Errorf("after the undo the machine keeps %+v and netplan's file %q", applied, config)
	}
	if got := plan.entries(); got[len(got)-1] != "take back 10.20.0.5" {
		t.Errorf("the plan's edits: %q", got)
	}
}

func TestANetworkChangeThatCutsLanvoyOffRevertsOnItsOwn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, plan := f.withDataCards(t)
	ctx := t.Context()
	f.lab1.netconf.cards = map[string]string{"eth0": "true|true|null"}
	params, err := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, []InterfaceSpec{{Kind: "bond", Name: "bond0", Cards: []string{"enp6s0", "eth0"}}})
	if err != nil {
		t.Fatalf("the parameters: %v", err)
	}
	moved := params.After[0].Moved
	if moved == nil || moved.Card != "eth0" || !moved.DHCP4 || !slices.Equal(moved.Addresses, []string{"192.168.150.11/24"}) {
		t.Fatalf("the bond takes %+v", moved)
	}
	p, err := f.engine.Preview(ctx, f.grace, ConfigureNetworkKind, params)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if !slices.Contains(p.Steps[0].Effects.Stops, "192.168.150.11/24 on lab-1 eth0, while it moves to bond0") || len(p.ApprovalReasons) == 0 {
		t.Fatalf("moving an address: %+v, approval %q", p.Steps[0].Effects, p.ApprovalReasons)
	}
	if err := f.engine.Approve(ctx, p.ChangeID, f.grace, "123456", "the move"); err != nil {
		t.Fatal(err)
	}
	f.lab1.mu.Lock()
	f.lab1.netconf.cutOff = true
	f.lab1.mu.Unlock()
	report, err := f.engine.Start(ctx, p.ChangeID, f.grace)
	if err != nil {
		t.Fatal(err)
	}
	if report.State != changes.Failed || report.Steps[0].Reason != "Lanvoy could not reach lab-1 on its new network settings within 2 seconds, so the machine restored its previous ones on its own" {
		t.Fatalf("the cut-off: %s, %q", report.State, report.Steps[0].Reason)
	}
	f.lab1.mu.Lock()
	applied, reverted := f.lab1.netconf.applied, f.lab1.netconf.reverted
	f.lab1.mu.Unlock()
	if len(applied) != 0 || !reverted {
		t.Errorf("the machine keeps %+v, reverted %v", applied, reverted)
	}
	if got := plan.entries(); !slices.Equal(got, []string{"follow eth0 to bond0", "follow bond0 to eth0"}) {
		t.Errorf("the plan's edits: %q; want the assignment back on eth0", got)
	}
}

func TestANetworkChangeTheMachineDoesNotTakeAsWrittenIsRestored(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, plan := f.withDataCards(t)
	ctx := t.Context()
	f.lab1.netconf.dropCard = "enp7s0"
	params, err := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, dataSet("br0"))
	if err != nil {
		t.Fatal(err)
	}
	report := f.run(t, ConfigureNetworkKind, params)
	if report.State != changes.Failed || report.Steps[0].Reason != "lab-1 did not take its new network settings as written: enp7s0 is not in bond0; Lanvoy restored the previous ones" {
		t.Fatalf("a card that does not join: %s, %q", report.State, report.Steps[0].Reason)
	}
	f.lab1.mu.Lock()
	applied := f.lab1.netconf.applied
	f.lab1.mu.Unlock()
	if len(applied) != 0 {
		t.Errorf("the machine keeps %+v", applied)
	}
	if got := plan.entries(); !slices.Equal(got, []string{"give 10.20.0.5 to br0.20", "take back 10.20.0.5"}) {
		t.Errorf("the plan's edits: %q", got)
	}
}

func TestNothingIsRemovedWhileSomethingUsesIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, _ := f.withDataCards(t)
	ctx := t.Context()
	params, err := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, dataSet("br0"))
	if err != nil {
		t.Fatal(err)
	}
	if report := f.run(t, ConfigureNetworkKind, params); report.State != changes.Succeeded {
		t.Fatalf("set up: %s %+v", report.State, report.Steps)
	}
	removal := func(names ...string) error {
		params, err := f.machines.NetworkRemovalParametersFor(ctx, m.ID, f.grace, names)
		if err != nil {
			return err
		}
		_, err = f.engine.Preview(ctx, f.grace, RemoveNetworkKind, params)
		return err
	}
	if err := removal("bond0"); err == nil || !strings.Contains(err.Error(), "br0 is built on bond0; remove it too, or first") {
		t.Errorf("removing a bond a bridge is built on: %v", err)
	}
	if err := removal("eth0"); err == nil || !strings.Contains(err.Error(), "Lanvoy did not set up eth0 on lab-1") {
		t.Errorf("removing what Lanvoy did not set up: %v", err)
	}
	f.lab1.mu.Lock()
	f.lab1.netconf.ports = map[string][]string{"br0": {"tap101i0"}}
	f.lab1.mu.Unlock()
	if err := removal("br0.20", "br0", "bond0"); err == nil || !strings.Contains(err.Error(), "tap101i0 is on the bridge br0, such as a guest's; move it off first") {
		t.Errorf("removing a bridge a guest is on: %v", err)
	}
	f.lab1.mu.Lock()
	f.lab1.netconf.ports = nil
	f.lab1.netconf.guests = map[string][]string{"br0": {"101"}}
	f.lab1.mu.Unlock()
	if err := removal("br0.20", "br0", "bond0"); err == nil || !strings.Contains(err.Error(), "the guests 101 name the bridge br0 in their settings; move them off it first") {
		t.Errorf("removing a bridge a guest names: %v", err)
	}
	f.lab1.mu.Lock()
	f.lab1.netconf.guests = nil
	f.lab1.mu.Unlock()
	params, err = f.machines.NetworkRemovalParametersFor(ctx, m.ID, f.grace, []string{"br0.20", "br0", "bond0"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.engine.Preview(ctx, f.grace, RemoveNetworkKind, params)
	if err != nil || !slices.Contains(p.Steps[0].Effects.Stops, "10.20.0.5/24 on lab-1 br0.20") || len(p.ApprovalReasons) == 0 {
		t.Fatalf("removing an address needs approval: %+v, %q, %v", p.Steps, p.ApprovalReasons, err)
	}
}

func TestNetworkChangesNeedNetplanOrIfupdown2AndNoChangeWaiting(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, _ := f.withDataCards(t)
	ctx := t.Context()
	f.lab1.netconf.tool = "NetworkManager"
	if _, err := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, dataSet("br0")); err == nil ||
		!strings.Contains(err.Error(), "lab-1 sets its network up with NetworkManager; Lanvoy changes networks set up with netplan or ifupdown2") {
		t.Errorf("a machine NetworkManager sets up: %v", err)
	}
	f.lab1.netconf.tool, f.lab1.netconf.pending = "", true
	if _, err := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, dataSet("br0")); err == nil || !strings.Contains(err.Error(), "waits for its timer") {
		t.Errorf("a machine whose last change waits for its timer: %v", err)
	}
	f.lab1.netconf.pending = false
	f.lab1.netconf.cards = map[string]string{"eth0": "null|null|[\"192.168.150.11/24\"]"}
	if _, err := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, []InterfaceSpec{{Kind: "bridge", Name: "br0", Port: "eth0"}}); err == nil ||
		!strings.Contains(err.Error(), "eth0's addresses are set in a netplan file of another's, which Lanvoy does not edit") {
		t.Errorf("a card with static addresses in another's file: %v", err)
	}
	if _, err := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, []InterfaceSpec{{Kind: "vlan", Name: "enp6s0.30", Parent: "enp6s0", VLAN: 30, Subnet: 1}}); err == nil ||
		!strings.Contains(err.Error(), "enp6s0.30 is on VLAN 30, and 10.20.0.0/24 on VLAN 20; choose a subnet of VLAN 30") {
		t.Errorf("another VLAN's address on a VLAN interface: %v", err)
	}
	if _, err := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, []InterfaceSpec{{Kind: "bond", Name: "bond0", Cards: []string{"enp6s0"}, Subnet: 1}}); err == nil ||
		!strings.Contains(err.Error(), "bond0 carries untagged traffic, and 10.20.0.0/24 is on VLAN 20") {
		t.Errorf("a VLAN's address on a bond: %v", err)
	}
	if _, err := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, []InterfaceSpec{{Kind: "bond", Name: "bond0", Cards: []string{"enp9s0"}}}); err != nil {
		t.Fatalf("the parameters of a bond of a missing card: %v", err)
	} else if params, _ := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, []InterfaceSpec{{Kind: "bond", Name: "bond0", Cards: []string{"enp9s0"}}}); true {
		if _, err := f.engine.Preview(ctx, f.grace, ConfigureNetworkKind, params); err == nil || !strings.Contains(err.Error(), "lab-1 has no interface enp9s0 for bond0") {
			t.Errorf("a bond of a missing card: %v", err)
		}
	}
}

func TestIfupdown2sFileKeepsWhatLanvoyDidNotWrite(t *testing.T) {
	t.Parallel()
	file := `auto lo
iface lo inet loopback

iface enp1s0 inet manual

auto enp2s0
iface enp2s0 inet static
	address 10.1.0.5/24
	gateway 10.1.0.1
#storage

auto vmbr0
iface vmbr0 inet static
	address 192.168.150.14/24
	gateway 192.168.150.1
	bridge-ports enp1s0
	bridge-stp off
	bridge-fd 0

auto bond0
iface bond0 inet manual
	bond-slaves enp6s0
	bond-miimon 100
	bond-mode active-backup
	bond-primary enp6s0
#Set up by Lanvoy

source /etc/network/interfaces.d/*
`
	moved := &MovedCard{Card: "enp2s0", MAC: "52:54:00:00:00:02", Addresses: []string{"10.1.0.5/24"}, Method: "static", Options: []string{"address 10.1.0.5/24", "gateway 10.1.0.1"}}
	before := []NetInterface{{Kind: "bond", Name: "bond0", Cards: []string{"enp6s0"}, Mode: "active-backup"}}
	after := []NetInterface{
		{Kind: "bond", Name: "bond1", Cards: []string{"enp2s0", "enp7s0"}, Mode: "802.3ad", Moved: moved},
		{Kind: "vlan", Name: "data20", Parent: "bond1", VLAN: 20, Address: "10.20.0.5/24"},
	}
	got := renderIfupdown2(file, before, after)
	want := `auto lo
iface lo inet loopback

iface enp1s0 inet manual

auto enp2s0
iface enp2s0 inet manual
#storage

auto vmbr0
iface vmbr0 inet static
	address 192.168.150.14/24
	gateway 192.168.150.1
	bridge-ports enp1s0
	bridge-stp off
	bridge-fd 0

auto bond1
iface bond1 inet static
	address 10.1.0.5/24
	gateway 10.1.0.1
	hwaddress 52:54:00:00:00:02
	bond-slaves enp2s0 enp7s0
	bond-miimon 100
	bond-mode 802.3ad
#Set up by Lanvoy

auto data20
iface data20 inet static
	address 10.20.0.5/24
	vlan-raw-device bond1
	vlan-id 20
#Set up by Lanvoy

source /etc/network/interfaces.d/*
`
	if got != want {
		t.Errorf("ifupdown2's file:\n%s\nwant:\n%s", got, want)
	}
	// Removing the bond gives the card its stanza back.
	back := renderIfupdown2(got, after, nil)
	if !strings.Contains(back, "iface enp2s0 inet static\n\taddress 10.1.0.5/24\n\tgateway 10.1.0.1\n#storage") || strings.Contains(back, lanvoyComment) {
		t.Errorf("after removing:\n%s", back)
	}
}

func TestNetplansFileMovesACardsAddressesOntoTheBond(t *testing.T) {
	t.Parallel()
	got := renderNetplan([]NetInterface{{Kind: "bond", Name: "bond0", Cards: []string{"enp1s0", "enp6s0"}, Mode: "active-backup",
		Moved: &MovedCard{Card: "enp1s0", MAC: "52:54:00:4c:41:01", DHCP4: true, DHCP6: true}}},
		&Resolvers{Interface: "bond0", Servers: []string{"192.168.150.1", "9.9.9.9"}, DHCP4: true})
	want := `# Set up by Lanvoy, which writes this file whole.
network:
  version: 2
  ethernets:
    enp1s0:
      dhcp4: false
      dhcp6: false
    enp6s0: {}
  bonds:
    bond0:
      interfaces: [enp1s0, enp6s0]
      macaddress: "52:54:00:4c:41:01"
      dhcp4: true
      dhcp6: true
      dhcp4-overrides:
        use-dns: false
      nameservers:
        addresses: ["192.168.150.1", "9.9.9.9"]
      parameters:
        mode: active-backup
        mii-monitor-interval: 100
        primary: enp1s0
`
	if got != want {
		t.Errorf("netplan's file:\n%s\nwant:\n%s", got, want)
	}
	if renderNetplan(nil, nil) != "" {
		t.Error("no interfaces and no DNS servers leave a file")
	}
	// DNS servers alone go on the card holding the machine's address.
	got = renderNetplan(nil, &Resolvers{Interface: "enp1s0", Servers: []string{"192.168.150.1"}, DHCP4: true, DHCP6: true})
	if !strings.Contains(got, "  ethernets:\n    enp1s0:\n      dhcp4-overrides:\n        use-dns: false\n      dhcp6-overrides:\n        use-dns: false\n      nameservers:\n        addresses: [\"192.168.150.1\"]\n") {
		t.Errorf("netplan's file for DNS servers alone:\n%s", got)
	}
}
