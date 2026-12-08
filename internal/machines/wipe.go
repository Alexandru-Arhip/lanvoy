package machines

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/boot"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// WipeKind erases every disk of a machine through Lanvoy's boot image, as
// design/features/bare-metal.md describes.
const WipeKind = "wipe-machine"

const (
	// wipeFloor is the slowest a disk is expected to wipe, in bytes a
	// second, which sets its time limit, with wipeMargin.
	wipeFloor  = 50_000_000
	wipeMargin = time.Hour
	// wipePoll is how often Lanvoy reads where a wipe stands.
	wipePoll = time.Minute
)

// WipeParameters name the machine, and the address its boot image takes:
// one the plan offers in a subnet, or the one a USB stick waiting on the
// machine carries. RequestedBy is the person who asks, whom the plan's
// history names.
type WipeParameters struct {
	Machine     int64      `json:"machine"`
	Subnet      int64      `json:"subnet"`
	Address     netip.Addr `json:"address"`
	Stick       int64      `json:"stick,omitempty"`
	RequestedBy int64      `json:"requestedBy,omitempty"`
}

// WipeParametersFor gives a wipe the next free address of subnet, which the
// plan offers, for person, who asks. On a machine without virtual media,
// where a USB stick waits, the wipe goes through the stick.
func (s *Service) WipeParametersFor(ctx context.Context, machine, person, subnet int64) (WipeParameters, error) {
	if s.addresses == nil {
		return WipeParameters{}, errors.New("this Lanvoy keeps no address plan")
	}
	m, err := s.Machine(ctx, machine)
	if err != nil {
		return WipeParameters{}, err
	}
	if !s.offersVirtualMedia(m) {
		k, err := s.waitingStick(ctx, machine)
		if err != nil {
			return WipeParameters{}, err
		}
		if k != nil {
			return WipeParameters{Machine: machine, Subnet: k.Subnet, Address: k.Address, Stick: k.ID, RequestedBy: person}, nil
		}
	}
	address, err := s.addresses.Offer(ctx, subnet)
	if err != nil {
		return WipeParameters{}, err
	}
	return WipeParameters{Machine: machine, Subnet: subnet, Address: address, RequestedBy: person}, nil
}

func (s *Service) wipeAction(raw json.RawMessage) (changes.Action, error) {
	var p WipeParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Machine == 0 || p.Subnet == 0 || !p.Address.IsValid() {
		return nil, errors.New("wiping a machine needs the machine, a subnet and the address its boot image takes there")
	}
	return &wipe{s: s, p: p}, nil
}

type wipe struct {
	s *Service
	p WipeParameters
}

func (a *wipe) Targets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *wipe) Access() bool { return false }

// The wipe is one step, which switches a machine that is on off itself: a
// retry, which may find the boot image still wiping, previews the same.
func (a *wipe) Steps(ctx context.Context) ([]changes.Step, error) {
	s, p := a.s, a.p
	st := &wipeStep{s: s, person: p.RequestedBy}
	var err error
	if p.Stick != 0 {
		if st.m, err = s.Machine(ctx, p.Machine); err != nil {
			return nil, err
		}
		k, err := s.Stick(ctx, p.Stick)
		if err != nil {
			return nil, err
		}
		running, err := s.runningWipe(ctx, st.m.ID)
		if err != nil {
			return nil, err
		}
		switch {
		case k.Machine != st.m.ID:
			return nil, fmt.Errorf("USB stick %d waits on another machine than %s", k.ID, st.m.HostName)
		case !k.Waiting(s.now()) && running == nil:
			return nil, fmt.Errorf("USB stick %d has ended; make another, and start %s from it", k.ID, st.m.HostName)
		case k.Address != p.Address || k.Subnet != p.Subnet:
			return nil, fmt.Errorf("USB stick %d carries %s, not %s", k.ID, k.Address, p.Address)
		}
		st.stick = &k
		if st.n, err = s.networkIn(ctx, k.Subnet, k.Address); err != nil {
			return nil, err
		}
	} else {
		if st.m, err = s.startable(ctx, p.Machine); err != nil {
			return nil, err
		}
		st.n, err = s.bootNetwork(ctx, st.m, p.Subnet, p.Address, "")
	}
	if err != nil {
		return nil, err
	}
	return []changes.Step{st}, nil
}

