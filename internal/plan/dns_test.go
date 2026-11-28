package plan

import (
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// fakeDNS is a DNS server on 127.0.0.1 that answers A and PTR queries from
// what a test sets, and with "no such name" for the rest.
type fakeDNS struct {
	mu   sync.Mutex
	a    map[string][]netip.Addr // By name, with its final dot.
	ptr  map[string]string       // By reverse name, such as 11.150.168.192.in-addr.arpa.
	port uint16
	// silentReverse leaves every reverse query without an answer, as a
	// server forwarding it nowhere does.
	silentReverse bool
}

func newFakeDNS(t *testing.T) *fakeDNS {
	t.Helper()
	conn, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	d := &fakeDNS{a: map[string][]netip.Addr{}, ptr: map[string]string{}, port: conn.LocalAddr().(*net.UDPAddr).AddrPort().Port()}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			if answer, err := d.answer(buf[:n]); err == nil {
				_, _ = conn.WriteTo(answer, from)
			}
		}
	}()
	return d
}

// set gives name the address a, and a its name back.
func (d *fakeDNS) set(name string, a netip.Addr) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.a[name+"."] = []netip.Addr{a}
	b := a.As4()
	d.ptr[strings.Join([]string{itoa(b[3]), itoa(b[2]), itoa(b[1]), itoa(b[0]), "in-addr", "arpa", ""}, ".")] = name + "."
}

func itoa(b byte) string { return strconv.Itoa(int(b)) }

func (d *fakeDNS) answer(query []byte) ([]byte, error) {
	var p dnsmessage.Parser
	h, err := p.Start(query)
	if err != nil {
		return nil, err
	}
	q, err := p.Question()
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if q.Type == dnsmessage.TypePTR && d.silentReverse {
		return nil, errors.New("no answer")
	}
	name := strings.ToLower(q.Name.String())
	addrs, target := d.a[name], d.ptr[name]
	rcode := dnsmessage.RCodeSuccess
	if len(addrs) == 0 && target == "" {
		rcode = dnsmessage.RCodeNameError
	}
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: h.ID, Response: true, Authoritative: true, RCode: rcode})
	if err := b.StartQuestions(); err != nil {
		return nil, err
	}
	if err := b.Question(q); err != nil {
		return nil, err
	}
	if err := b.StartAnswers(); err != nil {
		return nil, err
	}
	header := dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: 60}
	if q.Type == dnsmessage.TypeA {
		for _, a := range addrs {
			if err := b.AResource(header, dnsmessage.AResource{A: a.As4()}); err != nil {
				return nil, err
			}
		}
	}
	if q.Type == dnsmessage.TypePTR && target != "" {
		if err := b.PTRResource(header, dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(target)}); err != nil {
			return nil, err
		}
	}
	return b.Finish()
}

func (f *fixture) dnsFlag(t *testing.T) string {
	t.Helper()
	list, err := flags.New(f.db.Core).List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, fl := range list {
		if strings.HasPrefix(fl.Message, "The DNS records") {
			return fl.Message
		}
	}
	return ""
}

