package machines

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/boot"
	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/install"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// InstallKind installs a system of the catalog on a machine over Redfish,
// as design/features/bare-metal.md describes.
const InstallKind = "install-machine"

const (
	// installTimeout bounds an installation from the start of the machine
	// until its system answers: two firmware starts on a slow server, the
	// installation itself, and Debian's downloads.
	installTimeout = 60 * time.Minute
	// installPoll is how often Lanvoy tries to reach the installed system.
	installPoll = 15 * time.Second
	// consoleLines is how much of the console a failed installation
	// reports.
	consoleLines = 200
)

// InstallParameters say what to install where: a release of the catalog, on
// a disk the machine's last inspection found, with a name and an address the
// plan offers in a subnet, and, for Proxmox, the repository the company
// chooses. RequestedBy is the person who asks, whom the plan's history
// names.
type InstallParameters struct {
	Machine     int64      `json:"machine"`
	Release     string     `json:"release"`
	Disk        string     `json:"disk"`
	Name        string     `json:"name"`
	Subnet      int64      `json:"subnet"`
	Address     netip.Addr `json:"address"`
	Repository  string     `json:"repository,omitempty"`
	RequestedBy int64      `json:"requestedBy,omitempty"`
}

// Images gives the catalog's images, checked against their publishers'
// signatures before each use, and the company's proxy.
type Images interface {
	Path(ctx context.Context, id string) (string, error)
	Proxy(ctx context.Context) (string, error)
}

// UseImages has installations take their images from images. Set it before
// the service is used.
func (s *Service) UseImages(images Images) {
	s.images = images
}

// InstallParametersFor gives an installation the next free address of
// subnet, which the plan offers, for person, who asks.
func (s *Service) InstallParametersFor(ctx context.Context, machine, person int64, release, disk, name string, subnet int64, repository string) (InstallParameters, error) {
	if s.addresses == nil {
		return InstallParameters{}, errors.New("this Lanvoy keeps no address plan")
	}
	address, err := s.addresses.Offer(ctx, subnet)
	if err != nil {
		return InstallParameters{}, err
	}
	return InstallParameters{Machine: machine, Release: release, Disk: disk, Name: name, Subnet: subnet, Address: address,
		Repository: repository, RequestedBy: person}, nil
}

func (s *Service) installAction(raw json.RawMessage) (changes.Action, error) {
	var p InstallParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	switch {
	case p.Machine == 0 || p.Release == "" || p.Disk == "" || p.Subnet == 0 || !p.Address.IsValid():
		return nil, errors.New("installing needs the machine, a release, a disk, a subnet and the address there")
	case !hostNamePattern.MatchString(p.Name):
		return nil, fmt.Errorf("%q is no host name: small letters, digits and hyphens, at most 63", p.Name)
	}
	return &installation{s: s, p: p}, nil
}

type installation struct {
	s *Service
	p InstallParameters
}

func (a *installation) Targets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *installation) Access() bool { return false }

// planned is what an installation works out before it runs.
type planned struct {
	m          Machine
	release    catalog.Release
	disk       boot.Disk
	card       boot.NetworkCard
	n          bootNetwork
	repository string
	keys       []string
	person     int64
}

func (a *installation) Steps(ctx context.Context) ([]changes.Step, error) {
	p, err := a.plan(ctx)
	if err != nil {
		return nil, err
	}
	steps, err := a.s.offSteps(ctx, p.m)
	if err != nil {
		return nil, err
	}
	if p.disk.Empty {
		steps = append(steps, &confirmEmptyStep{s: a.s, p: p})
	}
	steps = append(steps, &installStep{s: a.s, p: p, name: a.p.Name})
	// What adopting a machine adds, on the machine as it is once installed.
	if a.s.terminalAuthority != nil {
		key, err := a.s.terminalAuthority(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the terminal authority: %w", err)
		}
		steps = append(steps, &builtStep{s: a.s, id: p.m.ID,
			name:  fmt.Sprintf("Let %s trust Lanvoy's terminal certificates for the accounts it keeps", a.p.Name),
			build: func(m Machine) (changes.Step, error) { return &trustStep{s: a.s, m: m, key: key}, nil }})
	}
	accounts, err := a.s.coveringAccounts(ctx, p.m.ID)
	if err != nil {
		return nil, err
	}
	for _, account := range accounts {
		if !account.Active {
			continue
		}
		steps = append(steps, &builtStep{s: a.s, id: p.m.ID,
			name: fmt.Sprintf("Create %s's account, %s, with their keys, on %s", account.Name, account.Username, a.p.Name),
			build: func(m Machine) (changes.Step, error) {
				return a.s.accountStep(ctx, account, m)
			}})
	}
	return steps, nil
}

