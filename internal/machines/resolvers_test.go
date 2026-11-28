package machines

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// fakeDNSChecks stands for the address plan's DNS checks.
type fakeDNSChecks struct {
	mu      sync.Mutex
	subnet  netip.Prefix
	servers []netip.Addr
	checked int
}

func (d *fakeDNSChecks) DNSRecords(_ context.Context, _ int64, hostName string, extra []netip.Addr) ([]string, error) {
	records := []string{strings.ToLower(hostName) + ".lab to 192.168.150.11, and back"}
	for _, a := range extra {
		records = append(records, strings.ToLower(hostName)+".data.lab to "+a.String()+", and back")
	}
	return records, nil
}

func (d *fakeDNSChecks) CheckMachineDNS(context.Context, int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.checked++
	return nil
}

func (d *fakeDNSChecks) SubnetServers(_ context.Context, address netip.Addr) (netip.Prefix, []netip.Addr, error) {
	if !d.subnet.Contains(address) {
		return netip.Prefix{}, nil, nil
	}
	return d.subnet, d.servers, nil
}

func (d *fakeDNSChecks) checks() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.checked
}

func labDNS() *fakeDNSChecks {
	return &fakeDNSChecks{
		subnet:  netip.MustParsePrefix("192.168.150.0/24"),
		servers: []netip.Addr{netip.MustParseAddr("192.168.150.1"), netip.MustParseAddr("9.9.9.9")},
	}
}

func TestAMachineTakesItsSubnetsDNSServersUnderTheTimerAndGivesThemBack(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, _ := f.withDataCards(t)
	f.machines.UseDNS(labDNS())
	f.lab1.netconf.cards = map[string]string{"eth0": "true|true|null|null"}
	ctx := t.Context()
	params, err := f.machines.ResolversParametersFor(ctx, []int64{m.ID}, true)
	if err != nil {
		t.Fatalf("the parameters: %v", err)
	}
	p, err := f.engine.Preview(ctx, f.grace, ResolversKind, params)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if step := p.Steps[0]; step.Name != "Give lab-1 the DNS servers 192.168.150.1 and 9.9.9.9, on eth0, under a 2-second timer" ||
		!step.Effects.Reverts || len(p.ApprovalReasons) != 0 {
		t.Fatalf("the preview: %q %+v, approval %q", step.Name, step.Effects, p.ApprovalReasons)
	}
	if report, err := f.engine.Start(ctx, p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("set: %s, %v %+v", report.State, err, report.Steps)
	}
	f.lab1.mu.Lock()
	config, resolvers := f.lab1.netconf.config, f.lab1.netconf.resolvers
	f.lab1.mu.Unlock()
	if resolvers == nil || resolvers.Interface != "eth0" || !resolvers.DHCP4 || !slices.Equal(resolvers.Servers, []string{"192.168.150.1", "9.9.9.9"}) {
		t.Errorf("the machine keeps %+v", resolvers)
	}
	if !strings.Contains(config, "    eth0:\n      dhcp4-overrides:\n        use-dns: false\n      dhcp6-overrides:\n        use-dns: false\n      nameservers:\n        addresses: [\"192.168.150.1\", \"9.9.9.9\"]\n") {
		t.Errorf("netplan's file:\n%s", config)
	}
	if s := f.machine(t, m.ID).Settings; s == nil || !slices.Equal(s.Resolvers, []string{"192.168.150.1", "9.9.9.9"}) || len(s.LanvoyResolvers) != 2 {
		t.Errorf("the record holds the settings %+v", s)
	}
	f.observeOnce(t)
	if got := f.outsideChanges(t, m.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own DNS servers show as outside changes: %q", got)
	}

	// A network change keeps them.
	network, err := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, []InterfaceSpec{{Kind: "bridge", Name: "br9", Port: "enp7s0"}})
	if err != nil {
		t.Fatal(err)
	}
	if report := f.run(t, ConfigureNetworkKind, network); report.State != changes.Succeeded {
		t.Fatalf("a network change: %s %+v", report.State, report.Steps)
	}
	f.lab1.mu.Lock()
	config, resolvers = f.lab1.netconf.config, f.lab1.netconf.resolvers
	f.lab1.mu.Unlock()
	if resolvers == nil || !strings.Contains(config, "nameservers:") || !strings.Contains(config, "br9:") {
		t.Errorf("after a network change the machine keeps %+v and netplan's file:\n%s", resolvers, config)
	}
	removal, err := f.machines.NetworkRemovalParametersFor(ctx, m.ID, f.grace, []string{"br9"})
	if err != nil {
		t.Fatal(err)
	}
	if report := f.run(t, RemoveNetworkKind, removal); report.State != changes.Succeeded {
		t.Fatalf("removing the bridge: %s %+v", report.State, report.Steps)
	}

	report := f.undo(t, p.ChangeID)
	if report.Steps[0].Name != "Give lab-1 back the DNS servers DHCP gives eth0, under a 2-second timer" {
		t.Errorf("the undo: %q", report.Steps[0].Name)
	}
	f.lab1.mu.Lock()
	config, resolvers = f.lab1.netconf.config, f.lab1.netconf.resolvers
	f.lab1.mu.Unlock()
	if resolvers != nil || config != "" {
		t.Errorf("after the undo the machine keeps %+v and netplan's file %q", resolvers, config)
	}
}

