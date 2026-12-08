//go:build lab

package plan

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"maps"
	"net/netip"
	"os"
	"os/exec"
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

// dataRecord is the record the test adds to the lab network's DNS, served
// by libvirt's dnsmasq both ways.
const dataRecord = "<host ip='10.20.0.1'><hostname>lab-1.data.lab</hostname></host>"

// dnsBackScript puts back what a run of TestLabDNS that stopped half way may
// leave on a lab machine, as root: lab-1's name, and lab-pve's resolver as
// the lab wrote it.
const dnsBackScript = `set -u
if [ "$(hostname)" = web-1 ]; then
  hostnamectl set-hostname lab-1
  sed -i 's/\bweb-1\b/lab-1/g' /etc/hosts
fi
if [ ! -L /etc/resolv.conf ] && grep -q '^search lab' /etc/resolv.conf; then
  printf 'search lab\nnameserver 192.168.150.1\n' >/etc/resolv.conf
fi
true
`

// labDNSRecord adds or deletes the test's record in the lab network's DNS.
func labDNSRecord(ctx context.Context, verb string) ([]byte, error) {
	return exec.CommandContext(ctx, "virsh", "--connect", "qemu:///system", "net-update", "lanvoy-lab", verb, "dns-host", dataRecord, "--live").CombinedOutput()
}

