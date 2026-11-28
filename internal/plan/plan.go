// Package plan keeps the address plan, as design/features/network.md
// describes: the VLANs, subnets, reserved ranges and assignments engineers
// enter, from which Lanvoy hands out addresses. The plan is entered facts:
// anyone with an active account edits it directly, and every edit enters
// the history. IPv4 only.
package plan

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

const (
	// MaxDNSServers is the most DNS servers a subnet names.
	MaxDNSServers = 3
	// MaxText is the longest name, purpose or note the plan takes.
	MaxText = 200
)

var (
	// ErrInvalid means the plan refuses what was asked, as the error says.
	ErrInvalid = errors.New("the address plan refuses it")
	// ErrInUse means the part is in use and stays.
	ErrInUse = errors.New("it is in use")
	// ErrNotFound means the plan has no such part.
	ErrNotFound = errors.New("the address plan has no such part")
)

// VLAN is a VLAN of the plan.
type VLAN struct {
	ID     int64
	VLANID int
	Name   string
}

// Range is a reserved range: addresses Lanvoy never hands out.
type Range struct {
	ID          int64
	First, Last netip.Addr
	Purpose     string
}

// Assignment ties an address to a machine's interface, or to a device
// Lanvoy does not manage.
type Assignment struct {
	ID        int64
	Address   netip.Addr
	Machine   int64 // Zero for a device.
	HostName  string
	Interface string
	Device    string
	Note      string
}

// Subnet is a subnet of the plan, with its reserved ranges, its
// assignments and the next address Lanvoy would hand out.
type Subnet struct {
	ID         int64
	Network    netip.Prefix
	VLAN       *VLAN
	Gateway    netip.Addr // Invalid when it has none.
	DNSServers []netip.Addr
	// Domain is its DNS domain; empty when its addresses go unchecked.
	Domain      string
	Purpose     string
	Reserved    []Range
	Assignments []Assignment
	// Scanning is whether an admin switched scanning on.
	Scanning bool
	// Unknown are the addresses seen in use in it that the plan does not
	// account for.
	Unknown []Unknown
	// NextFree is the next address Lanvoy would hand out; invalid when
	// the subnet is full.
	NextFree netip.Addr
}

// Plan is the whole address plan.
type Plan struct {
	VLANs   []VLAN
	Subnets []Subnet
	// Suggestions are ranges on managed machines the plan does not cover.
	Suggestions []Suggestion
}

// SubnetInput is what an engineer enters of a subnet. Network is ignored
// when editing one, since a subnet's range is fixed.
type SubnetInput struct {
	Network    netip.Prefix
	VLAN       int64 // The plan's VLAN, or zero for none.
	Gateway    netip.Addr
	DNSServers []netip.Addr
	Domain     string
	Purpose    string
}

// domainPattern is a DNS domain of one or more labels, in lowercase.
var domainPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// normalized writes what an engineer enters of a subnet as the plan keeps
// it: its domain in lowercase, without a final dot.
func (in SubnetInput) normalized() SubnetInput {
	in.Domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(in.Domain), "."))
	return in
}

// AssignmentInput is what an engineer enters of an assignment: a machine
// and its interface, or a device.
type AssignmentInput struct {
	Address   netip.Addr
	Machine   int64
	Interface string
	Device    string
	Note      string
}

// Service keeps the plan in the record.
type Service struct {
	db      *pgxpool.Pool
	changed func()
	prober  Prober
	flags   *flags.Service
	now     func() time.Time
	// found is what the last round of reads found of the plan: its unknown
	// addresses and suggested subnets, to tell who follows the plan when it
	// changes.
	foundMu sync.Mutex
	found   string
	// dnsPort is where DNS servers answer; tests change it. dnsWork runs
	// the checks an edit of the plan asks for.
	dnsPort uint16
	dnsWork sync.WaitGroup
}

// New returns a Service on the record in db, connected as the core's role.
func New(db *pgxpool.Pool) *Service {
	return &Service{db: db, now: time.Now, dnsPort: 53}
}