// wipeStep erases every disk of a machine, checks each, and forgets the
// operating system that was on them.
type wipeStep struct {
	s      *Service
	m      Machine
	n      bootNetwork
	stick  *Stick
	person int64
	began  time.Time
}

func (st *wipeStep) Name() string {
	via := fmt.Sprintf("started as virtual media at %s", st.n.Address)
	if k := st.stick; k != nil {
		via = fmt.Sprintf("running from USB stick %d at %s", k.ID, k.Address)
	}
	return fmt.Sprintf("Wipe every disk of %s through Lanvoy's boot image, %s, %s: each with the strongest erase it supports, "+
		"checked by samples read before and after; then switch %s off, and forget its operating system",
		st.m.HostName, via, st.disks(), st.m.HostName)
}

// disks names the disks the machine's last inspection found.
func (st *wipeStep) disks() string {
	if st.m.Inspection == nil || len(st.m.Inspection.Report.Disks) == 0 {
		return "whichever it finds"
	}
	names := make([]string, len(st.m.Inspection.Report.Disks))
	for i, d := range st.m.Inspection.Report.Disks {
		names[i] = inspectedDisk(d)
	}
	return "as its last inspection found them, " + strings.Join(names, "; ")
}

// Effects: everything on the disks is lost for good, and whatever runs on
// the machine stops.
func (st *wipeStep) Effects() changes.Effects {
	return changes.Effects{
		Stops:    []string{"whatever runs on " + st.m.HostName},
		Destroys: []string{"everything on every disk of " + st.m.HostName},
	}
}

// Done: a wipe is done only by wiping.
func (st *wipeStep) Done(context.Context) (bool, error) { return false, nil }

// errLeftRunning means Lanvoy stopped while the boot image wipes on: the
// machine stays on, so a retry finds the wipe where it stands.
var errLeftRunning = errors.New("Lanvoy stopped while the wipe runs on in the boot image; retry to follow it") //nolint:staticcheck // Lanvoy is a name.

func (st *wipeStep) Do(ctx context.Context) error {
	s := st.s
	st.began = s.now()
	running, err := s.runningWipe(ctx, st.m.ID)
	if err != nil {
		return err
	}
	if running != nil {
		if image, ok := s.resume(ctx, *running); ok {
			st.began = running.began
			return st.finish(ctx, image, func() { st.end(ctx) })
		}
	}
	if k := st.stick; k != nil {
		return st.overStick(ctx, *k)
	}
	keys, err := newBootKeys()
	if err != nil {
		return err
	}
	if err := s.keepWipe(ctx, st.m.ID, st.n.Address.Addr(), keys, st.began); err != nil {
		return err
	}
	if err := st.switchOff(ctx); err != nil {
		return err
	}
	return s.withBootImage(ctx, st.m, st.n, keys, func(image sshconn.Machine, _ boot.Report) error {
		return st.finish(ctx, image, func() {})
	})
}

// overStick wipes through a USB stick's image, waiting on the machine: the
// stick serves this wipe alone.
func (st *wipeStep) overStick(ctx context.Context, k Stick) error {
	s := st.s
	if err := s.useStick(ctx, k, "by the wipe of "+st.m.HostName); err != nil {
		return err
	}
	_, host, lanvoy, err := s.stickKeys(ctx, k.ID)
	if err != nil {
		return err
	}
	keys := bootKeys{host: host, lanvoy: lanvoy}
	if err := s.keepWipe(ctx, st.m.ID, k.Address, keys, st.began); err != nil {
		return err
	}
	image, err := s.dialStick(ctx, k)
	if err != nil {
		return err
	}
	return st.finish(ctx, image, func() { st.end(ctx) })
}

// switchOff switches a machine that is on off, before it starts from the
// boot image: cleanly through its operating system where Lanvoy acts on
// it, otherwise by cutting the power.
func (st *wipeStep) switchOff(ctx context.Context) error {
	power, err := st.s.power(ctx, st.m)
	if err != nil || power == management.PowerOff {
		return err
	}
	var off changes.Step = &forceOffStep{s: st.s, m: st.m}
	if throughOS(st.m) {
		off = &shutDownStep{s: st.s, m: st.m, throughOS: true}
	}
	if err := off.Do(ctx); err != nil {
		return err
	}
	return off.Check(ctx)
}

