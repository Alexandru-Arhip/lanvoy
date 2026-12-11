package plan

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/history"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

type fixture struct {
	db      *recordtest.DB
	s       *Service
	grace   int64
	lab1    int64
	changes int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := recordtest.New(t)
	f := &fixture{db: db, s: New(db.Core)}
	f.s.OnChange(func() { f.changes++ })
	if err := db.Superuser.QueryRow(t.Context(), "INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id").Scan(&f.grace); err != nil {
		t.Fatal(err)
	}
	if err := db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name, distribution, version, kernel, started_at, time_zone)
		VALUES (gen_random_uuid(), '192.168.150.11', 'adopted', now(), now(), 'lab-1', 'debian', '13', '6.12', now(), 'Etc/UTC') RETURNING id`).Scan(&f.lab1); err != nil {
		t.Fatal(err)
	}
	return f
}

func addr(s string) netip.Addr     { return netip.MustParseAddr(s) }
func prefix(s string) netip.Prefix { return netip.MustParsePrefix(s) }

// lab enters the lab's subnet, on VLAN 150, with its DHCP pool reserved.
func (f *fixture) lab(t *testing.T) int64 {
	t.Helper()
	vlan, err := f.s.AddVLAN(t.Context(), f.grace, 150, "Lab")
	if err != nil {
		t.Fatalf("add the VLAN: %v", err)
	}
	subnet, err := f.s.AddSubnet(t.Context(), f.grace, SubnetInput{
		Network: prefix("192.168.150.0/24"), VLAN: vlan, Gateway: addr("192.168.150.1"),
		DNSServers: []netip.Addr{addr("192.168.150.1")}, Purpose: "The lab",
	})
	if err != nil {
		t.Fatalf("add the subnet: %v", err)
	}
	if _, err := f.s.Reserve(t.Context(), f.grace, subnet, Range{First: addr("192.168.150.100"), Last: addr("192.168.150.199"), Purpose: "DHCP"}); err != nil {
		t.Fatalf("reserve the DHCP pool: %v", err)
	}
	return subnet
}

func TestThePlanHandsOutTheNextFreeAddressAndRecordsEachEdit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	subnet := f.lab(t)
	if _, err := f.s.Assign(t.Context(), f.grace, AssignmentInput{Address: addr("192.168.150.11"), Machine: f.lab1, Interface: "eth0"}); err != nil {
		t.Fatalf("assign lab-1: %v", err)
	}
	if _, err := f.s.Assign(t.Context(), f.grace, AssignmentInput{Address: addr("192.168.150.2"), Device: "Office printer", Note: "2nd floor"}); err != nil {
		t.Fatalf("assign the printer: %v", err)
	}
	p, err := f.s.Plan(t.Context())
	if err != nil || len(p.Subnets) != 1 || len(p.VLANs) != 1 {
		t.Fatalf("the plan: %+v, %v", p, err)
	}
	sn := p.Subnets[0]
	if sn.NextFree != addr("192.168.150.3") || sn.VLAN == nil || sn.VLAN.VLANID != 150 || len(sn.Reserved) != 1 || len(sn.Assignments) != 2 {
		t.Errorf("the subnet: %+v", sn)
	}
	if a := sn.Assignments[1]; a.HostName != "lab-1" || a.Interface != "eth0" {
		t.Errorf("lab-1's assignment: %+v", a)
	}
	if f.changes != 5 {
		t.Errorf("the plan told of %d edits, want 5", f.changes)
	}

	entries, err := history.List(t.Context(), f.db.Core, history.Filter{})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	var summaries []string
	for _, e := range entries {
		if e.Kind == history.PlanEdit {
			summaries = append(summaries, e.Summary)
		}
	}
	for _, want := range []string{
		"VLAN 150: none → VLAN 150, Lab",
		"subnet 192.168.150.0/24: none → VLAN 150; gateway 192.168.150.1; DNS 192.168.150.1; The lab",
		"reserved range in 192.168.150.0/24: none → 192.168.150.100 to 192.168.150.199, DHCP",
		"address 192.168.150.11: none → lab-1 eth0",
		"address 192.168.150.2: none → device Office printer (2nd floor)",
	} {
		if !strings.Contains(strings.Join(summaries, "\n"), want) {
			t.Errorf("the history lacks %q in %q", want, summaries)
		}
	}
	machineEntries, _ := history.List(t.Context(), f.db.Core, history.Filter{Thing: history.Thing{Kind: history.MachineThing, ID: f.lab1}})
	if len(machineEntries) != 1 || machineEntries[0].Summary != "address 192.168.150.11: none → lab-1 eth0" {
		t.Errorf("lab-1's history is %+v", machineEntries)
	}

	// The subnet holds assignments: it stays until they move.
	if err := f.s.RemoveSubnet(t.Context(), f.grace, subnet); !errors.Is(err, ErrInUse) {
		t.Errorf("removing a subnet that holds assignments: %v", err)
	}
	if err := f.s.RemoveVLAN(t.Context(), f.grace, sn.VLAN.ID); !errors.Is(err, ErrInUse) {
		t.Errorf("removing a VLAN a subnet is on: %v", err)
	}
	for _, a := range sn.Assignments {
		if err := f.s.Unassign(t.Context(), f.grace, a.ID); err != nil {
			t.Fatalf("unassign: %v", err)
		}
	}
	if err := f.s.RemoveSubnet(t.Context(), f.grace, subnet); err != nil {
		t.Errorf("removing the empty subnet, with its range: %v", err)
	}
	if p, _ := f.s.Plan(t.Context()); len(p.Subnets) != 0 {
		t.Errorf("the plan keeps %+v", p.Subnets)
	}
}

func TestThePlanRefusesWhatItCannotHold(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	subnet := f.lab(t)
	for _, c := range []struct {
		name string
		in   SubnetInput
	}{
		{"an overlapping subnet", SubnetInput{Network: prefix("192.168.150.128/25")}},
		{"a range not where it starts", SubnetInput{Network: prefix("10.0.0.1/24")}},
		{"a /31", SubnetInput{Network: prefix("10.0.0.0/31")}},
		{"a gateway outside", SubnetInput{Network: prefix("10.0.0.0/24"), Gateway: addr("10.0.1.1")}},
		{"a gateway on the broadcast address", SubnetInput{Network: prefix("10.0.0.0/24"), Gateway: addr("10.0.0.255")}},
		{"four DNS servers", SubnetInput{Network: prefix("10.0.0.0/24"), DNSServers: []netip.Addr{addr("1.1.1.1"), addr("1.0.0.1"), addr("8.8.8.8"), addr("8.8.4.4")}}},
	} {
		if _, err := f.s.AddSubnet(t.Context(), f.grace, c.in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", c.name, err)
		}
	}
	if _, err := f.s.Assign(t.Context(), f.grace, AssignmentInput{Address: addr("192.168.150.11"), Machine: f.lab1, Interface: "eth0"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		in   AssignmentInput
		want string
	}{
		{"an address outside every subnet", AssignmentInput{Address: addr("10.9.9.9"), Device: "x"}, "none of the plan's subnets"},
		{"the network address", AssignmentInput{Address: addr("192.168.150.0"), Device: "x"}, "network address"},
		{"the broadcast address", AssignmentInput{Address: addr("192.168.150.255"), Device: "x"}, "broadcast address"},
		{"the gateway", AssignmentInput{Address: addr("192.168.150.1"), Device: "x"}, "the gateway"},
		{"a reserved address", AssignmentInput{Address: addr("192.168.150.150"), Device: "x"}, "reserved range"},
		{"an address assigned already", AssignmentInput{Address: addr("192.168.150.11"), Device: "x"}, "assigned already"},
		{"a machine and a device", AssignmentInput{Address: addr("192.168.150.12"), Machine: f.lab1, Interface: "eth0", Device: "x"}, "not both"},
		{"a machine without its interface", AssignmentInput{Address: addr("192.168.150.12"), Machine: f.lab1}, "interface"},
		{"a machine Lanvoy does not know", AssignmentInput{Address: addr("192.168.150.12"), Machine: 999, Interface: "eth0"}, "no such machine"},
	} {
		if _, err := f.s.Assign(t.Context(), f.grace, c.in); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	for _, c := range []struct {
		name string
		r    Range
		want string
	}{
		{"a range overlapping another", Range{First: addr("192.168.150.190"), Last: addr("192.168.150.210")}, "overlaps"},
		{"a range covering an assignment", Range{First: addr("192.168.150.10"), Last: addr("192.168.150.20")}, "assigned"},
		{"a range outside the subnet", Range{First: addr("192.168.151.10"), Last: addr("192.168.151.20")}, "inside"},
	} {
		if _, err := f.s.Reserve(t.Context(), f.grace, subnet, c.r); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	if _, err := f.s.AddVLAN(t.Context(), f.grace, 150, "Again"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a VLAN ID twice: %v", err)
	}
	if _, err := f.s.AddVLAN(t.Context(), f.grace, 4095, "Too high"); !errors.Is(err, ErrInvalid) {
		t.Errorf("VLAN 4095: %v", err)
	}
	if err := f.s.EditSubnet(t.Context(), f.grace, subnet, SubnetInput{Gateway: addr("192.168.150.11")}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an assigned address as the gateway: %v", err)
	}
}

func TestAFullSubnetHasNoNextFreeAddress(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if _, err := f.s.AddSubnet(t.Context(), f.grace, SubnetInput{Network: prefix("10.0.0.0/30"), Gateway: addr("10.0.0.1")}); err != nil {
		t.Fatal(err)
	}
	if p, _ := f.s.Plan(t.Context()); p.Subnets[0].NextFree != addr("10.0.0.2") {
		t.Errorf("the next free address of 10.0.0.0/30 is %s", p.Subnets[0].NextFree)
	}
	if _, err := f.s.Assign(t.Context(), f.grace, AssignmentInput{Address: addr("10.0.0.2"), Device: "router"}); err != nil {
		t.Fatal(err)
	}
	if p, _ := f.s.Plan(t.Context()); p.Subnets[0].NextFree.IsValid() {
		t.Errorf("a full subnet offers %s", p.Subnets[0].NextFree)
	}
	if got := broadcast(prefix("10.20.0.0/22")); got != addr("10.20.3.255") {
		t.Errorf("the broadcast address of 10.20.0.0/22 is %s", got)
	}
}