// OnChange has the service call f after each edit of the plan.
func (s *Service) OnChange(f func()) {
	s.changed = f
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

func checkText(what, text string, required bool) error {
	switch {
	case required && strings.TrimSpace(text) == "":
		return invalid("a %s is needed", what)
	case utf8.RuneCountInString(text) > MaxText:
		return invalid("a %s has at most %d characters", what, MaxText)
	case strings.ContainsFunc(text, unicode.IsControl):
		return invalid("a %s cannot hold control characters", what)
	}
	return nil
}

// Plan reads the whole plan.
func (s *Service) Plan(ctx context.Context) (Plan, error) {
	var p Plan
	rows, err := s.db.Query(ctx, "SELECT id, vlan_id, name FROM facts.vlans ORDER BY vlan_id")
	if err != nil {
		return Plan{}, err
	}
	if p.VLANs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (VLAN, error) {
		var v VLAN
		err := row.Scan(&v.ID, &v.VLANID, &v.Name)
		return v, err
	}); err != nil {
		return Plan{}, err
	}
	rows, err = s.db.Query(ctx, "SELECT id, network, vlan, gateway, dns_servers, domain, purpose, scanning FROM facts.subnets ORDER BY network")
	if err != nil {
		return Plan{}, err
	}
	p.Subnets, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Subnet, error) {
		var sn Subnet
		var vlan *int64
		var gateway *netip.Addr
		err := row.Scan(&sn.ID, &sn.Network, &vlan, &gateway, &sn.DNSServers, &sn.Domain, &sn.Purpose, &sn.Scanning)
		if gateway != nil {
			sn.Gateway = *gateway
		}
		if vlan != nil {
			for i := range p.VLANs {
				if p.VLANs[i].ID == *vlan {
					sn.VLAN = &p.VLANs[i]
				}
			}
		}
		return sn, err
	})
	if err != nil {
		return Plan{}, err
	}
	unknown, err := s.unknowns(ctx)
	if err != nil {
		return Plan{}, err
	}
	if p.Suggestions, err = s.Suggestions(ctx); err != nil {
		return Plan{}, err
	}
	for i := range p.Subnets {
		sn := &p.Subnets[i]
		sn.Unknown = unknown[sn.ID]
		if sn.Reserved, err = s.ranges(ctx, s.db, sn.ID); err != nil {
			return Plan{}, err
		}
		if sn.Assignments, err = s.assignments(ctx, sn.ID); err != nil {
			return Plan{}, err
		}
		sn.NextFree = nextFree(*sn)
	}
	return p, nil
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (s *Service) ranges(ctx context.Context, db querier, subnet int64) ([]Range, error) {
	rows, err := db.Query(ctx, "SELECT id, first, last, purpose FROM facts.reserved_ranges WHERE subnet = $1 ORDER BY first", subnet)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Range, error) {
		var r Range
		err := row.Scan(&r.ID, &r.First, &r.Last, &r.Purpose)
		return r, err
	})
}

func (s *Service) assignments(ctx context.Context, subnet int64) ([]Assignment, error) {
	rows, err := s.db.Query(ctx, `
		SELECT a.id, a.address, coalesce(a.machine_id, 0), coalesce(m.host_name, ''), a.interface, a.device, a.note
		FROM facts.assignments a LEFT JOIN live.machines m ON m.id = a.machine_id
		WHERE a.subnet = $1 ORDER BY a.address`, subnet)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Assignment, error) {
		var a Assignment
		err := row.Scan(&a.ID, &a.Address, &a.Machine, &a.HostName, &a.Interface, &a.Device, &a.Note)
		return a, err
	})
}

