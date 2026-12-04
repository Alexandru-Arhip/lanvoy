package machines

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// MemberRoom is how much room one member has for a new guest, as
// design/features/virtual-machines.md measures it: its memory less what its
// running guests are given. Holds says whether it can hold the guest at all,
// and Why says why not; Short, that it can, but with less free memory than
// the guest is given, which Proxmox VE allows.
type MemberRoom struct {
	Member  string `json:"member"`
	Machine int64  `json:"machine"`
	Free    int64  `json:"free"`
	Holds   bool   `json:"holds"`
	Short   bool   `json:"short"`
	Why     string `json:"why,omitempty"`
}

// GuestNeeds is what a new guest needs of the member that holds it.
type GuestNeeds struct {
	Kind    string
	Memory  int64
	Disk    int64
	Storage string
	Bridge  string
}

// content is the kind of content a storage holds for a guest's disks.
func diskContent(kind string) string {
	if kind == proxmox.Container {
		return "rootdir"
	}
	return "images"
}

// Room ranks a cluster's members by their room for a guest: each one that
// can hold it, from the most free memory, then the others, with why not.
// It returns the member Lanvoy suggests, empty when none can hold the guest,
// and why.
func (s *Service) Room(ctx context.Context, cluster int64, needs GuestNeeds) ([]MemberRoom, string, string, error) {
	c, err := s.operableCluster(ctx, cluster)
	if err != nil {
		return nil, "", "", err
	}
	given := map[string]int64{} // Memory given to running guests, by member.
	held, err := s.heldGuests(ctx, cluster)
	if err != nil {
		return nil, "", "", err
	}
	for _, h := range held {
		if h.guest.State == "running" {
			given[h.guest.Node] += h.guest.Memory
		}
	}
	client, err := s.clusterClient(ctx, cluster)
	if err != nil {
		return nil, "", "", err
	}
	defer client.Close()
	var rooms []MemberRoom
	for _, m := range c.Status.Members {
		r := MemberRoom{Member: m.Name, Machine: m.Machine, Free: max(m.Memory-given[m.Name], 0)}
		r.Why = s.cannotHold(ctx, client, c, m, needs)
		r.Holds = r.Why == ""
		r.Short = r.Holds && r.Free < needs.Memory
		rooms = append(rooms, r)
	}
	rooms, suggested, reason := ranked(rooms)
	return rooms, suggested, reason, nil
}

// ranked sorts rooms: those that can hold the guest first, by free memory
// compared to the MiB, then by name; then the others. It returns the member
// Lanvoy suggests, empty when none can hold the guest, and why.
func ranked(rooms []MemberRoom) ([]MemberRoom, string, string) {
	slices.SortStableFunc(rooms, func(a, b MemberRoom) int {
		switch {
		case a.Holds != b.Holds:
			if a.Holds {
				return -1
			}
			return 1
		case a.Free>>20 != b.Free>>20:
			if a.Free > b.Free {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Member, b.Member)
	})
	if len(rooms) == 0 || !rooms[0].Holds {
		return rooms, "", "no member can hold it"
	}
	return rooms, rooms[0].Member, suggestion(rooms)
}

// suggestion says why Lanvoy suggests the first of rooms: memory is compared
// to the MiB, so members within one are tied and the first by name wins.
func suggestion(rooms []MemberRoom) string {
	best := rooms[0]
	free := sizeText(best.Free) + " not given to running guests"
	if len(rooms) == 1 || !rooms[1].Holds {
		return "only member that can hold it: " + free
	}
	var tied []string
	for _, r := range rooms[1:] {
		if r.Holds && r.Free>>20 == best.Free>>20 {
			tied = append(tied, r.Member)
		}
	}
	if len(tied) > 0 {
		return fmt.Sprintf("most free memory: %s, tied with %s, first by name", free, joinAnd(tied))
	}
	return fmt.Sprintf("most free memory: %s, against %s on %s", free, sizeText(rooms[1].Free), rooms[1].Member)
}

// cannotHold says why a member cannot hold a guest: it is offline or in
// maintenance, Lanvoy does not reach it, it lacks the storage or room on it,
// or the bridge; empty when it can.
func (s *Service) cannotHold(ctx context.Context, client *proxmox.Client, c Cluster, m MemberStatus, needs GuestNeeds) string {
	switch {
	case !m.Online:
		return "it is offline"
	case m.Maintenance != nil:
		return "it is in maintenance"
	case m.Machine == 0:
		return "Lanvoy does not reach its system, which creating a guest needs"
	}
	if machine, err := s.Machine(ctx, m.Machine); err != nil || !machine.OSReached || !machine.Reachable {
		return "Lanvoy does not reach its system, which creating a guest needs"
	}
	var storage *proxmox.Storage
	for i, st := range c.Status.Storage {
		if st.Node == m.Name && st.Name == needs.Storage {
			storage = &c.Status.Storage[i]
		}
	}
	switch {
	case storage == nil:
		return "it has no storage " + needs.Storage
	case len(storage.Content) > 0 && !slices.Contains(storage.Content, diskContent(needs.Kind)):
		return fmt.Sprintf("its storage %s holds no %s disks", needs.Storage, kindWord(needs.Kind))
	case storage.Size-storage.Used < needs.Disk:
		return fmt.Sprintf("its storage %s has %s free, less than the disk's %s", needs.Storage, sizeText(storage.Size-storage.Used), sizeText(needs.Disk))
	}
	bridges, err := client.Bridges(ctx, m.Name)
	if err != nil {
		return "its bridges could not be read: " + err.Error()
	}
	if !slices.Contains(bridges, needs.Bridge) {
		return "it has no bridge " + needs.Bridge
	}
	return ""
}

// kindWord names a guest's kind.
func kindWord(kind string) string {
	if kind == proxmox.Container {
		return "container"
	}
	return "virtual machine"
}
