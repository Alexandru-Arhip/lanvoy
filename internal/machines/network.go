package machines

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// Network is what Lanvoy reads of a machine's network, as
// design/features/network.md describes: IPv4 only, without loopback and the
// interfaces guests and containers bring and take away with themselves.
type Network struct {
	// Tool sets the network up: netplan, ifupdown, ifupdown2,
	// NetworkManager, or none Lanvoy knows.
	Tool       string      `json:"tool"`
	Interfaces []Interface `json:"interfaces"`
	Routes     []Route     `json:"routes"`
	Neighbors  []Neighbor  `json:"neighbors"`
	// Lanvoy are the bonds, bridges and VLAN interfaces Lanvoy set up.
	Lanvoy []NetInterface `json:"lanvoy,omitempty"`
}

// Interface is one network interface of a machine.
type Interface struct {
	Name string `json:"name"`
	// Kind is ethernet, bridge, bond, vlan or other.
	Kind    string `json:"kind"`
	MAC     string `json:"mac"`
	Up      bool   `json:"up"`      // Turned up, as a person or a tool set it.
	Carrier bool   `json:"carrier"` // A link answers on it.
	Master  string `json:"master"`  // The bridge or bond it belongs to.
	Parent  string `json:"parent"`  // A VLAN interface's.
	VLANID  int    `json:"vlan_id"`
	// Addresses are its IPv4 addresses, with their prefix length.
	Addresses []string `json:"addresses"`
	// Switch is the switch and port it is plugged into, where the machine
	// reports it through LLDP.
	Switch string `json:"switch"`
}

// Route is one route of the main table.
type Route struct {
	Destination string `json:"destination"`
	Gateway     string `json:"gateway"`
	Interface   string `json:"interface"`
	Protocol    string `json:"protocol"`
}

// Neighbor is one entry of the neighbor table: an address the machine
// talked to recently.
type Neighbor struct {
	Address   string `json:"address"`
	MAC       string `json:"mac"`
	Interface string `json:"interface"`
	State     string `json:"state"`
}

// readNetworkShell prints the machine's links, IPv4 addresses, routes and
// neighbors as ip writes them in JSON, the tool that sets its network up,
// and what LLDP reports, where lldpd runs.
const readNetworkShell = `if command -v ip >/dev/null 2>&1 && ip -j link show lo >/dev/null 2>&1; then
  printf 'ip_link=%s\n' "$(ip -j -d link show 2>/dev/null)"
  printf 'ip_addr=%s\n' "$(ip -j -4 addr show 2>/dev/null)"
  printf 'ip_route=%s\n' "$(ip -j -4 route show table main 2>/dev/null)"
  printf 'ip_neigh=%s\n' "$(ip -j -4 neigh show 2>/dev/null)"
  tool=none
  if systemctl is-active --quiet NetworkManager 2>/dev/null; then tool=NetworkManager
  elif ls /etc/netplan/*.yaml >/dev/null 2>&1; then tool=netplan
  elif [ -f /etc/network/interfaces ] && [ "$(dpkg-query -W -f '${db:Status-Abbrev}' ifupdown2 2>/dev/null)" = "ii " ]; then tool=ifupdown2
  elif [ -f /etc/network/interfaces ]; then tool=ifupdown
  fi
  printf 'network_tool=%s\n' "$tool"
  # The interfaces Lanvoy set up, as netconf.sh keeps them.
  if [ -r /var/lib/lanvoy/network/interfaces.json ]; then
    printf 'network_lanvoy=%s\n' "$(tr -d '\n' </var/lib/lanvoy/network/interfaces.json)"
  fi
  # lldpcli lives in /usr/sbin, out of an ordinary account's path, and only
  # root and lldpd's group may run it.
  if [ -e /usr/sbin/lldpcli ] && systemctl is-active --quiet lldpd 2>/dev/null; then
    # lldpd's socket answers root and its own group alone.
    if [ "$(id -u)" -eq 0 ]; then lldp=$(/usr/sbin/lldpcli -f json0 show neighbors 2>/dev/null); else lldp=$(sudo -n /usr/sbin/lldpcli -f json0 show neighbors 2>/dev/null); fi
    printf 'lldp=%s\n' "$(printf "%s" "$lldp" | tr -d '\n')"
  fi
  printf 'network_read=yes\n'
fi
`

// guestInterface matches the interfaces guests and containers bring and
// take away with themselves: Proxmox's taps, veths and firewall bridges, and
// Docker's bridges.
var guestInterface = regexp.MustCompile(`^(tap|veth|fwbr|fwpr|fwln)|^docker0$|^br-[0-9a-f]{12}$`)

