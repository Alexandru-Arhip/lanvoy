package plan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/probe"
)

const (
	// SeenFor is how long an address stays seen after it last answered.
	SeenFor = 7 * 24 * time.Hour
	// ScanEvery is how often Lanvoy scans a subnet whose scanning is on.
	ScanEvery = 24 * time.Hour
	// MaxScan is the most addresses a scan probes: a /20.
	MaxScan = 4094
	// ScanKind probes every address of a subnet whose scanning is on.
	ScanKind = "scan-subnet"
)

// Prober probes addresses; the probe package provides it.
type Prober interface {
	Probe(ctx context.Context, subnet netip.Prefix, addresses []netip.Addr) (probe.Result, error)
	Via(ctx context.Context, subnet netip.Prefix) (string, int64, error)
}

// UseProber has the plan probe addresses before handing them out, and scan.
func (s *Service) UseProber(p Prober) { s.prober = p }

// UseFlags has the plan flag the addresses in use outside it.
func (s *Service) UseFlags(f *flags.Service) { s.flags = f }

// Unknown is an address seen in use in a subnet that the plan does not
// account for, or an assigned one answering with another MAC than its
// machine's interface.
type Unknown struct {
	Address  netip.Addr
	MAC      string
	SeenBy   string // The machine that saw it, or the Lanvoy machine.
	LastSeen time.Time
	// Conflict names the assignment it contradicts, when it is assigned.
	Conflict string
}

// Suggestion is a range on managed machines' interfaces that the plan does
// not cover.
type Suggestion struct {
	Network netip.Prefix
	On      []string // Each machine and interface, such as "lab-1 enp1s0".
	Gateway netip.Addr
}

// seenSince is the oldest time an address counts as seen.
func (s *Service) seenSince() time.Time { return s.now().Add(-SeenFor) }

// unknowns reads what each subnet's seen addresses hold that the plan does
// not account for.
func (s *Service) unknowns(ctx context.Context) (map[int64][]Unknown, error) {
	rows, err := s.db.Query(ctx, `
		SELECT s.id, sa.address, sa.mac, coalesce(m.host_name, $2), sa.last_seen,
		       a.machine_id, coalesce(am.host_name, ''), coalesce(a.interface, ''), coalesce(am.network, 'null'::jsonb)
		FROM live.seen_addresses sa
		JOIN facts.subnets s ON s.network >> sa.address
		LEFT JOIN live.machines m ON m.id = sa.seen_by
		LEFT JOIN facts.assignments a ON a.address = sa.address
		LEFT JOIN live.machines am ON am.id = a.machine_id
		WHERE sa.last_seen > $1
		  AND sa.address <> host(network(s.network))::inet AND sa.address <> host(broadcast(s.network))::inet
		  AND sa.address IS DISTINCT FROM s.gateway
		  AND NOT EXISTS (SELECT FROM facts.reserved_ranges r WHERE r.subnet = s.id AND sa.address BETWEEN r.first AND r.last)
		ORDER BY sa.address, sa.mac`, s.seenSince(), probe.LanvoyMachine)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]Unknown{}
	for rows.Next() {
		var subnet int64
		var u Unknown
		var assignedTo *int64
		var hostName, iface string
		var network json.RawMessage
		if err := rows.Scan(&subnet, &u.Address, &u.MAC, &u.SeenBy, &u.LastSeen, &assignedTo, &hostName, &iface, &network); err != nil {
			return nil, err
		}
		if assignedTo == nil {
			// Assigned to a device, or to nothing: a device answers as
			// it will; nothing assigned is unknown.
			var device bool
			if err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM facts.assignments WHERE address = $1)", u.Address).Scan(&device); err != nil {
				return nil, err
			}
			if !device {
				out[subnet] = append(out[subnet], u)
			}
			continue
		}
		if mac := interfaceMAC(network, iface); u.MAC != "" && mac != "" && !strings.EqualFold(mac, u.MAC) {
			u.Conflict = hostName + " " + iface
			out[subnet] = append(out[subnet], u)
		}
	}
	return out, rows.Err()
}

// interfaceMAC finds an interface's MAC in a machine's network, as the
// machines package records it.
func interfaceMAC(network json.RawMessage, name string) string {
	var n struct {
		Interfaces []struct {
			Name string `json:"name"`
			MAC  string `json:"mac"`
		} `json:"interfaces"`
	}
	if json.Unmarshal(network, &n) != nil {
		return ""
	}
	for _, i := range n.Interfaces {
		if i.Name == name {
			return i.MAC
		}
	}
	return ""
}

