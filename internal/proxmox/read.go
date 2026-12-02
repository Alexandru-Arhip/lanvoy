package proxmox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The two kinds of guests, as Proxmox VE names them in its paths.
const (
	VirtualMachine = "qemu"
	Container      = "lxc"
)

// Status is what a cluster says of itself: its own ID, which a standalone
// member reports on its own entry, its name, empty for a standalone member,
// whether it holds a majority, and its members.
type Status struct {
	ID         string
	Name       string
	Standalone bool
	Quorate    bool
	Members    []Member
}

// Member is one member as the cluster knows it.
type Member struct {
	Name    string
	Address string
	Online  bool
}

// Status reads the cluster's status.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var raw json.RawMessage
	if err := c.get(ctx, "/cluster/status", &raw); err != nil {
		return Status{}, err
	}
	return ParseStatus(raw)
}

// ParseStatus reads a cluster's status as the API gives it, and as
// "pvesh get /cluster/status --output-format json" prints it on a member.
func ParseStatus(raw []byte) (Status, error) {
	var entries []struct {
		Type      string `json:"type"`
		Name      string `json:"name"`
		ClusterID string `json:"cluster-id"`
		Quorate   int    `json:"quorate"`
		IP        string `json:"ip"`
		Online    int    `json:"online"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return Status{}, fmt.Errorf("read the cluster's status: %w", err)
	}
	s := Status{Standalone: true, Quorate: true}
	for _, e := range entries {
		switch e.Type {
		case "cluster":
			s.Standalone, s.Name, s.Quorate, s.ID = false, e.Name, e.Quorate == 1, e.ClusterID
		case "node":
			s.Members = append(s.Members, Member{Name: e.Name, Address: e.IP, Online: e.Online == 1})
			if s.Standalone && e.ClusterID != "" {
				s.ID = e.ClusterID
			}
		}
	}
	slices.SortFunc(s.Members, func(a, b Member) int { return strings.Compare(a.Name, b.Name) })
	if len(s.Members) == 0 {
		return Status{}, errors.New("the cluster's status names no member")
	}
	if s.ID == "" {
		return Status{}, errors.New("the cluster reports no cluster ID; update Proxmox VE, whose pve-cluster 9.1.13 or later gives one")
	}
	return s, nil
}

// Resources are what the cluster's members and guests hold and use.
type Resources struct {
	Members []MemberResources
	Guests  []GuestResources
	Storage []Storage
}

// MemberResources are one member's processors, memory and local disk.
type MemberResources struct {
	Name       string
	Online     bool
	CPUs       int
	CPUUsed    float64 // Of all its processors, from 0 to 1.
	Memory     int64
	MemoryUsed int64
	Disk       int64
	DiskUsed   int64
}

// GuestResources are one guest as the cluster lists it: its ID, kind, name,
// member, state, and what it is given. UID is the identifier Proxmox VE 9.3
// and later give a guest when it is created, which a guest created anew
// under the same ID does not share; empty from earlier versions.
type GuestResources struct {
	ID       int
	UID      string
	Kind     string
	Name     string
	Node     string
	State    string // "running" or "stopped", as Proxmox VE says.
	Template bool
	CPUs     int
	Memory   int64
	Disk     int64
}

// Storage is one storage as one member sees it, with the kinds of content
// it holds, as Proxmox VE names them: images, rootdir, iso, vztmpl, import.
type Storage struct {
	Name    string
	Node    string
	Type    string
	Shared  bool
	Size    int64
	Used    int64
	Content []string `json:",omitempty"`
}

// Resources reads what the cluster's members, guests and storage hold.
func (c *Client) Resources(ctx context.Context) (Resources, error) {
	var entries []struct {
		Type       string  `json:"type"`
		Node       string  `json:"node"`
		Status     string  `json:"status"`
		VMID       int     `json:"vmid"`
		UID        string  `json:"uid"`
		Name       string  `json:"name"`
		Template   int     `json:"template"`
		MaxCPU     float64 `json:"maxcpu"`
		CPU        float64 `json:"cpu"`
		MaxMem     int64   `json:"maxmem"`
		Mem        int64   `json:"mem"`
		MaxDisk    int64   `json:"maxdisk"`
		Disk       int64   `json:"disk"`
		Storage    string  `json:"storage"`
		PluginType string  `json:"plugintype"`
		Shared     int     `json:"shared"`
		Content    string  `json:"content"`
	}
	if err := c.get(ctx, "/cluster/resources", &entries); err != nil {
		return Resources{}, err
	}
	var r Resources
	for _, e := range entries {
		switch e.Type {
		case "node":
			r.Members = append(r.Members, MemberResources{
				Name: e.Node, Online: e.Status == "online", CPUs: int(e.MaxCPU), CPUUsed: e.CPU,
				Memory: e.MaxMem, MemoryUsed: e.Mem, Disk: e.MaxDisk, DiskUsed: e.Disk,
			})
		case VirtualMachine, Container:
			r.Guests = append(r.Guests, GuestResources{
				ID: e.VMID, UID: e.UID, Kind: e.Type, Name: e.Name, Node: e.Node, State: e.Status, Template: e.Template == 1,
				CPUs: int(e.MaxCPU), Memory: e.MaxMem, Disk: e.MaxDisk,
			})
		case "storage":
			st := Storage{Name: e.Storage, Node: e.Node, Type: e.PluginType, Shared: e.Shared == 1, Size: e.MaxDisk, Used: e.Disk}
			if e.Content != "" {
				st.Content = strings.Split(e.Content, ",")
			}
			r.Storage = append(r.Storage, st)
		}
	}
	slices.SortFunc(r.Members, func(a, b MemberResources) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(r.Guests, func(a, b GuestResources) int { return a.ID - b.ID })
	slices.SortFunc(r.Storage, func(a, b Storage) int {
		return strings.Compare(a.Node+"/"+a.Name, b.Node+"/"+b.Name)
	})
	return r, nil
}

// Config is what a guest's configuration says Lanvoy needs: the system UUID
// a virtual machine's firmware reports, its network cards and disks, its
// processors and memory, and whether a virtual machine has the guest agent
// turned on.
type Config struct {
	UUID   string
	Cards  []Card
	Disks  []Disk
	CPUs   int   // Zero for a container that may use every processor of its member.
	Memory int64 // Bytes.
	Agent  bool
}

// Card is one network card of a guest: its name in the configuration, such
// as net0, its MAC address, the bridge it joins and its VLAN, zero for none.
type Card struct {
	Name   string `json:"name"`
	MAC    string `json:"mac"`
	Bridge string `json:"bridge"`
	VLAN   int    `json:"vlan,omitempty"`
}

// Disk is one disk of a guest: its name in the configuration, such as scsi0
// or rootfs, its storage, its volume there, and its size in bytes.
type Disk struct {
	Name    string `json:"name"`
	Storage string `json:"storage"`
	Volume  string `json:"volume"`
	Size    int64  `json:"size"`
}

// Config reads a guest's configuration.
func (c *Client) Config(ctx context.Context, node, kind string, id int) (Config, error) {
	values, err := c.RawConfig(ctx, node, kind, id)
	if err != nil {
		return Config{}, err
	}
	return parseConfig(kind, values), nil
}

// RawConfig reads a guest's configuration as Proxmox VE writes it: each
// setting's value, as text.
func (c *Client) RawConfig(ctx context.Context, node, kind string, id int) (map[string]string, error) {
	var raw map[string]any
	if err := c.get(ctx, guestPath(node, kind, id)+"/config", &raw); err != nil {
		return nil, err
	}
	values := make(map[string]string, len(raw))
	for k, v := range raw {
		switch v := v.(type) {
		case string:
			values[k] = v
		case float64:
			values[k] = strconv.FormatFloat(v, 'f', -1, 64)
		default:
			values[k] = fmt.Sprint(v)
		}
	}
	return values, nil
}

var (
	cardKey    = regexp.MustCompile(`^net\d+$`)
	vmDiskKey  = regexp.MustCompile(`^(scsi|virtio|sata|ide)\d+$|^efidisk0$|^tpmstate0$`)
	ctDiskKey  = regexp.MustCompile(`^rootfs$|^mp\d+$`)
	macPattern = regexp.MustCompile(`^[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2}){5}$`)
)

// options splits a Proxmox VE property string, such as
// "virtio=BC:24:11:00:00:01,bridge=vmbr0", into its first value and its
// options.
func options(value string) (string, map[string]string) {
	parts := strings.Split(value, ",")
	opts := map[string]string{}
	first := ""
	for i, part := range parts {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			if i == 0 {
				first = part
			}
			continue
		}
		opts[k] = v
	}
	return first, opts
}

func parseConfig(kind string, values map[string]string) Config {
	var cfg Config
	for _, key := range slices.Sorted(maps.Keys(values)) {
		value := values[key]
		switch {
		case cardKey.MatchString(key):
			_, opts := options(value)
			card := Card{Name: key, Bridge: opts["bridge"]}
			if kind == Container {
				card.MAC = opts["hwaddr"]
			} else {
				// The model names the MAC address, as in virtio=BC:24:11:00:00:01,
				// and older configurations name it macaddr.
				for _, v := range opts {
					if macPattern.MatchString(v) {
						card.MAC = v
					}
				}
			}
			card.MAC = strings.ToLower(card.MAC)
			card.VLAN, _ = strconv.Atoi(opts["tag"])
			cfg.Cards = append(cfg.Cards, card)
		case kind == VirtualMachine && vmDiskKey.MatchString(key) || kind == Container && ctDiskKey.MatchString(key):
			first, opts := options(value)
			if opts["media"] == "cdrom" || first == "none" {
				continue
			}
			storage, volume, _ := strings.Cut(first, ":")
			cfg.Disks = append(cfg.Disks, Disk{Name: key, Storage: storage, Volume: volume, Size: ParseSize(opts["size"])})
		}
	}
	cores, sockets := 1, 1
	if n, err := strconv.Atoi(values["cores"]); err == nil {
		cores = n
	}
	if n, err := strconv.Atoi(values["sockets"]); err == nil {
		sockets = n
	}
	memory := values["memory"]
	if _, current, ok := strings.Cut(memory, "current="); ok {
		memory, _, _ = strings.Cut(current, ",")
	}
	mib := int64(512)
	if n, err := strconv.ParseInt(memory, 10, 64); err == nil {
		mib = n
	}
	cfg.Memory = mib << 20
	if kind == Container {
		cfg.CPUs, _ = strconv.Atoi(values["cores"])
	} else {
		cfg.CPUs = cores * sockets
		first, opts := options(values["agent"])
		cfg.Agent = first == "1" || opts["enabled"] == "1"
		if _, opts := options(values["smbios1"]); opts["uuid"] != "" {
			cfg.UUID = strings.ToLower(opts["uuid"])
		}
	}
	return cfg
}

// ParseSize reads a size as Proxmox VE writes it, such as 32G or 512M,
// into bytes; zero when it cannot.
func ParseSize(text string) int64 {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	shift := 0
	switch text[len(text)-1] {
	case 'K':
		shift = 10
	case 'M':
		shift = 20
	case 'G':
		shift = 30
	case 'T':
		shift = 40
	}
	if shift > 0 {
		text = text[:len(text)-1]
	}
	n, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return 0
	}
	return int64(n * float64(int64(1)<<shift))
}

// State reads a guest's state from its member, as it is now: the cluster's
// resources lag by up to the ten seconds its members take to report.
func (c *Client) State(ctx context.Context, node, kind string, id int) (string, error) {
	var status struct {
		Status    string `json:"status"`
		QMPStatus string `json:"qmpstatus"`
	}
	if err := c.get(ctx, guestPath(node, kind, id)+"/status/current", &status); err != nil {
		return "", err
	}
	// A paused virtual machine runs, as far as its process goes.
	if status.QMPStatus == "paused" || status.QMPStatus == "suspended" {
		return status.QMPStatus, nil
	}
	return status.Status, nil
}

// Snapshot is one snapshot of a guest.
type Snapshot struct {
	Name        string    `json:"name"`
	Taken       time.Time `json:"taken"`
	Description string    `json:"description,omitempty"`
	Parent      string    `json:"parent,omitempty"`
}

// Snapshots reads a guest's snapshots, oldest first, leaving out "current",
// which is the guest as it is now.
func (c *Client) Snapshots(ctx context.Context, node, kind string, id int) ([]Snapshot, error) {
	var entries []struct {
		Name        string `json:"name"`
		SnapTime    int64  `json:"snaptime"`
		Description string `json:"description"`
		Parent      string `json:"parent"`
	}
	if err := c.get(ctx, guestPath(node, kind, id)+"/snapshot", &entries); err != nil {
		return nil, err
	}
	var out []Snapshot
	for _, e := range entries {
		if e.Name == "current" {
			continue
		}
		out = append(out, Snapshot{
			Name: e.Name, Taken: time.Unix(e.SnapTime, 0).UTC(), Description: strings.TrimSpace(e.Description), Parent: e.Parent,
		})
	}
	slices.SortFunc(out, func(a, b Snapshot) int { return a.Taken.Compare(b.Taken) })
	return out, nil
}

// Interface is one network interface a running guest reports, with its
// addresses in CIDR form.
type Interface struct {
	Name      string   `json:"name"`
	MAC       string   `json:"mac"`
	Addresses []string `json:"addresses"`
}

// ErrNoAgent means a virtual machine's guest agent does not answer, so its
// addresses are unknown.
var ErrNoAgent = errors.New("the guest agent does not answer")

// Interfaces reads the network interfaces a running guest reports, leaving
// out its loopback: a virtual machine's through its guest agent, a
// container's through its member.
func (c *Client) Interfaces(ctx context.Context, node, kind string, id int) ([]Interface, error) {
	var out []Interface
	if kind == Container {
		var entries []struct {
			Name   string `json:"name"`
			HWAddr string `json:"hwaddr"`
			Inet   string `json:"inet"`
			Inet6  string `json:"inet6"`
		}
		if err := c.get(ctx, guestPath(node, kind, id)+"/interfaces", &entries); err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.Name == "lo" {
				continue
			}
			i := Interface{Name: e.Name, MAC: strings.ToLower(e.HWAddr)}
			for _, a := range []string{e.Inet, e.Inet6} {
				if a != "" {
					i.Addresses = append(i.Addresses, a)
				}
			}
			out = append(out, i)
		}
		return out, nil
	}
	var answer struct {
		Result []struct {
			Name            string `json:"name"`
			HardwareAddress string `json:"hardware-address"`
			IPAddresses     []struct {
				Address string `json:"ip-address"`
				Prefix  int    `json:"prefix"`
			} `json:"ip-addresses"`
		} `json:"result"`
	}
	err := c.get(ctx, guestPath(node, kind, id)+"/agent/network-get-interfaces", &answer)
	var refused *Error
	if errors.As(err, &refused) && refused.Status == http.StatusInternalServerError {
		return nil, fmt.Errorf("%w: %s", ErrNoAgent, refused.Message)
	}
	if err != nil {
		return nil, err
	}
	for _, r := range answer.Result {
		if r.Name == "lo" {
			continue
		}
		i := Interface{Name: r.Name, MAC: strings.ToLower(r.HardwareAddress)}
		for _, a := range r.IPAddresses {
			i.Addresses = append(i.Addresses, a.Address+"/"+strconv.Itoa(a.Prefix))
		}
		out = append(out, i)
	}
	return out, nil
}