func TestProxmoxTakesItsDNSServersInResolvConf(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, _ := f.withDataCards(t)
	f.machines.UseDNS(labDNS())
	f.lab1.netconf.tool = "ifupdown2"
	params, err := f.machines.ResolversParametersFor(t.Context(), []int64{m.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.engine.Preview(t.Context(), f.grace, ResolversKind, params)
	if err != nil || p.Steps[0].Name != "Give lab-1 the DNS servers 192.168.150.1 and 9.9.9.9, in /etc/resolv.conf" || p.Steps[0].Effects.Reverts {
		t.Fatalf("the preview: %+v, %v", p.Steps, err)
	}
	if report := f.run(t, ResolversKind, params); report.State != changes.Succeeded {
		t.Fatalf("set: %s %+v", report.State, report.Steps)
	}
	f.lab1.mu.Lock()
	resolvers, resolvconf, timed := f.lab1.netconf.resolvers, f.lab1.netconf.resolvconf, f.lab1.netconf.timer != nil
	f.lab1.mu.Unlock()
	if resolvers == nil || !slices.Equal(resolvers.Servers, []string{"192.168.150.1", "9.9.9.9"}) || !resolvconf || timed {
		t.Errorf("the machine keeps %+v; written in /etc/resolv.conf %v; under the timer %v", resolvers, resolvconf, timed)
	}
}

func TestDNSServersComeFromTheMachinesSubnet(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, _ := f.withDataCards(t)
	ctx := t.Context()
	dns := labDNS()
	f.machines.UseDNS(dns)
	dns.subnet = netip.MustParsePrefix("10.20.0.0/24")
	if _, err := f.machines.ResolversParametersFor(ctx, []int64{m.ID}, true); err == nil || !strings.Contains(err.Error(), "lab-1's address 192.168.150.11 lies in none of the plan's subnets") {
		t.Errorf("a machine outside the plan: %v", err)
	}
	dns.subnet, dns.servers = netip.MustParsePrefix("192.168.150.0/24"), nil
	if _, err := f.machines.ResolversParametersFor(ctx, []int64{m.ID}, true); err == nil || !strings.Contains(err.Error(), "the plan names no DNS servers for 192.168.150.0/24") {
		t.Errorf("a subnet without DNS servers: %v", err)
	}
	dns.servers = labDNS().servers
	f.lab1.netconf.cards = map[string]string{"eth0": `true|true|null|["10.0.0.53"]`}
	params, err := f.machines.ResolversParametersFor(ctx, []int64{m.ID}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Preview(ctx, f.grace, ResolversKind, params); err == nil || !strings.Contains(err.Error(), "eth0's DNS servers are set in a netplan file of another's") {
		t.Errorf("DNS servers in another's netplan file: %v", err)
	}
	f.lab1.netconf.tool = "NetworkManager"
	if _, err := f.machines.ResolversParametersFor(ctx, []int64{m.ID}, true); err == nil || !strings.Contains(err.Error(), "sets its network up with NetworkManager") {
		t.Errorf("a machine NetworkManager sets up: %v", err)
	}
}

func TestDNSServersChangedByHandAreAnOutsideChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)
	f.lab1.mu.Lock()
	f.lab1.netconf.ownServers = []string{"10.0.0.53"}
	f.lab1.mu.Unlock()
	f.observeOnce(t)
	if got := f.outsideChanges(t, m.ID); !slices.Contains(got, "DNS resolvers: 192.168.150.1 → 10.0.0.53") {
		t.Errorf("the outside changes are %q", got)
	}
}

func TestRenamingAndGivingAnAddressEndByCheckingDNS(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, _ := f.withDataCards(t)
	dns := labDNS()
	f.machines.UseDNS(dns)
	ctx := t.Context()
	params, err := f.machines.RenameParametersFor(ctx, m.ID, "web-1")
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.engine.Preview(ctx, f.grace, RenameKind, params)
	if err != nil || len(p.Steps) != 2 || p.Steps[1].Name != "Check the DNS records web-1 needs: web-1.lab to 192.168.150.11, and back" || len(p.ApprovalReasons) != 0 {
		t.Fatalf("the rename's preview: %+v, %q, %v", p.Steps, p.ApprovalReasons, err)
	}
	if report, err := f.engine.Start(ctx, p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded || dns.checks() != 1 {
		t.Fatalf("rename: %s, %v, %d checks", report.State, err, dns.checks())
	}

	network, err := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, dataSet("br0"))
	if err != nil {
		t.Fatal(err)
	}
	p, err = f.engine.Preview(ctx, f.grace, ConfigureNetworkKind, network)
	if err != nil || len(p.Steps) != 2 || p.Steps[1].Name != "Check the DNS records web-1 needs: web-1.lab to 192.168.150.11, and back; web-1.data.lab to 10.20.0.5, and back" {
		t.Fatalf("the network change's preview: %+v, %v", p.Steps, err)
	}
	bridge, err := f.machines.ConfigureNetworkParametersFor(ctx, m.ID, f.grace, []InterfaceSpec{{Kind: "bridge", Name: "br9", Port: "enp7s0"}})
	if err != nil {
		t.Fatal(err)
	}
	if p, err := f.engine.Preview(ctx, f.grace, ConfigureNetworkKind, bridge); err != nil || len(p.Steps) != 1 {
		t.Errorf("a network change that gives no address checks DNS: %+v, %v", p.Steps, err)
	}
}
