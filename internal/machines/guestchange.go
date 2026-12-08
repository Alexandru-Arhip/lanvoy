package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// The changes on a guest of design/features/virtual-machines.md beside its
// power, which the power actions take: changing what it is given, and
// deleting it.
const (
	ChangeGuestKind = "change-guest"
	DeleteGuestKind = "delete-guest"
)

// guestOf returns a guest Lanvoy acts on through its cluster now: one whose
// cluster has been read, answers and holds its majority.
func (s *Service) guestOf(ctx context.Context, id int64) (Machine, Guest, error) {
	m, err := s.Machine(ctx, id)
	if err != nil {
		return Machine{}, Guest{}, err
	}
	if m.Cluster == nil || m.Cluster.Guest == nil {
		return Machine{}, Guest{}, fmt.Errorf("%s is no guest of a cluster", m.HostName)
	}
	if _, err := s.operableCluster(ctx, m.Cluster.ID); err != nil {
		return Machine{}, Guest{}, err
	}
	return m, *m.Cluster.Guest, nil
}

// errGuestGone means the cluster holds the guest no more.
var errGuestGone = errors.New("the cluster holds the guest no more")

// guestNow returns the guest on the member that holds it now. The cluster's
// list lags by up to ten seconds behind a guest just created, moved or
// deleted, so the member it names is asked first, then the member the
// record names, then the others; what the list gives beside the member
// stays.
func guestNow(ctx context.Context, client *proxmox.Client, g Guest) (proxmox.GuestResources, error) {
	r, err := client.Resources(ctx)
	if err != nil {
		return proxmox.GuestResources{}, err
	}
	listed := proxmox.GuestResources{}
	var nodes []string
	for _, res := range r.Guests {
		if res.ID == g.ID && res.Kind == g.Kind {
			listed = res
			nodes = append(nodes, res.Node)
		}
	}
	nodes = append(nodes, g.Node)
	online := map[string]bool{}
	for _, m := range r.Members {
		nodes = append(nodes, m.Name)
		online[m.Name] = m.Online
	}
	asked := map[string]bool{}
	var unanswered error
	for _, node := range nodes {
		if node == "" || asked[node] {
			continue
		}
		asked[node] = true
		guests, err := client.NodeGuests(ctx, node, g.Kind)
		if err != nil {
			if online[node] {
				unanswered = err
			}
			continue
		}
		for _, res := range guests {
			if res.ID != g.ID {
				continue
			}
			if listed.ID != 0 {
				listed.Node, listed.State = res.Node, res.State
				return listed, nil
			}
			return res, nil
		}
	}
	switch {
	case unanswered != nil && listed.ID != 0:
		// A member that holds it may not answer: the list stands.
		return listed, nil
	case unanswered != nil:
		return proxmox.GuestResources{}, unanswered
	}
	return proxmox.GuestResources{}, fmt.Errorf("%w: the %s %d", errGuestGone, kindWord(g.Kind), g.ID)
}

// guestPowerStep starts, shuts down, restarts or stops a guest through its
// cluster: shutting down and restarting ask its operating system, through
// the virtual machine's power button or the container's init, and Lanvoy
// never stops one by force on its own.
type guestPowerStep struct {
	s       *Service
	m       Machine
	guest   Guest
	cluster int64
	action  string
	// why says what the step is for, after its action, where it is part of
	// a larger change; empty for none.
	why string
}

func (st *guestPowerStep) Name() string {
	name, kind := st.m.HostName, kindWord(st.guest.Kind)
	answers := "until its operating system answers"
	if !st.m.OSReached {
		answers = "until its cluster reports it running"
	}
	switch st.action {
	case proxmox.Start:
		return fmt.Sprintf("Start the %s %s through its cluster%s, and wait %s", kind, name, st.why, answers)
	case proxmox.Shutdown:
		return fmt.Sprintf("Shut down the %s %s through its cluster%s, asking its operating system, and wait up to %s until it stops; "+
			"Lanvoy never stops it by force on its own", kind, name, st.why, durationWords(st.s.powerTimeout))
	case proxmox.Reboot:
		return fmt.Sprintf("Restart the %s %s through its cluster%s, asking its operating system, and wait %s again", kind, name, st.why, answers)
	}
	return fmt.Sprintf("Stop the %s %s through its cluster%s, without asking its operating system", kind, name, st.why)
}