// plan checks what the installation needs, from the machine's last
// inspection, the catalog and the plan.
func (a *installation) plan(ctx context.Context) (planned, error) {
	s, p := a.s, a.p
	m, err := s.startable(ctx, p.Machine)
	if err != nil {
		return planned{}, err
	}
	if s.images == nil {
		return planned{}, errors.New("this Lanvoy keeps no catalog of images")
	}
	r, ok := catalog.Find(s.releases, p.Release)
	if !ok || !r.Offered(s.now()) {
		return planned{}, fmt.Errorf("the catalog offers no %q", p.Release)
	}
	family, ok := install.FamilyOf(r)
	if !ok {
		return planned{}, fmt.Errorf("Lanvoy installs no %s", r.Name) //nolint:staticcheck // Lanvoy is a name.
	}
	repository := ""
	if family == install.Proxmox {
		if p.Repository != install.Enterprise && p.Repository != install.NoSubscription {
			return planned{}, errors.New("choose Proxmox's enterprise repository or its no-subscription one")
		}
		repository = p.Repository
	}
	inspection, err := s.Inspection(ctx, m.ID)
	if err != nil {
		return planned{}, err
	}
	if inspection == nil {
		return planned{}, fmt.Errorf("%s has not been inspected; inspect it first, so Lanvoy knows its disks", m.HostName)
	}
	var disk *boot.Disk
	for _, d := range inspection.Report.Disks {
		if d.Name == p.Disk {
			disk = &d
		}
	}
	if disk == nil {
		return planned{}, fmt.Errorf("%s's last inspection, on %s, found no disk %s", m.HostName, inspection.At.Format(time.RFC3339), p.Disk)
	}
	var card *boot.NetworkCard
	for _, c := range inspection.Report.NetworkCards {
		if c.Name == inspection.Report.Reached {
			card = &c
		}
	}
	if card == nil {
		return planned{}, fmt.Errorf("%s's last inspection names no network card that reached the gateway", m.HostName)
	}
	n, err := s.bootNetwork(ctx, m, p.Subnet, p.Address, card.Name)
	if err != nil {
		return planned{}, err
	}
	keys, err := s.EmergencyKeys(ctx)
	if err != nil {
		return planned{}, err
	}
	if len(keys) == 0 {
		return planned{}, errors.New("the company's emergency keys must be registered before Lanvoy installs a machine")
	}
	return planned{m: m, release: r, disk: *disk, card: *card, n: n, repository: repository, keys: keys, person: p.RequestedBy}, nil
}

// inspectedDisk names a disk the boot image read as an engineer recognizes it.
func inspectedDisk(d boot.Disk) string {
	parts := []string{}
	if d.Model != "" {
		parts = append(parts, d.Model)
	}
	parts = append(parts, fmt.Sprintf("%s %s", strconv.FormatFloat(float64(d.SizeBytes)/1e9, 'f', 0, 64)+" GB", d.Kind))
	if d.SerialNumber != "" {
		parts = append(parts, "serial number "+d.SerialNumber)
	}
	return fmt.Sprintf("%s (%s)", d.Name, strings.Join(parts, ", "))
}

// sameDisk reports whether the boot image reads d as the disk chosen: by
// serial number where it has one, otherwise by its name and size.
func sameDisk(d, chosen boot.Disk) bool {
	if chosen.SerialNumber != "" {
		return d.SerialNumber == chosen.SerialNumber
	}
	return d.Name == chosen.Name && d.SizeBytes == chosen.SizeBytes
}

// diskWritten records in the machine's inspection that an installation
// writes to a disk, which then no longer counts as empty: installing there
// again needs approval, whether this installation finishes or not.
func (s *Service) diskWritten(ctx context.Context, machine int64, disk boot.Disk) error {
	i, err := s.Inspection(ctx, machine)
	if err != nil || i == nil {
		return err
	}
	for n, d := range i.Report.Disks {
		if sameDisk(d, disk) {
			i.Report.Disks[n].Empty = false
		}
	}
	if _, err := s.db.Exec(ctx, "UPDATE live.inspections SET report = $2 WHERE machine_id = $1", machine, i.Report); err != nil {
		return fmt.Errorf("record that the installation writes to the disk: %w", err)
	}
	s.notify(machine)
	return nil
}