// usable reports whether addr may be handed out in sn: inside it, neither
// its network, broadcast nor gateway address, outside its reserved ranges
// and assigned to nothing.
func usable(sn Subnet, addr netip.Addr) bool {
	if !sn.Network.Contains(addr) || addr == sn.Network.Addr() || addr == broadcast(sn.Network) || addr == sn.Gateway {
		return false
	}
	for _, r := range sn.Reserved {
		if addr.Compare(r.First) >= 0 && addr.Compare(r.Last) <= 0 {
			return false
		}
	}
	return !slices.ContainsFunc(sn.Assignments, func(a Assignment) bool { return a.Address == addr })
}

// nextFree returns the lowest address of sn Lanvoy would hand out.
func nextFree(sn Subnet) netip.Addr {
	for addr := sn.Network.Addr().Next(); sn.Network.Contains(addr); addr = addr.Next() {
		if usable(sn, addr) {
			return addr
		}
	}
	return netip.Addr{}
}

// broadcast returns a subnet's last address.
func broadcast(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().As4()
	host := 32 - p.Bits()
	for i := 3; i >= 0 && host > 0; i-- {
		n := min(host, 8)
		b[i] |= byte(1<<n - 1)
		host -= n
	}
	return netip.AddrFrom4(b)
}

// record writes one edit of the plan to the history, in tx.
func record(ctx context.Context, tx pgx.Tx, person, machine int64, part, before, after string) error {
	var m *int64
	if machine != 0 {
		m = &machine
	}
	_, err := tx.Exec(ctx, "INSERT INTO history.plan_edits (person_id, machine_id, part, before, after) VALUES ($1, $2, $3, $4, $5)",
		person, m, part, before, after)
	return err
}

// edit runs f in a transaction, then tells who follows the plan.
func (s *Service) edit(ctx context.Context, f func(tx pgx.Tx) error) error {
	if err := pgx.BeginFunc(ctx, s.db, f); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch pgErr.Code {
			case "23P01":
				return invalid("the subnet overlaps one the plan has")
			case "23505":
				return invalid("the plan has it already")
			}
		}
		return err
	}
	if s.changed != nil {
		s.changed()
	}
	_ = s.Check(ctx)
	return nil
}

func vlanText(v VLAN) string { return fmt.Sprintf("VLAN %d, %s", v.VLANID, v.Name) }

// AddVLAN adds a VLAN to the plan.
func (s *Service) AddVLAN(ctx context.Context, person int64, vlanID int, name string) (int64, error) {
	if vlanID < 1 || vlanID > 4094 {
		return 0, invalid("a VLAN ID is from 1 to 4094")
	}
	if err := checkText("VLAN name", name, true); err != nil {
		return 0, err
	}
	var id int64
	err := s.edit(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "INSERT INTO facts.vlans (vlan_id, name) VALUES ($1, $2) RETURNING id", vlanID, name).Scan(&id); err != nil {
			return err
		}
		return record(ctx, tx, person, 0, fmt.Sprintf("VLAN %d", vlanID), "none", vlanText(VLAN{VLANID: vlanID, Name: name}))
	})
	return id, err
}

// RenameVLAN renames one of the plan's VLANs.
func (s *Service) RenameVLAN(ctx context.Context, person, id int64, name string) error {
	if err := checkText("VLAN name", name, true); err != nil {
		return err
	}
	return s.edit(ctx, func(tx pgx.Tx) error {
		var v VLAN
		if err := tx.QueryRow(ctx, "SELECT vlan_id, name FROM facts.vlans WHERE id = $1 FOR UPDATE", id).Scan(&v.VLANID, &v.Name); err != nil {
			return notFound(err)
		}
		if _, err := tx.Exec(ctx, "UPDATE facts.vlans SET name = $2 WHERE id = $1", id, name); err != nil {
			return err
		}
		return record(ctx, tx, person, 0, fmt.Sprintf("VLAN %d", v.VLANID), vlanText(v), vlanText(VLAN{VLANID: v.VLANID, Name: name}))
	})
}

