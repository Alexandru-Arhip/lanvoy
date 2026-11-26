package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
)

// addressWait is how long the helper waits for an address it set to appear
// on its interface.
const addressWait = 15 * time.Second

// staticAddress is an address set by hand at the console, for a network
// without DHCP or one Lanvoy should not depend on: IPv4, with its gateway
// and DNS servers. IPv6, where the network offers it, stays automatic.
type staticAddress struct {
	// MAC names the interface by its hardware address, which outlives a
	// change of the interface's name.
	MAC     string   `json:"mac"`
	Address string   `json:"address"` // With its prefix, as 192.168.1.20/24.
	Gateway string   `json:"gateway"`
	DNS     []string `json:"dns"`
}

// check refuses an address that cannot work, before anything is written.
func (a staticAddress) check() error {
	if _, err := net.ParseMAC(a.MAC); err != nil {
		return fmt.Errorf("the interface's hardware address %q is not one", a.MAC)
	}
	prefix, err := netip.ParsePrefix(a.Address)
	if err != nil || !prefix.Addr().Is4() {
		return fmt.Errorf("%q is not an IPv4 address with its prefix, such as 192.168.1.20/24", a.Address)
	}
	ip := prefix.Addr()
	if prefix.Bits() < 8 || prefix.Bits() > 30 {
		return fmt.Errorf("the prefix /%d leaves no room for the machine and its gateway; use one from /8 to /30", prefix.Bits())
	}
	if !ip.IsGlobalUnicast() || ip.IsLinkLocalUnicast() {
		return fmt.Errorf("%s cannot be the machine's address", ip)
	}
	if ip == prefix.Masked().Addr() || ip == broadcast(prefix) {
		return fmt.Errorf("%s is the network's own address, not one for a machine", ip)
	}
	gateway, err := netip.ParseAddr(a.Gateway)
	if err != nil || !gateway.Is4() {
		return fmt.Errorf("the gateway %q is not an IPv4 address", a.Gateway)
	}
	if !prefix.Contains(gateway) || gateway == ip {
		return fmt.Errorf("the gateway %s is not another address in %s", gateway, prefix.Masked())
	}
	if len(a.DNS) == 0 {
		return errors.New("name at least one DNS server")
	}
	for _, s := range a.DNS {
		if dns, err := netip.ParseAddr(s); err != nil || dns.IsUnspecified() {
			return fmt.Errorf("the DNS server %q is not an address", s)
		}
	}
	return nil
}

// broadcast returns the last address of prefix.
func broadcast(prefix netip.Prefix) netip.Addr {
	b := prefix.Masked().Addr().As4()
	for i := prefix.Bits(); i < 32; i++ {
		b[i/8] |= 1 << (7 - i%8)
	}
	return netip.AddrFrom4(b)
}

// networkFileContent is the systemd-networkd file for the address.
func (a staticAddress) networkFileContent() string {
	var b strings.Builder
	b.WriteString("# Set at Lanvoy's console before setup; the certificate setup made names it.\n")
	fmt.Fprintf(&b, "[Match]\nMACAddress=%s\n\n[Network]\nDHCP=no\nAddress=%s\nGateway=%s\n", a.MAC, a.Address, a.Gateway)
	for _, s := range a.DNS {
		fmt.Fprintf(&b, "DNS=%s\n", s)
	}
	return b.String()
}

