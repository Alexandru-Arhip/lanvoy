package plan

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// DNS checks, as design/features/network.md describes: an address the plan
// assigns to a machine, in a subnet with a domain and DNS servers, needs the
// machine's name in that domain pointing to it, and the address pointing
// back. Lanvoy asks the subnet's DNS servers from the Lanvoy machine, and
// never writes DNS.
const (
	// DNSEvery is how often Lanvoy checks every machine's records.
	DNSEvery = 5 * time.Minute
	// dnsTimeout is how long one DNS server may take to answer.
	dnsTimeout = 2 * time.Second
)

// dnsRecord is a pair of records a machine needs: its name in a subnet's domain
// pointing to an address, and the address pointing back.
type dnsRecord struct {
	name    string
	address netip.Addr
	servers []netip.Addr
}

func (r dnsRecord) text() string { return fmt.Sprintf("%s to %s, and back", r.name, r.address) }

func dnsFlag(machine int64) string { return fmt.Sprintf("dns:%d", machine) }

// records returns the records machine needs under hostName: one for each
// address the plan assigns it, and each of extra, in a subnet with a domain
// and DNS servers.
func (s *Service) records(ctx context.Context, machine int64, hostName string, extra []netip.Addr) ([]dnsRecord, error) {
	rows, err := s.db.Query(ctx, `
		SELECT a.address, s.domain, s.dns_servers FROM facts.assignments a JOIN facts.subnets s ON s.id = a.subnet
		WHERE a.machine_id = $1 AND s.domain <> '' AND cardinality(s.dns_servers) > 0 ORDER BY a.address`, machine)
	if err != nil {
		return nil, err
	}
	type found struct {
		address netip.Addr
		domain  string
		servers []netip.Addr
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (found, error) {
		var f found
		err := row.Scan(&f.address, &f.domain, &f.servers)
		return f, err
	})
	if err != nil {
		return nil, err
	}
	for _, a := range extra {
		if slices.ContainsFunc(list, func(f found) bool { return f.address == a }) {
			continue
		}
		f := found{address: a}
		err := s.db.QueryRow(ctx, "SELECT domain, dns_servers FROM facts.subnets WHERE network >> $1", a).Scan(&f.domain, &f.servers)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if f.domain != "" && len(f.servers) > 0 {
			list = append(list, f)
		}
	}
	records := make([]dnsRecord, len(list))
	for k, f := range list {
		records[k] = dnsRecord{name: strings.ToLower(hostName) + "." + f.domain, address: f.address, servers: f.servers}
	}
	return records, nil
}

// DNSRecords lists the records a machine needs under hostName, with extra
// addresses it is about to get, as a change's preview shows them.
func (s *Service) DNSRecords(ctx context.Context, machine int64, hostName string, extra []netip.Addr) ([]string, error) {
	records, err := s.records(ctx, machine, hostName, extra)
	if err != nil {
		return nil, err
	}
	texts := make([]string, len(records))
	for k, r := range records {
		texts[k] = r.text()
	}
	return texts, nil
}

// SubnetServers returns the plan's subnet holding address and its DNS
// servers; an invalid prefix when no subnet holds it.
func (s *Service) SubnetServers(ctx context.Context, address netip.Addr) (netip.Prefix, []netip.Addr, error) {
	var network netip.Prefix
	var servers []netip.Addr
	err := s.db.QueryRow(ctx, "SELECT network, dns_servers FROM facts.subnets WHERE network >> $1", address).Scan(&network, &servers)
	if errors.Is(err, pgx.ErrNoRows) {
		return netip.Prefix{}, nil, nil
	}
	return network, servers, err
}

// resolver asks one DNS server, at the port tests may change.
func (s *Service) resolver(server netip.Addr) *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, netip.AddrPortFrom(server, s.dnsPort).String())
	}}
}