func (st *guestPowerStep) Effects() changes.Effects {
	what := "everything running on " + st.m.HostName
	switch st.action {
	case proxmox.Start:
		return changes.Effects{Undoable: true}
	case proxmox.Reboot:
		what += ", briefly"
	case proxmox.Stop:
		what += ", without shutting down: unsaved data may be lost"
	}
	return changes.Effects{Stops: []string{what}}
}

func (st *guestPowerStep) state(ctx context.Context) (proxmox.GuestResources, string, error) {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return proxmox.GuestResources{}, "", err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if err != nil {
		return res, "", err
	}
	state, err := client.State(ctx, res.Node, res.Kind, res.ID)
	return res, state, err
}

func (st *guestPowerStep) Done(ctx context.Context) (bool, error) {
	_, state, err := st.state(ctx)
	if err != nil {
		return false, err
	}
	switch st.action {
	case proxmox.Start:
		return state == "running", nil
	case proxmox.Shutdown, proxmox.Stop:
		return state == "stopped", nil
	}
	return false, nil
}

func (st *guestPowerStep) Do(ctx context.Context) error {
	s := st.s
	res, state, err := st.state(ctx)
	if err != nil {
		return err
	}
	if st.action == proxmox.Reboot && state != "running" {
		return fmt.Errorf("%s is not running; start it in place of restarting it", st.m.HostName)
	}
	var before Facts
	if st.action == proxmox.Reboot && st.m.OSReached {
		if before, err = s.readNow(ctx, st.m); err != nil {
			return fmt.Errorf("read %s before restarting it: %w", st.m.HostName, err)
		}
	}
	client, err := s.clusterClient(ctx, st.cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	settings := url.Values{}
	if st.action == proxmox.Shutdown {
		settings.Set("timeout", strconv.Itoa(int(s.powerTimeout.Seconds())))
		settings.Set("forceStop", "0")
	}
	if err := client.Power(ctx, res.Node, res.Kind, res.ID, st.action, settings); err != nil {
		if st.action == proxmox.Shutdown {
			return fmt.Errorf("%s did not shut down: %w; Lanvoy never stops it by force on its own: stop it if it hangs", st.m.HostName, err)
		}
		return err
	}
	switch {
	case (st.action == proxmox.Start || st.action == proxmox.Reboot) && st.m.OSReached:
		return s.waitFor(ctx, func(ctx context.Context) bool {
			after, err := s.readNow(ctx, st.m)
			return err == nil && (st.action == proxmox.Start || after.BootID != before.BootID)
		}, func() error {
			return fmt.Errorf("%s's operating system did not answer within %s; reach it through its console", st.m.HostName, durationWords(s.powerTimeout))
		})
	case st.action == proxmox.Start || st.action == proxmox.Reboot:
		return nil
	}
	return s.waitFor(ctx, func(ctx context.Context) bool {
		_, state, err := st.state(ctx)
		return err == nil && state == "stopped"
	}, func() error {
		return fmt.Errorf("%s's cluster did not report it stopped within %s", st.m.HostName, durationWords(s.powerTimeout))
	})
}

// Check reads the cluster again, so what the step did is no outside change,
// and the new start, where Lanvoy reaches the system.
func (st *guestPowerStep) Check(ctx context.Context) error {
	_, state, err := st.state(ctx)
	if err != nil {
		return err
	}
	want := "stopped"
	if st.action == proxmox.Start || st.action == proxmox.Reboot {
		want = "running"
	}
	if state != want {
		return fmt.Errorf("%s's cluster reports it %s, not %s", st.m.HostName, state, want)
	}
	if want == "running" && st.m.OSReached {
		if err := st.s.recordStart(ctx, st.m); err != nil {
			return err
		}
	}
	return st.s.observeCluster(ctx, st.cluster)
}

// guestPowerStep returns the step that switches a guest's power through its
// cluster, and true, for a guest; false for a machine whose power goes
// through its management interface or its system.
func (s *Service) guestPowerStep(ctx context.Context, id int64, action string) (changes.Step, bool, error) {
	m, err := s.Machine(ctx, id)
	if err != nil {
		return nil, false, err
	}
	if m.Cluster == nil || m.Cluster.Guest == nil {
		return nil, false, nil
	}
	m, g, err := s.guestOf(ctx, id)
	if err != nil {
		return nil, true, err
	}
	return &guestPowerStep{s: s, m: m, guest: g, cluster: m.Cluster.ID, action: action}, true, nil
}

// ChangeGuestParameters are what a guest is given anew: its processors,
// its memory in bytes, and the size its first disk grows to, zero to leave
// it.
type ChangeGuestParameters struct {
	Machine int64 `json:"machine"`
	CPUs    int   `json:"cpus"`
	Memory  int64 `json:"memory"`
	Disk    int64 `json:"disk"`
}

// ChangeGuestParametersFor checks what a guest is given anew: disks only
// grow, and something must change.
func (s *Service) ChangeGuestParametersFor(ctx context.Context, machine int64, cpus int, memory, disk int64) (ChangeGuestParameters, error) {
	m, g, err := s.guestOf(ctx, machine)
	if err != nil {
		return ChangeGuestParameters{}, err
	}
	p := ChangeGuestParameters{Machine: machine, CPUs: cpus, Memory: memory, Disk: disk}
	switch {
	case cpus < 1:
		return p, errors.New("a guest needs at least one processor")
	case memory < minMemory || memory%(1<<20) != 0:
		return p, fmt.Errorf("a guest needs at least %s of memory, in whole MiB", sizeText(minMemory))
	case disk != 0 && disk%(1<<30) != 0:
		return p, errors.New("a disk grows in whole GiB")
	}
	if d, ok := firstDisk(g); disk != 0 {
		switch {
		case !ok:
			return p, fmt.Errorf("%s has no disk to grow", m.HostName)
		case disk < d.Size:
			return p, fmt.Errorf("%s's disk %s holds %s, and disks only grow", m.HostName, d.Name, sizeText(d.Size))
		case disk == d.Size:
			p.Disk = 0
		}
	}
	if p.CPUs == g.CPUs && p.Memory == g.Memory && p.Disk == 0 {
		return p, fmt.Errorf("%s has %d %s and %s of memory already", m.HostName, g.CPUs, plural(g.CPUs, "processor", "processors"), sizeText(g.Memory))
	}
	return p, nil
}

// firstDisk returns a guest's first disk: the one it starts from.
func firstDisk(g Guest) (proxmox.Disk, bool) {
	for _, d := range g.Disks {
		if d.Name == "rootfs" || d.Name == "scsi0" || d.Name == "virtio0" {
			return d, true
		}
	}
	if len(g.Disks) > 0 {
		return g.Disks[0], true
	}
	return proxmox.Disk{}, false
}

func (s *Service) changeGuestAction(raw json.RawMessage) (changes.Action, error) {
	var p ChangeGuestParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Machine == 0 {
		return nil, errors.New("changing a guest needs the guest")
	}
	return &changeGuest{s: s, p: p}, nil
}

type changeGuest struct {
	s *Service
	p ChangeGuestParameters
}

func (a *changeGuest) Targets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *changeGuest) Access() bool { return false }

