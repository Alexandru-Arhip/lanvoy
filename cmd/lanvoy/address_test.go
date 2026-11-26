package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

// testInterfaces is the machine the console tests see: one wired interface.
var testInterfaces = []net.Interface{{Name: "enp1s0", HardwareAddr: net.HardwareAddr{0x52, 0x54, 0x00, 0x4c, 0x41, 0x03}}}

func TestAnAddressThatCannotWorkIsRefused(t *testing.T) {
	t.Parallel()
	good := staticAddress{MAC: "52:54:00:4c:41:03", Address: "192.168.150.20/24", Gateway: "192.168.150.1", DNS: []string{"192.168.150.1", "2001:db8::53"}}
	if err := good.check(); err != nil {
		t.Fatalf("a good address: %v", err)
	}
	for name, change := range map[string]func(*staticAddress){
		"no prefix":              func(a *staticAddress) { a.Address = "192.168.150.20" },
		"IPv6":                   func(a *staticAddress) { a.Address = "2001:db8::20/64" },
		"a prefix too long":      func(a *staticAddress) { a.Address = "192.168.150.20/31" },
		"the network's address":  func(a *staticAddress) { a.Address = "192.168.150.0/24" },
		"the broadcast address":  func(a *staticAddress) { a.Address = "192.168.150.255/24" },
		"loopback":               func(a *staticAddress) { a.Address = "127.0.0.2/8" },
		"a gateway outside":      func(a *staticAddress) { a.Gateway = "192.168.151.1" },
		"the gateway as address": func(a *staticAddress) { a.Gateway = "192.168.150.20" },
		"no DNS server":          func(a *staticAddress) { a.DNS = nil },
		"a DNS server mistyped":  func(a *staticAddress) { a.DNS = []string{"192.168.150"} },
		"no hardware address":    func(a *staticAddress) { a.MAC = "enp1s0" },
	} {
		a := good
		change(&a)
		if err := a.check(); err == nil {
			t.Errorf("%s: %+v was accepted", name, a)
		}
	}
}

// fakeNetwork stands in for the machine's network: the interface takes the
// address once applied.
type fakeNetwork struct {
	mu      sync.Mutex
	applied []string
	addrs   []net.Addr
}

func (n *fakeNetwork) paths(dir string, takes string) setupPaths {
	return setupPaths{
		setUp:      filepath.Join(dir, "set-up"),
		network:    filepath.Join(dir, "10-lanvoy.network"),
		interfaces: func() ([]net.Interface, error) { return testInterfaces, nil },
		addressesOf: func(string) ([]net.Addr, error) {
			n.mu.Lock()
			defer n.mu.Unlock()
			return n.addrs, nil
		},
		apply: func(_ context.Context, name string) error {
			n.mu.Lock()
			defer n.mu.Unlock()
			n.applied = append(n.applied, name)
			if takes != "" {
				ip, prefix, _ := net.ParseCIDR(takes)
				n.addrs = []net.Addr{&net.IPNet{IP: ip, Mask: prefix.Mask}}
			}
			return nil
		},
	}
}

