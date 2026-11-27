package machines

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Seen is an address that answered, with the MAC that did, when one did.
type Seen struct {
	Address netip.Addr
	MAC     string
}

// recordSeen records m's neighbors and its own addresses as seen now.
func (s *Service) recordSeen(ctx context.Context, db execer, m Machine, n *Network, now time.Time) error {
	if n == nil {
		return nil
	}
	type seen struct{ address, mac, how string }
	var all []seen
	for _, i := range n.Interfaces {
		for _, a := range i.Addresses {
			address, _, _ := strings.Cut(a, "/")
			all = append(all, seen{address, i.MAC, "own"})
		}
	}
	for _, nb := range n.Neighbors {
		all = append(all, seen{nb.Address, nb.MAC, "neighbor"})
	}
	for _, x := range all {
		if _, err := db.Exec(ctx, `
			INSERT INTO live.seen_addresses (address, mac, seen_by, how, first_seen, last_seen) VALUES ($1, $2, $3, $4, $5, $5)
			ON CONFLICT (address, mac) DO UPDATE SET seen_by = EXCLUDED.seen_by, how = EXCLUDED.how, last_seen = EXCLUDED.last_seen`,
			x.address, x.mac, m.ID, x.how, now); err != nil {
			return err
		}
	}
	return nil
}

// InSubnet returns a machine Lanvoy reaches with an address in subnet, to
// probe from, and whether there is one.
func (s *Service) InSubnet(ctx context.Context, subnet netip.Prefix) (Machine, bool, error) {
	all, err := s.Machines(ctx)
	if err != nil {
		return Machine{}, false, err
	}
	for _, m := range all {
		if !m.Reachable || m.Network == nil {
			continue
		}
		for _, i := range m.Network.Interfaces {
			for _, a := range i.Addresses {
				if p, err := netip.ParsePrefix(a); err == nil && subnet.Contains(p.Addr()) {
					return m, true, nil
				}
			}
		}
	}
	return Machine{}, false, nil
}

// probeScript pings each address its input names, a few dozen at a time,
// then prints the neighbor table: an address with a MAC there answered ARP,
// even if it ignores ping.
const probeScript = `xargs -r -P 32 -n 1 ping -c 1 -W 1 >/dev/null 2>&1
ip -j -4 neigh show`

// ProbeFrom has m probe addresses on its own segment, and returns those
// that answered.
func (s *Service) ProbeFrom(ctx context.Context, m Machine, addresses []netip.Addr) ([]Seen, error) {
	var input strings.Builder
	want := map[netip.Addr]bool{}
	for _, a := range addresses {
		input.WriteString(a.String() + "\n")
		want[a] = true
	}
	out, err := s.runAsLanvoy(ctx, m, probeScript, []byte(input.String()))
	if err != nil {
		return nil, fmt.Errorf("probe from %s: %w", m.HostName, err)
	}
	var neighbors []ipNeigh
	if err := json.Unmarshal(out, &neighbors); err != nil {
		return nil, fmt.Errorf("read the neighbors of %s: %w", m.HostName, err)
	}
	var seen []Seen
	for _, nb := range neighbors {
		a, err := netip.ParseAddr(nb.Dst)
		if err != nil || !want[a] || nb.LLAddr == "" {
			continue
		}
		if len(nb.State) > 0 && (nb.State[0] == "FAILED" || nb.State[0] == "INCOMPLETE") {
			continue
		}
		seen = append(seen, Seen{Address: a, MAC: nb.LLAddr})
	}
	return seen, nil
}
