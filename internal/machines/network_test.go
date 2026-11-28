package machines

import (
	"slices"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// busyNetwork is lab-1 with a bond, a VLAN interface, a guest's tap, Docker's
// bridge, and LLDP reporting eth0's switch port.
func busyNetwork(p *pretendMachine) {
	n := &p.network
	n.links = append(n.links,
		link("eth1", "", false, map[string]any{"master": "bond0"}),
		link("bond0", "bond", true, nil),
		link("eth0.42", "vlan", true, map[string]any{"link": "eth0", "linkinfo": map[string]any{"info_kind": "vlan", "info_data": map[string]any{"id": 42}}}),
		link("tap100i0", "tun", true, nil),
		link("docker0", "bridge", true, nil),
	)
	n.addrs = append(n.addrs,
		map[string]any{"ifname": "eth0.42", "addr_info": []map[string]any{{"family": "inet", "local": "10.42.0.11", "prefixlen": 24}}},
		map[string]any{"ifname": "docker0", "addr_info": []map[string]any{{"family": "inet", "local": "172.17.0.1", "prefixlen": 16}}},
	)
	n.routes = append(n.routes, map[string]any{"dst": "172.17.0.0/16", "dev": "docker0", "protocol": "boot"})
	n.lldp = `{"lldp": [{"interface": [{"name": "eth0", "chassis": [{"name": [{"value": "sw-1"}]}], "port": [{"id": [{"value": "gi1/0/12"}], "descr": [{"value": "Gi1/0/12"}]}]}]}]}`
}

func TestAMachinesNetworkIsReadWithoutWhatGuestsBring(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.lab1.setTo(busyNetwork)
	m := f.connected(t)
	n := f.machine(t, m.ID).Network
	if n == nil || n.Tool != "netplan" {
		t.Fatalf("the network: %+v", n)
	}
	var names []string
	for _, i := range n.Interfaces {
		names = append(names, i.Name+": "+i.text())
	}
	want := []string{"eth0: ethernet, up, 192.168.150.11/24", "eth1: ethernet, down, in bond0", "bond0: bond, up", "eth0.42: vlan, up, VLAN 42 on eth0, 10.42.0.11/24"}
	if !slices.Equal(names, want) {
		t.Errorf("the interfaces are %q, want %q", names, want)
	}
	if n.Interfaces[0].Switch != "sw-1 Gi1/0/12" || !n.Interfaces[0].Carrier {
		t.Errorf("eth0 is %+v, want its switch port from LLDP", n.Interfaces[0])
	}
	if len(n.Routes) != 1 || n.Routes[0].text() != "default via 192.168.150.1 on eth0" {
		t.Errorf("the routes are %+v, want the default one alone", n.Routes)
	}
	if len(n.Neighbors) != 1 || n.Neighbors[0].Address != "192.168.150.1" || n.Neighbors[0].State != "reachable" {
		t.Errorf("the neighbors are %+v", n.Neighbors)
	}
}

func TestANetworkChangedByHandIsAnOutsideChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)
	f.lab1.setTo(func(p *pretendMachine) {
		n := &p.network
		n.links = append(n.links, link("eth1", "", true, nil), link("tap101i0", "tun", true, nil))
		n.addrs = append(n.addrs, map[string]any{"ifname": "eth1", "addr_info": []map[string]any{{"family": "inet", "local": "10.99.0.1", "prefixlen": 24}}})
		n.routes = append(n.routes, map[string]any{"dst": "10.20.0.0/16", "gateway": "10.99.0.254", "dev": "eth1", "protocol": "static"})
		n.neighbors = append(n.neighbors, map[string]any{"dst": "192.168.150.50", "dev": "eth0", "lladdr": "52:54:00:aa:bb:cc", "state": []string{"STALE"}})
		// eth0 loses its carrier, as a cable does.
		n.links[1]["flags"] = []string{"BROADCAST", "MULTICAST", "UP"}
	})
	f.observeOnce(t)
	got := f.outsideChanges(t, m.ID)
	want := []string{
		"interface eth1: none → ethernet, up, 10.99.0.1/24",
		"routes: default via 192.168.150.1 on eth0 → 10.20.0.0/16 via 10.99.0.254 on eth1; default via 192.168.150.1 on eth0",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the outside changes are %q, want %q", got, want)
	}

	// eth1 goes, and its route with it.
	f.lab1.setTo(func(p *pretendMachine) {
		n := &p.network
		n.links = slices.DeleteFunc(n.links, func(l map[string]any) bool { return l["ifname"] == "eth1" })
		n.addrs = slices.DeleteFunc(n.addrs, func(a map[string]any) bool { return a["ifname"] == "eth1" })
		n.routes = slices.DeleteFunc(n.routes, func(r map[string]any) bool { return r["dev"] == "eth1" })
	})
	f.observeOnce(t)
	if got := f.outsideChanges(t, m.ID); len(got) != 4 || got[2] != "interface eth1: ethernet, up, 10.99.0.1/24 → none" {
		t.Errorf("after eth1 went, the outside changes are %q", got)
	}
}

func TestAnAssignmentToAnInterfaceTheMachineLacksIsFlagged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	m := f.connected(t)
	var subnet int64
	if err := f.db.Superuser.QueryRow(t.Context(), "INSERT INTO facts.subnets (network) VALUES ('192.168.150.0/24') RETURNING id").Scan(&subnet); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Superuser.Exec(t.Context(), "INSERT INTO facts.assignments (address, subnet, machine_id, interface) VALUES ('192.168.150.11', $1, $2, 'eth9')", subnet, m.ID); err != nil {
		t.Fatal(err)
	}
	f.observeOnce(t)
	if list := f.flagged(t); len(list) != 1 || !strings.Contains(list[0].Message, "192.168.150.11 to eth9, which lab-1 does not have") {
		t.Fatalf("the flags are %+v", list)
	}
	if _, err := f.db.Superuser.Exec(t.Context(), "UPDATE facts.assignments SET interface = 'eth0'"); err != nil {
		t.Fatal(err)
	}
	f.observeOnce(t)
	if list := f.flagged(t); len(list) != 0 {
		t.Errorf("the flag stays: %+v", list)
	}
}

func TestAReadRecordsTheAddressesItSees(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.connected(t)
	f.observeOnce(t)
	rows, err := f.db.Superuser.Query(t.Context(), "SELECT host(address) || ' ' || how FROM live.seen_addresses ORDER BY address")
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		seen = append(seen, s)
	}
	rows.Close()
	if !slices.Equal(seen, []string{"192.168.150.1 neighbor", "192.168.150.11 own"}) {
		t.Errorf("the read saw %q, want the gateway as a neighbor and lab-1's own address", seen)
	}
}

func TestARouteThroughAGatewayIsReadEvenWhenIfupdown2MarksItTheKernels(t *testing.T) {
	t.Parallel()
	n, err := parseNetwork(map[string]string{
		"ip_link":  `[{"ifname": "vmbr0", "flags": ["UP", "LOWER_UP"], "link_type": "ether", "linkinfo": {"info_kind": "bridge"}}]`,
		"ip_route": `[{"dst": "default", "gateway": "192.168.150.1", "dev": "vmbr0", "protocol": "kernel"}, {"dst": "192.168.150.0/24", "dev": "vmbr0", "protocol": "kernel"}]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Routes) != 1 || n.Routes[0].text() != "default via 192.168.150.1 on vmbr0" {
		t.Errorf("the routes are %+v, want the default one alone", n.Routes)
	}
}
