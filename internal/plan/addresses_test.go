package plan

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/history"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/probe"
)

// fakeProber answers for the addresses it holds, with their MACs, from
// lab-1.
type fakeProber struct {
	answers map[netip.Addr]string
	calls   [][]netip.Addr
	machine int64
}

func (p *fakeProber) Probe(_ context.Context, _ netip.Prefix, addresses []netip.Addr) (probe.Result, error) {
	p.calls = append(p.calls, addresses)
	r := probe.Result{From: "lab-1", Machine: p.machine}
	for _, a := range addresses {
		if mac, ok := p.answers[a]; ok {
			r.Seen = append(r.Seen, machines.Seen{Address: a, MAC: mac})
		}
	}
	return r, nil
}

func (p *fakeProber) Via(context.Context, netip.Prefix) (string, int64, error) {
	return "lab-1", p.machine, nil
}

// seen records an address as a machine's read would.
func (f *fixture) seen(t *testing.T, address, mac string, at time.Time) {
	t.Helper()
	if _, err := f.db.Superuser.Exec(t.Context(), `
		INSERT INTO live.seen_addresses (address, mac, seen_by, how, first_seen, last_seen) VALUES ($1, $2, $3, 'neighbor', $4, $4)
		ON CONFLICT (address, mac) DO UPDATE SET last_seen = EXCLUDED.last_seen`, address, mac, f.lab1, at); err != nil {
		t.Fatal(err)
	}
}