// confirmEmptyStep starts the boot image once more and confirms that the
// disk chosen is still there and still empty, since the installation
// needed no approval only because it was.
type confirmEmptyStep struct {
	s *Service
	p planned
}

func (st *confirmEmptyStep) Name() string {
	return fmt.Sprintf("Start %s from Lanvoy's boot image as virtual media, at %s, and confirm that its disk %s is still empty",
		st.p.m.HostName, st.p.n.Address, inspectedDisk(st.p.disk))
}

func (st *confirmEmptyStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *confirmEmptyStep) Done(context.Context) (bool, error) { return false, nil }

func (st *confirmEmptyStep) Do(ctx context.Context) error {
	report, err := st.s.runBootImage(ctx, st.p.m, st.p.n)
	if err != nil {
		return err
	}
	if err := st.s.recordInspection(ctx, st.p.m.ID, report); err != nil {
		return err
	}
	for _, d := range report.Disks {
		if sameDisk(d, st.p.disk) {
			if !d.Empty {
				return fmt.Errorf("%s's disk %s is no longer empty; inspect it again and install with approval", st.p.m.HostName, inspectedDisk(d))
			}
			return nil
		}
	}
	return fmt.Errorf("%s's disk %s is gone; inspect it again", st.p.m.HostName, inspectedDisk(st.p.disk))
}

func (st *confirmEmptyStep) Check(ctx context.Context) error {
	return st.s.settlePower(ctx, st.p.m)
}

// installStep installs the system and waits until it answers over SSH.
type installStep struct {
	s    *Service
	p    planned
	name string
}

func (st *installStep) fqdn() string {
	if st.p.n.Subnet.Domain == "" {
		return st.name
	}
	return st.name + "." + st.p.n.Subnet.Domain
}

func (st *installStep) Name() string {
	return fmt.Sprintf("Install %s on %s's disk %s, as %s at %s on %s: start its installer as virtual media, "+
		"from a copy of its image with Lanvoy's answer, then start it from its disk and wait until %s answers over SSH",
		st.p.release.Name, st.p.m.HostName, inspectedDisk(st.p.disk), st.fqdn(), st.p.n.Address, st.p.card.Name, st.name)
}

// Effects: on a disk that is not empty, the data on it is lost for good.
func (st *installStep) Effects() changes.Effects {
	if st.p.disk.Empty {
		return changes.Effects{Undoable: true}
	}
	return changes.Effects{Destroys: []string{fmt.Sprintf("everything on %s's disk %s", st.p.m.HostName, inspectedDisk(st.p.disk))}}
}

// Done: an installation is done only by installing.
func (st *installStep) Done(context.Context) (bool, error) { return false, nil }