// RemoveVLAN removes a VLAN no subnet uses.
func (s *Service) RemoveVLAN(ctx context.Context, person, id int64) error {
	return s.edit(ctx, func(tx pgx.Tx) error {
		var v VLAN
		if err := tx.QueryRow(ctx, "SELECT vlan_id, name FROM facts.vlans WHERE id = $1 FOR UPDATE", id).Scan(&v.VLANID, &v.Name); err != nil {
			return notFound(err)
		}
		var used bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM facts.subnets WHERE vlan = $1)", id).Scan(&used); err != nil {
			return err
		}
		if used {
			return fmt.Errorf("%w: a subnet is on VLAN %d", ErrInUse, v.VLANID)
		}
		if _, err := tx.Exec(ctx, "DELETE FROM facts.vlans WHERE id = $1", id); err != nil {
			return err
		}
		return record(ctx, tx, person, 0, fmt.Sprintf("VLAN %d", v.VLANID), vlanText(v), "none")
	})
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (in SubnetInput) check(network netip.Prefix) error {
	if in.Gateway.IsValid() && (!in.Gateway.Is4() || !network.Contains(in.Gateway) ||
		in.Gateway == network.Masked().Addr() || in.Gateway == broadcast(network)) {
		return invalid("the gateway %s is not an address of %s", in.Gateway, network)
	}
	if len(in.DNSServers) > MaxDNSServers {
		return invalid("a subnet names at most %d DNS servers", MaxDNSServers)
	}
	for _, d := range in.DNSServers {
		if !d.Is4() {
			return invalid("the DNS server %s is not an IPv4 address", d)
		}
	}
	if in.Domain != "" && (len(in.Domain) > 253 || !domainPattern.MatchString(in.Domain)) {
		return invalid("%q is not a DNS domain, such as lab.example.com", in.Domain)
	}
	return checkText("purpose", in.Purpose, false)
}

func subnetText(in SubnetInput, vlan string) string {
	parts := []string{}
	if vlan != "" {
		parts = append(parts, vlan)
	}
	if in.Gateway.IsValid() {
		parts = append(parts, "gateway "+in.Gateway.String())
	}
	if len(in.DNSServers) > 0 {
		dns := make([]string, len(in.DNSServers))
		for i, d := range in.DNSServers {
			dns[i] = d.String()
		}
		parts = append(parts, "DNS "+strings.Join(dns, ", "))
	}
	if in.Domain != "" {
		parts = append(parts, "domain "+in.Domain)
	}
	if in.Purpose != "" {
		parts = append(parts, in.Purpose)
	}
	if len(parts) == 0 {
		return "entered"
	}
	return strings.Join(parts, "; ")
}

func (s *Service) vlanName(ctx context.Context, tx pgx.Tx, id int64) (*int64, string, error) {
	if id == 0 {
		return nil, "", nil
	}
	var v VLAN
	if err := tx.QueryRow(ctx, "SELECT vlan_id, name FROM facts.vlans WHERE id = $1", id).Scan(&v.VLANID, &v.Name); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", invalid("the plan has no such VLAN")
		}
		return nil, "", err
	}
	return &id, fmt.Sprintf("VLAN %d", v.VLANID), nil
}

func addrOrNil(a netip.Addr) *netip.Addr {
	if !a.IsValid() {
		return nil
	}
	return &a
}

// AddSubnet adds a subnet to the plan.
func (s *Service) AddSubnet(ctx context.Context, person int64, in SubnetInput) (int64, error) {
	in = in.normalized()
	network := in.Network.Masked()
	switch {
	case !network.IsValid() || !network.Addr().Is4():
		return 0, invalid("a subnet is an IPv4 range, such as 10.20.0.0/24")
	case network != in.Network:
		return 0, invalid("%s is not where its range starts; did you mean %s?", in.Network, network)
	case network.Bits() < 8 || network.Bits() > 30:
		return 0, invalid("a subnet is from /8 to /30")
	}
	if err := in.check(network); err != nil {
		return 0, err
	}
	var id int64
	err := s.edit(ctx, func(tx pgx.Tx) error {
		vlan, vlanText, err := s.vlanName(ctx, tx, in.VLAN)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO facts.subnets (network, vlan, gateway, dns_servers, domain, purpose) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
			network, vlan, addrOrNil(in.Gateway), nonNil(in.DNSServers), in.Domain, in.Purpose).Scan(&id); err != nil {
			return err
		}
		return record(ctx, tx, person, 0, "subnet "+network.String(), "none", subnetText(in, vlanText))
	})
	return id, err
}

