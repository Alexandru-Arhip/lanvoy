//go:build lab

package plan

import (
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/probe"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// TestLabUnknownAddresses suggests the lab's subnet from lab-1 and lab-3,
// refuses lab-2's address because lab-2 answers its probe, flags lab-2 until
// the plan names it, finds lab-pve by scanning through lab-1, and dismisses a
// data subnet set by hand. lab-2 and lab-pve stand for devices Lanvoy does
// not manage.
func TestLabUnknownAddresses(t *testing.T) {
	ctx := t.Context()
	labKey, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_ed25519"))
	if err != nil {
		t.Fatalf("read the lab's key; run make lab-up first: %v", err)
	}
	given := machines.Credentials{Username: "debian", PrivateKey: labKey}
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, _ := secrets.New(key)
	var grace int64
	if err := db.Superuser.QueryRow(ctx, "INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id").Scan(&grace); err != nil {
		t.Fatal(err)
	}
	mach := machines.New(db.Core, box, sshconn.Client{})
	fl := flags.New(db.Core)
	s := New(db.Core)
	s.UseFlags(fl)
	s.UseProber(probe.New(mach))
	kinds := mach.Kinds()
	maps.Copy(kinds, s.Kinds())
	engine := changes.New(db.Core, noScopes{}, kinds)
	byHand := func(address, script string) {
		t.Helper()
		session, err := (sshconn.Client{}).Dial(context.WithoutCancel(ctx), address, "debian", sshconn.Auth{PrivateKey: labKey}, nil)
		if err != nil {
			t.Fatalf("sign in to %s: %v", address, err)
		}
		defer func() { _ = session.Close() }()
		if out, err := session.Run(context.WithoutCancel(ctx), script, nil); err != nil {
			t.Fatalf("%s on %s: %v %s", script, address, err, out)
		}
	}
	t.Cleanup(func() {
		session, err := (sshconn.Client{}).Dial(context.Background(), "192.168.150.11", "debian", sshconn.Auth{PrivateKey: labKey}, nil)
		if err == nil {
			_, _ = session.Run(context.Background(), "sudo sh -c 'ip addr flush dev enp6s0; ip link set enp6s0 down'", nil)
			_ = session.Close()
		}
	})
	// lab-1 and lab-3 start without lab-2 and lab-pve in their neighbor
	// tables, which a run moments before may have left there.
	for _, address := range []string{"192.168.150.11", "192.168.150.15"} {
		byHand(address, "sudo sh -c 'ip neigh flush to 192.168.150.12; ip neigh flush to 192.168.150.14'")
	}
	ids := map[string]int64{}
	// lab-1 first, so the plan probes through it, the first machine it finds.
	for _, c := range []struct{ name, address string }{{"lab-1", "192.168.150.11"}, {"lab-3", "192.168.150.15"}} {
		name, address := c.name, c.address
		handle, err := mach.GiveCredentials(ctx, given)
		if err != nil {
			t.Fatal(err)
		}
		p, err := engine.Preview(ctx, grace, machines.ConnectKind, machines.ConnectParameters{Address: address, Credentials: handle})
		if err != nil {
			t.Fatalf("preview connecting %s: %v", name, err)
		}
		_ = engine.Approve(ctx, p.ChangeID, grace, "123456", "the lab")
		if report, err := engine.Start(ctx, p.ChangeID, grace); err != nil || report.State != changes.Succeeded {
			t.Fatalf("connect %s: %s, %v", name, report.State, err)
		}
		all, _ := mach.Machines(ctx)
		for _, m := range all {
			if m.Address == address {
				ids[name] = m.ID
			}
		}
	}
	observe := func() {
		t.Helper()
		if err := mach.ObserveOnce(ctx); err != nil {
			t.Fatalf("observe: %v", err)
		}
		if err := s.Check(ctx); err != nil {
			t.Fatalf("check: %v", err)
		}
	}
	unknown := func() []string {
		t.Helper()
		p, err := s.Plan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var list []string
		for _, sn := range p.Subnets {
			for _, u := range sn.Unknown {
				list = append(list, u.Address.String())
			}
		}
		return list
	}

	// The lab's subnet is suggested from lab-1 and lab-3, then entered.
	observe()
	p, _ := s.Plan(ctx)
	k := slices.IndexFunc(p.Suggestions, func(sg Suggestion) bool { return sg.Network.String() == "192.168.150.0/24" })
	if k < 0 || p.Suggestions[k].Gateway != netip.MustParseAddr("192.168.150.1") || len(p.Suggestions[k].On) != 2 {
		t.Fatalf("the suggestions are %+v", p.Suggestions)
	}
	subnet, err := s.AddSubnet(ctx, grace, SubnetInput{Network: p.Suggestions[k].Network, Gateway: p.Suggestions[k].Gateway})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reserve(ctx, grace, subnet, Range{First: netip.MustParseAddr("192.168.150.100"), Last: netip.MustParseAddr("192.168.150.199"), Purpose: "DHCP"}); err != nil {
		t.Fatal(err)
	}
	for name, address := range map[string]string{"lab-1": "192.168.150.11", "lab-3": "192.168.150.15"} {
		if _, err := s.Assign(ctx, grace, AssignmentInput{Address: netip.MustParseAddr(address), Machine: ids[name], Interface: "enp1s0"}); err != nil {
			t.Fatalf("assign %s: %v", name, err)
		}
	}

	// lab-2 ignores ping, yet answers ARP, so its probe through lab-1 finds
	// it: its address is refused, and flagged until the plan names it.
	byHand("192.168.150.12", "sudo iptables -I INPUT -p icmp --icmp-type echo-request -j DROP")
	t.Cleanup(func() {
		session, err := (sshconn.Client{}).Dial(context.Background(), "192.168.150.12", "debian", sshconn.Auth{PrivateKey: labKey}, nil)
		if err == nil {
			_, _ = session.Run(context.Background(), "sudo iptables -D INPUT -p icmp --icmp-type echo-request -j DROP", nil)
			_ = session.Close()
		}
	})
	if _, err := s.Assign(ctx, grace, AssignmentInput{Address: netip.MustParseAddr("192.168.150.12"), Device: "printer"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "answers its probe from lab-1") {
		t.Fatalf("assigning lab-2's address: %v", err)
	}
	if got := unknown(); !slices.Contains(got, "192.168.150.12") {
		t.Errorf("the unknown addresses are %q, want lab-2's among them", got)
	}
	list, _ := fl.List(ctx)
	if !slices.ContainsFunc(list, func(f flags.Flag) bool { return strings.Contains(f.Message, "192.168.150.12") }) {
		t.Errorf("no flag for lab-2 in %+v", list)
	}
	if _, err := s.Assign(ctx, grace, AssignmentInput{Address: netip.MustParseAddr("192.168.150.12"), Device: "lab-2"}); err != nil {
		t.Fatalf("assign lab-2 as the device it is: %v", err)
	}
	if got := unknown(); slices.Contains(got, "192.168.150.12") {
		t.Errorf("lab-2 stays unknown once the plan names it: %q", got)
	}

	// A scan through lab-1 finds lab-pve, which no neighbor table held.
	if slices.Contains(unknown(), "192.168.150.14") {
		t.Fatal("lab-pve is known before the scan")
	}
	if err := s.SetScanning(ctx, grace, subnet, true); err != nil {
		t.Fatal(err)
	}
	preview, err := engine.Preview(ctx, grace, ScanKind, ScanParameters{Subnet: subnet})
	if err != nil || preview.Steps[0].Name != "Probe every address of 192.168.150.0/24 from lab-1" && preview.Steps[0].Name != "Probe every address of 192.168.150.0/24 from lab-3" {
		t.Fatalf("the scan's preview: %+v, %v", preview.Steps, err)
	}
	if report, err := engine.Start(ctx, preview.ChangeID, grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("scan: %s, %v %+v", report.State, err, report.Steps)
	}
	if got := unknown(); !slices.Contains(got, "192.168.150.14") {
		t.Errorf("after the scan the unknown addresses are %q, want lab-pve's among them", got)
	}

	// The Lanvoy machine, outside any managed machine's view, finds lab-2
	// by its SSH port.
	r, err := probe.New(nil).Probe(ctx, netip.MustParsePrefix("192.168.150.0/24"), []netip.Addr{netip.MustParseAddr("192.168.150.12"), netip.MustParseAddr("192.168.150.99")})
	if err != nil || r.From != probe.LanvoyMachine || len(r.Seen) != 1 || r.Seen[0].Address != netip.MustParseAddr("192.168.150.12") {
		t.Errorf("probing from the Lanvoy machine: %+v, %v", r, err)
	}

	// A data subnet set by hand on lab-1 is suggested, then dismissed.
	byHand("192.168.150.11", "sudo sh -c 'ip addr add 10.99.0.1/24 dev enp6s0 && ip link set enp6s0 up'")
	observe()
	p, _ = s.Plan(ctx)
	if !slices.ContainsFunc(p.Suggestions, func(sg Suggestion) bool {
		return sg.Network.String() == "10.99.0.0/24" && slices.Equal(sg.On, []string{"lab-1 enp6s0"})
	}) {
		t.Fatalf("the suggestions are %+v, want 10.99.0.0/24 on lab-1", p.Suggestions)
	}
	if err := s.Dismiss(ctx, grace, netip.MustParsePrefix("10.99.0.0/24")); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Plan(ctx); len(p.Suggestions) != 0 {
		t.Errorf("the suggestions stay: %+v", p.Suggestions)
	}
}
