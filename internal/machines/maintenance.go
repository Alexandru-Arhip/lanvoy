package machines

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// The changes of design/features/virtual-machines.md that put a member into
// maintenance, return it from maintenance, and update a cluster one member
// at a time.
const (
	MaintainMemberKind = "maintain-member"
	ReturnMemberKind   = "return-member"
	UpdateClusterKind  = "update-cluster"
)

// GuestPlan is what a member's maintenance does with one of its guests:
// moves it to the member To, for Reason, or leaves it there, since it
// cannot move, for Stays. Running is whether it ran when previewed.
type GuestPlan struct {
	Machine   int64  `json:"machine"`
	Name      string `json:"name"`
	Running   bool   `json:"running"`
	To        string `json:"to,omitempty"`
	ToMachine int64  `json:"toMachine,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Stays     string `json:"stays,omitempty"`
}

// stuck lists the running guests of a plan that cannot move, each with why.
func stuck(plan []GuestPlan) []string {
	var out []string
	for _, g := range plan {
		if g.To == "" && g.Running {
			out = append(out, fmt.Sprintf("%s (%s)", g.Name, g.Stays))
		}
	}
	return out
}

// stuckError refuses a maintenance that would leave running guests that
// cannot move, unless the engineer chose to shut them down; nil when none.
func stuckError(member string, plan []GuestPlan, shutDown bool) error {
	if s := stuck(plan); len(s) > 0 && !shutDown {
		return fmt.Errorf("%s holds guests that cannot move: %s; choose to shut them down, or cancel", member, strings.Join(s, "; "))
	}
	return nil
}

// memberOf returns a cluster a change can act on now, and one of its members
// that Lanvoy reaches.
func (s *Service) memberOf(ctx context.Context, cluster, machine int64) (Cluster, MemberStatus, error) {
	c, err := s.operableCluster(ctx, cluster)
	if err != nil {
		return Cluster{}, MemberStatus{}, err
	}
	i := slices.IndexFunc(c.Status.Members, func(m MemberStatus) bool { return m.Machine == machine })
	if i < 0 {
		m, err := s.Machine(ctx, machine)
		if err != nil {
			return Cluster{}, MemberStatus{}, err
		}
		return Cluster{}, MemberStatus{}, fmt.Errorf("%s is no member of the cluster %s that Lanvoy reaches", m.HostName, c.Name)
	}
	return c, c.Status.Members[i], nil
}

// maintenancePlan works out where each guest of a member goes, as
// design/features/virtual-machines.md says: the running guests first, the
// largest memory first, then the stopped ones, each to the member with the
// most free memory once the guests before it are counted; a running guest
// needs its memory free there. A guest no member could take, however empty,
// stays. It returns the plan, and why the other members cannot hold every
// guest; empty when they can.
func (s *Service) maintenancePlan(ctx context.Context, c Cluster, member string) ([]GuestPlan, string, error) {
	held, err := s.heldGuests(ctx, c.ID)
	if err != nil {
		return nil, "", err
	}
	var others []MemberStatus
	for _, m := range c.Status.Members {
		if m.Name != member {
			others = append(others, m)
		}
	}
	// A cluster of one has nowhere to move a guest, which needs no question
	// to the cluster.
	var client *proxmox.Client
	if len(others) > 0 {
		if client, err = s.clusterClient(ctx, c.ID); err != nil {
			return nil, "", err
		}
		defer client.Close()
	}
	given := map[string]int64{} // Memory given to running guests, by member.
	var leaving []heldGuest
	for _, h := range held {
		switch {
		case h.guest.Node == member:
			leaving = append(leaving, h)
		case h.guest.State == "running":
			given[h.guest.Node] += h.guest.Memory
		}
	}
	slices.SortFunc(leaving, func(a, b heldGuest) int {
		ra, rb := a.guest.State == "running", b.guest.State == "running"
		switch {
		case ra != rb:
			if ra {
				return -1
			}
			return 1
		case a.guest.Memory != b.guest.Memory:
			return cmp.Compare(b.guest.Memory, a.guest.Memory)
		case a.guest.Name != b.guest.Name:
			return strings.Compare(a.guest.Name, b.guest.Name)
		}
		return cmp.Compare(a.guest.ID, b.guest.ID)
	})
	bridges := map[string][]string{} // Those of each other member that answers.
	for _, m := range others {
		if m.Online {
			if b, err := client.Bridges(ctx, m.Name); err == nil {
				bridges[m.Name] = b
			}
		}
	}
	// The storage the guests placed so far take.
	status := *c.Status
	status.Storage = slices.Clone(c.Status.Storage)
	placing := c
	placing.Status = &status
	var plan []GuestPlan
	var refused []string
	for _, h := range leaving {
		g := h.guest
		gp := GuestPlan{Machine: h.machine, Name: g.Name, Running: g.State == "running"}
		why, proxmoxRefuses, err := s.cannotMove(ctx, client, c, others, bridges, g, member)
		if err != nil {
			return nil, "", err
		}
		if why != "" {
			gp.Stays = why
			plan = append(plan, gp)
			continue
		}
		needs := guestNeeds(g)
		rooms := make([]MemberRoom, 0, len(others))
		for _, m := range others {
			r := MemberRoom{Member: m.Name, Machine: m.Machine, Free: max(m.Memory-given[m.Name], 0)}
			r.Why = s.cannotHold(ctx, client, placing, m, needs)
			if r.Why == "" {
				r.Why = proxmoxRefuses[m.Name]
			}
			if r.Why == "" && gp.Running && r.Free < g.Memory {
				r.Why = fmt.Sprintf("it has %s not given to running guests, less than the %s %s is given", sizeText(r.Free), sizeText(g.Memory), g.Name)
			}
			r.Holds = r.Why == ""
			rooms = append(rooms, r)
		}
		rooms, to, reason := ranked(rooms)
		if to == "" {
			refused = append(refused, fmt.Sprintf("%s (%s)", g.Name, whyNot(rooms)))
			continue
		}
		gp.To, gp.ToMachine, gp.Reason = to, rooms[0].Machine, "with the "+reason
		if gp.Running {
			given[to] += g.Memory
		}
		for i, st := range status.Storage {
			if st.Name == needs.Storage && st.Node == to && !st.Shared {
				status.Storage[i].Used += needs.Disk
			}
		}
		plan = append(plan, gp)
	}
	return plan, strings.Join(refused, "; "), nil
}

// cannotMove says why no other member could take a guest, however empty it
// was: the cluster has no other member, no other member has its storage or
// bridge, it uses a device of its member's own, or Proxmox VE refuses every
// other member; empty when one could. For a virtual machine, it also
// returns the members Proxmox VE refuses, each with why.
func (s *Service) cannotMove(ctx context.Context, client *proxmox.Client, c Cluster, others []MemberStatus, bridges map[string][]string, g Guest, member string) (string, map[string]string, error) {
	if len(others) == 0 {
		return "the cluster has no other member", nil, nil
	}
	for _, d := range g.Disks {
		if !slices.ContainsFunc(c.Status.Storage, func(st proxmox.Storage) bool {
			return st.Name == d.Storage && (st.Shared || slices.ContainsFunc(others, func(m MemberStatus) bool { return m.Name == st.Node }))
		}) {
			return fmt.Sprintf("its storage %s is on no other member", d.Storage), nil, nil
		}
	}
	if len(bridges) > 0 {
		for _, card := range g.Cards {
			found := false
			for _, b := range bridges {
				found = found || slices.Contains(b, card.Bridge)
			}
			if !found {
				return fmt.Sprintf("its bridge %s is on no other member", card.Bridge), nil, nil
			}
		}
	}
	if g.Kind != proxmox.VirtualMachine {
		return "", nil, nil
	}
	check, err := client.CheckMigration(ctx, member, g.ID)
	if err != nil {
		return "", nil, fmt.Errorf("ask Proxmox VE where %s can move: %w", g.Name, err)
	}
	if len(check.Local) > 0 {
		return fmt.Sprintf("it uses %s, which %s alone has", joinAnd(check.Local), member), nil, nil
	}
	var whys []string
	for _, m := range others {
		if why, ok := check.Refused[m.Name]; ok {
			whys = append(whys, m.Name+": "+why)
		}
	}
	if len(whys) == len(others) {
		return "Proxmox VE refuses every other member: " + strings.Join(whys, "; "), nil, nil
	}
	return "", check.Refused, nil
}

// MaintenanceParameters put a member into maintenance: what happens to each
// guest it holds, and whether the running ones that cannot move shut down.
type MaintenanceParameters struct {
	Cluster     int64       `json:"cluster"`
	Machine     int64       `json:"machine"`
	Member      string      `json:"member"`
	ShutDown    bool        `json:"shutDown"`
	Guests      []GuestPlan `json:"guests"`
	RequestedBy int64       `json:"requestedBy,omitempty"`
}

// MaintenanceParametersFor works out a member's maintenance from the
// cluster as it is now. It is refused when the other members cannot hold
// every guest, and while running guests cannot move, unless the engineer
// chose to shut them down.
func (s *Service) MaintenanceParametersFor(ctx context.Context, cluster, machine int64, shutDown bool) (MaintenanceParameters, error) {
	p := MaintenanceParameters{Cluster: cluster, Machine: machine, ShutDown: shutDown}
	if _, _, err := s.memberOf(ctx, cluster, machine); err != nil {
		return p, err
	}
	if err := s.observeCluster(ctx, cluster); err != nil {
		return p, err
	}
	c, member, err := s.memberOf(ctx, cluster, machine)
	if err != nil {
		return p, err
	}
	p.Member = member.Name
	switch {
	case member.Maintenance != nil:
		return p, fmt.Errorf("%s is in maintenance already", member.Name)
	case !member.Online:
		return p, fmt.Errorf("%s is offline, so its guests cannot move", member.Name)
	}
	plan, refused, err := s.maintenancePlan(ctx, c, member.Name)
	if err != nil {
		return p, err
	}
	if refused != "" {
		return p, fmt.Errorf("the other members cannot hold every guest of %s: %s", member.Name, refused)
	}
	if err := stuckError(member.Name, plan, shutDown); err != nil {
		return p, err
	}
	p.Guests = plan
	return p, nil
}

func (s *Service) maintainMemberAction(raw json.RawMessage) (changes.Action, error) {
	var p MaintenanceParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cluster == 0 || p.Machine == 0 || p.Member == "" {
		return nil, errors.New("maintenance needs the cluster and its member")
	}
	return &maintainMember{s: s, p: p}, nil
}

type maintainMember struct {
	s *Service
	p MaintenanceParameters
}

// Targets: the cluster, so no other change fills the members its guests
// move to, the member and its guests.
func (a *maintainMember) Targets() []string {
	return planTargets(a.p.Cluster, a.p.Machine, a.p.Guests)
}

func planTargets(cluster, member int64, guests []GuestPlan) []string {
	targets := []string{clusterTarget(cluster), machineTarget(member)}
	for _, g := range guests {
		targets = append(targets, machineTarget(g.Machine))
	}
	return targets
}

func (a *maintainMember) Access() bool { return false }

func (a *maintainMember) Steps(ctx context.Context) ([]changes.Step, error) {
	_, member, err := a.s.memberOf(ctx, a.p.Cluster, a.p.Machine)
	if err != nil {
		return nil, err
	}
	if member.Maintenance != nil {
		return nil, fmt.Errorf("%s is in maintenance already", member.Name)
	}
	return a.s.leaveSteps(ctx, a.p.Cluster, a.p.Member, a.p.Machine, a.p.Guests, a.p.ShutDown)
}

// leaveSteps move a member's guests away as its plan says, then shut down
// the running ones that cannot move, when the engineer chose so, then mark
// the member. The shutdowns come last, so a move that fails stops no guest
// needlessly.
func (s *Service) leaveSteps(ctx context.Context, cluster int64, member string, machine int64, plan []GuestPlan, shutDown bool) ([]changes.Step, error) {
	if err := stuckError(member, plan, shutDown); err != nil {
		return nil, err
	}
	var steps, shutdowns []changes.Step
	for _, gp := range plan {
		m, g, err := s.guestOf(ctx, gp.Machine)
		if err != nil {
			return nil, err
		}
		if gp.To != "" {
			steps = append(steps, s.moveSteps(m, g, cluster, member, MemberRoom{Member: gp.To, Machine: gp.ToMachine}, gp.Reason, gp.Running)...)
			continue
		}
		if gp.Running {
			shutdowns = append(shutdowns, &guestPowerStep{s: s, m: m, guest: g, cluster: cluster, action: proxmox.Shutdown,
				why: fmt.Sprintf(", since it cannot move off %s (%s)", member, gp.Stays)})
		}
	}
	steps = append(steps, shutdowns...)
	return append(steps, &markStep{s: s, cluster: cluster, member: member, machine: machine, plan: plan}), nil
}

// moveSteps move a guest from source to the member room names: a virtual
// machine, or a stopped guest, in one step; a running container shut down
// through its system, moved, and started there. Each move checks first
// that its member still has the room for the guest.
func (s *Service) moveSteps(m Machine, g Guest, cluster int64, source string, room MemberRoom, reason string, running bool) []changes.Step {
	move := &migrateStep{s: s, m: m, guest: g, cluster: cluster, source: source, room: room, reason: reason, running: running, strict: true}
	if g.Kind == proxmox.VirtualMachine || !running {
		return []changes.Step{move}
	}
	return []changes.Step{
		&guestPowerStep{s: s, m: m, guest: g, cluster: cluster, action: proxmox.Shutdown, why: " to move it to " + room.Member},
		move,
		&guestPowerStep{s: s, m: m, guest: g, cluster: cluster, action: proxmox.Start, why: " on " + room.Member},
	}
}

// stillHolds checks that a member still has the room for a guest about to
// move there: its storage, the room on it and its bridge, and, for a guest
// that runs there, its memory free. It reads the cluster first, since the
// record may be minutes old, from before a disk that left was deleted.
func (s *Service) stillHolds(ctx context.Context, cluster int64, m Machine, g Guest, member string, running bool) error {
	if err := s.observeCluster(ctx, cluster); err != nil {
		return err
	}
	rooms, _, _, err := s.Room(ctx, cluster, guestNeeds(g))
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rooms, func(r MemberRoom) bool { return r.Member == member })
	switch {
	case i < 0:
		return fmt.Errorf("the cluster has no member %s for %s", member, m.HostName)
	case !rooms[i].Holds:
		return fmt.Errorf("%s can no longer hold %s: %s", member, m.HostName, rooms[i].Why)
	case running && rooms[i].Free < g.Memory:
		return fmt.Errorf("%s has %s not given to running guests now, less than the %s %s is given", member, sizeText(rooms[i].Free), sizeText(g.Memory), m.HostName)
	}
	return nil
}

// markStep marks a member as in maintenance, so it takes no new guests, and
// records what its maintenance did with each guest, which returning reads.
type markStep struct {
	s       *Service
	cluster int64
	member  string
	machine int64
	plan    []GuestPlan
}

func (st *markStep) Name() string {
	name := fmt.Sprintf("Mark %s as in maintenance, so it takes no new guests", st.member)
	for _, g := range st.plan {
		switch {
		case g.To != "":
		case g.Running:
			name += fmt.Sprintf("; %s stays on it, shut down", g.Name)
		default:
			name += fmt.Sprintf("; %s stays on it, stopped already", g.Name)
		}
	}
	return name
}

func (st *markStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *markStep) marked(ctx context.Context) (bool, error) {
	var marked bool
	err := st.s.db.QueryRow(ctx, "SELECT maintenance_since IS NOT NULL FROM live.machines WHERE id = $1", st.machine).Scan(&marked)
	return marked, err
}

func (st *markStep) Done(ctx context.Context) (bool, error) { return st.marked(ctx) }

func (st *markStep) Do(ctx context.Context) error {
	var change *int64
	if id, ok := changes.ChangeID(ctx); ok {
		change = &id
	}
	err := pgx.BeginFunc(ctx, st.s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "UPDATE live.machines SET maintenance_since = $2, maintenance_change = $3 WHERE id = $1",
			st.machine, st.s.now(), change); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM live.maintenance_guests WHERE member_id = $1", st.machine); err != nil {
			return err
		}
		for _, g := range st.plan {
			var to *string
			if g.To != "" {
				to = &g.To
			}
			if _, err := tx.Exec(ctx, "INSERT INTO live.maintenance_guests (member_id, machine_id, moved_to, shut_down) VALUES ($1, $2, $3, $4)",
				st.machine, g.Machine, to, g.To == "" && g.Running); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	st.s.notify(st.machine)
	st.s.notifyCluster(st.cluster)
	return nil
}

func (st *markStep) Check(ctx context.Context) error {
	marked, err := st.marked(ctx)
	if err == nil && !marked {
		err = fmt.Errorf("%s is not marked as in maintenance", st.member)
	}
	if err == nil {
		st.s.flagCluster(ctx, st.cluster)
	}
	return err
}

// ReturnGuest is what returning a member from maintenance does with a guest
// its maintenance dealt with: moves it Back from the member From, Starts it,
// or leaves it, for Stays. Running is whether it ran when previewed.
type ReturnGuest struct {
	Machine int64  `json:"machine"`
	Name    string `json:"name"`
	Running bool   `json:"running"`
	Back    bool   `json:"back,omitempty"`
	From    string `json:"from,omitempty"`
	Start   bool   `json:"start,omitempty"`
	Stays   string `json:"stays,omitempty"`
}

// ReturnMemberParameters return a member from maintenance: whether the
// guests that left move back, and what happens to each guest.
type ReturnMemberParameters struct {
	Cluster     int64         `json:"cluster"`
	Machine     int64         `json:"machine"`
	Member      string        `json:"member"`
	MoveBack    bool          `json:"moveBack"`
	Guests      []ReturnGuest `json:"guests"`
	RequestedBy int64         `json:"requestedBy,omitempty"`
}

// ReturnMemberParametersFor works out a member's return from maintenance:
// the guests its maintenance shut down start again; when the engineer
// chose, the guests that left move back, each that is still where its
// maintenance sent it and that the member still has the room for.
func (s *Service) ReturnMemberParametersFor(ctx context.Context, cluster, machine int64, moveBack bool) (ReturnMemberParameters, error) {
	p := ReturnMemberParameters{Cluster: cluster, Machine: machine, MoveBack: moveBack}
	if _, _, err := s.memberOf(ctx, cluster, machine); err != nil {
		return p, err
	}
	if err := s.observeCluster(ctx, cluster); err != nil {
		return p, err
	}
	c, member, err := s.memberOf(ctx, cluster, machine)
	if err != nil {
		return p, err
	}
	p.Member = member.Name
	if member.Maintenance == nil {
		return p, fmt.Errorf("%s is not in maintenance", member.Name)
	}
	held, err := s.heldGuests(ctx, cluster)
	if err != nil {
		return p, err
	}
	byMachine := map[int64]Guest{}
	free := member.Memory
	for _, h := range held {
		byMachine[h.machine] = h.guest
		if h.guest.Node == member.Name && h.guest.State == "running" {
			free -= h.guest.Memory
		}
	}
	// Only a guest that moves back needs the member's room, which asks the
	// cluster.
	var client *proxmox.Client
	defer func() {
		if client != nil {
			client.Close()
		}
	}()
	// The member's room, as it will be once returned.
	status := *c.Status
	status.Storage = slices.Clone(c.Status.Storage)
	placing := c
	placing.Status = &status
	back := member
	back.Maintenance = nil
	guests := member.Maintenance.Guests
	// Those maintenance shut down start first, so the room counts them.
	slices.SortStableFunc(guests, func(a, b MaintenanceGuest) int {
		switch {
		case a.ShutDown == b.ShutDown:
			return 0
		case a.ShutDown:
			return -1
		}
		return 1
	})
	for _, mg := range guests {
		g, ok := byMachine[mg.Machine]
		rg := ReturnGuest{Machine: mg.Machine, Name: mg.Name, Running: ok && g.State == "running"}
		switch {
		case mg.MovedTo == "" && !mg.ShutDown:
			continue
		case mg.MovedTo != "" && !moveBack:
			continue
		case !ok:
			rg.Stays = "it was deleted"
		case mg.ShutDown && g.Node != member.Name:
			rg.Stays = fmt.Sprintf("it moved to %s since", g.Node)
		case mg.ShutDown && g.State == "running":
			continue
		case mg.ShutDown:
			rg.Start = true
			free -= g.Memory
		case g.Node != mg.MovedTo:
			rg.Stays = fmt.Sprintf("it moved to %s since", g.Node)
		default:
			if client == nil {
				if client, err = s.clusterClient(ctx, cluster); err != nil {
					return p, err
				}
			}
			needs := guestNeeds(g)
			if why := s.cannotHold(ctx, client, placing, back, needs); why != "" {
				rg.Stays = fmt.Sprintf("%s cannot hold it now: %s", member.Name, why)
			} else if rg.Running && free < g.Memory {
				rg.Stays = fmt.Sprintf("%s has %s not given to running guests, less than the %s it is given", member.Name, sizeText(max(free, 0)), sizeText(g.Memory))
			} else {
				rg.Back, rg.From = true, g.Node
				if rg.Running {
					free -= g.Memory
				}
				for i, st := range status.Storage {
					if st.Name == needs.Storage && st.Node == member.Name && !st.Shared {
						status.Storage[i].Used += needs.Disk
					}
				}
			}
		}
		p.Guests = append(p.Guests, rg)
	}
	return p, nil
}

func (s *Service) returnMemberAction(raw json.RawMessage) (changes.Action, error) {
	var p ReturnMemberParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cluster == 0 || p.Machine == 0 || p.Member == "" {
		return nil, errors.New("returning from maintenance needs the cluster and its member")
	}
	return &returnMember{s: s, p: p}, nil
}

type returnMember struct {
	s *Service
	p ReturnMemberParameters
}

func (a *returnMember) Targets() []string {
	targets := []string{clusterTarget(a.p.Cluster), machineTarget(a.p.Machine)}
	for _, g := range a.p.Guests {
		targets = append(targets, machineTarget(g.Machine))
	}
	return targets
}

func (a *returnMember) Access() bool { return false }

// Steps come from the parameters alone, so a retry finds the member
// unmarked and the guests started or back done.
func (a *returnMember) Steps(ctx context.Context) ([]changes.Step, error) {
	if _, _, err := a.s.memberOf(ctx, a.p.Cluster, a.p.Machine); err != nil {
		return nil, err
	}
	return a.s.returnSteps(ctx, a.p.Cluster, a.p.Member, a.p.Machine, a.p.Guests, a.p.MoveBack)
}

// returnSteps unmark a member, start the guests its maintenance shut down,
// then move back the guests that left, as chosen.
func (s *Service) returnSteps(ctx context.Context, cluster int64, member string, machine int64, guests []ReturnGuest, moveBack bool) ([]changes.Step, error) {
	unmark := &unmarkStep{s: s, cluster: cluster, member: member, machine: machine, moveBack: moveBack}
	steps := []changes.Step{unmark}
	var backs []changes.Step
	for _, rg := range guests {
		if rg.Stays != "" {
			unmark.stays = append(unmark.stays, fmt.Sprintf("%s stays where it is: %s", rg.Name, rg.Stays))
			continue
		}
		m, g, err := s.guestOf(ctx, rg.Machine)
		if err != nil {
			return nil, err
		}
		switch {
		case rg.Start:
			steps = append(steps, &guestPowerStep{s: s, m: m, guest: g, cluster: cluster, action: proxmox.Start,
				why: fmt.Sprintf(", as %s's maintenance shut it down", member)})
		case rg.Back:
			backs = append(backs, s.moveSteps(m, g, cluster, rg.From, MemberRoom{Member: member, Machine: machine},
				fmt.Sprintf("back where it was before %s's maintenance", member), rg.Running)...)
		}
	}
	return append(steps, backs...), nil
}

// unmarkStep returns a member from maintenance, so it takes new guests
// again, and lets go of what its maintenance recorded.
type unmarkStep struct {
	s        *Service
	cluster  int64
	member   string
	machine  int64
	moveBack bool
	stays    []string
}

func (st *unmarkStep) Name() string {
	name := fmt.Sprintf("Return %s from maintenance, so it takes new guests again", st.member)
	if !st.moveBack {
		name += "; the guests that left stay where they went"
	}
	for _, s := range st.stays {
		name += "; " + s
	}
	return name
}

func (st *unmarkStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *unmarkStep) Done(ctx context.Context) (bool, error) {
	var marked bool
	err := st.s.db.QueryRow(ctx, "SELECT maintenance_since IS NOT NULL FROM live.machines WHERE id = $1", st.machine).Scan(&marked)
	return !marked, err
}

func (st *unmarkStep) Do(ctx context.Context) error {
	err := pgx.BeginFunc(ctx, st.s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "UPDATE live.machines SET maintenance_since = NULL, maintenance_change = NULL WHERE id = $1", st.machine); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM live.maintenance_guests WHERE member_id = $1", st.machine)
		return err
	})
	if err != nil {
		return err
	}
	st.s.notify(st.machine)
	st.s.notifyCluster(st.cluster)
	return nil
}

func (st *unmarkStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s is still marked as in maintenance", st.member)
	}
	if err == nil {
		st.s.flagCluster(ctx, st.cluster)
	}
	return err
}

// MemberUpdatePlan is one member's part of a cluster's update: its updates,
// at the versions previewed, and its maintenance.
type MemberUpdatePlan struct {
	Machine int64          `json:"machine"`
	Member  string         `json:"member"`
	Updates MachineUpdates `json:"updates"`
	Guests  []GuestPlan    `json:"guests"`
}

// UpdateClusterParameters update a cluster one member at a time: each
// member's part, by name, and whether the running guests that cannot move
// shut down.
type UpdateClusterParameters struct {
	Cluster     int64              `json:"cluster"`
	ShutDown    bool               `json:"shutDown"`
	Members     []MemberUpdatePlan `json:"members"`
	RequestedBy int64              `json:"requestedBy,omitempty"`
}

// UpdateClusterParametersFor works out a cluster's update: on each member,
// by name, the official updates its freshly fetched lists offer, and its
// maintenance from the cluster as it is now. A member with neither updates
// nor a needed restart is left out. It is refused while a member is offline,
// unreached or in maintenance, so at most one is ever out.
func (s *Service) UpdateClusterParametersFor(ctx context.Context, cluster int64, shutDown bool) (UpdateClusterParameters, error) {
	p := UpdateClusterParameters{Cluster: cluster, ShutDown: shutDown}
	if _, err := s.operableCluster(ctx, cluster); err != nil {
		return p, err
	}
	if err := s.observeCluster(ctx, cluster); err != nil {
		return p, err
	}
	c, err := s.operableCluster(ctx, cluster)
	if err != nil {
		return p, err
	}
	members := slices.Clone(c.Status.Members)
	slices.SortFunc(members, func(a, b MemberStatus) int { return strings.Compare(a.Name, b.Name) })
	ids := make([]int64, len(members))
	for i, m := range members {
		switch {
		case !m.Online:
			return p, fmt.Errorf("%s is offline; the cluster updates only while every member answers", m.Name)
		case m.Machine == 0:
			return p, fmt.Errorf("Lanvoy does not reach %s's system, which updating it needs", m.Name) //nolint:staticcheck // Lanvoy is a name.
		case m.Maintenance != nil:
			return p, fmt.Errorf("%s is in maintenance; return it before updating the cluster, so at most one member is out at a time", m.Name)
		}
		ids[i] = m.Machine
	}
	updates, err := s.UpdatesParametersFor(ctx, ids, false, true)
	if err != nil {
		return p, err
	}
	for i, m := range members {
		mu := updates.Machines[i]
		machine, err := s.Machine(ctx, m.Machine)
		if err != nil {
			return p, err
		}
		needed := machine.Updates != nil && machine.Updates.RestartNeeded
		if len(mu.Install) == 0 && len(mu.Remove) == 0 && !needed {
			continue
		}
		plan, refused, err := s.maintenancePlan(ctx, c, m.Name)
		if err != nil {
			return p, err
		}
		if refused != "" {
			return p, fmt.Errorf("the other members cannot hold every guest of %s: %s", m.Name, refused)
		}
		if err := stuckError(m.Name, plan, shutDown); err != nil {
			return p, err
		}
		p.Members = append(p.Members, MemberUpdatePlan{Machine: m.Machine, Member: m.Name, Updates: mu, Guests: plan})
	}
	if len(p.Members) == 0 {
		return p, fmt.Errorf("no member of the cluster %s has updates waiting or needs a restart", c.Name)
	}
	return p, nil
}

func (s *Service) updateClusterAction(raw json.RawMessage) (changes.Action, error) {
	var p UpdateClusterParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cluster == 0 || len(p.Members) == 0 {
		return nil, errors.New("updating a cluster needs the cluster and its members' updates")
	}
	for _, m := range p.Members {
		if err := m.Updates.check(); err != nil {
			return nil, err
		}
	}
	return &updateCluster{s: s, p: p}, nil
}

type updateCluster struct {
	s *Service
	p UpdateClusterParameters
}

// Targets: the cluster, for the whole update, every member updated and
// every guest that moves or stops.
func (a *updateCluster) Targets() []string {
	targets := []string{clusterTarget(a.p.Cluster)}
	for _, m := range a.p.Members {
		targets = append(targets, planTargets(a.p.Cluster, m.Machine, m.Guests)[1:]...)
	}
	return targets
}

func (a *updateCluster) Access() bool { return false }

// Steps take each member in turn through maintenance, its updates, a
// restart if they need one, and its return, its guests moving back. They
// come from the parameters alone, so a retry finds the same steps and those
// done done.
func (a *updateCluster) Steps(ctx context.Context) ([]changes.Step, error) {
	s, p := a.s, a.p
	c, err := s.operableCluster(ctx, p.Cluster)
	if err != nil {
		return nil, err
	}
	var steps []changes.Step
	for _, mp := range p.Members {
		m, err := s.operable(ctx, mp.Machine, true)
		if err != nil {
			return nil, err
		}
		leave, err := s.leaveSteps(ctx, p.Cluster, mp.Member, mp.Machine, mp.Guests, p.ShutDown)
		if err != nil {
			return nil, err
		}
		steps = append(steps, leave...)
		if len(mp.Updates.Install) > 0 || len(mp.Updates.Remove) > 0 {
			steps = append(steps, &updatesStep{s: s, m: m, mu: mp.Updates, restarts: true})
		}
		restart := &restartIfNeededStep{s: s, m: m}
		if len(c.Status.Members) == 2 {
			for _, other := range c.Status.Members {
				if other.Name != mp.Member {
					restart.peer = other.Name
				}
			}
		}
		again := &clusterAgainStep{s: s, cluster: p.Cluster, name: c.Name, member: mp.Member}
		for _, st := range c.Status.Storage {
			if st.Node == mp.Member && !st.Shared && st.Size > 0 {
				again.storage = append(again.storage, st.Name)
			}
		}
		steps = append(steps, restart, again)
		var back []ReturnGuest
		for _, gp := range mp.Guests {
			switch {
			case gp.To != "":
				back = append(back, ReturnGuest{Machine: gp.Machine, Name: gp.Name, Running: gp.Running, Back: true, From: gp.To})
			case gp.Running && p.ShutDown:
				back = append(back, ReturnGuest{Machine: gp.Machine, Name: gp.Name, Start: true})
			}
		}
		ret, err := s.returnSteps(ctx, p.Cluster, mp.Member, mp.Machine, back, true)
		if err != nil {
			return nil, err
		}
		steps = append(steps, ret...)
	}
	return steps, nil
}

// restartIfNeededStep restarts a member after its updates when it needs a
// restart: when it runs an older kernel than the newest installed, or its
// system asks for one. It is done when it needs none. peer is the member
// left alone while it restarts, in a cluster of two; empty otherwise.
type restartIfNeededStep struct {
	s    *Service
	m    Machine
	peer string
}

func (st *restartIfNeededStep) Name() string {
	name := fmt.Sprintf("Restart %s if it needs it, as after a new kernel, and wait until it answers", st.m.HostName)
	if st.peer != "" {
		name += fmt.Sprintf("; while it restarts, %s alone holds no majority: its guests keep running, but nothing on the cluster changes until %s is back",
			st.peer, st.m.HostName)
	}
	return name
}

func (st *restartIfNeededStep) Effects() changes.Effects {
	return changes.Effects{Stops: []string{fmt.Sprintf("everything still running on %s, briefly, if it restarts", st.m.HostName)}}
}

func (st *restartIfNeededStep) Done(ctx context.Context) (bool, error) {
	facts, err := st.s.readNow(ctx, st.m)
	if err != nil {
		return false, fmt.Errorf("read whether %s needs a restart: %w", st.m.HostName, err)
	}
	return facts.updates != nil && !facts.updates.RestartNeeded, nil
}

func (st *restartIfNeededStep) Do(ctx context.Context) error {
	return (&restartStep{s: st.s, m: st.m}).Do(ctx)
}

func (st *restartIfNeededStep) Check(ctx context.Context) error {
	return (&restartStep{s: st.s, m: st.m}).Check(ctx)
}

// clusterAgainStep waits until the cluster holds its majority, and a member
// answers through it with its storage, as after the member restarted: for a
// few seconds after its start, the cluster lists it online while its own API
// refuses calls and Proxmox VE reports its storage as empty, and the guests
// that move back need both. storage names the member's own storage, as the
// record held it before the restart.
type clusterAgainStep struct {
	s       *Service
	cluster int64
	name    string
	member  string
	storage []string
}

func (st *clusterAgainStep) Name() string {
	return fmt.Sprintf("Wait until the cluster %s holds its majority, and %s answers through it with its storage", st.name, st.member)
}

func (st *clusterAgainStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *clusterAgainStep) ready(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	status, err := client.Status(ctx)
	switch {
	case err != nil:
		return err
	case !slices.ContainsFunc(status.Members, func(m proxmox.Member) bool { return m.Name == st.member && m.Online }):
		return fmt.Errorf("the cluster %s does not list %s online", st.name, st.member)
	case !status.Quorate:
		return fmt.Errorf("the cluster %s does not hold its majority", st.name)
	}
	if _, err := client.Bridges(ctx, st.member); err != nil {
		return fmt.Errorf("%s does not answer through the cluster yet: %w", st.member, err)
	}
	resources, err := client.Resources(ctx)
	if err != nil {
		return err
	}
	for _, name := range st.storage {
		if !slices.ContainsFunc(resources.Storage, func(got proxmox.Storage) bool {
			return got.Node == st.member && got.Name == name && got.Size > 0
		}) {
			return fmt.Errorf("%s does not report its storage %s yet", st.member, name)
		}
	}
	return nil
}

func (st *clusterAgainStep) Done(ctx context.Context) (bool, error) { return st.ready(ctx) == nil, nil }

func (st *clusterAgainStep) Do(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, st.s.restartTimeout)
	defer cancel()
	for {
		err := st.ready(ctx)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("within %s: %w", st.s.restartTimeout, err)
		case <-time.After(st.s.restartPoll):
		}
	}
}

func (st *clusterAgainStep) Check(ctx context.Context) error {
	return st.s.observeCluster(ctx, st.cluster)
}

// maintenanceFlag is the flag of a member in maintenance that holds a guest
// its maintenance did not leave there.
func maintenanceFlag(member int64) string { return fmt.Sprintf("maintenance guest:%d", member) }

// flagMaintenance raises the flag of a member in maintenance that holds a
// guest its maintenance did not leave there, as one put there through
// Proxmox VE's own interface, or clears it.
func (s *Service) flagMaintenance(ctx context.Context, m MemberStatus, held map[int]heldGuest) {
	if s.flags == nil || m.Machine == 0 {
		return
	}
	var strays []string
	if m.Maintenance != nil {
		left := map[int64]bool{}
		for _, g := range m.Maintenance.Guests {
			if g.MovedTo == "" {
				left[g.Machine] = true
			}
		}
		for _, h := range held {
			if h.guest.Node == m.Name && !left[h.machine] {
				strays = append(strays, h.guest.Name)
			}
		}
	}
	if len(strays) == 0 {
		_ = s.flags.Clear(ctx, maintenanceFlag(m.Machine))
		return
	}
	slices.Sort(strays)
	_ = s.flags.Raise(ctx, maintenanceFlag(m.Machine), flags.Attention, fmt.Sprintf(
		"%s is in maintenance, yet holds %s, which its maintenance did not leave there: move %s away, or return %s from maintenance.",
		m.Name, joinAnd(strays), plural(len(strays), "it", "them"), m.Name))
}
