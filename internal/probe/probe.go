// Package probe finds whether addresses answer, as design/features/network.md
// describes: through a managed machine in their subnet, whose neighbor table
// shows what answered ARP even when it ignores ping, or else from the Lanvoy
// machine, by ICMP and a few TCP ports.
package probe

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// LanvoyMachine names the Lanvoy machine as what probes.
const LanvoyMachine = "the Lanvoy machine"

// Machines finds a machine in a subnet and probes from it; the machines
// package provides it.
type Machines interface {
	InSubnet(ctx context.Context, subnet netip.Prefix) (machines.Machine, bool, error)
	ProbeFrom(ctx context.Context, m machines.Machine, addresses []netip.Addr) ([]machines.Seen, error)
}

// Result is what a probe found: the addresses that answered, and what
// probed them.
type Result struct {
	Seen    []machines.Seen
	From    string // A machine's host name, or LanvoyMachine.
	Machine int64  // Zero for the Lanvoy machine.
}

// Prober probes addresses.
type Prober struct {
	machines Machines
	timeout  time.Duration
	ports    []int
	at       int // Probes from the Lanvoy machine at once.
}

// New returns a Prober that probes through machines where it can.
func New(m Machines) *Prober {
	return &Prober{machines: m, timeout: time.Second, ports: []int{22, 80, 443, 3389}, at: 32}
}

// Via says what would probe subnet: a machine in it, or the Lanvoy machine.
func (p *Prober) Via(ctx context.Context, subnet netip.Prefix) (string, int64, error) {
	if p.machines != nil {
		m, ok, err := p.machines.InSubnet(ctx, subnet)
		if err != nil {
			return "", 0, err
		}
		if ok {
			return m.HostName, m.ID, nil
		}
	}
	return LanvoyMachine, 0, nil
}

// Probe probes addresses of subnet and returns those that answered.
func (p *Prober) Probe(ctx context.Context, subnet netip.Prefix, addresses []netip.Addr) (Result, error) {
	if p.machines != nil {
		m, ok, err := p.machines.InSubnet(ctx, subnet)
		if err != nil {
			return Result{}, err
		}
		if ok {
			seen, err := p.machines.ProbeFrom(ctx, m, addresses)
			return Result{Seen: seen, From: m.HostName, Machine: m.ID}, err
		}
	}
	return Result{Seen: p.fromHere(ctx, addresses), From: LanvoyMachine}, nil
}

// fromHere probes from the Lanvoy machine, a few dozen addresses at a time.
func (p *Prober) fromHere(ctx context.Context, addresses []netip.Addr) []machines.Seen {
	var mu sync.Mutex
	var seen []machines.Seen
	turns := make(chan struct{}, p.at)
	var wg sync.WaitGroup
	for _, a := range addresses {
		wg.Go(func() {
			turns <- struct{}{}
			defer func() { <-turns }()
			if p.answers(ctx, a) {
				mu.Lock()
				seen = append(seen, machines.Seen{Address: a})
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return seen
}

// answers reports whether a answers an ICMP echo, or a TCP connection on
// one of the ports: a refused connection counts, since only a host refuses.
func (p *Prober) answers(ctx context.Context, a netip.Addr) bool {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	found := make(chan bool, len(p.ports)+1)
	go func() { found <- p.echo(ctx, a) }()
	for _, port := range p.ports {
		go func() {
			var d net.Dialer
			conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(a.String(), strconv.Itoa(port)))
			if err == nil {
				_ = conn.Close()
			}
			found <- err == nil || errors.Is(err, syscall.ECONNREFUSED)
		}()
	}
	for range len(p.ports) + 1 {
		if <-found {
			return true
		}
	}
	return false
}

// echo sends one ICMP echo through an unprivileged ping socket, where the
// system allows them, as Debian does.
func (p *Prober) echo(ctx context.Context, a netip.Addr) bool {
	conn, err := icmp.ListenPacket("udp4", "0.0.0.0")
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	msg := icmp.Message{Type: ipv4.ICMPTypeEcho, Body: &icmp.Echo{ID: os.Getpid() & 0xffff, Seq: 1, Data: []byte("lanvoy")}}
	b, err := msg.Marshal(nil)
	if err != nil {
		return false
	}
	if _, err := conn.WriteTo(b, &net.UDPAddr{IP: a.AsSlice()}); err != nil {
		return false
	}
	reply := make([]byte, 1500)
	for {
		n, peer, err := conn.ReadFrom(reply)
		if err != nil {
			return false
		}
		if u, ok := peer.(*net.UDPAddr); !ok || !u.IP.Equal(a.AsSlice()) {
			continue
		}
		if m, err := icmp.ParseMessage(1, reply[:n]); err == nil && m.Type == ipv4.ICMPTypeEchoReply {
			return true
		}
	}
}
