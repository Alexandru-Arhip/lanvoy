package plan

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// SpaceThresholds are where a subnet is flagged, as design/features/dashboard.md
// sets them: 90% of its addresses used, for attention, falling back 5 points
// below; nothing to act on now.
var SpaceThresholds = flags.Thresholds{Attention: 0.9, ActNow: 2, Margin: 0.05}

// Usage is how much of a subnet Lanvoy can no longer hand out: of its host
// addresses, those assigned, those in reserved ranges, and its gateway.
type Usage struct {
	Hosts    int
	Assigned int
	Reserved int
	Gateway  bool
}

// Used is how many host addresses Lanvoy can no longer hand out.
func (u Usage) Used() int {
	used := u.Assigned + u.Reserved
	if u.Gateway {
		used++
	}
	return used
}

// Left is how many host addresses Lanvoy can still hand out.
func (u Usage) Left() int { return u.Hosts - u.Used() }

// Full is how much of the subnet is used, from 0 to 1; 0 for one without
// host addresses.
func (u Usage) Full() float64 {
	if u.Hosts == 0 {
		return 0
	}
	return float64(u.Used()) / float64(u.Hosts)
}

// UsageOf counts a subnet's host addresses, all but its network and
// broadcast addresses, by what holds each: the gateway, then an assignment,
// then a reserved range.
func UsageOf(sn Subnet) Usage {
	var u Usage
	assigned := map[netip.Addr]bool{}
	for _, a := range sn.Assignments {
		assigned[a.Address] = true
	}
	for addr := sn.Network.Addr().Next(); sn.Network.Contains(addr); addr = addr.Next() {
		if addr == broadcast(sn.Network) {
			break
		}
		u.Hosts++
		switch {
		case addr == sn.Gateway:
			u.Gateway = true
		case assigned[addr]:
			u.Assigned++
		case inReserved(sn, addr):
			u.Reserved++
		}
	}
	return u
}

func inReserved(sn Subnet, addr netip.Addr) bool {
	for _, r := range sn.Reserved {
		if addr.Compare(r.First) >= 0 && addr.Compare(r.Last) <= 0 {
			return true
		}
	}
	return false
}

// UsageText says a subnet's usage, as "229 of 254 used: 200 assigned, 28
// reserved, the gateway; 25 left to hand out".
func UsageText(u Usage) string {
	var parts []string
	if u.Assigned > 0 {
		parts = append(parts, fmt.Sprintf("%d assigned", u.Assigned))
	}
	if u.Reserved > 0 {
		parts = append(parts, fmt.Sprintf("%d reserved", u.Reserved))
	}
	if u.Gateway {
		parts = append(parts, "the gateway")
	}
	text := fmt.Sprintf("%d of %d used", u.Used(), u.Hosts)
	if len(parts) > 0 {
		text += ": " + strings.Join(parts, ", ")
	}
	return text + fmt.Sprintf("; %d left to hand out", u.Left())
}

// subnetSpaceFlag names the flag a subnet raises while 90% of its addresses
// are used.
func subnetSpaceFlag(subnet int64) string { return fmt.Sprintf("subnet space:%d", subnet) }

// flagSpace raises or clears each subnet's space flag, and clears those of
// subnets gone.
func (s *Service) flagSpace(ctx context.Context) error {
	p, err := s.Plan(ctx)
	if err != nil {
		return err
	}
	kept := map[string]bool{}
	for _, sn := range p.Subnets {
		u := UsageOf(sn)
		subject := subnetSpaceFlag(sn.ID)
		kept[subject] = true
		if err := s.flags.Measure(ctx, subject, SpaceThresholds, u.Full(), func(flags.Level) string {
			return fmt.Sprintf("The subnet %s is %d%% used: %s. Widen it, or free addresses, before Lanvoy has none left to hand out.",
				sn.Network, int(u.Full()*100), UsageText(u))
		}); err != nil {
			return err
		}
	}
	raised, err := s.flags.List(ctx)
	if err != nil {
		return err
	}
	for _, f := range raised {
		if f.Kind() == "subnet space" && !kept[f.Subject] {
			if err := s.flags.Clear(ctx, f.Subject); err != nil {
				return err
			}
		}
	}
	return nil
}
