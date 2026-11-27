package probe

import (
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestTheLanvoyMachineFindsAHostByTCPAndNothingWhereNothingIs(t *testing.T) {
	t.Parallel()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	port := ln.Addr().(*net.TCPAddr).Port
	p := &Prober{timeout: 500 * time.Millisecond, ports: []int{port}, at: 4}
	r, err := p.Probe(t.Context(), netip.MustParsePrefix("127.0.0.0/8"), []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("192.0.2.1")})
	if err != nil || r.From != LanvoyMachine || len(r.Seen) != 1 || r.Seen[0].Address != netip.MustParseAddr("127.0.0.1") {
		t.Errorf("the probe found %+v, %v; want 127.0.0.1 alone, from the Lanvoy machine", r, err)
	}
	// A refused connection is a host too.
	_ = ln.Close()
	if r, _ := p.Probe(t.Context(), netip.MustParsePrefix("127.0.0.0/8"), []netip.Addr{netip.MustParseAddr("127.0.0.1")}); len(r.Seen) != 1 {
		t.Errorf("a host that refuses the connection: %+v", r)
	}
}