// ipLink, ipAddr, ipRoute and ipNeigh are what ip -j writes.
type ipLink struct {
	Name     string   `json:"ifname"`
	Flags    []string `json:"flags"`
	LinkType string   `json:"link_type"`
	Address  string   `json:"address"`
	Master   string   `json:"master"`
	Link     string   `json:"link"`
	LinkInfo *struct {
		Kind string `json:"info_kind"`
		Data *struct {
			ID int `json:"id"`
		} `json:"info_data"`
	} `json:"linkinfo"`
}

type ipAddr struct {
	Name     string `json:"ifname"`
	AddrInfo []struct {
		Family    string `json:"family"`
		Local     string `json:"local"`
		PrefixLen int    `json:"prefixlen"`
	} `json:"addr_info"`
}

type ipRoute struct {
	Dst      string `json:"dst"`
	Gateway  string `json:"gateway"`
	Dev      string `json:"dev"`
	Protocol string `json:"protocol"`
}

type ipNeigh struct {
	Dst    string   `json:"dst"`
	Dev    string   `json:"dev"`
	LLAddr string   `json:"lladdr"`
	State  []string `json:"state"`
}

// lldpNeighbors is what lldpcli -f json0 writes: for each interface, the
// chassis and port on its other end.
type lldpNeighbors struct {
	LLDP []struct {
		Interface []struct {
			Name    string `json:"name"`
			Chassis []struct {
				Name []struct {
					Value string `json:"value"`
				} `json:"name"`
			} `json:"chassis"`
			Port []struct {
				ID []struct {
					Value string `json:"value"`
				} `json:"id"`
				Descr []struct {
					Value string `json:"value"`
				} `json:"descr"`
			} `json:"port"`
		} `json:"interface"`
	} `json:"lldp"`
}

// switchPorts reads what LLDP reports into each interface's switch and
// port.
func switchPorts(text string) map[string]string {
	ports := map[string]string{}
	var n lldpNeighbors
	if json.Unmarshal([]byte(text), &n) != nil {
		return ports
	}
	for _, l := range n.LLDP {
		for _, i := range l.Interface {
			chassis, port := "", ""
			if len(i.Chassis) > 0 && len(i.Chassis[0].Name) > 0 {
				chassis = i.Chassis[0].Name[0].Value
			}
			if len(i.Port) > 0 {
				switch {
				case len(i.Port[0].Descr) > 0 && i.Port[0].Descr[0].Value != "":
					port = i.Port[0].Descr[0].Value
				case len(i.Port[0].ID) > 0:
					port = i.Port[0].ID[0].Value
				}
			}
			if chassis != "" || port != "" {
				ports[i.Name] = strings.TrimSpace(chassis + " " + port)
			}
		}
	}
	return ports
}

// parseNetwork reads the network lines of the read script.
func parseNetwork(values map[string]string) (*Network, error) {
	var links []ipLink
	var addrs []ipAddr
	var routes []ipRoute
	var neighbors []ipNeigh
	for key, into := range map[string]any{"ip_link": &links, "ip_addr": &addrs, "ip_route": &routes, "ip_neigh": &neighbors} {
		if values[key] == "" {
			continue
		}
		if err := json.Unmarshal([]byte(values[key]), into); err != nil {
			return nil, fmt.Errorf("read the machine's %s: %w", strings.TrimPrefix(key, "ip_"), err)
		}
	}
	n := &Network{Tool: values["network_tool"], Interfaces: []Interface{}, Routes: []Route{}, Neighbors: []Neighbor{}}
	if text := values["network_lanvoy"]; text != "" {
		if err := json.Unmarshal([]byte(text), &n.Lanvoy); err != nil {
			return nil, fmt.Errorf("read the interfaces Lanvoy set up: %w", err)
		}
	}
	ports := switchPorts(values["lldp"])
	kept := map[string]bool{}
	for _, l := range links {
		if slices.Contains(l.Flags, "LOOPBACK") || guestInterface.MatchString(l.Name) {
			continue
		}
		i := Interface{
			Name: l.Name, MAC: l.Address, Up: slices.Contains(l.Flags, "UP"), Carrier: slices.Contains(l.Flags, "LOWER_UP"),
			Master: l.Master, Addresses: []string{}, Switch: ports[l.Name],
		}
		switch {
		case l.LinkInfo == nil && l.LinkType == "ether":
			i.Kind = "ethernet"
		case l.LinkInfo != nil && slices.Contains([]string{"bridge", "bond", "vlan"}, l.LinkInfo.Kind):
			i.Kind = l.LinkInfo.Kind
		default:
			i.Kind = "other"
		}
		if i.Kind == "vlan" {
			i.Parent = l.Link
			if l.LinkInfo.Data != nil {
				i.VLANID = l.LinkInfo.Data.ID
			}
		}
		kept[l.Name] = true
		n.Interfaces = append(n.Interfaces, i)
	}
	for _, a := range addrs {
		for k := range n.Interfaces {
			if n.Interfaces[k].Name != a.Name {
				continue
			}
			for _, info := range a.AddrInfo {
				if info.Family == "inet" {
					n.Interfaces[k].Addresses = append(n.Interfaces[k].Addresses, fmt.Sprintf("%s/%d", info.Local, info.PrefixLen))
				}
			}
		}
	}
	for _, r := range routes {
		// A route the kernel adds for an address follows the address; one
		// through a gateway was set, even when ifupdown2 marks it the
		// kernel's.
		if (r.Protocol == "kernel" && r.Gateway == "") || !kept[r.Dev] {
			continue
		}
		n.Routes = append(n.Routes, Route{Destination: r.Dst, Gateway: r.Gateway, Interface: r.Dev, Protocol: r.Protocol})
	}
	for _, nb := range neighbors {
		if nb.LLAddr == "" || !kept[nb.Dev] {
			continue
		}
		state := ""
		if len(nb.State) > 0 {
			state = strings.ToLower(nb.State[0])
		}
		n.Neighbors = append(n.Neighbors, Neighbor{Address: nb.Dst, MAC: nb.LLAddr, Interface: nb.Dev, State: state})
	}
	return n, nil
}

