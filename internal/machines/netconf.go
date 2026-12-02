package machines

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// The network changes of design/features/network.md: bonds, bridges and VLAN
// interfaces, written with netplan or ifupdown2 and applied under a timer
// that restores the previous settings unless Lanvoy reaches the machine on
// the new ones in time.
const (
	// ConfigureNetworkKind sets up bonds, bridges and VLAN interfaces on a
	// machine, or changes those Lanvoy set up. Undoing it restores what
	// Lanvoy kept there before.
	ConfigureNetworkKind = "configure-network"
	// RemoveNetworkKind removes bonds, bridges and VLAN interfaces Lanvoy set
	// up. Undoing it sets them up again.
	RemoveNetworkKind = "remove-network"

	// RevertAfter is how long a machine waits for Lanvoy to confirm new
	// network settings before it restores its previous ones.
	RevertAfter = 2 * time.Minute

	// lanvoyComment marks the stanzas Lanvoy writes in ifupdown2's file; it
	// is the interface's comment Proxmox keeps and shows.
	lanvoyComment = "Set up by Lanvoy"
)

// netconfScript changes a machine's network, as root; see netconf.sh.
//
//go:embed netconf.sh
var netconfScript string

// NetInterface is a bond, bridge or VLAN interface Lanvoy sets up on a
// machine.
type NetInterface struct {
	// Kind is bond, bridge or vlan.
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Cards are a bond's; in active-backup, the first is the primary.
	Cards []string `json:"cards,omitempty"`
	// Mode is a bond's: active-backup or 802.3ad.
	Mode string `json:"mode,omitempty"`
	// Port is a bridge's: a card, a bond, or none.
	Port string `json:"port,omitempty"`
	// Parent and VLAN are a VLAN interface's.
	Parent string `json:"parent,omitempty"`
	VLAN   int    `json:"vlan,omitempty"`
	// Address is one the address plan gave, with its prefix length.
	Address string `json:"address,omitempty"`
	// Moved is the card whose addresses moved onto this bond or bridge.
	Moved *MovedCard `json:"moved,omitempty"`
}

// MovedCard is a card whose addresses moved onto a bond or bridge, as it
// was set up before: removing the bond or bridge gives them back.
type MovedCard struct {
	Card string `json:"card"`
	MAC  string `json:"mac"`
	// Addresses are those it had, which the plan's assignments follow.
	Addresses []string `json:"addresses,omitempty"`
	// DHCP4 and DHCP6 are netplan's: how it took them.
	DHCP4 bool `json:"dhcp4,omitempty"`
	DHCP6 bool `json:"dhcp6,omitempty"`
	// Method and Options are ifupdown2's: its stanza's method, such as
	// static or dhcp, and options, such as its address and gateway.
	Method  string   `json:"method,omitempty"`
	Options []string `json:"options,omitempty"`
}

// NetworkParameters name a machine and the interfaces Lanvoy keeps on it
// before and after the change. Undoing swaps the two.
type NetworkParameters struct {
	Machine     int64          `json:"machine"`
	RequestedBy int64          `json:"requestedBy"`
	Before      []NetInterface `json:"before"`
	After       []NetInterface `json:"after"`
}

// InterfaceSpec is what an engineer asks of one interface. Subnet, when
// set, is the plan subnet its address comes from; Address picks one there,
// or else Lanvoy offers the next free one.
type InterfaceSpec struct {
	Kind    string
	Name    string
	Cards   []string
	Mode    string
	Port    string
	Parent  string
	VLAN    int
	Subnet  int64
	Address string
}

// Addresses are the address plan's, as network changes use them; the plan
// package provides them.
type Addresses interface {
	// SubnetForNetwork returns a plan subnet's range and its VLAN's ID,
	// zero when untagged.
	SubnetForNetwork(ctx context.Context, subnet int64) (netip.Prefix, int, error)
	// Offer returns the next address of a subnet that is free, seen in use
	// by nothing, and answers no probe, besides the ones given.
	Offer(ctx context.Context, subnet int64, besides ...netip.Addr) (netip.Addr, error)
	// Usable fails unless address may go to the machine's interface: free,
	// or assigned to it already.
	Usable(ctx context.Context, address netip.Addr, machine int64, iface string) error
	// Give assigns address to the machine's interface, probed, unless it is
	// so already.
	Give(ctx context.Context, person int64, address netip.Addr, machine int64, iface string) error
	// TakeBack removes the machine's assignment of address, if any;
	// TakeBackAll removes every one of the machine's.
	TakeBack(ctx context.Context, person int64, address netip.Addr, machine int64) error
	TakeBackAll(ctx context.Context, person, machine int64) error
	// Follow moves the machine's assignments from one interface to another.
	Follow(ctx context.Context, person, machine int64, from, to string) error
	// SubnetFor returns what the plan holds of a subnet.
	SubnetFor(ctx context.Context, subnet int64) (SubnetFacts, error)
	// Hold assigns address to a device named holder, such as a USB stick
	// that carries it, probed first; Release removes that assignment, if
	// any; Holds reports whether holder holds address.
	Hold(ctx context.Context, person int64, address netip.Addr, holder, note string) error
	Release(ctx context.Context, person int64, address netip.Addr, holder string) error
	Holds(ctx context.Context, address netip.Addr, holder string) (bool, error)
	// Hand moves holder's assignment of address to the machine's interface,
	// unprobed, since the machine answers there already.
	Hand(ctx context.Context, person int64, address netip.Addr, holder string, machine int64, iface string) error
}

// SubnetFacts is what the plan holds of a subnet a machine takes an address
// in: its range, gateway, DNS servers, DNS domain and VLAN, zero when
// untagged.
type SubnetFacts struct {
	Network    netip.Prefix
	Gateway    netip.Addr // Invalid when it has none.
	DNSServers []netip.Addr
	Domain     string
	VLAN       int
}

// UseAddresses has network changes take addresses from the plan. Set it
// before the service is used.
func (s *Service) UseAddresses(a Addresses) {
	s.addresses = a
}