// end switches the machine off once the wipe is over, where Lanvoy reached
// the image without starting it: through its management interface, or the
// image's own shutdown, and ends a stick.
func (st *wipeStep) end(ctx context.Context) {
	s := st.s
	ctx = context.WithoutCancel(ctx)
	if k := st.stick; k != nil {
		if image, err := s.dialStick(ctx, *k); err == nil {
			_, _ = image.Run(ctx, "systemctl --no-block poweroff", nil)
			_ = image.Close()
		}
		k.UsedAt = s.now()
		_ = s.endStick(ctx, *k, "", "")
		if s.addresses != nil {
			_ = s.addresses.Release(ctx, k.MadeBy, k.Address, stickHolder(k.ID))
		}
		return
	}
	if client, err := s.dialInterface(ctx, st.m.Management); err == nil {
		s.endStart(ctx, st.m, client)
		client.Close()
	}
}

// finish follows the wipe in the running image to its end, checks each
// disk, and on success records the machine as wiped. The wipe is over
// whatever happens, unless Lanvoy stops meanwhile; end then switches the
// machine off where the image's start does not.
func (st *wipeStep) finish(ctx context.Context, image sshconn.Machine, end func()) error {
	s := st.s
	outcome, read, err := st.follow(ctx, image)
	if ctx.Err() != nil {
		return fmt.Errorf("%w: %w", errLeftRunning, ctx.Err())
	}
	defer end()
	_ = s.forgetWipe(context.WithoutCancel(ctx), st.m.ID)
	if err != nil {
		return err
	}
	if err := s.recordInspection(ctx, st.m.ID, read); err != nil {
		return err
	}
	if err := st.forget(ctx); err != nil {
		return err
	}
	changes.Outcome(ctx, outcome)
	return nil
}

// follow starts the wipe where none runs yet, then reads where each disk
// stands until every one has ended, falling back to an overwrite on a disk
// that refused its own erase, and checks each against its samples. It
// returns what it did for each disk, and the machine as read at the end.
func (st *wipeStep) follow(ctx context.Context, image sshconn.Machine) (string, boot.Report, error) {
	s := st.s
	read, err := boot.Read(ctx, image)
	if err != nil {
		return "", boot.Report{}, err
	}
	statuses, err := boot.WipeStatuses(ctx, image)
	if err != nil {
		return "", boot.Report{}, err
	}
	if len(statuses) == 0 {
		if len(read.Disks) == 0 {
			return "", boot.Report{}, fmt.Errorf("Lanvoy's boot image finds no disk on %s", st.m.HostName) //nolint:staticcheck // Lanvoy is a name.
		}
		wipings, err := boot.ProbeWipe(ctx, image, read.Disks)
		if err != nil {
			return "", boot.Report{}, err
		}
		for _, w := range wipings {
			before, err := boot.ReadSamples(ctx, image, w.Disk)
			if err != nil {
				return "", boot.Report{}, err
			}
			if err := boot.StartWipe(ctx, image, w, before, ""); err != nil {
				return "", boot.Report{}, err
			}
		}
	}
	disks := map[string]boot.Disk{}
	for _, d := range read.Disks {
		disks[d.Name] = d
	}
	late := map[string]time.Duration{}
	for {
		if statuses, err = boot.WipeStatuses(ctx, image); err != nil {
			return "", boot.Report{}, err
		}
		ended := true
		for name, w := range statuses {
			if w.State == boot.Failed && w.Method != boot.Overwrite && w.Note == "" {
				// A disk that refuses its own erase is overwritten instead.
				note := fmt.Sprintf("refused %s: %s", w.Method, w.Error)
				if err := boot.StartWipe(ctx, image, boot.Wiping{Disk: disks[name], Method: boot.Overwrite}, w.Before, note); err != nil {
					return "", boot.Report{}, err
				}
				ended = false
				continue
			}
			if w.State == boot.Running {
				limit := time.Duration(disks[name].SizeBytes/wipeFloor)*time.Second + wipeMargin
				if s.now().Sub(st.began) > limit {
					late[name] = limit
					continue
				}
				ended = false
			}
		}
		changes.Progress(ctx, progressOf(statuses))
		if ended {
			break
		}
		select {
		case <-ctx.Done():
			return "", boot.Report{}, ctx.Err()
		case <-time.After(s.wipePoll):
		}
	}
	if err := boot.Refresh(ctx, image, sortedKeys(statuses)); err != nil {
		return "", boot.Report{}, err
	}
	after, err := boot.Read(ctx, image)
	if err != nil {
		return "", boot.Report{}, err
	}
	empty := map[string]bool{}
	for _, d := range after.Disks {
		empty[d.Name] = d.Empty
	}
	var lines []string
	failed := false
	for _, name := range sortedKeys(statuses) {
		w := statuses[name]
		line := inspectedDisk(disks[name]) + ": " + string(w.Method)
		if w.Note != "" {
			line += ", after it " + w.Note
		}
		switch {
		case late[name] != 0:
			line += fmt.Sprintf(", not wiped: it did not finish within %s", late[name])
			failed = true
		case w.State == boot.Failed:
			line += ", not wiped: " + w.Error
			failed = true
		default:
			samples, err := boot.ReadSamples(ctx, image, disks[name])
			if err != nil {
				return "", boot.Report{}, err
			}
			left := boot.Unerased(w.Before, samples)
			switch {
			case len(left) > 0:
				line += fmt.Sprintf(", not wiped: %d of %d samples still hold what they held before", len(left), len(samples))
				failed = true
			case !empty[name]:
				line += ", not wiped: a partition table or a signature is left"
				failed = true
			default:
				line += fmt.Sprintf(", checked at %d samples", len(samples))
			}
		}
		lines = append(lines, line)
	}
	outcome := strings.Join(lines, "; ")
	if failed {
		return "", boot.Report{}, fmt.Errorf("not every disk of %s was wiped: %s", st.m.HostName, outcome)
	}
	return outcome, after, nil
}

