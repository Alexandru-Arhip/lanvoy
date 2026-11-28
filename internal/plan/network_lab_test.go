//go:build lab

package plan

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/probe"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// networkBackScript puts a lab machine's network back as the lab made it,
// as root: what a run of TestLabNetworkChanges that stopped half way may
// leave. lab-pve's file is kept aside the first time, as the lab wrote it.
const networkBackScript = `set -u
systemctl disable --now lanvoy-network-restore.timer 2>/dev/null
rm -rf /var/lib/lanvoy/network
rm -f /etc/systemd/system/lanvoy-network-restore.service /etc/systemd/system/lanvoy-network-restore.timer
systemctl daemon-reload
rm -f /etc/pve/qemu-server/999.conf
ip link delete tap-lanvoy 2>/dev/null
for name in br0.20 vmbr1.20 br0 vmbr1 bond0; do ip link delete "$name" 2>/dev/null; done
if [ -f /etc/netplan/90-lanvoy.yaml ]; then rm -f /etc/netplan/90-lanvoy.yaml; netplan apply; fi
if command -v ifreload >/dev/null; then
  if [ -f /root/interfaces.lab ]; then cp /root/interfaces.lab /etc/network/interfaces; ifreload -a; else cp /etc/network/interfaces /root/interfaces.lab; fi
fi
ip link set enp6s0 down 2>/dev/null
ip link set enp7s0 down 2>/dev/null
true
`

// labRun runs a command on a lab machine as the lab's user.
func labRun(ctx context.Context, key []byte, address, command string, stdin []byte) ([]byte, error) {
	session, err := (sshconn.Client{}).Dial(ctx, address, "debian", sshconn.Auth{PrivateKey: key}, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = session.Close() }()
	return session.Run(ctx, command, stdin)
}