// setAddress writes the address for the interface it names and has
// systemd-networkd take it up, then waits for it to appear.
func (paths setupPaths) setAddress(ctx context.Context, a staticAddress, step func(string)) error {
	if err := a.check(); err != nil {
		return err
	}
	name, err := paths.interfaceWith(a.MAC)
	if err != nil {
		return err
	}
	step(fmt.Sprintf("Writing the address of %s", name))
	temp := paths.network + ".new"
	if err := os.WriteFile(temp, []byte(a.networkFileContent()), 0o644); err != nil { //nolint:gosec // systemd-networkd reads it.
		return fmt.Errorf("write the network file: %w", err)
	}
	if err := os.Rename(temp, paths.network); err != nil {
		return fmt.Errorf("write the network file: %w", err)
	}
	step("Applying it")
	if err := paths.apply(ctx, name); err != nil {
		return err
	}
	want := netip.MustParsePrefix(a.Address).Addr()
	for deadline := time.Now().Add(addressWait); ; time.Sleep(200 * time.Millisecond) {
		addrs, err := paths.addressesOf(name)
		if err != nil {
			return err
		}
		for _, addr := range addrs {
			if n, ok := addr.(*net.IPNet); ok && n.IP.Equal(want.AsSlice()) {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s does not hold %s %s after it was set", name, want, addressWait)
		}
	}
}

// interfaceWith names the interface with the hardware address mac.
func (paths setupPaths) interfaceWith(mac string) (string, error) {
	ifaces, err := paths.interfaces()
	if err != nil {
		return "", fmt.Errorf("list the network interfaces: %w", err)
	}
	for _, i := range ifaces {
		if strings.EqualFold(i.HardwareAddr.String(), mac) {
			return i.Name, nil
		}
	}
	return "", fmt.Errorf("no network interface has the hardware address %s", mac)
}

func interfaceAddresses(name string) ([]net.Addr, error) {
	i, err := net.InterfaceByName(name)
	if err != nil {
		return nil, err
	}
	return i.Addrs()
}

// applyNetwork has systemd-networkd read its files again and configure the
// interface anew, which drops an address DHCP gave it.
func applyNetwork(ctx context.Context, name string) error {
	if err := runQuiet(ctx, "networkctl", "reload"); err != nil {
		return err
	}
	return runQuiet(ctx, "networkctl", "reconfigure", name)
}

// wiredInterfaces lists the interfaces an address can be set on: the wired
// ones the image's DHCP file matches.
func wiredInterfaces() ([]net.Interface, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list the network interfaces: %w", err)
	}
	var wired []net.Interface
	for _, i := range all {
		if len(i.HardwareAddr) > 0 && (strings.HasPrefix(i.Name, "en") || strings.HasPrefix(i.Name, "eth")) {
			wired = append(wired, i)
		}
	}
	return wired, nil
}

// setAddressByHand asks for an address, its gateway and DNS servers, and has
// the setup helper set them.
func (c *console) setAddressByHand(ctx context.Context) error {
	ifaces, err := c.interfaces()
	if err != nil {
		return err
	}
	if len(ifaces) == 0 {
		return errors.New("this machine has no wired network interface")
	}
	iface := ifaces[0]
	if len(ifaces) > 1 {
		c.t.show("\nThe network interfaces:\n\n")
		for n, i := range ifaces {
			c.t.show("%d. %s, %s\n", n+1, i.Name, i.HardwareAddr)
		}
		c.t.show("\n")
		answer, err := c.t.ask("Choose an interface")
		if err != nil {
			return err
		}
		n, err := strconv.Atoi(strings.TrimSpace(answer))
		if err != nil || n < 1 || n > len(ifaces) {
			return fmt.Errorf("the choice is a number from 1 to %d", len(ifaces))
		}
		iface = ifaces[n-1]
	}
	c.t.show("\nSet the address of %s by hand.\n\n", iface.Name)
	a := staticAddress{MAC: iface.HardwareAddr.String()}
	if a.Address, err = c.t.ask("Address with its prefix, such as 192.168.1.20/24"); err != nil {
		return err
	}
	if a.Gateway, err = c.t.ask("Gateway, such as 192.168.1.1"); err != nil {
		return err
	}
	dns, err := c.t.ask("DNS servers, separated by spaces")
	if err != nil {
		return err
	}
	a.Address, a.Gateway, a.DNS = strings.TrimSpace(a.Address), strings.TrimSpace(a.Gateway), strings.Fields(dns)
	if err := a.check(); err != nil {
		return err
	}
	if err := c.askHelper(ctx, setupRequest{Action: addressAction, Address: &a}); err != nil {
		return err
	}
	c.t.show("\n%s is at %s now, and the certificate setup makes names it.\n\n", iface.Name, netip.MustParsePrefix(a.Address).Addr())
	return nil
}

// addressesLine says where the machine is, on the menu before setup.
func addressesLine() string {
	ips, err := machineAddresses()
	if err != nil || len(ips) == 0 {
		return "This machine has no address yet; set one by hand with 3."
	}
	list := make([]string, len(ips))
	for i, ip := range ips {
		list[i] = ip.String()
	}
	if len(list) == 1 {
		return "This machine's address is " + list[0] + "."
	}
	return "This machine's addresses are " + strings.Join(list, ", ") + "."
}