func TestTheSetupHelperWritesTheAddressForNetworkd(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	n := &fakeNetwork{}
	paths := n.paths(dir, "192.168.150.20/24")
	a := staticAddress{MAC: "52:54:00:4c:41:03", Address: "192.168.150.20/24", Gateway: "192.168.150.1", DNS: []string{"192.168.150.1", "9.9.9.9"}}

	if err := askSetupHelper(t, paths, setupRequest{Action: addressAction, Address: &a}); err != nil {
		t.Fatalf("set the address: %v", err)
	}
	written, err := os.ReadFile(paths.network)
	if err != nil {
		t.Fatalf("read the network file: %v", err)
	}
	for _, line := range []string{"MACAddress=52:54:00:4c:41:03", "DHCP=no", "Address=192.168.150.20/24", "Gateway=192.168.150.1", "DNS=192.168.150.1", "DNS=9.9.9.9"} {
		if !strings.Contains(string(written), line+"\n") {
			t.Errorf("the network file lacks %s:\n%s", line, written)
		}
	}
	if len(n.applied) != 1 || n.applied[0] != "enp1s0" {
		t.Errorf("networkd was asked to apply %v, want enp1s0", n.applied)
	}

	// Refused: an interface the machine lacks, an address that cannot work,
	// and any address once the machine is set up.
	other := a
	other.MAC = "52:54:00:00:00:99"
	if err := askSetupHelper(t, paths, setupRequest{Action: addressAction, Address: &other}); err == nil || !strings.Contains(err.Error(), "no network interface") {
		t.Errorf("an interface the machine lacks: %v, want a refusal", err)
	}
	other = a
	other.Gateway = "10.0.0.1"
	if err := askSetupHelper(t, paths, setupRequest{Action: addressAction, Address: &other}); err == nil || !strings.Contains(err.Error(), "gateway") {
		t.Errorf("a gateway outside the network: %v, want a refusal", err)
	}
	_ = os.WriteFile(paths.setUp, nil, 0o600)
	if err := askSetupHelper(t, paths, setupRequest{Action: addressAction, Address: &a}); err == nil || !strings.Contains(err.Error(), "set up already") {
		t.Errorf("a machine already set up: %v, want a refusal", err)
	}
}

func TestAnAddressThatNeverAppearsFailsTheHelper(t *testing.T) {
	t.Parallel()
	n := &fakeNetwork{}
	paths := n.paths(t.TempDir(), "")
	a := staticAddress{MAC: "52:54:00:4c:41:03", Address: "192.168.150.20/24", Gateway: "192.168.150.1", DNS: []string{"192.168.150.1"}}
	start := time.Now()
	if err := paths.setAddress(t.Context(), a, func(string) {}); err == nil || !strings.Contains(err.Error(), "does not hold 192.168.150.20") {
		t.Errorf("an address that never appears: %v, want a failure", err)
	}
	if time.Since(start) < addressWait {
		t.Error("the helper did not wait for the address")
	}
}

func TestTheConsoleSetsTheAddressByHandBeforeSetup(t *testing.T) {
	t.Parallel()
	db, key, dir := recordtest.New(t), newDataKey(), t.TempDir()
	requests := make(chan setupRequest, 1)
	fakeHelper(t, filepath.Join(dir, "setup.sock"), requests)
	s := newScreen(t, db, key, dir)

	// A gateway outside the network is refused before the helper is asked.
	s.waitFor("Choose 1, 2 or 3: ")
	s.typeIn("3", "192.168.150.20/24", "10.0.0.1", "192.168.150.1")
	s.waitFor("That stopped: the gateway 10.0.0.1 is not another address in 192.168.150.0/24")

	s.waitFor("Choose 1, 2 or 3: ")
	s.typeIn("3", " 192.168.150.20/24 ", "192.168.150.1", "192.168.150.1  9.9.9.9")
	if shown := s.waitFor("enp1s0 is at 192.168.150.20 now"); !strings.Contains(shown, "Set the address of enp1s0 by hand.") {
		t.Errorf("the console did not name the interface:\n%s", shown)
	}
	// Back at the menu, setup can follow: the machine is not marked as set
	// up, which would start Lanvoy and keep a restore out.
	if shown := s.waitFor("Choose 1, 2 or 3: "); strings.Contains(shown, "That stopped") {
		t.Errorf("the console stopped after the address was set:\n%s", shown)
	}
	if _, err := os.Stat(filepath.Join(dir, setUpFile)); err == nil {
		t.Error("setting the address marked the machine as set up")
	}
	s.close()
	select {
	case req := <-requests:
		want := staticAddress{MAC: "52:54:00:4c:41:03", Address: "192.168.150.20/24", Gateway: "192.168.150.1", DNS: []string{"192.168.150.1", "9.9.9.9"}}
		if req.Action != addressAction || req.Address == nil || req.Address.MAC != want.MAC || req.Address.Address != want.Address ||
			req.Address.Gateway != want.Gateway || strings.Join(req.Address.DNS, " ") != strings.Join(want.DNS, " ") {
			t.Errorf("the helper was asked %+v, want %+v", req, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the helper was never asked")
	}
}