// Steps: processors and memory change, the disk grows while the guest runs,
// and a running virtual machine restarts when its cluster holds the change
// until then, as it does without hotplug.
func (a *changeGuest) Steps(ctx context.Context) ([]changes.Step, error) {
	s, p := a.s, a.p
	m, g, err := s.guestOf(ctx, p.Machine)
	if err != nil {
		return nil, err
	}
	var steps []changes.Step
	resources := p.CPUs != g.CPUs || p.Memory != g.Memory
	if resources {
		steps = append(steps, &guestResourcesStep{s: s, m: m, guest: g, cluster: m.Cluster.ID, cpus: p.CPUs, memory: p.Memory})
	}
	if d, ok := firstDisk(g); ok && p.Disk > d.Size {
		steps = append(steps, &growDiskStep{s: s, m: m, guest: g, cluster: m.Cluster.ID, disk: d, size: p.Disk})
	}
	if resources && g.Kind == proxmox.VirtualMachine && g.State == "running" {
		steps = append(steps, &pendingRestartStep{guestPowerStep{s: s, m: m, guest: g, cluster: m.Cluster.ID, action: proxmox.Reboot,
			why: " so it takes its new processors and memory"}})
	}
	return steps, nil
}

// guestResourcesStep gives a guest processors and memory anew.
type guestResourcesStep struct {
	s       *Service
	m       Machine
	guest   Guest
	cluster int64
	cpus    int
	memory  int64
}

func (st *guestResourcesStep) Name() string {
	held := ""
	if st.guest.Kind == proxmox.VirtualMachine && st.guest.State == "running" {
		held = "; its cluster holds them until it restarts"
	}
	return fmt.Sprintf("Give %s %d %s and %s of memory, in place of %d and %s%s", st.m.HostName,
		st.cpus, plural(st.cpus, "processor", "processors"), sizeText(st.memory), st.guest.CPUs, sizeText(st.guest.Memory), held)
}