// text writes an interface as the history shows it: what a person sets up,
// not its carrier.
func (i Interface) text() string {
	parts := []string{i.Kind}
	if i.Up {
		parts = append(parts, "up")
	} else {
		parts = append(parts, "down")
	}
	switch {
	case i.Kind == "vlan":
		parts = append(parts, fmt.Sprintf("VLAN %d on %s", i.VLANID, i.Parent))
	case i.Master != "":
		parts = append(parts, "in "+i.Master)
	}
	if len(i.Addresses) > 0 {
		parts = append(parts, strings.Join(i.Addresses, ", "))
	}
	return strings.Join(parts, ", ")
}

func (r Route) text() string {
	text := r.Destination
	if r.Gateway != "" {
		text += " via " + r.Gateway
	}
	return text + " on " + r.Interface
}

// networkDifferences lists what a person changed in a machine's network
// since the record last held it: interfaces, their addresses and state, and
// the routes. Neighbors and carriers change on their own.
func networkDifferences(held, read *Network) []difference {
	if held == nil || read == nil {
		return nil
	}
	before, after := map[string]string{}, map[string]string{}
	for _, i := range held.Interfaces {
		before[i.Name] = i.text()
	}
	for _, i := range read.Interfaces {
		after[i.Name] = i.text()
	}
	var found []difference
	for _, i := range read.Interfaces {
		if b, ok := before[i.Name]; !ok {
			found = append(found, difference{"interface " + i.Name, "none", after[i.Name]})
		} else if b != after[i.Name] {
			found = append(found, difference{"interface " + i.Name, b, after[i.Name]})
		}
	}
	for _, i := range held.Interfaces {
		if _, ok := after[i.Name]; !ok {
			found = append(found, difference{"interface " + i.Name, before[i.Name], "none"})
		}
	}
	routes := func(list []Route) string {
		texts := make([]string, len(list))
		for i, r := range list {
			texts[i] = r.text()
		}
		slices.Sort(texts)
		if len(texts) == 0 {
			return "none"
		}
		return strings.Join(texts, "; ")
	}
	if b, a := routes(held.Routes), routes(read.Routes); b != a {
		found = append(found, difference{"routes", b, a})
	}
	return found
}

// planFlag names the flag a machine raises while the address plan assigns
// addresses to interfaces it does not have.
func planFlag(machine int64) string {
	return fmt.Sprintf("plan disagreement:%d", machine)
}

// flagPlan raises or clears m's flag for assignments to interfaces it does
// not have, now that its network is read.
func (s *Service) flagPlan(ctx context.Context, m Machine, n *Network) error {
	if s.flags == nil || n == nil {
		return nil
	}
	rows, err := s.db.Query(ctx, "SELECT host(address), interface FROM facts.assignments WHERE machine_id = $1 ORDER BY address", m.ID)
	if err != nil {
		return err
	}
	var missing []string
	for rows.Next() {
		var address, iface string
		if err := rows.Scan(&address, &iface); err != nil {
			rows.Close()
			return err
		}
		if !slices.ContainsFunc(n.Interfaces, func(i Interface) bool { return i.Name == iface }) {
			missing = append(missing, fmt.Sprintf("%s to %s", address, iface))
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(missing) == 0 {
		return s.flags.Clear(ctx, planFlag(m.ID))
	}
	return s.flags.Raise(ctx, planFlag(m.ID), flags.Attention, fmt.Sprintf(
		"The address plan assigns %s, which %s does not have; fix the plan or the machine.", strings.Join(missing, ", "), m.HostName))
}