// unknownFlag names the flag a subnet raises while addresses in it are in
// use outside the plan.
func unknownFlag(subnet int64) string { return fmt.Sprintf("unknown addresses:%d", subnet) }

// Check forgets addresses unseen for SeenFor, then raises or clears each
// subnet's flags: for the addresses in use outside the plan, and for its
// space.
func (s *Service) Check(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, "DELETE FROM live.seen_addresses WHERE last_seen <= $1", s.seenSince()); err != nil {
		return err
	}
	if s.flags == nil {
		return nil
	}
	if err := s.flagSpace(ctx); err != nil {
		return err
	}
	unknown, err := s.unknowns(ctx)
	if err != nil {
		return err
	}
	rows, err := s.db.Query(ctx, "SELECT id, network FROM facts.subnets")
	if err != nil {
		return err
	}
	type subnet struct {
		id      int64
		network netip.Prefix
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (subnet, error) {
		var sn subnet
		err := row.Scan(&sn.id, &sn.network)
		return sn, err
	})
	if err != nil {
		return err
	}
	for _, sn := range all {
		list := unknown[sn.id]
		if len(list) == 0 {
			if err := s.flags.Clear(ctx, unknownFlag(sn.id)); err != nil {
				return err
			}
			continue
		}
		var outside, conflicts []string
		for _, u := range list {
			if u.Conflict != "" {
				conflicts = append(conflicts, fmt.Sprintf("%s answers from %s, not as %s", u.Address, u.MAC, u.Conflict))
			} else if !slices.Contains(outside, u.Address.String()) {
				outside = append(outside, u.Address.String())
			}
		}
		var parts []string
		if len(outside) > 0 {
			word := "addresses are"
			if len(outside) == 1 {
				word = "address is"
			}
			parts = append(parts, fmt.Sprintf("%d %s in use in %s outside the plan: %s", len(outside), word, sn.network, strings.Join(outside, ", ")))
		}
		if len(conflicts) > 0 {
			parts = append(parts, "the plan's addresses in "+sn.network.String()+" answer from other devices: "+strings.Join(conflicts, "; "))
		}
		if err := s.flags.Raise(ctx, unknownFlag(sn.id), flags.Attention, strings.Join(parts, "; ")+"."); err != nil {
			return err
		}
	}
	return nil
}

// Round runs after each round of machine reads: it raises and clears the
// flags, and tells who follows the plan when the reads found other unknown
// addresses or suggested subnets than the last round did.
func (s *Service) Round(ctx context.Context) {
	_ = s.Check(ctx)
	unknown, err := s.unknowns(ctx)
	if err != nil {
		return
	}
	suggestions, err := s.Suggestions(ctx)
	if err != nil {
		return
	}
	var found []string
	for subnet, list := range unknown {
		for _, u := range list {
			found = append(found, fmt.Sprintf("%d %s %s %s", subnet, u.Address, u.MAC, u.Conflict))
		}
	}
	for _, sg := range suggestions {
		found = append(found, fmt.Sprintf("%s %s %s", sg.Network, strings.Join(sg.On, ","), sg.Gateway))
	}
	slices.Sort(found)
	text := strings.Join(found, "\n")
	s.foundMu.Lock()
	changed := text != s.found
	s.found = text
	s.foundMu.Unlock()
	if changed && s.changed != nil {
		s.changed()
	}
}

// recordSeen records what a probe found as seen now.
func (s *Service) recordSeen(ctx context.Context, how string, r probe.Result) error {
	var by *int64
	if r.Machine != 0 {
		by = &r.Machine
	}
	for _, seen := range r.Seen {
		if _, err := s.db.Exec(ctx, `
			INSERT INTO live.seen_addresses (address, mac, seen_by, how, first_seen, last_seen) VALUES ($1, $2, $3, $4, $5, $5)
			ON CONFLICT (address, mac) DO UPDATE SET seen_by = EXCLUDED.seen_by, how = EXCLUDED.how, last_seen = EXCLUDED.last_seen`,
			seen.Address, seen.MAC, by, how, s.now()); err != nil {
			return err
		}
	}
	return nil
}