func (st *installStep) Do(ctx context.Context) error {
	s, p := st.s, st.p
	src, err := s.images.Path(ctx, p.release.ID)
	if err != nil {
		return err
	}
	proxy, err := s.images.Proxy(ctx)
	if err != nil {
		return err
	}
	_, lanvoyKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	hostKey, err := boot.NewHostKey()
	if err != nil {
		return err
	}
	lanvoySigner, err := ssh.NewSignerFromKey(lanvoyKey)
	if err != nil {
		return err
	}
	hostSigner, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		return err
	}
	if err := s.addresses.Give(ctx, p.person, p.n.Address.Addr(), p.m.ID, p.card.Name); err != nil {
		return err
	}
	installed := false
	defer func() {
		if !installed {
			_ = s.addresses.TakeBack(context.WithoutCancel(ctx), p.person, p.n.Address.Addr(), p.m.ID)
		}
	}()

	c, err := s.media.NewCopy(p.release.ID + ".iso")
	if err != nil {
		return err
	}
	defer func() { _ = s.media.Remove(c) }()
	if err := s.writeInstaller(ctx, src, c.File, install.Answer{
		Release: p.release, HostName: st.name, Domain: p.n.Subnet.Domain,
		Address: p.n.Address, Gateway: p.n.Gateway, DNSServers: p.n.Subnet.DNSServers,
		Card:      install.Card{Name: p.card.Name, MAC: p.card.MAC},
		Disk:      install.Disk{Name: p.disk.Name, SerialNumber: p.disk.SerialNumber, SizeBytes: p.disk.SizeBytes},
		LanvoyKey: lanvoySigner.PublicKey(), EmergencyKeys: p.keys, HostKey: hostKey,
		Repository: p.repository, Proxy: proxy,
	}); err != nil {
		return err
	}
	client, err := s.dialInterface(ctx, p.m.Management)
	if err != nil {
		return err
	}
	defer client.Close()
	address, err := s.offerTo(ctx, p.m.Management, c)
	if err != nil {
		return err
	}
	defer func() { _ = client.EjectCD(context.WithoutCancel(ctx)) }()

	tail, stop := s.holdConsole(ctx, p.m, fmt.Sprintf("the installation of %s as %s", p.release.Name, st.name))
	defer stop()
	if err := s.diskWritten(ctx, p.m.ID, p.disk); err != nil {
		return err
	}
	if err := client.InsertCD(ctx, address); err != nil {
		return err
	}
	if err := client.BootOnceFromCD(ctx); err != nil {
		return err
	}
	if err := client.Switch(ctx, powerUp); err != nil {
		return err
	}
	// The installer switches the machine off once it is done, so the
	// machine starts from its disk with its CD empty, whatever start order
	// its interface keeps.
	limit, cancel := context.WithTimeout(ctx, s.installTimeout)
	defer cancel()
	if err := s.waitInstallerDone(limit, p.m); err != nil {
		return fmt.Errorf("%w\n%s", s.unfetched(c, p.m, err), tail())
	}
	if err := client.EjectCD(ctx); err != nil {
		return err
	}
	if err := client.Switch(ctx, powerUp); err != nil {
		return err
	}
	key := pem.EncodeToMemory(mustBlock(lanvoyKey))
	reached, err := s.waitInstalled(limit, p.n.Address.Addr().String(), key, hostSigner.PublicKey())
	if err != nil {
		return fmt.Errorf("%w\n%s", err, tail())
	}
	defer func() { _ = reached.Close() }()
	if err := s.recordBuilt(ctx, p, st.name, reached, key, hostSigner.PublicKey()); err != nil {
		return err
	}
	installed = true
	return nil
}

func mustBlock(key ed25519.PrivateKey) *pem.Block {
	block, err := ssh.MarshalPrivateKey(key, "lanvoy")
	if err != nil {
		panic(err) // An Ed25519 key always marshals.
	}
	return block
}

// waitInstallerDone waits until the installer switches the machine off, or
// the installation's time ends. It first waits one poll, so the interface
// reports the start it was asked for.
func (s *Service) waitInstallerDone(ctx context.Context, m Machine) error {
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("the installer did not finish within %s: %s is still on", s.installTimeout, m.HostName)
		case <-time.After(s.installPoll):
		}
		if s.powerIs(m, management.PowerOff)(ctx) {
			return nil
		}
	}
}

// waitInstalled tries to reach the installed system, as Lanvoy's own
// account, with the host key Lanvoy made, until it answers and sudo works
// there, as it does once Proxmox has fetched sudo, or the installation's
// time ends.
func (s *Service) waitInstalled(ctx context.Context, address string, key []byte, hostKey ssh.PublicKey) (sshconn.Machine, error) {
	for {
		m, err := s.dialer.Dial(ctx, address, AccountName, sshconn.Auth{PrivateKey: key}, hostKey)
		late := fmt.Sprintf("the installed system did not answer at %s within %s", address, s.installTimeout)
		if err == nil {
			if _, err = m.Run(ctx, sudoCheck, nil); err == nil {
				return m, nil
			}
			_ = m.Close()
			late = fmt.Sprintf("the installed system answered at %s, but Lanvoy's own account could not use sudo there within %s", address, s.installTimeout)
		}
		if errors.Is(err, sshconn.ErrHostKeyChanged) {
			return nil, fmt.Errorf("another system answers at %s, with another host key than the one Lanvoy made for the installation", address)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%s: %w", late, err)
		case <-time.After(s.installPoll):
		}
	}
}

