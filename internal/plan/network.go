package plan

import (
	"context"
	"errors"
	"net/netip"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// The address plan as network changes use it, as design/features/network.md
// describes: an interface Lanvoy sets up takes its address from the plan
// subnet on its VLAN, probed and assigned when the change runs, and gives it
// back when removed; an address that moves to another interface keeps its
// assignment, which follows it.

// maxOffers bounds the addresses Offer probes before it gives up.
const maxOffers = 16

// SubnetForNetwork returns a plan subnet's range and its VLAN's ID, zero
// when untagged.
func (s *Service) SubnetForNetwork(ctx context.Context, id int64) (netip.Prefix, int, error) {
	var network netip.Prefix
	var vlan *int
	if err := s.db.QueryRow(ctx, `
		SELECT s.network, v.vlan_id FROM facts.subnets s LEFT JOIN facts.vlans v ON v.id = s.vlan WHERE s.id = $1`, id).Scan(&network, &vlan); err != nil {
		return netip.Prefix{}, 0, notFound(err)
	}
	if vlan == nil {
		return network, 0, nil
	}
	return network, *vlan, nil
}

// subnetWith returns the plan's subnet that holds address, or the one of
// id when id is set.
func (s *Service) subnetWith(ctx context.Context, id int64, address netip.Addr) (Subnet, error) {
	p, err := s.Plan(ctx)
	if err != nil {
		return Subnet{}, err
	}
	for _, sn := range p.Subnets {
		if (id != 0 && sn.ID == id) || (id == 0 && sn.Network.Contains(address)) {
			return sn, nil
		}
	}
	if id != 0 {
		return Subnet{}, ErrNotFound
	}
	return Subnet{}, invalid("%s lies in none of the plan's subnets", address)
}

// SubnetFor returns what the plan holds of a subnet, for a machine Lanvoy
// installs or inspects there.
func (s *Service) SubnetFor(ctx context.Context, id int64) (machines.SubnetFacts, error) {
	sn, err := s.subnetWith(ctx, id, netip.Addr{})
	if err != nil {
		return machines.SubnetFacts{}, err
	}
	facts := machines.SubnetFacts{Network: sn.Network, Gateway: sn.Gateway, DNSServers: sn.DNSServers, Domain: sn.Domain}
	if sn.VLAN != nil {
		facts.VLAN = sn.VLAN.VLANID
	}
	return facts, nil
}

// Offer returns the next address of a subnet Lanvoy would hand out that
// nothing is seen using and that answers no probe, besides the addresses
// offered already for the same change, as for each member of a cluster. One
// that answers is flagged, as when an engineer assigns it.
func (s *Service) Offer(ctx context.Context, subnet int64, besides ...netip.Addr) (netip.Addr, error) {
	sn, err := s.subnetWith(ctx, subnet, netip.Addr{})
	if err != nil {
		return netip.Addr{}, err
	}
	for _, a := range besides {
		sn.Assignments = append(sn.Assignments, Assignment{Address: a})
	}
	for range maxOffers {
		a := nextFree(sn)
		if !a.IsValid() {
			return netip.Addr{}, invalid("%s has no free address", sn.Network)
		}
		var seen bool
		if err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM live.seen_addresses WHERE address = $1 AND last_seen > $2)",
			a, s.seenSince()).Scan(&seen); err != nil {
			return netip.Addr{}, err
		}
		if !seen {
			err := s.probeFree(ctx, a)
			if err == nil {
				return a, nil
			}
			if !errors.Is(err, ErrInvalid) {
				return netip.Addr{}, err
			}
		}
		sn.Assignments = append(sn.Assignments, Assignment{Address: a})
	}
	return netip.Addr{}, invalid("the first %d free addresses of %s are all in use outside the plan", maxOffers, sn.Network)
}