func nonNil(list []netip.Addr) []netip.Addr {
	if list == nil {
		return []netip.Addr{}
	}
	return list
}

// EditSubnet changes a subnet's VLAN, gateway, DNS servers, domain and
// purpose; its range stays. The records its machines need are checked again.
func (s *Service) EditSubnet(ctx context.Context, person, id int64, in SubnetInput) error {
	in = in.normalized()
	var machines []int64
	err := s.edit(ctx, func(tx pgx.Tx) error {
		var before SubnetInput
		var vlan *int64
		var gateway *netip.Addr
		var network netip.Prefix
		if err := tx.QueryRow(ctx, "SELECT network, vlan, gateway, dns_servers, domain, purpose FROM facts.subnets WHERE id = $1 FOR UPDATE", id).Scan(
			&network, &vlan, &gateway, &before.DNSServers, &before.Domain, &before.Purpose); err != nil {
			return notFound(err)
		}
		if err := in.check(network); err != nil {
			return err
		}
		if gateway != nil {
			before.Gateway = *gateway
			if in.Gateway != *gateway && in.Gateway.IsValid() {
				var taken bool
				if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM facts.assignments WHERE address = $1)", in.Gateway).Scan(&taken); err != nil {
					return err
				}
				if taken {
					return invalid("%s is assigned; it cannot be the gateway", in.Gateway)
				}
			}
		}
		beforeVLAN := ""
		if vlan != nil {
			_, beforeVLAN, _ = s.vlanName(ctx, tx, *vlan)
		}
		newVLAN, vlanText, err := s.vlanName(ctx, tx, in.VLAN)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE facts.subnets SET vlan = $2, gateway = $3, dns_servers = $4, domain = $5, purpose = $6 WHERE id = $1",
			id, newVLAN, addrOrNil(in.Gateway), nonNil(in.DNSServers), in.Domain, in.Purpose); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT DISTINCT machine_id FROM facts.assignments WHERE subnet = $1 AND machine_id IS NOT NULL", id)
		if err != nil {
			return err
		}
		if machines, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
			return err
		}
		return record(ctx, tx, person, 0, "subnet "+network.String(), subnetText(before, beforeVLAN), subnetText(in, vlanText))
	})
	if err == nil && len(machines) > 0 {
		s.checkSoon(machines...)
	}
	return err
}

// RemoveSubnet removes a subnet that holds no assignments, with its
// reserved ranges.
func (s *Service) RemoveSubnet(ctx context.Context, person, id int64) error {
	return s.edit(ctx, func(tx pgx.Tx) error {
		var network netip.Prefix
		if err := tx.QueryRow(ctx, "SELECT network FROM facts.subnets WHERE id = $1 FOR UPDATE", id).Scan(&network); err != nil {
			return notFound(err)
		}
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM facts.assignments WHERE subnet = $1", id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%w: %s holds %d assignments; move them first", ErrInUse, network, n)
		}
		if _, err := tx.Exec(ctx, "DELETE FROM facts.subnets WHERE id = $1", id); err != nil {
			return err
		}
		return record(ctx, tx, person, 0, "subnet "+network.String(), "entered", "none")
	})
}

