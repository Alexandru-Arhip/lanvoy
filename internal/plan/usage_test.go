package plan

import (
	"strconv"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

func TestASubnetsUsageCountsWhatLanvoyCanNoLongerHandOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	subnet := f.lab(t)
	for _, a := range []string{"192.168.150.11", "192.168.150.2"} {
		if _, err := f.s.Assign(t.Context(), f.grace, AssignmentInput{Address: addr(a), Device: "device " + a}); err != nil {
			t.Fatalf("assign %s: %v", a, err)
		}
	}
	p, err := f.s.Plan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var u Usage
	for _, sn := range p.Subnets {
		if sn.ID == subnet {
			u = UsageOf(sn)
		}
	}
	if want := (Usage{Hosts: 254, Assigned: 2, Reserved: 100, Gateway: true}); u != want {
		t.Errorf("the usage is %+v, want %+v", u, want)
	}
	if got := UsageText(u); got != "103 of 254 used: 2 assigned, 100 reserved, the gateway; 151 left to hand out" {
		t.Errorf("the usage reads %q", got)
	}
}

func TestASubnetIsFlaggedOnce90PercentIsUsedUntilItFallsUnder85(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	fl := flags.New(f.db.Core)
	f.s.UseFlags(fl)
	ctx := t.Context()
	// A /28 has 14 host addresses: the gateway, and 12 assigned, is 13, 92%.
	subnet, err := f.s.AddSubnet(ctx, f.grace, SubnetInput{Network: prefix("10.20.0.0/28"), Gateway: addr("10.20.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	level := func() (flags.Level, string) {
		f, err := fl.Get(ctx, subnetSpaceFlag(subnet))
		if err != nil {
			return "", ""
		}
		return f.Level, f.Message
	}
	var ids []int64
	for i := 2; i <= 13; i++ {
		id, err := f.s.Assign(ctx, f.grace, AssignmentInput{Address: addr("10.20.0." + strconv.Itoa(i)), Device: "device"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		if l, _ := level(); i < 12 && l != "" {
			t.Errorf("with %d of 14 used, the subnet is flagged", i)
		}
	}
	if l, message := level(); l != flags.Attention ||
		message != "The subnet 10.20.0.0/28 is 92% used: 13 of 14 used: 12 assigned, the gateway; 1 left to hand out. Widen it, or free addresses, before Lanvoy has none left to hand out." {
		t.Errorf("at 13 of 14, the flag is %s %q", l, message)
	}
	// 12 of 14 is 85.7%: within 5 points, the flag stays; 11 of 14, 78.6%,
	// clears it.
	_ = f.s.Unassign(ctx, f.grace, ids[len(ids)-1])
	if l, _ := level(); l != flags.Attention {
		t.Errorf("at 12 of 14, the flag is %q, want it kept", l)
	}
	_ = f.s.Unassign(ctx, f.grace, ids[len(ids)-2])
	if l, _ := level(); l != "" {
		t.Errorf("at 11 of 14, the flag is %q, want none", l)
	}
	// A subnet gone takes its flag along.
	for _, id := range ids[:len(ids)-2] {
		_ = f.s.Unassign(ctx, f.grace, id)
	}
	if _, err := f.s.Reserve(ctx, f.grace, subnet, Range{First: addr("10.20.0.2"), Last: addr("10.20.0.14")}); err != nil {
		t.Fatal(err)
	}
	if l, _ := level(); l != flags.Attention {
		t.Errorf("with every address reserved, the flag is %q", l)
	}
	if err := f.s.RemoveSubnet(ctx, f.grace, subnet); err != nil {
		t.Fatalf("remove the subnet: %v", err)
	}
	if l, _ := level(); l != "" {
		t.Errorf("the flag of a subnet gone is %q", l)
	}
}
