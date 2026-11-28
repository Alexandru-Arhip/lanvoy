//go:build lab

package machines

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// labNetworkBack takes away what the test set up by hand on a machine.
const labNetworkBack = `sudo sh -c 'ip addr flush dev enp6s0 2>/dev/null; ip link set enp6s0 down 2>/dev/null; DEBIAN_FRONTEND=noninteractive apt-get -q -y purge --auto-remove lldpd >/dev/null 2>&1; true'`

// TestLabMachineNetworks reads the networks of the Debian, Ubuntu and
// Proxmox lab machines, finds an address added by hand as an outside change,
// reads the switch port LLDP reports, with lab-3 standing in for a switch,
// and flags an assignment to an interface lab-1 does not have.
func TestLabMachineNetworks(t *testing.T) {
	svc, engine, grace, given := labFixture(t)
	svc.UseFlags(flags.New(svc.db))
	ctx := t.Context()
	// lab-pve's network is as Proxmox's installer leaves it: its address on
	// the bridge vmbr0, its card in it, set up by ifupdown2.
	lab := []struct{ name, address, tool, main string }{
		{"lab-1", "192.168.150.11", "netplan", "enp1s0"},
		{"lab-3", "192.168.150.15", "netplan", "enp1s0"},
		{"lab-pve", "192.168.150.14", "ifupdown2", "vmbr0"},
	}
	byHand := func(address, script string) {
		t.Helper()
		session, err := (sshconn.Client{}).Dial(context.WithoutCancel(ctx), address, "debian", given.auth(), nil)
		if err != nil {
			t.Fatalf("sign in to %s as debian: %v", address, err)
		}
		defer func() { _ = session.Close() }()
		if out, err := session.Run(context.WithoutCancel(ctx), script, nil); err != nil {
			t.Fatalf("%s on %s: %v %s", script, address, err, out)
		}
	}
	ids := map[string]int64{}
	for _, l := range lab {
		t.Cleanup(func() {
			session, err := (sshconn.Client{}).Dial(context.Background(), l.address, "debian", given.auth(), nil)
			if err == nil {
				_, _ = session.Run(context.Background(), labNetworkBack, nil)
				_ = session.Close()
			}
		})
		ids[l.name] = labConnectOn(t, svc, engine, grace, given, l.address).ID
	}
	network := func(name string) *Network {
		t.Helper()
		m, err := svc.Machine(ctx, ids[name])
		if err != nil || m.Network == nil {
			t.Fatalf("the network of %s: %v", name, err)
		}
		return m.Network
	}
	iface := func(n *Network, name string) Interface {
		for _, i := range n.Interfaces {
			if i.Name == name {
				return i
			}
		}
		return Interface{}
	}

	// Each machine's network as connecting read it.
	for _, l := range lab {
		n := network(l.name)
		main, a, b := iface(n, l.main), iface(n, "enp6s0"), iface(n, "enp7s0")
		if n.Tool != l.tool || !slices.Equal(main.Addresses, []string{l.address + "/24"}) || !main.Up || !main.Carrier {
			t.Errorf("%s: tool %s, main interface %+v", l.name, n.Tool, main)
		}
		if card := iface(n, "enp1s0"); l.main != "enp1s0" && card.Master != l.main {
			t.Errorf("%s: its card is %+v, want it in %s", l.name, card, l.main)
		}
		if a.Kind != "ethernet" || b.Kind != "ethernet" || len(a.Addresses)+len(b.Addresses) != 0 {
			t.Errorf("%s: the data cards are %+v and %+v, want two unconfigured cards", l.name, a, b)
		}
		if !slices.ContainsFunc(n.Routes, func(r Route) bool { return r.Destination == "default" && r.Gateway == "192.168.150.1" }) {
			t.Errorf("%s has the routes %+v, want the default one through the lab's gateway", l.name, n.Routes)
		}
		if !slices.ContainsFunc(n.Neighbors, func(nb Neighbor) bool { return nb.Address == "192.168.150.1" }) {
			t.Errorf("%s has the neighbors %+v, want the lab's gateway among them", l.name, n.Neighbors)
		}
	}

	// By hand: an address on lab-1's first data card, and lldpd on lab-1 and
	// lab-3, whose first data cards face each other. A Linux bridge does not
	// forward LLDP's reserved address, so they speak CDP, which lldpd reports
	// the same way.
	byHand(lab[0].address, "sudo sh -c 'ip addr add 10.99.0.1/24 dev enp6s0 && ip link set enp6s0 up'")
	byHand(lab[1].address, "sudo ip link set enp6s0 up")
	for _, l := range lab[:2] {
		byHand(l.address, `sudo sh -c 'apt-get -q update >/dev/null && DEBIAN_FRONTEND=noninteractive apt-get -q -y install lldpd >/dev/null && echo DAEMON_ARGS=\"-cc\" > /etc/default/lldpd && systemctl restart lldpd'`)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for {
		session, err := (sshconn.Client{}).Dial(ctx, lab[0].address, "debian", given.auth(), nil)
		if err != nil {
			t.Fatalf("sign in to lab-1: %v", err)
		}
		_, _ = session.Run(ctx, "sudo lldpcli update", nil)
		out, _ := session.Run(ctx, "sudo lldpcli show neighbors ports enp6s0", nil)
		_ = session.Close()
		if strings.Contains(string(out), "lab-3") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("lab-1 hears no LLDP from lab-3 within 2 minutes:\n%s", out)
		}
		time.Sleep(5 * time.Second)
	}
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatalf("observe: %v", err)
	}
	var change string
	if err := svc.db.QueryRow(ctx, "SELECT before || ' → ' || after FROM history.outside_changes WHERE machine_id = $1 AND fact = 'interface enp6s0'",
		ids["lab-1"]).Scan(&change); err != nil || change != "ethernet, down → ethernet, up, 10.99.0.1/24" {
		t.Errorf("lab-1 records the change to enp6s0 as %q, %v", change, err)
	}
	if got := iface(network("lab-1"), "enp6s0").Switch; !strings.Contains(got, "lab-3") {
		t.Errorf("lab-1's enp6s0 is plugged into %q, want lab-3, as LLDP reports it", got)
	}

	// An assignment to an interface lab-1 does not have is flagged, until
	// the plan names the right one.
	var subnet int64
	if err := svc.db.QueryRow(ctx, "INSERT INTO facts.subnets (network, gateway) VALUES ('192.168.150.0/24', '192.168.150.1') RETURNING id").Scan(&subnet); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Exec(ctx, "INSERT INTO facts.assignments (address, subnet, machine_id, interface) VALUES ('192.168.150.11', $1, $2, 'eth0')", subnet, ids["lab-1"]); err != nil {
		t.Fatal(err)
	}
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatalf("observe: %v", err)
	}
	list, _ := flags.New(svc.db).List(ctx)
	if !slices.ContainsFunc(list, func(f flags.Flag) bool {
		return strings.Contains(f.Message, "192.168.150.11 to eth0, which lab-1 does not have")
	}) {
		t.Errorf("no flag for the assignment to eth0 in %+v", list)
	}
	if _, err := svc.db.Exec(ctx, "UPDATE facts.assignments SET interface = 'enp1s0'"); err != nil {
		t.Fatal(err)
	}
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatalf("observe: %v", err)
	}
	list, _ = flags.New(svc.db).List(ctx)
	if slices.ContainsFunc(list, func(f flags.Flag) bool { return strings.Contains(f.Message, "address plan") }) {
		t.Errorf("the flag stays: %+v", list)
	}
}