var (
	interfaceName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,14}$`)
	bondModes     = []string{"active-backup", "802.3ad"}
)

// netState is what netconf.sh reports of a machine.
type netState struct {
	Tool     string
	Pending  bool
	Reverted bool
	Lanvoy   []NetInterface
	// Resolvers are the DNS servers Lanvoy set; nil when it set none.
	Resolvers *Resolvers
	// File is ifupdown2's /etc/network/interfaces.
	File string
	// Cards are how netplan sets up the cards asked about.
	Cards map[string]netplanCard
	// Ports are each bridge's ports; Guests the Proxmox guests whose
	// settings name each bridge.
	Ports  map[string][]string
	Guests map[string][]string
}

// netplanCard is how netplan sets up a card, across its files.
type netplanCard struct {
	DHCP4, DHCP6 bool
	// Static is whether a file gives it addresses; Nameservers whether one
	// gives it DNS servers.
	Static, Nameservers bool
}

func netconfCommand(mode string, args ...string) string {
	return strings.TrimSpace("sudo -n sh -s -- " + mode + " " + strings.Join(args, " "))
}

// encoded writes an argument of netconf.sh: base64, or "-" for none.
func encoded(text string) string {
	if text == "" {
		return "-"
	}
	return base64.StdEncoding.EncodeToString([]byte(text))
}

// netStateOf runs netconf.sh's state on m, asking netplan about cards.
func (s *Service) netStateOf(ctx context.Context, m Machine, cards []string) (netState, error) {
	out, err := s.runAsLanvoy(ctx, m, netconfCommand("state", cards...), []byte(netconfScript))
	if err != nil {
		return netState{}, fmt.Errorf("read how %s sets its network up: %w", m.HostName, err)
	}
	st := netState{Cards: map[string]netplanCard{}, Ports: map[string][]string{}, Guests: map[string][]string{}}
	read := false
	lines := bufio.NewScanner(bytes.NewReader(out))
	lines.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for lines.Scan() {
		key, value, ok := strings.Cut(lines.Text(), "=")
		if !ok {
			continue
		}
		switch key {
		case "tool":
			st.Tool = value
		case "pending":
			st.Pending = true
		case "reverted":
			st.Reverted = true
		case "lanvoy":
			text, err := base64.StdEncoding.DecodeString(value)
			if err == nil {
				err = json.Unmarshal(text, &st.Lanvoy)
			}
			if err != nil {
				return netState{}, fmt.Errorf("read the interfaces Lanvoy keeps on %s: %w", m.HostName, err)
			}
		case "file":
			text, err := base64.StdEncoding.DecodeString(value)
			if err != nil {
				return netState{}, fmt.Errorf("read the network settings of %s: %w", m.HostName, err)
			}
			st.File = string(text)
		case "card":
			parts := strings.SplitN(value, "|", 5)
			for len(parts) < 5 {
				parts = append(parts, "")
			}
			set := func(v string) bool { return v != "" && v != "null" }
			st.Cards[parts[0]] = netplanCard{DHCP4: parts[1] == "true", DHCP6: parts[2] == "true", Static: set(parts[3]), Nameservers: set(parts[4])}
		case "resolvers":
			text, err := base64.StdEncoding.DecodeString(value)
			if err == nil {
				err = json.Unmarshal(text, &st.Resolvers)
			}
			if err != nil {
				return netState{}, fmt.Errorf("read the DNS servers Lanvoy keeps on %s: %w", m.HostName, err)
			}
		case "port":
			bridge, port, _ := strings.Cut(value, "|")
			st.Ports[bridge] = append(st.Ports[bridge], port)
		case "guest":
			guest, bridge, _ := strings.Cut(value, "|")
			st.Guests[bridge] = append(st.Guests[bridge], guest)
		case "state_read":
			read = true
		}
	}
	if !read {
		return netState{}, fmt.Errorf("read how %s sets its network up: the machine said nothing", m.HostName)
	}
	return st, nil
}

// readNetworkNow reads m's network alone, as each read does.
func (s *Service) readNetworkNow(ctx context.Context, m Machine) (*Network, error) {
	out, err := s.runAsLanvoy(ctx, m, readNetworkShell, nil)
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	lines := bufio.NewScanner(bytes.NewReader(out))
	lines.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for lines.Scan() {
		if key, value, ok := strings.Cut(lines.Text(), "="); ok {
			values[key] = value
		}
	}
	if values["network_read"] != "yes" {
		return nil, fmt.Errorf("read the network of %s: the machine said nothing", m.HostName)
	}
	return parseNetwork(values)
}

// sameInterfaces reports whether two lists hold the same interfaces.
func sameInterfaces(a, b []NetInterface) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func findInterface(list []NetInterface, name string) (NetInterface, bool) {
	for _, i := range list {
		if i.Name == name {
			return i, true
		}
	}
	return NetInterface{}, false
}

func liveInterface(n *Network, name string) (Interface, bool) {
	if n == nil {
		return Interface{}, false
	}
	for _, i := range n.Interfaces {
		if i.Name == name {
			return i, true
		}
	}
	return Interface{}, false
}

// uses names what an interface is built on: a bond's cards, a bridge's port
// or a VLAN interface's parent.
func (i NetInterface) uses() []string {
	switch i.Kind {
	case "bond":
		return i.Cards
	case "bridge":
		if i.Port != "" {
			return []string{i.Port}
		}
	case "vlan":
		return []string{i.Parent}
	}
	return nil
}

// checkInterfaces checks a list of interfaces on its own: their names,
// kinds and settings, and that each uses only what exists once.
func checkInterfaces(list []NetInterface) error {
	names := map[string]bool{}
	used := map[string]string{}
	for _, i := range list {
		if !interfaceName.MatchString(i.Name) {
			return fmt.Errorf("%q is not an interface name: a letter, then letters, digits, dots, hyphens or underscores, up to 15", i.Name)
		}
		if names[i.Name] {
			return fmt.Errorf("two interfaces are named %s", i.Name)
		}
		names[i.Name] = true
		switch i.Kind {
		case "bond":
			if len(i.Cards) == 0 {
				return fmt.Errorf("the bond %s needs at least one card", i.Name)
			}
			if !slices.Contains(bondModes, i.Mode) {
				return fmt.Errorf("the bond %s needs a mode: active-backup or 802.3ad", i.Name)
			}
		case "bridge":
		case "vlan":
			if i.Parent == "" {
				return fmt.Errorf("the VLAN interface %s needs the interface it sits on", i.Name)
			}
			if i.VLAN < 1 || i.VLAN > 4094 {
				return fmt.Errorf("the VLAN interface %s needs a VLAN ID from 1 to 4094", i.Name)
			}
		default:
			return fmt.Errorf("%s is no bond, bridge or VLAN interface", i.Name)
		}
		for _, u := range i.uses() {
			if !interfaceName.MatchString(u) {
				return fmt.Errorf("%q is not an interface name", u)
			}
			if u == i.Name {
				return fmt.Errorf("%s cannot be built on itself", i.Name)
			}
			if other, ok := used[u]; ok && i.Kind != "vlan" {
				return fmt.Errorf("%s is in both %s and %s", u, other, i.Name)
			}
			if i.Kind != "vlan" {
				used[u] = i.Name
			}
		}
		if i.Address != "" {
			if p, err := netip.ParsePrefix(i.Address); err != nil || !p.Addr().Is4() {
				return fmt.Errorf("%s's address %q is not an IPv4 address with its prefix length", i.Name, i.Address)
			}
			if i.Moved != nil {
				return fmt.Errorf("%s takes %s's addresses, and no other", i.Name, i.Moved.Card)
			}
		}
		if i.Moved != nil && !slices.Contains(i.uses(), i.Moved.Card) {
			return fmt.Errorf("%s takes the addresses of %s, which is not in it", i.Name, i.Moved.Card)
		}
	}
	// What an interface is built on is a card or one of the list, made
	// before it.
	for k, i := range list {
		for _, u := range i.uses() {
			if j := slices.IndexFunc(list, func(o NetInterface) bool { return o.Name == u }); j > k {
				return fmt.Errorf("%s is built on %s, which comes after it", i.Name, u)
			}
		}
	}
	return nil
}

// changedInterfaces are those of after that before lacks or holds
// otherwise, and the names of those before that after lacks, the ones built
// on others first.
func changedInterfaces(before, after []NetInterface) (set []NetInterface, removed []string) {
	for _, a := range after {
		if b, ok := findInterface(before, a.Name); !ok || !sameInterfaces([]NetInterface{a}, []NetInterface{b}) {
			set = append(set, a)
		}
	}
	for k := len(before) - 1; k >= 0; k-- {
		if _, ok := findInterface(after, before[k].Name); !ok {
			removed = append(removed, before[k].Name)
		}
	}
	return set, removed
}

// cardsOf are the cards a list of interfaces takes: those its bonds and
// bridges use that are none of its own.
func cardsOf(list []NetInterface) []string {
	var cards []string
	for _, i := range list {
		if i.Kind == "vlan" {
			continue
		}
		for _, u := range i.uses() {
			if _, own := findInterface(list, u); !own && !slices.Contains(cards, u) {
				cards = append(cards, u)
			}
		}
	}
	return cards
}

func (i NetInterface) text() string {
	var text string
	switch i.Kind {
	case "bond":
		text = fmt.Sprintf("bond %s of %s, %s", i.Name, joinAnd(i.Cards), i.Mode)
	case "bridge":
		port := "no port"
		if i.Port != "" {
			port = "over " + i.Port
		}
		text = fmt.Sprintf("bridge %s %s", i.Name, port)
	case "vlan":
		text = fmt.Sprintf("VLAN interface %s, VLAN %d on %s", i.Name, i.VLAN, i.Parent)
	}
	if i.Address != "" {
		text += ", with " + i.Address
	}
	if i.Moved != nil {
		text += ", taking " + i.Moved.Card + "'s addresses"
	}
	return text
}

func joinAnd(list []string) string {
	switch len(list) {
	case 0:
		return ""
	case 1:
		return list[0]
	}
	return strings.Join(list[:len(list)-1], ", ") + " and " + list[len(list)-1]
}

// ConfigureNetworkParametersFor returns the parameters that set up the
// interfaces specs asks on a machine, beside those Lanvoy keeps there: an
// interface of a name Lanvoy set up already is changed.
func (s *Service) ConfigureNetworkParametersFor(ctx context.Context, machineID, person int64, specs []InterfaceSpec) (NetworkParameters, error) {
	m, err := s.operable(ctx, machineID, true)
	if err != nil {
		return NetworkParameters{}, err
	}
	if len(specs) == 0 {
		return NetworkParameters{}, errors.New("name at least one interface to set up")
	}
	var cards []string
	for _, sp := range specs {
		for _, c := range append(slices.Clone(sp.Cards), sp.Port) {
			if c != "" && interfaceName.MatchString(c) {
				cards = append(cards, c)
			}
		}
	}
	st, err := s.netStateOf(ctx, m, cards)
	if err != nil {
		return NetworkParameters{}, err
	}
	if err := changeableTool(m, st); err != nil {
		return NetworkParameters{}, err
	}
	live, err := s.readNetworkNow(ctx, m)
	if err != nil {
		return NetworkParameters{}, err
	}
	p := NetworkParameters{Machine: machineID, RequestedBy: person, Before: st.Lanvoy, After: slices.Clone(st.Lanvoy)}
	for _, sp := range specs {
		i := NetInterface{Kind: sp.Kind, Name: strings.TrimSpace(sp.Name), Cards: sp.Cards, Mode: sp.Mode, Port: sp.Port, Parent: sp.Parent, VLAN: sp.VLAN}
		if i.Kind == "bond" && i.Mode == "" {
			i.Mode = "active-backup"
		}
		if i.Kind != "vlan" {
			i.VLAN = 0
		}
		if sp.Subnet != 0 {
			address, err := s.offerAddress(ctx, i, sp)
			if err != nil {
				return NetworkParameters{}, err
			}
			i.Address = address
		} else if sp.Address != "" {
			return NetworkParameters{}, fmt.Errorf("%s's address comes from a subnet of the plan; choose the subnet", i.Name)
		}
		moved, err := movedCard(m, st, live, i)
		if err != nil {
			return NetworkParameters{}, err
		}
		if moved != nil && i.Address != "" {
			return NetworkParameters{}, fmt.Errorf("%s takes %s's addresses, and no address from the plan beside them", i.Name, moved.Card)
		}
		i.Moved = moved
		if k := slices.IndexFunc(p.After, func(o NetInterface) bool { return o.Name == i.Name }); k >= 0 {
			if p.After[k].Moved != nil && i.Moved == nil && slices.Contains(i.uses(), p.After[k].Moved.Card) {
				i.Moved = p.After[k].Moved
			}
			p.After[k] = i
		} else {
			p.After = append(p.After, i)
		}
	}
	if err := checkInterfaces(p.After); err != nil {
		return NetworkParameters{}, err
	}
	return p, nil
}

// offerAddress returns the address i gets from the plan subnet sp names,
// with the subnet's prefix length.
func (s *Service) offerAddress(ctx context.Context, i NetInterface, sp InterfaceSpec) (string, error) {
	if s.addresses == nil {
		return "", errors.New("the address plan is not set up")
	}
	subnet, vlan, err := s.addresses.SubnetForNetwork(ctx, sp.Subnet)
	if err != nil {
		return "", err
	}
	switch {
	case i.Kind == "vlan" && vlan != i.VLAN:
		return "", fmt.Errorf("%s is on VLAN %d, and %s on %s; choose a subnet of VLAN %d", i.Name, i.VLAN, subnet, vlanText(vlan), i.VLAN)
	case i.Kind != "vlan" && vlan != 0:
		return "", fmt.Errorf("%s carries untagged traffic, and %s is on VLAN %d; give the address to a VLAN interface", i.Name, subnet, vlan)
	}
	var address netip.Addr
	if sp.Address != "" {
		address, err = netip.ParseAddr(strings.TrimSpace(sp.Address))
		if err != nil || !subnet.Contains(address) {
			return "", fmt.Errorf("%q is not an address of %s", sp.Address, subnet)
		}
	} else if address, err = s.addresses.Offer(ctx, sp.Subnet); err != nil {
		return "", err
	}
	return netip.PrefixFrom(address, subnet.Bits()).String(), nil
}

func vlanText(vlan int) string {
	if vlan == 0 {
		return "no VLAN"
	}
	return fmt.Sprintf("VLAN %d", vlan)
}

// changeableTool fails unless Lanvoy writes the network settings of a
// machine set up as st says.
func changeableTool(m Machine, st netState) error {
	if st.Tool != "netplan" && st.Tool != "ifupdown2" {
		tool := st.Tool
		if tool == "none" {
			tool = "a tool Lanvoy does not know"
		}
		return fmt.Errorf("%s sets its network up with %s; Lanvoy changes networks set up with netplan or ifupdown2", m.HostName, tool)
	}
	if st.Pending {
		return fmt.Errorf("an earlier network change on %s waits for its timer; try again once it is confirmed or restored", m.HostName)
	}
	return nil
}

// movedCard returns the card whose addresses move onto i, a bond or bridge
// taking a card that has them, as the machine sets that card up.
func movedCard(m Machine, st netState, live *Network, i NetInterface) (*MovedCard, error) {
	if i.Kind == "vlan" {
		return nil, nil
	}
	var moved *MovedCard
	for _, card := range i.uses() {
		c, ok := liveInterface(live, card)
		if !ok || c.Kind != "ethernet" || len(c.Addresses) == 0 || c.Master != "" {
			continue
		}
		if moved != nil {
			return nil, fmt.Errorf("%s and %s both have addresses; %s can take those of one card", moved.Card, card, i.Name)
		}
		moved = &MovedCard{Card: card, MAC: c.MAC, Addresses: c.Addresses}
		switch st.Tool {
		case "netplan":
			nc := st.Cards[card]
			if nc.Static {
				return nil, fmt.Errorf("%s's addresses are set in a netplan file of another's, which Lanvoy does not edit; move them by hand, or leave %s out", card, card)
			}
			if !nc.DHCP4 && !nc.DHCP6 {
				return nil, fmt.Errorf("%s has addresses netplan does not set up, such as ones added by hand; remove them, or leave %s out", card, card)
			}
			moved.DHCP4, moved.DHCP6 = nc.DHCP4, nc.DHCP6
		case "ifupdown2":
			method, options, found := stanzaOf(st.File, card)
			if !found || method == "manual" {
				return nil, fmt.Errorf("%s has addresses /etc/network/interfaces does not set up, such as ones added by hand; remove them, or leave %s out", card, card)
			}
			moved.Method, moved.Options = method, options
		}
	}
	return moved, nil
}

// NetworkRemovalParametersFor returns the parameters that remove the named
// interfaces Lanvoy set up on a machine.
func (s *Service) NetworkRemovalParametersFor(ctx context.Context, machineID, person int64, names []string) (NetworkParameters, error) {
	m, err := s.operable(ctx, machineID, true)
	if err != nil {
		return NetworkParameters{}, err
	}
	if len(names) == 0 {
		return NetworkParameters{}, errors.New("name at least one interface to remove")
	}
	st, err := s.netStateOf(ctx, m, nil)
	if err != nil {
		return NetworkParameters{}, err
	}
	if err := changeableTool(m, st); err != nil {
		return NetworkParameters{}, err
	}
	p := NetworkParameters{Machine: machineID, RequestedBy: person, Before: st.Lanvoy}
	for _, name := range names {
		if _, ok := findInterface(st.Lanvoy, name); !ok {
			return NetworkParameters{}, fmt.Errorf("Lanvoy did not set up %s on %s; it removes only what it set up", name, m.HostName) //nolint:staticcheck // Lanvoy is a name.
		}
	}
	for _, i := range st.Lanvoy {
		if !slices.Contains(names, i.Name) {
			p.After = append(p.After, i)
		}
	}
	return p, nil
}

func (s *Service) configureNetworkAction(raw json.RawMessage) (changes.Action, error) {
	return s.networkAction(raw, ConfigureNetworkKind)
}

func (s *Service) removeNetworkAction(raw json.RawMessage) (changes.Action, error) {
	return s.networkAction(raw, RemoveNetworkKind)
}

func (s *Service) networkAction(raw json.RawMessage, kind string) (changes.Action, error) {
	var p NetworkParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Machine == 0 {
		return nil, errors.New("a network change needs a machine")
	}
	if err := checkInterfaces(p.After); err != nil {
		return nil, err
	}
	if sameInterfaces(p.Before, p.After) {
		return nil, errors.New("the change leaves the network as it is")
	}
	return &networkChange{s: s, p: p, kind: kind}, nil
}

type networkChange struct {
	s    *Service
	p    NetworkParameters
	kind string
}

func (a *networkChange) Targets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *networkChange) Access() bool { return false }

// Undo restores what Lanvoy kept before: removing what this change only
// added, or setting the rest back.
func (a *networkChange) Undo() (string, any) {
	back := NetworkParameters{Machine: a.p.Machine, RequestedBy: a.p.RequestedBy, Before: a.p.After, After: a.p.Before}
	set, _ := changedInterfaces(back.Before, back.After)
	if len(set) == 0 {
		return RemoveNetworkKind, back
	}
	return ConfigureNetworkKind, back
}

func (a *networkChange) Steps(ctx context.Context) ([]changes.Step, error) {
	m, err := a.s.operable(ctx, a.p.Machine, true)
	if err != nil {
		return nil, err
	}
	st, err := a.s.netStateOf(ctx, m, nil)
	if err != nil {
		return nil, err
	}
	steps := []changes.Step{&networkStep{s: a.s, m: m, p: a.p, tool: st.Tool}}
	// The addresses the change gives need the machine's name in the DNS of
	// each subnet with a domain.
	set, _ := changedInterfaces(a.p.Before, a.p.After)
	var given []netip.Addr
	for _, i := range set {
		if prefix, err := netip.ParsePrefix(i.Address); err == nil {
			given = append(given, prefix.Addr())
		}
	}
	if len(given) > 0 {
		dns, err := a.s.dnsStepFor(ctx, m, m.HostName, given)
		if err != nil {
			return nil, err
		}
		if dns != nil {
			steps = append(steps, dns)
		}
	}
	if sameInterfaces(st.Lanvoy, a.p.After) && !st.Pending {
		return steps, nil
	}
	if err := changeableTool(m, st); err != nil {
		return nil, err
	}
	if !sameInterfaces(st.Lanvoy, a.p.Before) {
		return nil, fmt.Errorf("the interfaces Lanvoy set up on %s changed since the preview; preview the change again", m.HostName)
	}
	live, err := a.s.readNetworkNow(ctx, m)
	if err != nil {
		return nil, err
	}
	if err := checkOnMachine(m, st, live, a.p.Before, a.p.After); err != nil {
		return nil, err
	}
	for _, address := range given {
		if a.s.addresses == nil {
			return nil, errors.New("the address plan is not set up")
		}
		iface := ""
		for _, i := range set {
			if p, err := netip.ParsePrefix(i.Address); err == nil && p.Addr() == address {
				iface = i.Name
			}
		}
		if err := a.s.addresses.Usable(ctx, address, m.ID, iface); err != nil {
			return nil, err
		}
	}
	return steps, nil
}

// checkOnMachine checks a change against the machine: what the new
// interfaces are built on exists and is free, and nothing uses what goes,
// as design/features/network.md describes.
func checkOnMachine(m Machine, st netState, live *Network, before, after []NetInterface) error {
	set, removed := changedInterfaces(before, after)
	ownBefore := func(name string) bool { _, ok := findInterface(before, name); return ok }
	ownAfter := func(name string) bool { _, ok := findInterface(after, name); return ok }
	for _, i := range set {
		if l, ok := liveInterface(live, i.Name); ok && !ownBefore(i.Name) {
			return fmt.Errorf("%s has an interface %s already, a %s", m.HostName, i.Name, l.Kind)
		}
		for _, u := range i.uses() {
			if ownAfter(u) {
				continue
			}
			l, ok := liveInterface(live, u)
			if !ok {
				return fmt.Errorf("%s has no interface %s for %s", m.HostName, u, i.Name)
			}
			if i.Kind == "vlan" {
				continue
			}
			if l.Kind != "ethernet" {
				return fmt.Errorf("%s is a %s; %s takes cards, or a bond Lanvoy sets up", u, l.Kind, i.Name)
			}
			if l.Master != "" && !ownBefore(l.Master) {
				return fmt.Errorf("%s is in %s already, which Lanvoy did not set up", u, l.Master)
			}
			if l.has(m.Address) && (i.Moved == nil || i.Moved.Card != u) {
				return fmt.Errorf("Lanvoy reaches %s on %s, through %s; %s would take it away", m.HostName, m.Address, u, i.Name) //nolint:staticcheck // Lanvoy is a name.
			}
		}
	}
	for _, name := range removed {
		gone, _ := findInterface(before, name)
		for _, a := range after {
			if slices.Contains(a.uses(), name) {
				return fmt.Errorf("%s is built on %s; remove it too, or first", a.Name, name)
			}
		}
		for _, l := range live.Interfaces {
			// Its own cards and port are no users of it.
			if ownBefore(l.Name) || slices.Contains(gone.uses(), l.Name) {
				continue
			}
			if l.Master == name || (l.Kind == "vlan" && l.Parent == name) {
				return fmt.Errorf("%s is built on %s, and Lanvoy did not set it up; remove it by hand first", l.Name, name)
			}
		}
		for _, port := range st.Ports[name] {
			if port != gone.Port && !slices.Contains(removed, port) {
				return fmt.Errorf("%s is on the bridge %s, such as a guest's; move it off first", port, name)
			}
		}
		if guests := st.Guests[name]; len(guests) > 0 {
			return fmt.Errorf("the guests %s name the bridge %s in their settings; move them off it first", joinAnd(guests), name)
		}
		if l, ok := liveInterface(live, name); ok {
			for _, address := range l.Addresses {
				ours := address == gone.Address || (gone.Moved != nil && slices.Contains(gone.Moved.Addresses, address))
				if gone.Moved != nil && gone.Moved.DHCP4 {
					ours = true
				}
				if !ours {
					return fmt.Errorf("%s has the address %s, which Lanvoy did not give it; remove it by hand first", name, address)
				}
			}
			if gone.Moved == nil && l.has(m.Address) {
				return fmt.Errorf("Lanvoy reaches %s on %s, through %s; removing it would cut Lanvoy off", m.HostName, m.Address, name) //nolint:staticcheck // Lanvoy is a name.
			}
		}
	}
	return nil
}

// has reports whether the interface holds address.
func (i Interface) has(address string) bool {
	return slices.ContainsFunc(i.Addresses, func(a string) bool {
		host, _, _ := strings.Cut(a, "/")
		return host == address
	})
}

// networkStep writes Lanvoy's interfaces on a machine, applies them under
// the timer and confirms them once Lanvoy reaches the machine on them.
type networkStep struct {
	s    *Service
	m    Machine
	p    NetworkParameters
	tool string
}

func (st *networkStep) Name() string {
	set, removed := changedInterfaces(st.p.Before, st.p.After)
	var parts []string
	if len(set) > 0 {
		texts := make([]string, len(set))
		for k, i := range set {
			texts[k] = i.text()
		}
		parts = append(parts, "set up "+strings.Join(texts, "; "))
	}
	if len(removed) > 0 {
		texts := make([]string, len(removed))
		for k, name := range removed {
			gone, _ := findInterface(st.p.Before, name)
			texts[k] = name
			switch {
			case gone.Moved != nil:
				texts[k] += ", giving " + gone.Moved.Card + " its addresses back"
			case gone.Address != "":
				texts[k] += ", giving back " + gone.Address
			}
		}
		parts = append(parts, "remove "+strings.Join(texts, "; "))
	}
	return fmt.Sprintf("On %s, under a %s timer: %s", st.m.HostName, durationText(st.s.netTimer), strings.Join(parts, "; and "))
}

func durationText(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		if d == time.Minute {
			return "1-minute"
		}
		return fmt.Sprintf("%d-minute", int(d/time.Minute))
	}
	return fmt.Sprintf("%d-second", int(d/time.Second))
}

// Effects lists the addresses the change moves or takes away, which stop
// working for a moment or for good.
func (st *networkStep) Effects() changes.Effects {
	set, removed := changedInterfaces(st.p.Before, st.p.After)
	var stops []string
	for _, i := range set {
		if i.Moved == nil {
			continue
		}
		if b, ok := findInterface(st.p.Before, i.Name); ok && b.Moved != nil && b.Moved.Card == i.Moved.Card {
			continue
		}
		for _, a := range i.Moved.Addresses {
			stops = append(stops, fmt.Sprintf("%s on %s %s, while it moves to %s", a, st.m.HostName, i.Moved.Card, i.Name))
		}
	}
	for _, name := range removed {
		gone, _ := findInterface(st.p.Before, name)
		if gone.Address != "" {
			stops = append(stops, fmt.Sprintf("%s on %s %s", gone.Address, st.m.HostName, name))
		}
		if gone.Moved != nil {
			for _, a := range gone.Moved.Addresses {
				stops = append(stops, fmt.Sprintf("%s on %s %s, while it moves back to %s", a, st.m.HostName, name, gone.Moved.Card))
			}
		}
	}
	return changes.Effects{Stops: stops, Undoable: true, Reverts: true}
}

func (st *networkStep) Done(ctx context.Context) (bool, error) {
	state, err := st.s.netStateOf(ctx, st.m, nil)
	if err != nil {
		return false, err
	}
	return !state.Pending && sameInterfaces(state.Lanvoy, st.p.After), nil
}

// planWrites are the address plan's edits a network change makes: those
// made before applying, undone if the machine restores its settings.
type planWrites struct {
	s      *Service
	person int64
	m      Machine
	undo   []func(context.Context) error
}

func (w *planWrites) give(ctx context.Context, address string, iface string) error {
	prefix, err := netip.ParsePrefix(address)
	if err != nil {
		return err
	}
	if err := w.s.addresses.Give(ctx, w.person, prefix.Addr(), w.m.ID, iface); err != nil {
		return err
	}
	w.undo = append(w.undo, func(ctx context.Context) error {
		return w.s.addresses.TakeBack(ctx, w.person, prefix.Addr(), w.m.ID)
	})
	return nil
}

func (w *planWrites) follow(ctx context.Context, from, to string) error {
	if err := w.s.addresses.Follow(ctx, w.person, w.m.ID, from, to); err != nil {
		return err
	}
	w.undo = append(w.undo, func(ctx context.Context) error {
		return w.s.addresses.Follow(ctx, w.person, w.m.ID, to, from)
	})
	return nil
}

// rollBack undoes the plan's edits, the last first.
func (w *planWrites) rollBack(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	for k := len(w.undo) - 1; k >= 0; k-- {
		_ = w.undo[k](ctx)
	}
	w.undo = nil
}

func (st *networkStep) Do(ctx context.Context) error {
	state, err := st.s.netStateOf(ctx, st.m, nil)
	if err != nil {
		return err
	}
	if err := changeableTool(st.m, state); err != nil {
		return err
	}
	if !sameInterfaces(state.Lanvoy, st.p.Before) {
		return fmt.Errorf("the interfaces Lanvoy set up on %s changed since the preview; preview the change again", st.m.HostName)
	}
	set, removed := changedInterfaces(st.p.Before, st.p.After)
	// The DNS servers Lanvoy set stay, on the card that gets the addresses
	// back when the bond or bridge holding them goes.
	resolvers := state.Resolvers
	if resolvers != nil && slices.Contains(removed, resolvers.Interface) {
		if gone, _ := findInterface(st.p.Before, resolvers.Interface); gone.Moved != nil {
			moved := *resolvers
			moved.Interface = gone.Moved.Card
			resolvers = &moved
		}
	}
	config, err := renderNetwork(state.Tool, state.File, st.p.Before, st.p.After, resolvers)
	if err != nil {
		return err
	}

	// The plan's assignments follow the addresses before the machine takes
	// them; a restore undoes them.
	writes := &planWrites{s: st.s, person: st.p.RequestedBy, m: st.m}
	if st.s.addresses != nil {
		for _, i := range set {
			if i.Address != "" {
				if err := writes.give(ctx, i.Address, i.Name); err != nil {
					writes.rollBack(ctx)
					return err
				}
			}
			if i.Moved != nil {
				if b, ok := findInterface(st.p.Before, i.Name); !ok || b.Moved == nil {
					if err := writes.follow(ctx, i.Moved.Card, i.Name); err != nil {
						writes.rollBack(ctx)
						return err
					}
				}
			}
		}
		for _, name := range removed {
			if gone, _ := findInterface(st.p.Before, name); gone.Moved != nil {
				if err := writes.follow(ctx, name, gone.Moved.Card); err != nil {
					writes.rollBack(ctx)
					return err
				}
			}
		}
	}

	var created []string
	for _, i := range set {
		if _, ok := findInterface(st.p.Before, i.Name); !ok {
			created = append(created, i.Name)
		}
	}
	var taken, given []string
	beforeCards, afterCards := cardsOf(st.p.Before), cardsOf(st.p.After)
	for _, c := range afterCards {
		if !slices.Contains(beforeCards, c) {
			taken = append(taken, c)
		}
	}
	for _, c := range beforeCards {
		if !slices.Contains(afterCards, c) {
			given = append(given, c)
		}
	}
	command := st.s.applyCommand(state.Tool, config, st.p.After, resolvers, created, removed, taken, given)
	start := time.Now()
	if out, err := st.s.runAsLanvoy(ctx, st.m, command, []byte(netconfScript)); err != nil {
		writes.rollBack(ctx)
		return fmt.Errorf("write the new network settings of %s: %w %s", st.m.HostName, err, strings.TrimSpace(string(out)))
	}
	if err := st.await(ctx, start); err != nil {
		writes.rollBack(ctx)
		return err
	}

	// Confirmed: the addresses the change took away leave the plan.
	if st.s.addresses != nil {
		for _, name := range removed {
			if gone, _ := findInterface(st.p.Before, name); gone.Address != "" {
				prefix, _ := netip.ParsePrefix(gone.Address)
				_ = st.s.addresses.TakeBack(ctx, st.p.RequestedBy, prefix.Addr(), st.m.ID)
			}
		}
	}
	return nil
}

// await waits for Lanvoy to reach the machine on its new interfaces and find
// them as written, then confirms them and records the network.
func (st *networkStep) await(ctx context.Context, start time.Time) error {
	var live *Network
	return st.s.confirmUnderTimer(ctx, st.m, start, func(ctx context.Context) (string, error) {
		var err error
		if live, err = st.s.readNetworkNow(ctx, st.m); err != nil {
			return "", err
		}
		return writtenDifference(live, st.p.Before, st.p.After), nil
	}, func(ctx context.Context) error {
		if _, err := st.s.db.Exec(ctx, "UPDATE live.machines SET network = $2 WHERE id = $1", st.m.ID, live); err != nil {
			return err
		}
		st.s.notify(st.m.ID)
		return nil
	})
}

// confirmUnderTimer waits for Lanvoy to reach m on the network settings it
// applied at start and find them as written, as written says, then confirms
// them and runs confirmed. Short of that before the timer, it restores the
// previous settings, or finds that the machine did.
func (s *Service) confirmUnderTimer(ctx context.Context, m Machine, start time.Time,
	written func(context.Context) (string, error), confirmed func(context.Context) error) error {
	deadline := start.Add(s.netTimer - s.netMargin)
	reached, lastDifference := false, ""
	wait := s.netSettle
	for {
		if err := sleepCtx(ctx, wait); err != nil {
			return err
		}
		wait = s.netPoll
		if !time.Now().Before(deadline) {
			break
		}
		tryCtx, cancel := context.WithTimeout(ctx, s.netTry)
		difference, err := written(tryCtx)
		cancel()
		if err != nil {
			reached = false
			continue
		}
		reached, lastDifference = true, difference
		if lastDifference != "" {
			continue
		}
		confirmCtx, cancel := context.WithTimeout(ctx, s.netTry)
		_, err = s.runAsLanvoy(confirmCtx, m, netconfCommand("confirm"), []byte(netconfScript))
		cancel()
		if err != nil {
			continue
		}
		return confirmed(ctx)
	}
	if reached {
		if _, err := s.runAsLanvoy(ctx, m, netconfCommand("restore"), []byte(netconfScript)); err != nil {
			return fmt.Errorf("%s did not take its new network settings as written: %s; restoring the previous ones failed, and its timer restores them: %w", m.HostName, lastDifference, err)
		}
		return fmt.Errorf("%s did not take its new network settings as written: %s; Lanvoy restored the previous ones", m.HostName, lastDifference)
	}
	// Cut off: the machine restores its previous settings when its timer
	// ends.
	giveUp := start.Add(s.netTimer + s.netGrace)
	for time.Now().Before(giveUp) {
		if err := sleepCtx(ctx, s.netPoll); err != nil {
			return err
		}
		tryCtx, cancel := context.WithTimeout(ctx, s.netTry)
		state, err := s.netStateOf(tryCtx, m, nil)
		cancel()
		if err != nil {
			continue
		}
		if state.Pending {
			_, _ = s.runAsLanvoy(ctx, m, netconfCommand("restore"), []byte(netconfScript))
		}
		return fmt.Errorf("Lanvoy could not reach %s on its new network settings within %s, so the machine restored its previous ones on its own", m.HostName, durationWords(s.netTimer)) //nolint:staticcheck // Lanvoy is a name.
	}
	return fmt.Errorf("%s answers neither on its new network settings nor on its previous ones, which it should have restored %s after the change; it needs its console", m.HostName, durationWords(s.netTimer))
}

// applyCommand writes netconf.sh's apply: the tool's new settings, the
// interfaces and DNS servers Lanvoy keeps after, and what the change creates,
// removes, takes and gives back.
func (s *Service) applyCommand(tool, config string, lanvoy []NetInterface, resolvers *Resolvers, created, removed, taken, given []string) string {
	interfaces, servers := "", ""
	if len(lanvoy) > 0 {
		text, _ := json.Marshal(lanvoy)
		interfaces = string(text)
	}
	if resolvers != nil {
		text, _ := json.Marshal(resolvers)
		servers = string(text)
	}
	seconds := max(int(s.netTimer/time.Second), 1)
	return netconfCommand("apply", strconv.Itoa(seconds), tool, encoded(config), encoded(interfaces),
		encoded(strings.Join(created, " ")), encoded(strings.Join(removed, " ")),
		encoded(strings.Join(taken, " ")), encoded(strings.Join(given, " ")), encoded(servers))
}

func durationWords(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		if d == time.Minute {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", int(d/time.Minute))
	}
	return fmt.Sprintf("%d seconds", int(d/time.Second))
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// writtenDifference says how the machine's network differs from what the
// change wrote, or nothing when it reads as written.
func writtenDifference(live *Network, before, after []NetInterface) string {
	for _, i := range after {
		l, ok := liveInterface(live, i.Name)
		if !ok {
			return i.Name + " is missing"
		}
		if l.Kind != i.Kind {
			return fmt.Sprintf("%s is a %s, not a %s", i.Name, l.Kind, i.Kind)
		}
		switch i.Kind {
		case "bond":
			for _, c := range i.Cards {
				if card, ok := liveInterface(live, c); !ok || card.Master != i.Name {
					return fmt.Sprintf("%s is not in %s", c, i.Name)
				}
			}
		case "bridge":
			if i.Port != "" {
				if port, ok := liveInterface(live, i.Port); !ok || port.Master != i.Name {
					return fmt.Sprintf("%s is not on %s", i.Port, i.Name)
				}
			}
		case "vlan":
			if l.Parent != i.Parent || l.VLANID != i.VLAN {
				return fmt.Sprintf("%s is VLAN %d on %s, not VLAN %d on %s", i.Name, l.VLANID, l.Parent, i.VLAN, i.Parent)
			}
		}
		if i.Address != "" {
			prefix, _ := netip.ParsePrefix(i.Address)
			if !l.has(prefix.Addr().String()) {
				return fmt.Sprintf("%s lacks %s", i.Name, i.Address)
			}
		}
		if i.Moved != nil && len(i.Moved.Addresses) > 0 && len(l.Addresses) == 0 {
			return fmt.Sprintf("%s has none of %s's addresses yet", i.Name, i.Moved.Card)
		}
	}
	for _, b := range before {
		if _, ok := findInterface(after, b.Name); ok {
			continue
		}
		if _, ok := liveInterface(live, b.Name); ok {
			return b.Name + " is still there"
		}
		if b.Moved != nil && len(b.Moved.Addresses) > 0 {
			if card, ok := liveInterface(live, b.Moved.Card); !ok || len(card.Addresses) == 0 {
				return fmt.Sprintf("%s has not got its addresses back yet", b.Moved.Card)
			}
		}
	}
	return ""
}

// Check reads the network back: Lanvoy's interfaces as written, nothing
// waiting for the timer.
func (st *networkStep) Check(ctx context.Context) error {
	state, err := st.s.netStateOf(ctx, st.m, nil)
	if err != nil {
		return err
	}
	if state.Pending {
		return fmt.Errorf("the new network settings of %s wait for their timer still", st.m.HostName)
	}
	if !sameInterfaces(state.Lanvoy, st.p.After) {
		return fmt.Errorf("the interfaces Lanvoy keeps on %s are not those the change set up", st.m.HostName)
	}
	live, err := st.s.readNetworkNow(ctx, st.m)
	if err != nil {
		return err
	}
	if d := writtenDifference(live, st.p.Before, st.p.After); d != "" {
		return fmt.Errorf("%s does not read as the change set it up: %s", st.m.HostName, d)
	}
	return nil
}

// renderNetwork writes what the tool needs for Lanvoy's interfaces: netplan's
// file of Lanvoy's own, with the DNS servers Lanvoy set, or ifupdown2's whole
// file, whose DNS servers are /etc/resolv.conf's.
func renderNetwork(tool, file string, before, after []NetInterface, resolvers *Resolvers) (string, error) {
	switch tool {
	case "netplan":
		return renderNetplan(after, resolvers), nil
	case "ifupdown2":
		return renderIfupdown2(file, before, after), nil
	}
	return "", fmt.Errorf("Lanvoy writes no network settings with %s", tool) //nolint:staticcheck // Lanvoy is a name.
}

// lines are netplan's settings that give an interface the DNS servers
// Lanvoy set, and stop DHCP giving it others.
func (r *Resolvers) lines() string {
	var b strings.Builder
	if r.DHCP4 {
		b.WriteString("      dhcp4-overrides:\n        use-dns: false\n")
	}
	if r.DHCP6 {
		b.WriteString("      dhcp6-overrides:\n        use-dns: false\n")
	}
	quoted := make([]string, len(r.Servers))
	for k, s := range r.Servers {
		quoted[k] = strconv.Quote(s)
	}
	fmt.Fprintf(&b, "      nameservers:\n        addresses: [%s]\n", strings.Join(quoted, ", "))
	return b.String()
}

// renderNetplan writes netplan's file of Lanvoy's interfaces: the cards
// they take, a moved card's addresses switched off on it, then the bonds,
// bridges and VLAN interfaces, and the DNS servers Lanvoy set on the
// interface holding the machine's address. Nothing leaves no file.
func renderNetplan(after []NetInterface, resolvers *Resolvers) string {
	if len(after) == 0 && resolvers == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("# " + lanvoyComment + ", which writes this file whole.\nnetwork:\n  version: 2\n")
	moved := map[string]bool{}
	for _, i := range after {
		if i.Moved != nil {
			moved[i.Moved.Card] = true
		}
	}
	// netplan needs each card a VLAN interface sits on declared too; it is
	// no card Lanvoy takes.
	cards := cardsOf(after)
	for _, i := range after {
		if _, own := findInterface(after, i.Parent); i.Kind == "vlan" && !own && !slices.Contains(cards, i.Parent) {
			cards = append(cards, i.Parent)
		}
	}
	// The DNS servers go on a card of their own when no interface of
	// Lanvoy's holds the address.
	onCard := ""
	if resolvers != nil {
		if _, own := findInterface(after, resolvers.Interface); !own {
			onCard = resolvers.Interface
			if !slices.Contains(cards, onCard) {
				cards = append(cards, onCard)
			}
		}
	}
	if len(cards) > 0 {
		b.WriteString("  ethernets:\n")
		for _, c := range cards {
			var lines string
			if moved[c] {
				lines = "      dhcp4: false\n      dhcp6: false\n"
			}
			if c == onCard {
				lines += resolvers.lines()
			}
			if lines == "" {
				fmt.Fprintf(&b, "    %s: {}\n", c)
			} else {
				fmt.Fprintf(&b, "    %s:\n%s", c, lines)
			}
		}
	}
	section := func(kind, heading string) {
		first := true
		for _, i := range after {
			if i.Kind != kind {
				continue
			}
			if first {
				b.WriteString("  " + heading + ":\n")
				first = false
			}
			fmt.Fprintf(&b, "    %s:\n", i.Name)
			switch kind {
			case "bond":
				fmt.Fprintf(&b, "      interfaces: [%s]\n", strings.Join(i.Cards, ", "))
			case "bridge":
				if i.Port != "" {
					fmt.Fprintf(&b, "      interfaces: [%s]\n", i.Port)
				} else {
					b.WriteString("      interfaces: []\n")
				}
			case "vlan":
				fmt.Fprintf(&b, "      id: %d\n      link: %s\n", i.VLAN, i.Parent)
			}
			if i.Moved != nil {
				fmt.Fprintf(&b, "      macaddress: %q\n", i.Moved.MAC)
				if i.Moved.DHCP4 {
					b.WriteString("      dhcp4: true\n")
				}
				if i.Moved.DHCP6 {
					b.WriteString("      dhcp6: true\n")
				}
			}
			if i.Address != "" {
				fmt.Fprintf(&b, "      addresses: [%q]\n", i.Address)
			}
			if resolvers != nil && resolvers.Interface == i.Name {
				b.WriteString(resolvers.lines())
			}
			switch kind {
			case "bond":
				fmt.Fprintf(&b, "      parameters:\n        mode: %s\n        mii-monitor-interval: 100\n", i.Mode)
				if i.Mode == "active-backup" {
					fmt.Fprintf(&b, "        primary: %s\n", i.Cards[0])
				}
			case "bridge":
				b.WriteString("      parameters:\n        stp: false\n        forward-delay: 0\n")
			}
		}
	}
	section("bond", "bonds")
	section("bridge", "bridges")
	section("vlan", "vlans")
	return b.String()
}

// eniKeyword starts a stanza or a line of its own in ifupdown2's file.
var eniKeyword = regexp.MustCompile(`^\s*(iface|mapping|auto|source|source-directory|allow-\S+)\s`)

// eniChunks splits ifupdown2's file into chunks, each a keyword line and
// the lines after it up to the next, the first chunk being what comes
// before any keyword.
func eniChunks(file string) [][]string {
	chunks := [][]string{{}}
	for _, line := range strings.Split(strings.TrimRight(file, "\n"), "\n") {
		if eniKeyword.MatchString(line) {
			chunks = append(chunks, []string{line})
			continue
		}
		chunks[len(chunks)-1] = append(chunks[len(chunks)-1], line)
	}
	return chunks
}

// ifaceOf returns the interface an iface chunk sets up.
func ifaceOf(chunk []string) (string, bool) {
	if len(chunk) == 0 {
		return "", false
	}
	fields := strings.Fields(chunk[0])
	if len(fields) >= 2 && fields[0] == "iface" {
		return fields[1], true
	}
	return "", false
}

// stanzaOf returns the method and options of a card's IPv4 stanza in
// ifupdown2's file.
func stanzaOf(file, card string) (method string, options []string, found bool) {
	for _, chunk := range eniChunks(file) {
		fields := strings.Fields(chunk[0])
		if len(fields) < 4 || fields[0] != "iface" || fields[1] != card || fields[2] != "inet" {
			continue
		}
		for _, line := range chunk[1:] {
			if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, "#") {
				options = append(options, t)
			}
		}
		return fields[3], options, true
	}
	return "", nil, false
}

// renderIfupdown2 writes ifupdown2's whole file: Lanvoy's stanzas, marked
// with its comment, replaced by those after holds, a moved card's stanza
// switched to manual, and a card given back its own.
func renderIfupdown2(file string, before, after []NetInterface) string {
	isOurs := func(chunk []string) bool {
		return slices.ContainsFunc(chunk[1:], func(l string) bool { return strings.TrimSpace(l) == "#"+lanvoyComment })
	}
	ours := map[string]bool{}
	for _, chunk := range eniChunks(file) {
		if name, ok := ifaceOf(chunk); ok && isOurs(chunk) {
			ours[name] = true
		}
	}
	movedNow := map[string]*MovedCard{}
	for _, i := range after {
		if i.Moved != nil {
			movedNow[i.Moved.Card] = i.Moved
		}
	}
	givenBack := map[string]*MovedCard{}
	for _, b := range before {
		if b.Moved != nil && movedNow[b.Moved.Card] == nil {
			givenBack[b.Moved.Card] = b.Moved
		}
	}
	stanza := func(name, method string, options []string) []string {
		lines := []string{"iface " + name + " inet " + method}
		for _, o := range options {
			lines = append(lines, "\t"+o)
		}
		return lines
	}
	var kept [][]string
	seen := map[string]bool{}
	for _, chunk := range eniChunks(file) {
		fields := strings.Fields(strings.TrimSpace(firstOr(chunk)))
		switch {
		case len(fields) > 0 && fields[0] == "auto":
			var names []string
			for _, n := range fields[1:] {
				if !ours[n] {
					names = append(names, n)
				}
			}
			if len(names) == 0 {
				continue
			}
			chunk = append([]string{"auto " + strings.Join(names, " ")}, chunk[1:]...)
		case len(fields) >= 4 && fields[0] == "iface":
			name := fields[1]
			if ours[name] {
				continue
			}
			if fields[2] == "inet" {
				if m := movedNow[name]; m != nil {
					seen[name] = true
					chunk = restanza(chunk, stanza(name, "manual", nil))
				} else if m := givenBack[name]; m != nil {
					seen[name] = true
					chunk = restanza(chunk, stanza(name, m.Method, m.Options))
				}
			}
		}
		kept = append(kept, chunk)
	}
	var added [][]string
	for card, m := range givenBack {
		if !seen[card] {
			added = append(added, append([]string{"auto " + card}, stanza(card, m.Method, m.Options)...))
		}
	}
	for _, i := range after {
		method, options := "manual", []string{}
		switch {
		case i.Address != "":
			method, options = "static", []string{"address " + i.Address}
		case i.Moved != nil:
			method, options = i.Moved.Method, slices.Clone(i.Moved.Options)
		}
		if i.Moved != nil {
			options = append(options, "hwaddress "+i.Moved.MAC)
		}
		switch i.Kind {
		case "bond":
			options = append(options, "bond-slaves "+strings.Join(i.Cards, " "), "bond-miimon 100", "bond-mode "+i.Mode)
			if i.Mode == "active-backup" {
				options = append(options, "bond-primary "+i.Cards[0])
			}
		case "bridge":
			port := i.Port
			if port == "" {
				port = "none"
			}
			options = append(options, "bridge-ports "+port, "bridge-stp off", "bridge-fd 0")
		case "vlan":
			if i.Name != fmt.Sprintf("%s.%d", i.Parent, i.VLAN) {
				options = append(options, "vlan-raw-device "+i.Parent, fmt.Sprintf("vlan-id %d", i.VLAN))
			}
		}
		lines := append([]string{"auto " + i.Name}, stanza(i.Name, method, options)...)
		added = append(added, append(lines, "#"+lanvoyComment))
	}
	// Lanvoy's stanzas go before a source line that ends the file, as
	// Proxmox writes it.
	at := len(kept)
	if at > 0 && strings.HasPrefix(strings.TrimSpace(firstOr(kept[at-1])), "source") {
		at--
	}
	// What Lanvoy did not write keeps its own lines and spacing; each of
	// Lanvoy's stanzas stands apart by one blank line.
	var out []string
	trim := func() {
		for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
			out = out[:len(out)-1]
		}
	}
	addOurs := func() {
		for _, a := range added {
			trim()
			if len(out) > 0 {
				out = append(out, "")
			}
			out = append(out, a...)
			out = append(out, "")
		}
	}
	for k, chunk := range kept {
		if k == at {
			addOurs()
		}
		out = append(out, chunk...)
	}
	if at == len(kept) {
		addOurs()
	}
	trim()
	return strings.Join(out, "\n") + "\n"
}

// restanza replaces a stanza's first line and options with lines, keeping
// its comments and the blank lines after it.
func restanza(chunk, lines []string) []string {
	out := append(lines, comments(chunk)...)
	k := len(chunk)
	for k > 1 && strings.TrimSpace(chunk[k-1]) == "" {
		k--
	}
	return append(out, chunk[k:]...)
}

func firstOr(chunk []string) string {
	if len(chunk) == 0 {
		return ""
	}
	return chunk[0]
}

// comments returns a stanza's comment lines, which Proxmox shows as its
// interface's comment.
func comments(chunk []string) []string {
	var lines []string
	for _, l := range chunk[1:] {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			lines = append(lines, l)
		}
	}
	return lines
}