// Effects: giving back what it had undoes it.
func (st *guestResourcesStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

// given reads what the guest is given, counting what waits for its restart.
func (st *guestResourcesStep) given(ctx context.Context) (int, int64, error) {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return 0, 0, err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if err != nil {
		return 0, 0, err
	}
	cfg, err := client.Config(ctx, res.Node, res.Kind, res.ID)
	if err != nil {
		return 0, 0, err
	}
	cpus, memory := cfg.CPUs, cfg.Memory
	if res.Kind == proxmox.VirtualMachine {
		if pending, err := client.PendingValues(ctx, res.Node, res.Kind, res.ID); err == nil {
			if v, ok := pending["cores"]; ok {
				cpus, _ = strconv.Atoi(v)
			}
			if v, ok := pending["memory"]; ok {
				mib, _ := strconv.ParseInt(v, 10, 64)
				memory = mib << 20
			}
		}
	}
	return cpus, memory, nil
}

func (st *guestResourcesStep) Done(ctx context.Context) (bool, error) {
	cpus, memory, err := st.given(ctx)
	return cpus == st.cpus && memory == st.memory, err
}

func (st *guestResourcesStep) Do(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if err != nil {
		return err
	}
	return client.SetConfig(ctx, res.Node, res.Kind, res.ID, url.Values{
		"cores": {strconv.Itoa(st.cpus)}, "memory": {strconv.FormatInt(st.memory>>20, 10)},
	})
}

func (st *guestResourcesStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s is not given %d %s and %s of memory", st.m.HostName, st.cpus, plural(st.cpus, "processor", "processors"), sizeText(st.memory))
	}
	if err != nil {
		return err
	}
	return st.s.observeCluster(ctx, st.cluster)
}

// growDiskStep grows a guest's disk while it runs; Proxmox VE never shrinks
// one.
type growDiskStep struct {
	s       *Service
	m       Machine
	guest   Guest
	cluster int64
	disk    proxmox.Disk
	size    int64
}

func (st *growDiskStep) Name() string {
	return fmt.Sprintf("Grow %s's disk %s on %s from %s to %s, without stopping it", st.m.HostName, st.disk.Name, st.disk.Storage, sizeText(st.disk.Size), sizeText(st.size))
}

// Effects: a disk never shrinks again, so growing it cannot be undone; no
// data is lost.
func (st *growDiskStep) Effects() changes.Effects { return changes.Effects{} }

// current reads the disk's size now.
func (st *growDiskStep) current(ctx context.Context) (int64, error) {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return 0, err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if err != nil {
		return 0, err
	}
	cfg, err := client.Config(ctx, res.Node, res.Kind, res.ID)
	if err != nil {
		return 0, err
	}
	for _, d := range cfg.Disks {
		if d.Name == st.disk.Name {
			return d.Size, nil
		}
	}
	return 0, fmt.Errorf("%s has no disk %s any more", st.m.HostName, st.disk.Name)
}

func (st *growDiskStep) Done(ctx context.Context) (bool, error) {
	size, err := st.current(ctx)
	return size >= st.size, err
}

func (st *growDiskStep) Do(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if err != nil {
		return err
	}
	return client.Resize(ctx, res.Node, res.Kind, res.ID, st.disk.Name, strconv.FormatInt(st.size>>30, 10)+"G")
}

func (st *growDiskStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s's disk %s did not grow to %s", st.m.HostName, st.disk.Name, sizeText(st.size))
	}
	if err != nil {
		return err
	}
	return st.s.observeCluster(ctx, st.cluster)
}

// pendingRestartStep restarts a virtual machine whose cluster holds changes
// until it restarts; done once it holds none.
type pendingRestartStep struct {
	guestPowerStep
}

func (st *pendingRestartStep) Done(ctx context.Context) (bool, error) {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return false, err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if err != nil {
		return false, err
	}
	pending, err := client.Pending(ctx, res.Node, res.Kind, res.ID)
	return len(pending) == 0, err
}

// DeleteGuestParameters name the guest to delete, and who asks, whom the
// plan's history names for the addresses it takes back.
type DeleteGuestParameters struct {
	Machine     int64 `json:"machine"`
	RequestedBy int64 `json:"requestedBy"`
}

func (s *Service) deleteGuestAction(raw json.RawMessage) (changes.Action, error) {
	var p DeleteGuestParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Machine == 0 {
		return nil, errors.New("deleting a guest needs the guest")
	}
	return &deleteGuest{s: s, p: p}, nil
}

type deleteGuest struct {
	s *Service
	p DeleteGuestParameters
}