// lockedSubnet reads a subnet for an edit inside it, locking it so two
// edits do not hand out one address.
func (s *Service) lockedSubnet(ctx context.Context, tx pgx.Tx, id int64) (Subnet, error) {
	var sn Subnet
	var gateway *netip.Addr
	if err := tx.QueryRow(ctx, "SELECT id, network, gateway FROM facts.subnets WHERE id = $1 FOR UPDATE", id).Scan(&sn.ID, &sn.Network, &gateway); err != nil {
		return Subnet{}, notFound(err)
	}
	if gateway != nil {
		sn.Gateway = *gateway
	}
	var err error
	if sn.Reserved, err = s.ranges(ctx, tx, id); err != nil {
		return Subnet{}, err
	}
	rows, err := tx.Query(ctx, "SELECT address FROM facts.assignments WHERE subnet = $1", id)
	if err != nil {
		return Subnet{}, err
	}
	addrs, err := pgx.CollectRows(rows, pgx.RowTo[netip.Addr])
	for _, a := range addrs {
		sn.Assignments = append(sn.Assignments, Assignment{Address: a})
	}
	return sn, err
}

func rangeText(r Range) string {
	text := r.First.String() + " to " + r.Last.String()
	if r.Purpose != "" {
		text += ", " + r.Purpose
	}
	return text
}

// Reserve adds a reserved range to a subnet: none of its addresses may be
// assigned or reserved already.
func (s *Service) Reserve(ctx context.Context, person, subnet int64, r Range) (int64, error) {
	if err := checkText("purpose", r.Purpose, false); err != nil {
		return 0, err
	}
	var id int64
	err := s.edit(ctx, func(tx pgx.Tx) error {
		sn, err := s.lockedSubnet(ctx, tx, subnet)
		if err != nil {
			return err
		}
		switch {
		case !r.First.Is4() || !r.Last.Is4() || !sn.Network.Contains(r.First) || !sn.Network.Contains(r.Last):
			return invalid("a reserved range lies inside %s", sn.Network)
		case r.First.Compare(r.Last) > 0:
			return invalid("a reserved range starts at its lower address")
		}
		for _, other := range sn.Reserved {
			if r.First.Compare(other.Last) <= 0 && r.Last.Compare(other.First) >= 0 {
				return invalid("the range overlaps %s", rangeText(other))
			}
		}
		for _, a := range sn.Assignments {
			if a.Address.Compare(r.First) >= 0 && a.Address.Compare(r.Last) <= 0 {
				return invalid("%s is assigned; a reserved range cannot cover it", a.Address)
			}
		}
		if err := tx.QueryRow(ctx, "INSERT INTO facts.reserved_ranges (subnet, first, last, purpose) VALUES ($1, $2, $3, $4) RETURNING id",
			subnet, r.First, r.Last, r.Purpose).Scan(&id); err != nil {
			return err
		}
		return record(ctx, tx, person, 0, "reserved range in "+sn.Network.String(), "none", rangeText(r))
	})
	return id, err
}

// Unreserve removes a reserved range.
func (s *Service) Unreserve(ctx context.Context, person, id int64) error {
	return s.edit(ctx, func(tx pgx.Tx) error {
		var r Range
		var network netip.Prefix
		if err := tx.QueryRow(ctx, `
			SELECT r.first, r.last, r.purpose, s.network FROM facts.reserved_ranges r JOIN facts.subnets s ON s.id = r.subnet
			WHERE r.id = $1 FOR UPDATE OF r`, id).Scan(&r.First, &r.Last, &r.Purpose, &network); err != nil {
			return notFound(err)
		}
		if _, err := tx.Exec(ctx, "DELETE FROM facts.reserved_ranges WHERE id = $1", id); err != nil {
			return err
		}
		return record(ctx, tx, person, 0, "reserved range in "+network.String(), rangeText(r), "none")
	})
}

func assignmentText(a AssignmentInput, hostName string) string {
	text := ""
	if a.Machine != 0 {
		text = hostName + " " + a.Interface
	} else {
		text = "device " + a.Device
	}
	if a.Note != "" {
		text += " (" + a.Note + ")"
	}
	return text
}