// TestLabDNS checks DNS records and sets DNS servers in the lab, as
// design/features/network.md and design/features/operating-systems.md
// describe: lab-1's records in the lab's domain check out; an address of
// another subnet's domain is flagged until the lab's DNS has its record;
// renaming lab-1 lists and checks the records its new name needs; lab-1,
// lab-3 and lab-pve take their subnet's DNS servers and give them back.
func TestLabDNS(t *testing.T) {
	ctx := t.Context()
	key, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_ed25519"))
	if err != nil {
		t.Fatalf("read the lab's key; run make lab-up first: %v", err)
	}
	type host struct {
		name, address string
		id            int64
	}
	hosts := []*host{{name: "lab-1", address: "192.168.150.11"}, {name: "lab-3", address: "192.168.150.15"}, {name: "lab-pve", address: "192.168.150.14"}}
	back := func() {
		_, _ = labDNSRecord(context.Background(), "delete")
		for _, h := range hosts {
			for _, script := range []string{dnsBackScript, networkBackScript} {
				if out, err := labRun(context.Background(), key, h.address, "sudo -n sh -s", []byte(script)); err != nil {
					t.Errorf("put %s back: %v %s", h.name, err, out)
				}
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
	fl := flags.New(db.Core)
	s := New(db.Core)
	s.UseFlags(fl)
	s.UseProber(probe.New(mach))
	mach.UseAddresses(s)
	mach.UseDNS(s)
	kinds := mach.Kinds()
	maps.Copy(kinds, s.Kinds())
	engine := changes.New(db.Core, noScopes{}, kinds)
	run := func(kind string, params any, err error) changes.Report {
		t.Helper()
		if err != nil {
			t.Fatalf("parameters of %s: %v", kind, err)
		}
		p, err := engine.Preview(ctx, grace, kind, params)
		if err != nil {
			t.Fatalf("preview %s: %v", kind, err)
		}
		for _, step := range p.Steps {
			t.Logf("preview: %s", step.Name)
		}
		if len(p.ApprovalReasons) > 0 {
			if err := engine.Approve(ctx, p.ChangeID, grace, "123456", "the lab"); err != nil {
				t.Fatalf("approve: %v", err)
			}
		}
		report, err := engine.Start(ctx, p.ChangeID, grace)
		if err != nil {
			t.Fatalf("start %s: %v", kind, err)
		}
		return report
	}
	dnsFlag := func() string {
		t.Helper()
		list, err := fl.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range list {
			if strings.HasPrefix(f.Message, "The DNS records") {
				return f.Message
			}
		}
		return ""
	}

	public, _, _ := ed25519.GenerateKey(rand.Reader)
	sshPublic, _ := ssh.NewPublicKey(public)
	keyLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic))) + " lab-emergency"
	if r := run(machines.EmergencyKeysKind, machines.EmergencyKeysParameters{Keys: []string{keyLine}}, nil); r.State != changes.Succeeded {
		t.Fatalf("register the emergency key: %s", r.State)
	}
	for _, h := range hosts {
		handle, err := mach.GiveCredentials(ctx, machines.Credentials{Username: "debian", PrivateKey: key})
		if err != nil {
			t.Fatal(err)
		}
		if r := run(machines.ConnectKind, machines.ConnectParameters{Address: h.address, Credentials: handle}, nil); r.State != changes.Succeeded {
			t.Fatalf("connect %s: %s", h.name, r.State)
		}
		all, _ := mach.Machines(ctx)
		for _, m := range all {
			if m.Address == h.address {
				h.id = m.ID
			}
		}
		if r := run(machines.AdoptKind, machines.MachineParameters{Machine: h.id}, nil); r.State != changes.Succeeded {
			t.Fatalf("adopt %s: %s", h.name, r.State)
		}
	}
	lab1 := hosts[0]

	// lab-1's records in the lab's domain, from libvirt's DHCP, check out.
	servers := []netip.Addr{netip.MustParseAddr("192.168.150.1"), netip.MustParseAddr("9.9.9.9")}
	if _, err := s.AddSubnet(ctx, grace, SubnetInput{Network: netip.MustParsePrefix("192.168.150.0/24"), Gateway: netip.MustParseAddr("192.168.150.1"), DNSServers: servers, Domain: "lab"}); err != nil {
		t.Fatal(err)
	}
	vlan, err := s.AddVLAN(ctx, grace, 20, "lab data")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddSubnet(ctx, grace, SubnetInput{Network: netip.MustParsePrefix("10.20.0.0/24"), VLAN: vlan, DNSServers: servers[:1], Domain: "data.lab"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Assign(ctx, grace, AssignmentInput{Address: netip.MustParseAddr(lab1.address), Machine: lab1.id, Interface: "enp1s0"}); err != nil {
		t.Fatal(err)
	}
	s.dnsWork.Wait()
	if got := dnsFlag(); got != "" {
		t.Errorf("lab-1's records in the lab's domain are flagged: %q", got)
	}

	// An address in data.lab is flagged until the lab's DNS has its record.
	// dnsmasq answers "no such name" for the name, and forwards the address,
	// whose name it does not have, to the resolver of the network the lab
	// runs in: some answer "no such name" too, others do not answer.
	if _, err := s.Assign(ctx, grace, AssignmentInput{Address: netip.MustParseAddr("10.20.0.1"), Machine: lab1.id, Interface: "br0.20"}); err != nil {
		t.Fatal(err)
	}
	s.dnsWork.Wait()
	if got := dnsFlag(); !strings.Contains(got, "lab-1.data.lab has no address; 10.20.0.1 has no name") &&
		!strings.Contains(got, "lab-1.data.lab has no address; no DNS server of the plan's, 192.168.150.1, answers for the name of 10.20.0.1") {
		t.Fatalf("the missing record's flag is %q", got)
	}
	if out, err := labDNSRecord(ctx, "add"); err != nil {
		t.Fatalf("add the record to the lab's DNS: %v %s", err, out)
	}
	time.Sleep(time.Second)
	if err := s.CheckDNS(ctx); err != nil {
		t.Fatal(err)
	}
	if got := dnsFlag(); got != "" {
		t.Errorf("the flag stays once the lab's DNS has the record: %q", got)
	}

	// Renaming lab-1 lists the records its new name needs, and checks them.
	params, err := mach.RenameParametersFor(ctx, lab1.id, "web-1")
	if err != nil {
		t.Fatal(err)
	}
	p, err := engine.Preview(ctx, grace, machines.RenameKind, params)
	if err != nil || len(p.Steps) != 2 || p.Steps[1].Name != "Check the DNS records web-1 needs: web-1.data.lab to 10.20.0.1, and back; web-1.lab to 192.168.150.11, and back" {
		t.Fatalf("the rename's preview: %+v, %v", p.Steps, err)
	}
	if report, err := engine.Start(ctx, p.ChangeID, grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("rename: %s, %v %+v", report.State, err, report.Steps)
	}
	if got := dnsFlag(); !strings.Contains(got, "web-1.lab has no address; 192.168.150.11 points back to lab-1.lab, not web-1.lab") {
		t.Errorf("after the rename the flag is %q", got)
	}
	undo, err := engine.Undo(ctx, p.ChangeID, grace)
	if err != nil {
		t.Fatal(err)
	}
	if report, err := engine.Start(ctx, undo.ChangeID, grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("rename back: %s, %v %+v", report.State, err, report.Steps)
	}
	if got := dnsFlag(); got != "" {
		t.Errorf("after renaming back the flag is %q", got)
	}

	// Each machine takes its subnet's DNS servers, 9.9.9.9 among them, which
	// DHCP does not give; then its own back.
	ids := []int64{hosts[0].id, hosts[1].id, hosts[2].id}
	used := func(h *host) []string {
		t.Helper()
		out, err := labRun(ctx, key, h.address, "if systemctl is-active --quiet systemd-resolved; then resolvectl dns; else cat /etc/resolv.conf; fi", nil)
		if err != nil {
			t.Fatalf("read the DNS servers of %s: %v", h.name, err)
		}
		return strings.Fields(string(out))
	}
	resolvers, err := mach.ResolversParametersFor(ctx, ids, true)
	if report := run(machines.ResolversKind, resolvers, err); report.State != changes.Succeeded {
		t.Fatalf("set the DNS servers: %s %+v", report.State, report.Steps)
	}
	for _, h := range hosts {
		if got := used(h); !slices.Contains(got, "9.9.9.9") || !slices.Contains(got, "192.168.150.1") {
			t.Errorf("%s uses %q, want its subnet's DNS servers", h.name, got)
		}
		if m, _ := mach.Machine(ctx, h.id); m.Settings == nil || !slices.Contains(m.Settings.LanvoyResolvers, "9.9.9.9") {
			t.Errorf("the record holds %s's settings as %+v", h.name, m.Settings)
		}
	}
	resolvers, err = mach.ResolversParametersFor(ctx, ids, false)
	if report := run(machines.ResolversKind, resolvers, err); report.State != changes.Succeeded {
		t.Fatalf("give the DNS servers back: %s %+v", report.State, report.Steps)
	}
	for _, h := range hosts {
		if got := used(h); slices.Contains(got, "9.9.9.9") || !slices.Contains(got, "192.168.150.1") {
			t.Errorf("%s uses %q, want its own DNS server back", h.name, got)
		}
	}
}