func (a *deleteGuest) Targets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *deleteGuest) Access() bool { return false }

// Steps: the guest stops at once, unless it has, since nothing of it stays;
// then it goes with its disks, and Lanvoy forgets it. The stop is there
// whatever the record last read, which a guest started since outruns.
func (a *deleteGuest) Steps(ctx context.Context) ([]changes.Step, error) {
	s := a.s
	m, g, err := s.guestOf(ctx, a.p.Machine)
	if err != nil {
		return nil, err
	}
	return []changes.Step{
		&guestPowerStep{s: s, m: m, guest: g, cluster: m.Cluster.ID, action: proxmox.Stop, why: ", since it is deleted, unless it has stopped"},
		&destroyGuestStep{s: s, m: m, guest: g, cluster: m.Cluster.ID},
		&forgetGuestStep{s: s, m: m, person: a.p.RequestedBy},
	}, nil
}

// destroyGuestStep deletes a stopped guest from its cluster, with its
// disks.
type destroyGuestStep struct {
	s       *Service
	m       Machine
	guest   Guest
	cluster int64
}

func (st *destroyGuestStep) disks() string {
	var list []string
	for _, d := range st.guest.Disks {
		list = append(list, fmt.Sprintf("%s, %s on %s", d.Name, sizeText(d.Size), d.Storage))
	}
	if len(list) == 0 {
		return "its disks"
	}
	return "its disks: " + strings.Join(list, "; ")
}

func (st *destroyGuestStep) Name() string {
	return fmt.Sprintf("Delete the %s %s, ID %d, from its cluster with %s", kindWord(st.guest.Kind), st.m.HostName, st.guest.ID, st.disks())
}

func (st *destroyGuestStep) Effects() changes.Effects {
	return changes.Effects{Destroys: []string{st.m.HostName + " and " + st.disks() + "; it cannot be undone"}}
}

// Done: the guest is gone once neither the cluster's list nor the member's
// own holds it; the cluster's lags behind a guest just deleted.
func (st *destroyGuestStep) Done(ctx context.Context) (bool, error) {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return false, err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if errors.Is(err, errGuestGone) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	guests, err := client.NodeGuests(ctx, res.Node, res.Kind)
	if err != nil {
		return false, err
	}
	return !slices.ContainsFunc(guests, func(g proxmox.GuestResources) bool { return g.ID == st.guest.ID }), nil
}

func (st *destroyGuestStep) Do(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	res, err := guestNow(ctx, client, st.guest)
	if err != nil {
		return err
	}
	if err := client.Destroy(ctx, res.Node, res.Kind, res.ID); err != nil {
		return err
	}
	// Proxmox VE took it out of the backup jobs that named it.
	return st.s.dropGuestFromJobs(ctx, st.cluster, res.ID)
}

func (st *destroyGuestStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the cluster still holds %s", st.m.HostName)
	}
	return err
}

// forgetGuestStep forgets a deleted guest: it leaves the machines list, its
// scopes and Lanvoy's access go, and its addresses go back to the plan.
type forgetGuestStep struct {
	s      *Service
	m      Machine
	person int64
}

func (st *forgetGuestStep) Name() string {
	return fmt.Sprintf("Forget %s: it leaves the machines list, and its addresses go back to the plan", st.m.HostName)
}

func (st *forgetGuestStep) Effects() changes.Effects { return changes.Effects{} }

func (st *forgetGuestStep) Done(ctx context.Context) (bool, error) {
	var gone bool
	err := st.s.db.QueryRow(ctx, "SELECT gone_at IS NOT NULL FROM live.machines WHERE id = $1", st.m.ID).Scan(&gone)
	return gone, err
}

func (st *forgetGuestStep) Do(ctx context.Context) error {
	s := st.s
	if s.addresses != nil {
		if err := s.addresses.TakeBackAll(ctx, st.person, st.m.ID); err != nil {
			return err
		}
	}
	// As a guest deleted outside Lanvoy goes, without the outside change.
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "UPDATE live.machines SET gone_at = $2, host_id = NULL, system_uuid = NULL WHERE id = $1", st.m.ID, s.now()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM accounts.scopes WHERE machine_id = $1", st.m.ID)
		return err
	})
	if err != nil {
		return err
	}
	s.clearServiceFlags(ctx, st.m.ID, nil)
	s.clearDockerFlags(ctx, st.m.ID, nil)
	s.notify(st.m.ID)
	return nil
}

func (st *forgetGuestStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s is still in the machines list", st.m.HostName)
	}
	return err
}