// progressOf says where each disk's wipe stands.
func progressOf(statuses map[string]boot.WipeStatus) string {
	var parts []string
	for _, name := range sortedKeys(statuses) {
		w := statuses[name]
		parts = append(parts, fmt.Sprintf("%s: %s, %s, %d%%", name, w.Method, w.State, w.Progress))
	}
	return strings.Join(parts, "; ")
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// forget records the machine as wiped by this change: Lanvoy forgets its
// operating system, which no longer exists, and the plan takes its
// addresses back. Its interface, scopes and inspection stay, until its asset
// is spare or retired, when it leaves the model.
func (st *wipeStep) forget(ctx context.Context) error {
	s, m := st.s, st.m
	change, _ := changes.ChangeID(ctx)
	var by *int64
	if change != 0 {
		by = &change
	}
	name := label(management.Identity{UUID: m.SystemUUID, SerialNumber: m.SerialNumber})
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM live.machine_access WHERE machine_id = $1", m.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM live.local_users WHERE machine_id = $1", m.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			UPDATE live.machines
			SET address = '', host_name = $2, distribution = '', version = '', kernel = '', started_at = NULL, time_zone = '',
			    boot_id = '', products = NULL, local_users = NULL, settings = NULL, packages = NULL, updates = NULL, network = NULL,
			    read_at = NULL, state = $3, reachable = true, missed_reads = 0, read_error = '', wiped_at = $4, wiped_by = $5,
			    virtualization = '', hardware = NULL, services = NULL, docker = NULL, answered_uuid = NULL, answered_serial = ''
			WHERE id = $1`, m.ID, name, Observed, s.now(), by)
		return err
	})
	if err != nil {
		return fmt.Errorf("record %s as wiped: %w", m.HostName, err)
	}
	if s.addresses != nil {
		if err := s.addresses.TakeBackAll(ctx, st.person, m.ID); err != nil {
			return err
		}
	}
	if s.flags != nil {
		for _, subject := range []string{owedFlag(m.ID), supportFlag(m.ID), sourcesFlag(m.ID), planFlag(m.ID), securityFlag(m.ID), leftFlag(m.ID)} {
			_ = s.flags.Clear(ctx, subject)
		}
		s.clearServiceFlags(ctx, m.ID, nil)
		s.clearDockerFlags(ctx, m.ID, nil)
	}
	s.notify(m.ID)
	// A machine whose asset is spare or retired already leaves the model.
	return s.LeaveIfDone(ctx, m.ID, st.person)
}

func (st *wipeStep) Check(ctx context.Context) error {
	m, err := st.s.Machine(ctx, st.m.ID)
	if err != nil {
		return err
	}
	if m.WipedAt.IsZero() || m.WipedAt.Before(st.began) || m.OSReached {
		return fmt.Errorf("%s is not recorded as wiped", st.m.HostName)
	}
	return nil
}

// runningWipeRecord is a wipe that may still run in a machine's boot image.
type runningWipeRecord struct {
	address netip.Addr
	keys    bootKeys
	began   time.Time
}

func wipePlace(machine int64, what string) string {
	return fmt.Sprintf("the %s of the boot image wiping machine %d", what, machine)
}

// keepWipe records a wipe starting, so that a retry reaches its image.
func (s *Service) keepWipe(ctx context.Context, machine int64, address netip.Addr, keys bootKeys, began time.Time) error {
	change, _ := changes.ChangeID(ctx)
	var by *int64
	if change != 0 {
		by = &change
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO live.wipes (machine_id, change_id, address, host_key, lanvoy_key, began_at) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (machine_id) DO UPDATE SET change_id = EXCLUDED.change_id, address = EXCLUDED.address,
		    host_key = EXCLUDED.host_key, lanvoy_key = EXCLUDED.lanvoy_key, began_at = EXCLUDED.began_at`,
		machine, by, address,
		s.box.Seal(pem.EncodeToMemory(mustBlock(keys.host)), wipePlace(machine, "host key")),
		s.box.Seal(pem.EncodeToMemory(mustBlock(keys.lanvoy)), wipePlace(machine, "key for Lanvoy")), began)
	if err != nil {
		return fmt.Errorf("record the wipe: %w", err)
	}
	return nil
}