// Usable fails unless address may go to the machine's interface: free in
// its subnet, or assigned to that interface already.
func (s *Service) Usable(ctx context.Context, address netip.Addr, machine int64, iface string) error {
	var owner *int64
	var assigned string
	err := s.db.QueryRow(ctx, "SELECT machine_id, interface FROM facts.assignments WHERE address = $1", address).Scan(&owner, &assigned)
	if err == nil {
		if owner != nil && *owner == machine && assigned == iface {
			return nil
		}
		return invalid("%s is assigned already", address)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	sn, err := s.subnetWith(ctx, 0, address)
	if err != nil {
		return err
	}
	if !usable(sn, address) {
		return invalid("%s is %s", address, whyNot(sn, address))
	}
	return nil
}

// Give assigns address to the machine's interface, probed first, unless it
// is so already.
func (s *Service) Give(ctx context.Context, person int64, address netip.Addr, machine int64, iface string) error {
	var already bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM facts.assignments WHERE address = $1 AND machine_id = $2 AND interface = $3)",
		address, machine, iface).Scan(&already); err != nil || already {
		return err
	}
	_, err := s.Assign(ctx, person, AssignmentInput{Address: address, Machine: machine, Interface: iface})
	return err
}

// TakeBack removes the machine's assignment of address, if it has one.
func (s *Service) TakeBack(ctx context.Context, person int64, address netip.Addr, machine int64) error {
	var id int64
	err := s.db.QueryRow(ctx, "SELECT id FROM facts.assignments WHERE address = $1 AND machine_id = $2", address, machine).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.Unassign(ctx, person, id)
}

// TakeBackAll removes every assignment of the machine's, as when it is
// wiped, each removal in the history.
func (s *Service) TakeBackAll(ctx context.Context, person, machine int64) error {
	rows, err := s.db.Query(ctx, "SELECT id FROM facts.assignments WHERE machine_id = $1 ORDER BY address", machine)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.Unassign(ctx, person, id); err != nil {
			return err
		}
	}
	return nil
}

// Hold assigns address to a device named holder, such as a USB stick that
// carries it, probed first.
func (s *Service) Hold(ctx context.Context, person int64, address netip.Addr, holder, note string) error {
	_, err := s.Assign(ctx, person, AssignmentInput{Address: address, Device: holder, Note: note})
	return err
}

// Release removes holder's assignment of address, if it has one.
func (s *Service) Release(ctx context.Context, person int64, address netip.Addr, holder string) error {
	var id int64
	err := s.db.QueryRow(ctx, "SELECT id FROM facts.assignments WHERE address = $1 AND device = $2", address, holder).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.Unassign(ctx, person, id)
}

// Holds reports whether holder holds address.
func (s *Service) Holds(ctx context.Context, address netip.Addr, holder string) (bool, error) {
	var held bool
	err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM facts.assignments WHERE address = $1 AND device = $2)", address, holder).Scan(&held)
	return held, err
}

// Hand moves holder's assignment of address to the machine's interface,
// unprobed, since the machine answers there already.
func (s *Service) Hand(ctx context.Context, person int64, address netip.Addr, holder string, machine int64, iface string) error {
	err := s.edit(ctx, func(tx pgx.Tx) error {
		var hostName string
		if err := tx.QueryRow(ctx, "SELECT host_name FROM live.machines WHERE id = $1", machine).Scan(&hostName); err != nil {
			return notFound(err)
		}
		tag, err := tx.Exec(ctx, `
			UPDATE facts.assignments SET machine_id = $3, interface = $4, device = '', note = ''
			WHERE address = $1 AND device = $2`, address, holder, machine, iface)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return invalid("%s is no longer held for %s", address, holder)
		}
		return record(ctx, tx, person, machine, "address "+address.String(), "device "+holder,
			assignmentText(AssignmentInput{Machine: machine, Interface: iface}, hostName))
	})
	if err == nil {
		s.checkSoon(machine)
	}
	return err
}

// Follow moves the machine's assignments from one of its interfaces to
// another, as its addresses moved, each move entering the history.
func (s *Service) Follow(ctx context.Context, person, machine int64, from, to string) error {
	return s.edit(ctx, func(tx pgx.Tx) error {
		var hostName string
		if err := tx.QueryRow(ctx, "SELECT host_name FROM live.machines WHERE id = $1", machine).Scan(&hostName); err != nil {
			return notFound(err)
		}
		rows, err := tx.Query(ctx, "UPDATE facts.assignments SET interface = $3 WHERE machine_id = $1 AND interface = $2 RETURNING address", machine, from, to)
		if err != nil {
			return err
		}
		moved, err := pgx.CollectRows(rows, pgx.RowTo[netip.Addr])
		if err != nil {
			return err
		}
		for _, a := range moved {
			if err := record(ctx, tx, person, machine, "address "+a.String(), hostName+" "+from, hostName+" "+to); err != nil {
				return err
			}
		}
		return nil
	})
}