// TestLabNetworkChanges sets up bonds, bridges and VLAN interfaces on the
// lab's data network, as design/features/network.md describes: a change
// that cuts Lanvoy off lab-1 reverts on its own; lab-1, lab-3 and lab-pve
// each get a bond of their two data cards, a bridge over it and a VLAN
// interface with an address from the plan, over which lab-1 reaches lab-3;
// nothing is removed while a guest uses it, and removing gives the cards
// back.
func TestLabNetworkChanges(t *testing.T) {
	ctx := t.Context()
	key, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_ed25519"))
	if err != nil {
		t.Fatalf("read the lab's key; run make lab-up first: %v", err)
	}
	type host struct {
		name, address, bridge string
		id                    int64
		vlanAddress           netip.Prefix
	}
	hosts := []*host{
		{name: "lab-1", address: "192.168.150.11", bridge: "br0"},
		{name: "lab-3", address: "192.168.150.15", bridge: "br0"},
		{name: "lab-pve", address: "192.168.150.14", bridge: "vmbr1"},
	}
	back := func() {
		for _, h := range hosts {
			// lab-1 may wait for its timer still, cut off.
			deadline := time.Now().Add(3 * time.Minute)
			for {
				_, err := labRun(context.Background(), key, h.address, "sudo -n sh -s", []byte(networkBackScript))
				if err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Errorf("put the network of %s back: %v", h.name, err)
					break
				}
				time.Sleep(5 * time.Second)
			}
		}
	}
	back()
	t.Cleanup(back)

	db := recordtest.New(t)
	secret := make([]byte, secrets.KeySize)
	_, _ = rand.Read(secret)
	box, _ := secrets.New(secret)
	var grace int64
	if err := db.Superuser.QueryRow(ctx, "INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id").Scan(&grace); err != nil {
		t.Fatal(err)
	}
	mach := machines.New(db.Core, box, sshconn.Client{})
	s := New(db.Core)
	s.UseFlags(flags.New(db.Core))
	s.UseProber(probe.New(mach))
	mach.UseAddresses(s)
	kinds := mach.Kinds()
	maps.Copy(kinds, s.Kinds())
	engine := changes.New(db.Core, noScopes{}, kinds)
	run := func(p changes.Preview) changes.Report {
		t.Helper()
		if len(p.ApprovalReasons) > 0 {
			if err := engine.Approve(ctx, p.ChangeID, grace, "123456", "the lab"); err != nil {
				t.Fatalf("approve: %v", err)
			}
		}
		report, err := engine.Start(ctx, p.ChangeID, grace)
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		return report
	}
	preview := func(kind string, params any, err error) changes.Preview {
		t.Helper()
		if err != nil {
			t.Fatalf("parameters of %s: %v", kind, err)
		}
		p, err := engine.Preview(ctx, grace, kind, params)
		if err != nil {
			t.Fatalf("preview %s: %v", kind, err)
		}
		return p
	}

	// Adopting needs the company's emergency key.
	public, _, _ := ed25519.GenerateKey(rand.Reader)
	sshPublic, _ := ssh.NewPublicKey(public)
	keyLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic))) + " lab-emergency"
	if r := run(preview(machines.EmergencyKeysKind, machines.EmergencyKeysParameters{Keys: []string{keyLine}}, nil)); r.State != changes.Succeeded {
		t.Fatalf("register the emergency key: %s", r.State)
	}
	for _, h := range hosts {
		handle, err := mach.GiveCredentials(ctx, machines.Credentials{Username: "debian", PrivateKey: key})
		if err != nil {
			t.Fatal(err)
		}
		if r := run(preview(machines.ConnectKind, machines.ConnectParameters{Address: h.address, Credentials: handle}, nil)); r.State != changes.Succeeded {
			t.Fatalf("connect %s: %s", h.name, r.State)
		}
		all, _ := mach.Machines(ctx)
		for _, m := range all {
			if m.Address == h.address {
				h.id = m.ID
			}
		}
		if r := run(preview(machines.AdoptKind, machines.MachineParameters{Machine: h.id}, nil)); r.State != changes.Succeeded {
			t.Fatalf("adopt %s: %s", h.name, r.State)
		}
	}

	vlan, err := s.AddVLAN(ctx, grace, 20, "lab data")
	if err != nil {
		t.Fatal(err)
	}
	data, err := s.AddSubnet(ctx, grace, SubnetInput{Network: netip.MustParsePrefix("10.20.0.0/24"), VLAN: vlan})
	if err != nil {
		t.Fatal(err)
	}
	lab, err := s.AddSubnet(ctx, grace, SubnetInput{Network: netip.MustParsePrefix("192.168.150.0/24"), Gateway: netip.MustParseAddr("192.168.150.1")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reserve(ctx, grace, lab, Range{First: netip.MustParseAddr("192.168.150.100"), Last: netip.MustParseAddr("192.168.150.199"), Purpose: "DHCP"}); err != nil {
		t.Fatal(err)
	}
	lab1 := hosts[0]
	if _, err := s.Assign(ctx, grace, AssignmentInput{Address: netip.MustParseAddr(lab1.address), Machine: lab1.id, Interface: "enp1s0"}); err != nil {
		t.Fatal(err)
	}
	assignedTo := func(address string) string {
		t.Helper()
		var iface string
		if err := db.Superuser.QueryRow(ctx, "SELECT coalesce((SELECT interface FROM facts.assignments WHERE address = $1), 'none')", address).Scan(&iface); err != nil {
			t.Fatal(err)
		}
		return iface
	}
	onMachine := func(h *host, command string) string {
		t.Helper()
		out, err := labRun(ctx, key, h.address, command, nil)
		if err != nil {
			t.Fatalf("%s on %s: %v %s", command, h.name, err, out)
		}
		return string(out)
	}

	// A bond whose primary card sits on the isolated data network takes
	// lab-1's address: Lanvoy loses lab-1, which restores its settings on
	// its own.
	cutOff, err := mach.ConfigureNetworkParametersFor(ctx, lab1.id, grace, []machines.InterfaceSpec{
		{Kind: "bond", Name: "bond0", Cards: []string{"enp6s0", "enp1s0"}},
	})
	p := preview(machines.ConfigureNetworkKind, cutOff, err)
	step := p.Steps[0]
	if !step.Effects.Reverts || !slices.Contains(step.Effects.Stops, "192.168.150.11/24 on lab-1 enp1s0, while it moves to bond0") || len(p.ApprovalReasons) == 0 {
		t.Fatalf("the cut-off's preview: %q, %+v, approval %q", step.Name, step.Effects, p.ApprovalReasons)
	}
	t.Logf("preview: %s", step.Name)
	started := time.Now()
	report := run(p)
	t.Logf("the cut-off ended after %s: %s", time.Since(started).Round(time.Second), report.Steps[0].Reason)
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "could not reach lab-1 on its new network settings within 2 minutes, so the machine restored its previous ones on its own") {
		t.Fatalf("the cut-off: %s, %q", report.State, report.Steps[0].Reason)
	}
	if out := onMachine(lab1, "ip -br -4 addr show enp1s0; ip -br link show bond0 2>&1 || true"); !strings.Contains(out, lab1.address+"/24") || !strings.Contains(out, "does not exist") {
		t.Errorf("after the cut-off, lab-1 reads %q; want its address on enp1s0 and no bond0", out)
	}
	if got := assignedTo(lab1.address); got != "enp1s0" {
		t.Errorf("after the cut-off, the plan gives lab-1's address to %s, want enp1s0", got)
	}

	// The data network's set on each machine, its address from the plan.
	for _, h := range hosts {
		vif := h.bridge + ".20"
		params, err := mach.ConfigureNetworkParametersFor(ctx, h.id, grace, []machines.InterfaceSpec{
			{Kind: "bond", Name: "bond0", Cards: []string{"enp6s0", "enp7s0"}},
			{Kind: "bridge", Name: h.bridge, Port: "bond0"},
			{Kind: "vlan", Name: vif, Parent: h.bridge, VLAN: 20, Subnet: data},
		})
		p := preview(machines.ConfigureNetworkKind, params, err)
		if len(p.ApprovalReasons) != 0 {
			t.Errorf("setting up %s's data network needs approval: %q", h.name, p.ApprovalReasons)
		}
		t.Logf("preview: %s", p.Steps[0].Name)
		if r := run(p); r.State != changes.Succeeded {
			t.Fatalf("set up %s's data network: %s %+v", h.name, r.State, r.Steps)
		}
		h.vlanAddress = netip.MustParsePrefix(params.After[2].Address)
		if got := assignedTo(h.vlanAddress.Addr().String()); got != vif {
			t.Errorf("the plan gives %s to %s, want %s", h.vlanAddress, got, vif)
		}
		out := onMachine(h, "ip -br -4 addr show "+vif+"; cat /proc/net/bonding/bond0 | grep -E 'Mode|Currently'")
		if !strings.Contains(out, h.vlanAddress.String()) || !strings.Contains(out, "active-backup") {
			t.Errorf("%s reads %q", h.name, out)
		}
	}
	lab3 := hosts[1]
	if out, err := labRun(ctx, key, lab1.address, "ping -c 3 -W 2 -I br0.20 "+lab3.vlanAddress.Addr().String(), nil); err != nil {
		t.Errorf("lab-1 reaches lab-3 over VLAN 20: %v %s", err, out)
	}

	// Nothing goes while something uses it: a guest's port on lab-1's
	// bridge, or a guest of lab-pve's whose settings name its bridge.
	onMachine(lab1, "sudo sh -c 'ip tuntap add tap-lanvoy mode tap && ip link set tap-lanvoy master br0'")
	params, err := mach.NetworkRemovalParametersFor(ctx, lab1.id, grace, []string{"br0.20", "br0", "bond0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Preview(ctx, grace, machines.RemoveNetworkKind, params); err == nil || !strings.Contains(err.Error(), "tap-lanvoy is on the bridge br0") {
		t.Errorf("removing a bridge a guest is on: %v", err)
	}
	onMachine(lab1, "sudo ip link delete tap-lanvoy")
	pve := hosts[2]
	onMachine(pve, `sudo sh -c 'printf "name: lanvoy-test\nnet0: virtio=BC:24:11:00:00:01,bridge=vmbr1\n" > /etc/pve/qemu-server/999.conf'`)
	params, err = mach.NetworkRemovalParametersFor(ctx, pve.id, grace, []string{"vmbr1.20", "vmbr1", "bond0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Preview(ctx, grace, machines.RemoveNetworkKind, params); err == nil || !strings.Contains(err.Error(), "the guests 999 name the bridge vmbr1") {
		t.Errorf("removing a bridge a guest names: %v", err)
	}
	onMachine(pve, "sudo rm -f /etc/pve/qemu-server/999.conf")

	// Removing gives the cards back, and the addresses to the plan.
	for _, h := range hosts {
		vif := h.bridge + ".20"
		params, err := mach.NetworkRemovalParametersFor(ctx, h.id, grace, []string{vif, h.bridge, "bond0"})
		p := preview(machines.RemoveNetworkKind, params, err)
		t.Logf("preview: %s", p.Steps[0].Name)
		if r := run(p); r.State != changes.Succeeded {
			t.Fatalf("remove %s's data network: %s %+v", h.name, r.State, r.Steps)
		}
		out := onMachine(h, "ip -br link show enp6s0; ip -br link show enp7s0; ip -br link show bond0 2>&1 || true")
		if strings.Contains(out, "SLAVE") || !strings.Contains(out, "does not exist") {
			t.Errorf("after removing, %s reads %q; want its cards free and no bond0", h.name, out)
		}
		if got := assignedTo(h.vlanAddress.Addr().String()); got != "none" {
			t.Errorf("after removing, the plan gives %s to %s", h.vlanAddress, got)
		}
	}
}