// network gives lab-1 a network as the machines package records it.
func (f *fixture) network(t *testing.T, machine int64, network string) {
	t.Helper()
	if _, err := f.db.Superuser.Exec(t.Context(), "UPDATE live.machines SET network = $2 WHERE id = $1", machine, network); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) flagged(t *testing.T) []flags.Flag {
	t.Helper()
	list, err := flags.New(f.db.Core).List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestAnAddressInUseOutsideThePlanIsFlaggedUntilResolved(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.s.UseFlags(flags.New(f.db.Core))
	f.lab(t)
	f.network(t, f.lab1, `{"interfaces": [{"name": "eth0", "mac": "52:54:00:4c:41:01", "addresses": ["192.168.150.11/24"]}]}`)
	if _, err := f.s.Assign(t.Context(), f.grace, AssignmentInput{Address: addr("192.168.150.11"), Machine: f.lab1, Interface: "eth0"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f.seen(t, "192.168.150.11", "52:54:00:4c:41:01", now)  // lab-1 itself.
	f.seen(t, "192.168.150.1", "52:54:00:78:3d:6e", now)   // The gateway.
	f.seen(t, "192.168.150.150", "52:54:00:00:01:50", now) // In the DHCP pool.
	f.seen(t, "192.168.150.12", "52:54:00:4c:41:02", now)  // Unknown.
	f.seen(t, "192.168.150.11", "52:54:00:aa:bb:cc", now)  // Another device on lab-1's address.
	f.seen(t, "192.168.150.30", "52:54:00:00:00:30", now.Add(-SeenFor-time.Hour))
	if err := f.s.Check(t.Context()); err != nil {
		t.Fatalf("check: %v", err)
	}
	list := f.flagged(t)
	if len(list) != 1 || !strings.Contains(list[0].Message, "1 address is in use in 192.168.150.0/24 outside the plan: 192.168.150.12") ||
		!strings.Contains(list[0].Message, "192.168.150.11 answers from 52:54:00:aa:bb:cc, not as lab-1 eth0") {
		t.Fatalf("the flags are %+v", list)
	}
	p, _ := f.s.Plan(t.Context())
	if got := p.Subnets[0].Unknown; len(got) != 2 {
		t.Errorf("the subnet's unknown addresses are %+v", got)
	}
	var old int
	_ = f.db.Superuser.QueryRow(t.Context(), "SELECT count(*) FROM live.seen_addresses WHERE address = '192.168.150.30'").Scan(&old)
	if old != 0 {
		t.Error("an address unseen for a week stays")
	}

	// lab-2 is assigned as the device it is; the other device leaves.
	if _, err := f.s.Assign(t.Context(), f.grace, AssignmentInput{Address: addr("192.168.150.12"), Device: "lab-2"}); err != nil {
		t.Fatalf("assign lab-2: %v", err)
	}
	if _, err := f.db.Superuser.Exec(t.Context(), "DELETE FROM live.seen_addresses WHERE mac = '52:54:00:aa:bb:cc'"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if list := f.flagged(t); len(list) != 0 {
		t.Errorf("the flag stays: %+v", list)
	}
}

func TestAnAddressThatAnswersItsProbeIsNotHandedOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.s.UseFlags(flags.New(f.db.Core))
	prober := &fakeProber{answers: map[netip.Addr]string{addr("192.168.150.20"): "52:54:00:00:00:20"}, machine: f.lab1}
	f.s.UseProber(prober)
	f.lab(t)
	if _, err := f.s.Assign(t.Context(), f.grace, AssignmentInput{Address: addr("192.168.150.20"), Device: "printer"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "answers its probe from lab-1") {
		t.Fatalf("an address that answers: %v", err)
	}
	if list := f.flagged(t); len(list) != 1 || !strings.Contains(list[0].Message, "192.168.150.20") {
		t.Errorf("the flags are %+v", list)
	}
	if _, err := f.s.Assign(t.Context(), f.grace, AssignmentInput{Address: addr("192.168.150.21"), Device: "printer"}); err != nil {
		t.Errorf("an address that does not answer: %v", err)
	}
	// An address seen in use is assigned to what uses it, without a probe.
	calls := len(prober.calls)
	if _, err := f.s.Assign(t.Context(), f.grace, AssignmentInput{Address: addr("192.168.150.20"), Device: "camera"}); err != nil || len(prober.calls) != calls {
		t.Errorf("assigning an address seen in use: %v, %d probes", err, len(prober.calls)-calls)
	}
	if list := f.flagged(t); len(list) != 0 {
		t.Errorf("the flag stays: %+v", list)
	}
}

func TestScanningIsAnAdminsConsentAndRecordsWhatAnswers(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.s.UseFlags(flags.New(f.db.Core))
	prober := &fakeProber{answers: map[netip.Addr]string{addr("192.168.150.13"): "52:54:00:4c:41:03"}, machine: f.lab1}
	f.s.UseProber(prober)
	subnet := f.lab(t)
	if _, err := f.s.Scan(t.Context(), subnet); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "an admin switches it on") {
		t.Errorf("scanning while it is off: %v", err)
	}
	if err := f.s.SetScanning(t.Context(), f.grace, subnet, true); err != nil {
		t.Fatalf("switch scanning on: %v", err)
	}
	engine := changes.New(f.db.Core, noScopes{}, f.s.Kinds())
	p, err := engine.Preview(t.Context(), f.grace, ScanKind, ScanParameters{Subnet: subnet})
	if err != nil || len(p.ApprovalReasons) != 0 || p.Steps[0].Name != "Probe every address of 192.168.150.0/24 from lab-1" {
		t.Fatalf("the scan's preview: %+v, %q, %v", p.Steps, p.ApprovalReasons, err)
	}
	if report, err := engine.Start(t.Context(), p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("scan: %s, %v", report.State, err)
	}
	if n := len(prober.calls[0]); n != 254 {
		t.Errorf("the scan probed %d addresses, want 254", n)
	}
	if list := f.flagged(t); len(list) != 1 || !strings.Contains(list[0].Message, "192.168.150.13") {
		t.Errorf("the flags are %+v", list)
	}
	entries, _ := history.List(t.Context(), f.db.Core, history.Filter{})
	if !slices.ContainsFunc(entries, func(e history.Entry) bool { return e.Summary == "scanning of 192.168.150.0/24: off → on" }) {
		t.Error("the history lacks the admin's consent to scanning")
	}
	wide, _ := f.s.AddSubnet(t.Context(), f.grace, SubnetInput{Network: prefix("10.0.0.0/16")})
	if err := f.s.SetScanning(t.Context(), f.grace, wide, true); !errors.Is(err, ErrInvalid) {
		t.Errorf("scanning a /16: %v", err)
	}
}

func TestSubnetsOnMachinesAreSuggestedUntilAddedOrDismissed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.network(t, f.lab1, `{"interfaces": [
		{"name": "eth0", "addresses": ["192.168.150.11/24"]},
		{"name": "eth1", "addresses": ["10.99.0.1/24"]},
		{"name": "eth2", "addresses": ["169.254.10.1/16"]}],
		"routes": [{"destination": "default", "gateway": "192.168.150.1", "interface": "eth0"}]}`)
	p, err := f.s.Plan(t.Context())
	if err != nil || len(p.Suggestions) != 2 {
		t.Fatalf("the suggestions: %+v, %v", p.Suggestions, err)
	}
	if sg := p.Suggestions[0]; sg.Network != prefix("192.168.150.0/24") || sg.Gateway != addr("192.168.150.1") || !slices.Equal(sg.On, []string{"lab-1 eth0"}) {
		t.Errorf("the first suggestion is %+v", sg)
	}
	if _, err := f.s.AddSubnet(t.Context(), f.grace, SubnetInput{Network: prefix("192.168.150.0/24"), Gateway: addr("192.168.150.1")}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Dismiss(t.Context(), f.grace, prefix("10.99.0.0/24")); err != nil {
		t.Fatal(err)
	}
	if p, _ := f.s.Plan(t.Context()); len(p.Suggestions) != 0 {
		t.Errorf("the suggestions stay: %+v", p.Suggestions)
	}
	entries, _ := history.List(t.Context(), f.db.Core, history.Filter{})
	if !slices.ContainsFunc(entries, func(e history.Entry) bool {
		return e.Summary == "suggested range 10.99.0.0/24: suggested → dismissed"
	}) {
		t.Error("the history lacks the dismissal")
	}
}

func TestARoundOfReadsTellsWhoFollowsThePlanWhatItFound(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.lab(t)
	told := 0
	f.s.OnChange(func() { told++ })
	now := time.Now()
	f.seen(t, "192.168.150.12", "52:54:00:4c:41:02", now)
	f.s.Round(t.Context())
	if told != 1 {
		t.Errorf("a new unknown address told %d times, want once", told)
	}
	f.seen(t, "192.168.150.12", "52:54:00:4c:41:02", now.Add(time.Minute))
	f.s.Round(t.Context())
	if told != 1 {
		t.Errorf("seeing the same address again told %d times, want none", told-1)
	}
	f.seen(t, "192.168.150.13", "52:54:00:4c:41:03", now)
	f.s.Round(t.Context())
	if told != 2 {
		t.Errorf("another unknown address told %d times in all, want twice", told)
	}
}

// noScopes approves every change and gives no scope reasons.
type noScopes struct{}

func (noScopes) MayApprove(context.Context, int64, []string) (bool, error)       { return true, nil }
func (noScopes) ScopeReasons(context.Context, int64, []string) ([]string, error) { return nil, nil }
func (noScopes) ConfirmSecondFactor(context.Context, int64, string) error        { return nil }

func TestAStickHoldsItsAddressUntilItIsHandedToTheMachine(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.lab(t)
	stick, held := "USB stick 7", addr("192.168.150.40")
	if err := f.s.Hold(t.Context(), f.grace, held, stick, "until 2026-12-01 10:00 UTC"); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.s.Holds(t.Context(), held, stick); err != nil || !ok {
		t.Fatalf("the stick holds %s: %v, %v", held, ok, err)
	}
	if offered, err := f.s.Offer(t.Context(), f.subnetOf(t, held)); err != nil || offered == held {
		t.Errorf("the plan offers %s: %v", offered, err)
	}
	if err := f.s.Hand(t.Context(), f.grace, held, "USB stick 8", f.lab1, "eno1"); !errors.Is(err, ErrInvalid) {
		t.Errorf("another stick's address was handed over: %v", err)
	}
	if err := f.s.Hand(t.Context(), f.grace, held, stick, f.lab1, "eno1"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := f.s.Holds(t.Context(), held, stick); ok {
		t.Error("the stick still holds the address")
	}
	if err := f.s.Usable(t.Context(), held, f.lab1, "eno1"); err != nil {
		t.Errorf("the address is not lab-1's: %v", err)
	}
	other := addr("192.168.150.41")
	if err := f.s.Hold(t.Context(), f.grace, other, "USB stick 9", ""); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Release(t.Context(), f.grace, other, "USB stick 9"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Usable(t.Context(), other, f.lab1, "eno2"); err != nil {
		t.Errorf("a released address is not free: %v", err)
	}
	entries, err := history.List(t.Context(), f.db.Core, history.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var summaries []string
	for _, e := range entries {
		if e.Kind == history.PlanEdit {
			summaries = append(summaries, e.Summary)
		}
	}
	for _, want := range []string{
		"address 192.168.150.40: none → device USB stick 7 (until 2026-12-01 10:00 UTC)",
		"address 192.168.150.40: device USB stick 7 → lab-1 eno1",
		"address 192.168.150.41: device USB stick 9 → none",
	} {
		if !slices.Contains(summaries, want) {
			t.Errorf("the history lacks %q: %q", want, summaries)
		}
	}
}

func TestAWipedMachineGivesEveryAddressBack(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.lab(t)
	for _, a := range []AssignmentInput{
		{Address: addr("192.168.150.42"), Machine: f.lab1, Interface: "eno1"},
		{Address: addr("192.168.150.43"), Machine: f.lab1, Interface: "eno2"},
		{Address: addr("192.168.150.44"), Device: "printer"},
	} {
		if _, err := f.s.Assign(t.Context(), f.grace, a); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.s.TakeBackAll(t.Context(), f.grace, f.lab1); err != nil {
		t.Fatal(err)
	}
	var left []string
	rows, err := f.db.Core.Query(t.Context(), "SELECT host(address) FROM facts.assignments WHERE address << '192.168.150.40/29' ORDER BY address")
	if err != nil {
		t.Fatal(err)
	}
	left, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(left, []string{"192.168.150.44"}) {
		t.Errorf("the assignments left: %v", left)
	}
}

// subnetOf returns the plan subnet holding address.
func (f *fixture) subnetOf(t *testing.T, address netip.Addr) int64 {
	t.Helper()
	var id int64
	if err := f.db.Core.QueryRow(t.Context(), "SELECT id FROM facts.subnets WHERE network >> $1", address).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestOffersForOneChangeAreEachTheirOwn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.lab(t)
	subnet := f.subnetOf(t, addr("192.168.150.40"))
	first, err := f.s.Offer(t.Context(), subnet)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.s.Offer(t.Context(), subnet, first)
	if err != nil || second == first {
		t.Fatalf("the second offer: %s after %s, %v", second, first, err)
	}
	third, err := f.s.Offer(t.Context(), subnet, first, second)
	if err != nil || third == first || third == second {
		t.Errorf("the third offer: %s after %s and %s, %v", third, first, second, err)
	}
	if again, _ := f.s.Offer(t.Context(), subnet); again != first {
		t.Errorf("an offer for another change: %s, want %s again", again, first)
	}
}