// Assign ties an address to a machine's interface or to a device: an
// address of one of the plan's subnets that Lanvoy may hand out.
func (s *Service) Assign(ctx context.Context, person int64, a AssignmentInput) (int64, error) {
	a.Interface, a.Device = strings.TrimSpace(a.Interface), strings.TrimSpace(a.Device)
	switch {
	case !a.Address.Is4():
		return 0, invalid("an assignment is an IPv4 address")
	case a.Machine != 0 && a.Device != "":
		return 0, invalid("an address goes to a machine or a device, not both")
	case a.Machine != 0 && a.Interface == "":
		return 0, invalid("name the machine's network interface, such as eth0")
	case a.Machine == 0 && a.Device == "":
		return 0, invalid("name the machine and its interface, or the device")
	case a.Machine == 0 && a.Interface != "":
		return 0, invalid("an interface belongs to a machine")
	}
	for what, text := range map[string]string{"interface": a.Interface, "device name": a.Device, "note": a.Note} {
		if err := checkText(what, text, false); err != nil {
			return 0, err
		}
	}
	if err := s.probeFree(ctx, a.Address); err != nil {
		return 0, err
	}
	var id int64
	err := s.edit(ctx, func(tx pgx.Tx) error {
		var subnet int64
		err := tx.QueryRow(ctx, "SELECT id FROM facts.subnets WHERE network >> $1", a.Address).Scan(&subnet)
		if errors.Is(err, pgx.ErrNoRows) {
			return invalid("%s lies in none of the plan's subnets", a.Address)
		}
		if err != nil {
			return err
		}
		sn, err := s.lockedSubnet(ctx, tx, subnet)
		if err != nil {
			return err
		}
		if !usable(sn, a.Address) {
			return invalid("%s is %s", a.Address, whyNot(sn, a.Address))
		}
		hostName := ""
		if a.Machine != 0 {
			if err := tx.QueryRow(ctx, "SELECT host_name FROM live.machines WHERE id = $1", a.Machine).Scan(&hostName); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return invalid("Lanvoy knows no such machine")
				}
				return err
			}
		}
		var machine *int64
		if a.Machine != 0 {
			machine = &a.Machine
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO facts.assignments (address, subnet, machine_id, interface, device, note) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
			a.Address, subnet, machine, a.Interface, a.Device, a.Note).Scan(&id); err != nil {
			return err
		}
		return record(ctx, tx, person, a.Machine, "address "+a.Address.String(), "none", assignmentText(a, hostName))
	})
	if err == nil && a.Machine != 0 {
		s.checkSoon(a.Machine)
	}
	return id, err
}

// whyNot says why sn does not hand out addr.
func whyNot(sn Subnet, addr netip.Addr) string {
	switch {
	case addr == sn.Network.Addr():
		return "the network address of " + sn.Network.String()
	case addr == broadcast(sn.Network):
		return "the broadcast address of " + sn.Network.String()
	case addr == sn.Gateway:
		return "the gateway of " + sn.Network.String()
	case slices.ContainsFunc(sn.Assignments, func(a Assignment) bool { return a.Address == addr }):
		return "assigned already"
	}
	return "in a reserved range"
}

// Unassign removes an assignment.
func (s *Service) Unassign(ctx context.Context, person, id int64) error {
	var a AssignmentInput
	err := s.edit(ctx, func(tx pgx.Tx) error {
		var machine *int64
		var hostName string
		if err := tx.QueryRow(ctx, `
			SELECT a.address, a.machine_id, coalesce(m.host_name, ''), a.interface, a.device, a.note
			FROM facts.assignments a LEFT JOIN live.machines m ON m.id = a.machine_id WHERE a.id = $1 FOR UPDATE OF a`, id).Scan(
			&a.Address, &machine, &hostName, &a.Interface, &a.Device, &a.Note); err != nil {
			return notFound(err)
		}
		if machine != nil {
			a.Machine = *machine
		}
		if _, err := tx.Exec(ctx, "DELETE FROM facts.assignments WHERE id = $1", id); err != nil {
			return err
		}
		return record(ctx, tx, person, a.Machine, "address "+a.Address.String(), assignmentText(a, hostName), "none")
	})
	if err == nil && a.Machine != 0 {
		s.checkSoon(a.Machine)
	}
	return err
}