// recordBuilt records the machine as built: its operating system as it
// reads now, at its address, with Lanvoy's key for it and the host key Lanvoy
// made.
func (s *Service) recordBuilt(ctx context.Context, p planned, name string, m sshconn.Machine, key []byte, hostKey ssh.PublicKey) error {
	f, err := read(ctx, m)
	if err != nil {
		return fmt.Errorf("read the installed system: %w", err)
	}
	if !sameSystem(f.SystemUUID, p.m.Management.UUID) {
		return fmt.Errorf("the installed system reads system UUID %s, not %s's %s", f.SystemUUID, p.m.HostName, p.m.Management.UUID)
	}
	if f.HostName != name {
		return fmt.Errorf("the installed system is called %s, not %s", f.HostName, name)
	}
	serial := ""
	if usableSerial(f.SerialNumber) {
		serial = f.SerialNumber
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE live.machines
			SET system_uuid = $2, serial_number = CASE WHEN $3 <> '' THEN $3 ELSE serial_number END, address = $4, read_at = $5,
			    host_name = $6, distribution = $7, version = $8, kernel = $9, started_at = $10, time_zone = $11, boot_id = $12,
			    products = $13, local_users = $14, settings = $15, packages = $16, network = $17, state = $18,
			    reachable = true, missed_reads = 0, read_error = ''
			WHERE id = $1`,
			p.m.ID, f.SystemUUID, serial, p.n.Address.Addr().String(), s.now(),
			f.HostName, f.Distribution, f.Version, f.Kernel, f.StartedAt, f.TimeZone, f.BootID, f.Products, f.Users, f.Settings, f.Packages, f.Network,
			Built); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO live.machine_access (machine_id, username, private_key, host_key) VALUES ($1, $2, $3, $4)
			ON CONFLICT (machine_id) DO UPDATE SET username = EXCLUDED.username, private_key = EXCLUDED.private_key, host_key = EXCLUDED.host_key`,
			p.m.ID, AccountName, s.box.Seal(key, keyPlace(p.m.ID)), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey))))
		return err
	})
	if err != nil {
		return fmt.Errorf("record the installed machine: %w", err)
	}
	s.notify(p.m.ID)
	// The plan names the interface that holds the address, a bridge over
	// the card where the system set one up, as Proxmox does.
	for _, i := range f.Network.Interfaces {
		if i.Name != p.card.Name && slices.Contains(i.Addresses, p.n.Address.String()) {
			return s.addresses.Follow(ctx, p.person, p.m.ID, p.card.Name, i.Name)
		}
	}
	return nil
}

// installedScript prints what the check of an installation compares: the
// disk holding the root file system, with its serial number and size, and
// the addresses on each interface, by its MAC address. A bridge over the
// card, as Proxmox sets up, has the card's MAC address.
const installedScript = `set -eu
source=$(findmnt -no SOURCE /)
disk=$(lsblk -nsro NAME,TYPE "$source" | awk '$2 == "disk" {print $1; exit}')
printf 'disk %s %s %s\n' "$disk" "$(lsblk -dnro SERIAL "/dev/$disk" | tr -d ' ')" "$(lsblk -dbnro SIZE "/dev/$disk")"
for path in /sys/class/net/*; do
	printf 'card %s %s\n' "$(cat "$path/address")" "$(ip -o -4 address show dev "${path##*/}" | awk '{print $4}' | tr '\n' ' ')"
done
`

// Check confirms the installation: Lanvoy's own account with sudo, the
// emergency account with the company's keys, the system on the chosen disk,
// and the address on the chosen card.
func (st *installStep) Check(ctx context.Context) error {
	m, err := st.s.Machine(ctx, st.p.m.ID)
	if err != nil {
		return err
	}
	if !m.OSReached || m.State != Built {
		return fmt.Errorf("%s is not recorded as built", st.name)
	}
	if _, err := st.s.runAsLanvoy(ctx, m, sudoCheck, nil); err != nil {
		return fmt.Errorf("Lanvoy's own account on %s cannot use sudo: %w", st.name, err) //nolint:staticcheck // Lanvoy is a name.
	}
	emergency := &emergencyStep{s: st.s, m: m, keys: st.p.keys}
	if err := emergency.Check(ctx); err != nil {
		return err
	}
	out, err := st.s.runAsLanvoy(ctx, m, installedScript, nil)
	if err != nil {
		return fmt.Errorf("read where %s is installed: %w", st.name, err)
	}
	var onDisk, onCard bool
	lines := bufio.NewScanner(bytes.NewReader(out))
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		switch {
		case len(fields) >= 2 && fields[0] == "disk":
			d := boot.Disk{Name: fields[1]}
			if len(fields) == 4 {
				d.SerialNumber = fields[2]
				d.SizeBytes, _ = strconv.ParseInt(fields[3], 10, 64)
			} else if len(fields) == 3 {
				d.SizeBytes, _ = strconv.ParseInt(fields[2], 10, 64)
			}
			onDisk = sameDisk(d, st.p.disk)
		case len(fields) >= 2 && fields[0] == "card" && fields[1] == st.p.card.MAC:
			for _, a := range fields[2:] {
				onCard = onCard || a == st.p.n.Address.String()
			}
		}
	}
	switch {
	case !onDisk:
		return fmt.Errorf("%s does not run from its disk %s", st.name, inspectedDisk(st.p.disk))
	case !onCard:
		return fmt.Errorf("%s does not hold %s on its card %s", st.name, st.p.n.Address, st.p.card.MAC)
	}
	return nil
}