// runningWipe returns the wipe recorded on a machine, if any.
func (s *Service) runningWipe(ctx context.Context, machine int64) (*runningWipeRecord, error) {
	var w runningWipeRecord
	var host, lanvoy []byte
	err := s.db.QueryRow(ctx, "SELECT address, host_key, lanvoy_key, began_at FROM live.wipes WHERE machine_id = $1", machine).Scan(
		&w.address, &host, &lanvoy, &w.began)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the wipe: %w", err)
	}
	for _, k := range []struct {
		sealed []byte
		what   string
		into   *ed25519.PrivateKey
	}{{host, "host key", &w.keys.host}, {lanvoy, "key for Lanvoy", &w.keys.lanvoy}} {
		block, err := s.box.Open(k.sealed, wipePlace(machine, k.what))
		if err != nil {
			return nil, err
		}
		raw, err := ssh.ParseRawPrivateKey(block)
		if err != nil {
			return nil, err
		}
		key, ok := raw.(*ed25519.PrivateKey)
		if !ok {
			return nil, errors.New("a wipe's key is no Ed25519 key")
		}
		*k.into = *key
	}
	return &w, nil
}

// forgetWipe forgets a wipe that ended.
func (s *Service) forgetWipe(ctx context.Context, machine int64) error {
	_, err := s.db.Exec(ctx, "DELETE FROM live.wipes WHERE machine_id = $1", machine)
	return err
}

// resume reaches the boot image of a wipe recorded on the machine, and
// reports whether it still wipes there.
func (s *Service) resume(ctx context.Context, w runningWipeRecord) (sshconn.Machine, bool) {
	reach, cancel := context.WithTimeout(ctx, s.readTimeout)
	defer cancel()
	image, err := w.keys.dial(reach, s.dialer, w.address.String())
	if err != nil {
		return nil, false
	}
	statuses, err := boot.WipeStatuses(reach, image)
	if err != nil || len(statuses) == 0 {
		_ = image.Close()
		return nil, false
	}
	return image, true
}