func TestAMachinesDNSRecordsAreFlaggedUntilTheyAgreeWithThePlan(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.s.UseFlags(flags.New(f.db.Core))
	dns := newFakeDNS(t)
	f.s.dnsPort = dns.port
	ctx := t.Context()
	subnet, err := f.s.AddSubnet(ctx, f.grace, SubnetInput{
		Network: prefix("192.168.150.0/24"), Gateway: addr("192.168.150.1"),
		DNSServers: []netip.Addr{addr("127.0.0.2"), addr("127.0.0.1")}, Domain: " Lab. ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := f.s.Plan(ctx); p.Subnets[0].Domain != "lab" {
		t.Errorf("the domain is kept as %q, want lab", p.Subnets[0].Domain)
	}

	// Assigning checks at once, in the background; 127.0.0.2 does not answer,
	// so 127.0.0.1 decides.
	if _, err := f.s.Assign(ctx, f.grace, AssignmentInput{Address: addr("192.168.150.11"), Machine: f.lab1, Interface: "eth0"}); err != nil {
		t.Fatal(err)
	}
	f.s.dnsWork.Wait()
	if got := f.dnsFlag(t); !strings.Contains(got, "lab-1.lab has no address; 192.168.150.11 has no name") {
		t.Errorf("the flag for missing records is %q", got)
	}

	dns.set("lab-1.lab", addr("192.168.150.12"))
	dns.set("other.lab", addr("192.168.150.11"))
	if err := f.s.CheckMachineDNS(ctx, f.lab1); err != nil {
		t.Fatal(err)
	}
	if got := f.dnsFlag(t); !strings.Contains(got, "lab-1.lab points to 192.168.150.12, not 192.168.150.11; 192.168.150.11 points back to other.lab, not lab-1.lab") {
		t.Errorf("the flag for wrong records is %q", got)
	}

	// The name and the address are asked apart: a server silent on the
	// address leaves the name's answer standing.
	dns.set("lab-1.lab", addr("192.168.150.11"))
	dns.mu.Lock()
	dns.silentReverse = true
	dns.mu.Unlock()
	if err := f.s.CheckMachineDNS(ctx, f.lab1); err != nil {
		t.Fatal(err)
	}
	if got := f.dnsFlag(t); !strings.Contains(got, "needs disagree with the address plan: no DNS server of the plan's, 127.0.0.2 or 127.0.0.1, answers for the name of 192.168.150.11.") {
		t.Errorf("the flag when the address goes unanswered is %q", got)
	}
	dns.mu.Lock()
	dns.silentReverse = false
	dns.mu.Unlock()
	if err := f.s.CheckDNS(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.dnsFlag(t); got != "" {
		t.Errorf("the flag stays once the records agree: %q", got)
	}

	// None of the servers answers.
	if err := f.s.EditSubnet(ctx, f.grace, subnet, SubnetInput{Gateway: addr("192.168.150.1"), DNSServers: []netip.Addr{addr("127.0.0.2")}, Domain: "lab"}); err != nil {
		t.Fatal(err)
	}
	f.s.dnsWork.Wait()
	if got := f.dnsFlag(t); !strings.Contains(got, "no DNS server of the plan's, 127.0.0.2, answers for lab-1.lab") {
		t.Errorf("the flag when no server answers is %q", got)
	}
	// Without a domain, nothing is checked.
	if err := f.s.EditSubnet(ctx, f.grace, subnet, SubnetInput{Gateway: addr("192.168.150.1"), DNSServers: []netip.Addr{addr("127.0.0.2")}}); err != nil {
		t.Fatal(err)
	}
	f.s.dnsWork.Wait()
	if got := f.dnsFlag(t); got != "" {
		t.Errorf("a subnet without a domain still flags: %q", got)
	}
}

func TestThePreviewListsTheRecordsAMachineNeeds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	if _, err := f.s.AddSubnet(ctx, f.grace, SubnetInput{Network: prefix("192.168.150.0/24"), DNSServers: []netip.Addr{addr("192.168.150.1")}, Domain: "lab"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AddSubnet(ctx, f.grace, SubnetInput{Network: prefix("10.20.0.0/24"), DNSServers: []netip.Addr{addr("192.168.150.1")}, Domain: "data.lab"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AddSubnet(ctx, f.grace, SubnetInput{Network: prefix("10.30.0.0/24"), Domain: "nodns.lab"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Assign(ctx, f.grace, AssignmentInput{Address: addr("192.168.150.11"), Machine: f.lab1, Interface: "eth0"}); err != nil {
		t.Fatal(err)
	}
	got, err := f.s.DNSRecords(ctx, f.lab1, "Web-1", []netip.Addr{addr("10.20.0.5"), addr("10.30.0.5"), addr("172.16.0.5")})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"web-1.lab to 192.168.150.11, and back", "web-1.data.lab to 10.20.0.5, and back"}; !slices.Equal(got, want) {
		t.Errorf("the records are %q, want %q", got, want)
	}
}

func TestASubnetsDomainIsADNSName(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, domain := range []string{"lab example", "-lab.example", "lab..example", strings.Repeat("a", 64) + ".example"} {
		if _, err := f.s.AddSubnet(t.Context(), f.grace, SubnetInput{Network: prefix("10.40.0.0/24"), Domain: domain}); !errors.Is(err, ErrInvalid) {
			t.Errorf("the domain %q: %v", domain, err)
		}
	}
}