func notFoundAnswer(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

// askEach asks servers in turn until one answers, "no such name" included;
// it reports false when none does.
func (s *Service) askEach(ctx context.Context, servers []netip.Addr, ask func(context.Context, *net.Resolver) error) bool {
	for _, server := range servers {
		c, cancel := context.WithTimeout(ctx, dnsTimeout)
		err := ask(c, s.resolver(server))
		cancel()
		if err == nil || notFoundAnswer(err) {
			return true
		}
	}
	return false
}

// lookUp says what is missing or wrong of r: its name and its address are
// asked apart, of the first server that answers each.
func (s *Service) lookUp(ctx context.Context, r dnsRecord) []string {
	servers := make([]string, len(r.servers))
	for k, a := range r.servers {
		servers[k] = a.String()
	}
	silent := func(what string) string {
		return fmt.Sprintf("no DNS server of the plan's, %s, answers for %s", strings.Join(servers, " or "), what)
	}
	var problems []string
	var addrs []netip.Addr
	answered := s.askEach(ctx, r.servers, func(ctx context.Context, res *net.Resolver) error {
		var err error
		addrs, err = res.LookupNetIP(ctx, "ip4", r.name+".")
		return err
	})
	switch {
	case !answered:
		problems = append(problems, silent(r.name))
	case len(addrs) == 0:
		problems = append(problems, r.name+" has no address")
	case !slices.Contains(addrs, r.address):
		texts := make([]string, len(addrs))
		for k, a := range addrs {
			texts[k] = a.String()
		}
		problems = append(problems, fmt.Sprintf("%s points to %s, not %s", r.name, strings.Join(texts, ", "), r.address))
	}
	var names []string
	answered = s.askEach(ctx, r.servers, func(ctx context.Context, res *net.Resolver) error {
		var err error
		names, err = res.LookupAddr(ctx, r.address.String())
		return err
	})
	for k := range names {
		names[k] = strings.ToLower(strings.TrimSuffix(names[k], "."))
	}
	switch {
	case !answered:
		problems = append(problems, silent("the name of "+r.address.String()))
	case len(names) == 0:
		problems = append(problems, r.address.String()+" has no name")
	case !slices.Contains(names, r.name):
		problems = append(problems, fmt.Sprintf("%s points back to %s, not %s", r.address, strings.Join(names, ", "), r.name))
	}
	return problems
}

// CheckMachineDNS looks a machine's records up, and raises or clears its
// flag.
func (s *Service) CheckMachineDNS(ctx context.Context, machine int64) error {
	if s.flags == nil {
		return nil
	}
	var hostName string
	if err := s.db.QueryRow(ctx, "SELECT host_name FROM live.machines WHERE id = $1", machine).Scan(&hostName); err != nil {
		return notFound(err)
	}
	records, err := s.records(ctx, machine, hostName, nil)
	if err != nil {
		return err
	}
	var problems []string
	for _, r := range records {
		problems = append(problems, s.lookUp(ctx, r)...)
	}
	if len(problems) == 0 {
		return s.flags.Clear(ctx, dnsFlag(machine))
	}
	return s.flags.Raise(ctx, dnsFlag(machine), flags.Attention, fmt.Sprintf(
		"The DNS records %s needs disagree with the address plan: %s. Fix them in the company's DNS.", hostName, strings.Join(problems, "; ")))
}

// CheckDNS checks every machine's records.
func (s *Service) CheckDNS(ctx context.Context) error {
	rows, err := s.db.Query(ctx, "SELECT id FROM live.machines WHERE gone_at IS NULL ORDER BY id")
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.CheckMachineDNS(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// RunDNSChecks checks every machine's records now and every DNSEvery, until
// ctx ends.
func (s *Service) RunDNSChecks(ctx context.Context) {
	ticker := time.NewTicker(DNSEvery)
	defer ticker.Stop()
	for {
		_ = s.CheckDNS(ctx)
		select {
		case <-ctx.Done():
			s.dnsWork.Wait()
			return
		case <-ticker.C:
		}
	}
}

// checkSoon checks the records of machines in the background, after an
// edit of the plan touched them, so the edit never waits on DNS.
func (s *Service) checkSoon(machines ...int64) {
	if s.flags == nil {
		return
	}
	s.dnsWork.Go(func() {
		for _, m := range machines {
			_ = s.CheckMachineDNS(context.Background(), m)
		}
	})
}
