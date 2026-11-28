package machines

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// DNSChecks are the address plan's checks of the DNS records a machine
// needs, as design/features/network.md describes; the plan package provides
// them.
type DNSChecks interface {
	// DNSRecords lists the records a machine needs under hostName, with
	// extra addresses it is about to get.
	DNSRecords(ctx context.Context, machine int64, hostName string, extra []netip.Addr) ([]string, error)
	// CheckMachineDNS looks a machine's records up and raises or clears its
	// flag.
	CheckMachineDNS(ctx context.Context, machine int64) error
	// SubnetServers returns the plan's subnet holding address and its DNS
	// servers; an invalid prefix when none holds it.
	SubnetServers(ctx context.Context, address netip.Addr) (netip.Prefix, []netip.Addr, error)
}

// UseDNS has changes list and check the DNS records machines need, and take
// DNS servers from the plan. Set it before the service is used.
func (s *Service) UseDNS(d DNSChecks) {
	s.dns = d
}

// dnsStepFor returns the step that checks the records m needs under
// hostName, with extra addresses, or nil when it needs none.
func (s *Service) dnsStepFor(ctx context.Context, m Machine, hostName string, extra []netip.Addr) (changes.Step, error) {
	if s.dns == nil {
		return nil, nil
	}
	records, err := s.dns.DNSRecords(ctx, m.ID, hostName, extra)
	if err != nil || len(records) == 0 {
		return nil, err
	}
	return &dnsStep{s: s, m: m, hostName: hostName, records: records}, nil
}

// dnsStep looks up the records a machine needs after a change, and raises or
// clears its flag; a missing record never fails the change.
type dnsStep struct {
	s        *Service
	m        Machine
	hostName string
	records  []string
}

func (st *dnsStep) Name() string {
	return fmt.Sprintf("Check the DNS records %s needs: %s", st.hostName, strings.Join(st.records, "; "))
}

func (st *dnsStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *dnsStep) Done(context.Context) (bool, error) { return false, nil }

func (st *dnsStep) Do(ctx context.Context) error { return st.s.dns.CheckMachineDNS(ctx, st.m.ID) }

func (st *dnsStep) Check(context.Context) error { return nil }