// builtStep runs a step on the machine as its installation recorded it,
// which the preview cannot know yet.
type builtStep struct {
	s     *Service
	id    int64
	name  string
	build func(Machine) (changes.Step, error)
}

func (st *builtStep) Name() string { return st.name }

// Effects: it acts on a system the installation has just made, so nothing
// of before is lost.
func (st *builtStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

// step builds the step on the machine as it is now; nil when nothing is
// owed.
func (st *builtStep) step(ctx context.Context) (changes.Step, error) {
	m, err := st.s.Machine(ctx, st.id)
	if err != nil {
		return nil, err
	}
	if !m.OSReached {
		return nil, fmt.Errorf("%s has no installed system yet", m.HostName)
	}
	return st.build(m)
}

func (st *builtStep) Done(ctx context.Context) (bool, error) {
	step, err := st.step(ctx)
	if err != nil || step == nil {
		return step == nil && err == nil, err
	}
	return step.Done(ctx)
}

func (st *builtStep) Do(ctx context.Context) error {
	step, err := st.step(ctx)
	if err != nil || step == nil {
		return err
	}
	return step.Do(ctx)
}

func (st *builtStep) Check(ctx context.Context) error {
	step, err := st.step(ctx)
	if err != nil || step == nil {
		return err
	}
	return step.Check(ctx)
}

// holdConsole opens a machine's console, where it is offered, for as long
// as Lanvoy needs it, and keeps its last lines; tail returns them, or why
// there are none. While it holds the console, opening it names what holds
// it.
func (s *Service) holdConsole(ctx context.Context, m Machine, what string) (tail func() string, stop func()) {
	if m.Management.Console == nil || m.Management.Console.Note != "" {
		note := "its management interface has not said"
		if m.Management.Console != nil {
			note = m.Management.Console.Note
		}
		return func() string {
			return fmt.Sprintf("The console's last output is not at hand: %s offers no console, since %s.", m.HostName, note)
		}, func() {}
	}
	lines := &consoleTail{}
	s.consoleHolders.Store(m.ID, what)
	console, err := s.openConsole(context.WithoutCancel(ctx), m.ID)
	if err != nil {
		s.consoleHolders.Delete(m.ID)
		return func() string { return "The console's last output is not at hand: " + err.Error() + "." }, func() {}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		for {
			n, err := console.Read(buf)
			lines.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}()
	return func() string {
			return "The console's last output:\n" + lines.String()
		}, func() {
			_ = console.Close()
			<-done
			s.consoleHolders.Delete(m.ID)
		}
}

// consoleTail keeps the last lines a console printed, as text: without the
// terminal's control sequences.
type consoleTail struct {
	mu      sync.Mutex
	lines   []string
	partial string
}

var controlSequence = regexp.MustCompile(`\x1b(\[[0-9;?=]*[ -/]*[@-~]|[@-Z\\-_]|\][^\x07]*\x07)|[\x00-\x08\x0b-\x1f\x7f]`)

func (c *consoleTail) Write(b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	text := c.partial + strings.ReplaceAll(string(b), "\r", "\n")
	parts := strings.Split(text, "\n")
	c.partial = parts[len(parts)-1]
	for _, p := range parts[:len(parts)-1] {
		if line := strings.TrimRight(controlSequence.ReplaceAllString(p, ""), " "); line != "" {
			c.lines = append(c.lines, line)
		}
	}
	if len(c.lines) > consoleLines {
		c.lines = c.lines[len(c.lines)-consoleLines:]
	}
}

func (c *consoleTail) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	lines := append([]string{}, c.lines...)
	if last := strings.TrimSpace(controlSequence.ReplaceAllString(c.partial, "")); last != "" {
		lines = append(lines, last)
	}
	if len(lines) == 0 {
		return "(nothing)"
	}
	return strings.Join(lines, "\n")
}