// probeFree probes an address no one is known to use before the plan hands
// it out, and refuses it, flagged, when something answers.
func (s *Service) probeFree(ctx context.Context, address netip.Addr) error {
	if s.prober == nil {
		return nil
	}
	var known bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM live.seen_addresses WHERE address = $1 AND last_seen > $2)",
		address, s.seenSince()).Scan(&known); err != nil {
		return err
	}
	if known {
		return nil
	}
	var network netip.Prefix
	err := s.db.QueryRow(ctx, "SELECT network FROM facts.subnets WHERE network >> $1", address).Scan(&network)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // Assign says why.
	}
	if err != nil {
		return err
	}
	r, err := s.prober.Probe(ctx, network, []netip.Addr{address})
	if err != nil {
		return fmt.Errorf("probe %s: %w", address, err)
	}
	if len(r.Seen) == 0 {
		return nil
	}
	if err := s.recordSeen(ctx, "probe", r); err != nil {
		return err
	}
	_ = s.Check(ctx)
	return invalid("%s answers its probe from %s: something uses it outside the plan. Once it shows among the unknown addresses, assign it to that device", address, r.From)
}

// SetScanning switches scanning of a subnet on or off: an admin's consent
// to probing every address in it, which some networks forbid.
func (s *Service) SetScanning(ctx context.Context, person, subnet int64, on bool) error {
	return s.edit(ctx, func(tx pgx.Tx) error {
		var network netip.Prefix
		var was bool
		if err := tx.QueryRow(ctx, "SELECT network, scanning FROM facts.subnets WHERE id = $1 FOR UPDATE", subnet).Scan(&network, &was); err != nil {
			return notFound(err)
		}
		if on && hosts(network) > MaxScan {
			return invalid("Lanvoy scans subnets of /20 or smaller, of at most %d addresses", MaxScan)
		}
		if was == on {
			return nil
		}
		if _, err := tx.Exec(ctx, "UPDATE facts.subnets SET scanning = $2 WHERE id = $1", subnet, on); err != nil {
			return err
		}
		return record(ctx, tx, person, 0, "scanning of "+network.String(), onOff(was), onOff(on))
	})
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// hosts counts a subnet's addresses Lanvoy may hand out or probe.
func hosts(p netip.Prefix) int {
	return 1<<(32-p.Bits()) - 2
}

// Scan probes every address of a subnet whose scanning is on, and records
// what answered.
func (s *Service) Scan(ctx context.Context, subnet int64) (probe.Result, error) {
	var network netip.Prefix
	var on bool
	if err := s.db.QueryRow(ctx, "SELECT network, scanning FROM facts.subnets WHERE id = $1", subnet).Scan(&network, &on); err != nil {
		return probe.Result{}, notFound(err)
	}
	if !on {
		return probe.Result{}, invalid("scanning of %s is off; an admin switches it on", network)
	}
	if s.prober == nil {
		return probe.Result{}, errors.New("probing is not set up")
	}
	var addresses []netip.Addr
	last := broadcast(network)
	for a := network.Addr().Next(); a.Compare(last) < 0; a = a.Next() {
		addresses = append(addresses, a)
	}
	r, err := s.prober.Probe(ctx, network, addresses)
	if err != nil {
		return probe.Result{}, fmt.Errorf("scan %s: %w", network, err)
	}
	if err := s.recordSeen(ctx, "scan", r); err != nil {
		return probe.Result{}, err
	}
	if _, err := s.db.Exec(ctx, `
		INSERT INTO live.subnet_scans (subnet, scanned_at) VALUES ($1, $2)
		ON CONFLICT (subnet) DO UPDATE SET scanned_at = EXCLUDED.scanned_at`, subnet, s.now()); err != nil {
		return probe.Result{}, err
	}
	_ = s.Check(ctx)
	if s.changed != nil {
		s.changed()
	}
	return r, nil
}

// RunScans scans each subnet whose scanning is on once a day, until ctx
// ends.
func (s *Service) RunScans(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		rows, err := s.db.Query(ctx, `
			SELECT s.id FROM facts.subnets s LEFT JOIN live.subnet_scans sc ON sc.subnet = s.id
			WHERE s.scanning AND (sc.scanned_at IS NULL OR sc.scanned_at <= $1)`, s.now().Add(-ScanEvery))
		if err == nil {
			ids, _ := pgx.CollectRows(rows, pgx.RowTo[int64])
			for _, id := range ids {
				_, _ = s.Scan(ctx, id)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Dismiss records a suggested range as no part of the plan.
func (s *Service) Dismiss(ctx context.Context, person int64, network netip.Prefix) error {
	network = network.Masked()
	if !network.IsValid() || !network.Addr().Is4() {
		return invalid("a suggestion is an IPv4 range")
	}
	return s.edit(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "INSERT INTO facts.dismissed_ranges (network) VALUES ($1) ON CONFLICT DO NOTHING", network)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return record(ctx, tx, person, 0, "suggested range "+network.String(), "suggested", "dismissed")
	})
}

// Suggestions lists the ranges on managed machines' interfaces that no
// plan subnet covers and no one dismissed, with a gateway guessed from a
// default route through the interface.
func (s *Service) Suggestions(ctx context.Context) ([]Suggestion, error) {
	rows, err := s.db.Query(ctx, "SELECT host_name, network FROM live.machines WHERE network IS NOT NULL ORDER BY host_name")
	if err != nil {
		return nil, err
	}
	type machine struct {
		hostName string
		network  struct {
			Interfaces []struct {
				Name      string   `json:"name"`
				Addresses []string `json:"addresses"`
			} `json:"interfaces"`
			Routes []struct {
				Destination string `json:"destination"`
				Gateway     string `json:"gateway"`
				Interface   string `json:"interface"`
			} `json:"routes"`
		}
	}
	machines, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (machine, error) {
		var m machine
		var raw json.RawMessage
		if err := row.Scan(&m.hostName, &raw); err != nil {
			return m, err
		}
		return m, json.Unmarshal(raw, &m.network)
	})
	if err != nil {
		return nil, err
	}
	linkLocal := netip.MustParsePrefix("169.254.0.0/16")
	var list []Suggestion
	for _, m := range machines {
		for _, i := range m.network.Interfaces {
			for _, a := range i.Addresses {
				p, err := netip.ParsePrefix(a)
				if err != nil || !p.Addr().Is4() || p.Bits() > 30 || p.Bits() < 8 || linkLocal.Overlaps(p) || p.Addr().IsLoopback() {
					continue
				}
				network := p.Masked()
				var covered bool
				if err := s.db.QueryRow(ctx, `
					SELECT EXISTS (SELECT FROM facts.subnets WHERE network && $1) OR EXISTS (SELECT FROM facts.dismissed_ranges WHERE network = $1)`,
					network).Scan(&covered); err != nil {
					return nil, err
				}
				if covered {
					continue
				}
				k := slices.IndexFunc(list, func(sg Suggestion) bool { return sg.Network == network })
				if k < 0 {
					list = append(list, Suggestion{Network: network})
					k = len(list) - 1
				}
				list[k].On = append(list[k].On, m.hostName+" "+i.Name)
				for _, r := range m.network.Routes {
					if g, err := netip.ParseAddr(r.Gateway); err == nil && r.Destination == "default" && r.Interface == i.Name && network.Contains(g) {
						list[k].Gateway = g
					}
				}
			}
		}
	}
	return list, nil
}

// Kinds returns the plan's change kinds.
func (s *Service) Kinds() map[string]changes.Kind {
	return map[string]changes.Kind{ScanKind: s.scanAction}
}

// ScanParameters name the subnet a scan probes.
type ScanParameters struct {
	Subnet int64 `json:"subnet"`
}

func (s *Service) scanAction(raw json.RawMessage) (changes.Action, error) {
	var p ScanParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &scan{s: s, p: p}, nil
}

type scan struct {
	s *Service
	p ScanParameters
}

func (a *scan) Targets() []string { return []string{fmt.Sprintf("subnet:%d", a.p.Subnet)} }

func (a *scan) Access() bool { return false }

func (a *scan) Steps(ctx context.Context) ([]changes.Step, error) {
	var network netip.Prefix
	var on bool
	if err := a.s.db.QueryRow(ctx, "SELECT network, scanning FROM facts.subnets WHERE id = $1", a.p.Subnet).Scan(&network, &on); err != nil {
		return nil, notFound(err)
	}
	if !on {
		return nil, invalid("scanning of %s is off; an admin switches it on", network)
	}
	if a.s.prober == nil {
		return nil, errors.New("probing is not set up")
	}
	from, _, err := a.s.prober.Via(ctx, network)
	if err != nil {
		return nil, err
	}
	return []changes.Step{&scanStep{a: a, network: network, from: from}}, nil
}

// scanStep probes every address of a subnet and records what answered.
type scanStep struct {
	a       *scan
	network netip.Prefix
	from    string
}

func (st *scanStep) Name() string {
	return fmt.Sprintf("Probe every address of %s from %s", st.network, st.from)
}

// Effects: a scan only reads, so nothing needs undoing.
func (st *scanStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *scanStep) Done(context.Context) (bool, error) { return false, nil }

func (st *scanStep) Do(ctx context.Context) error {
	_, err := st.a.s.Scan(ctx, st.a.p.Subnet)
	return err
}

func (st *scanStep) Check(context.Context) error { return nil }
