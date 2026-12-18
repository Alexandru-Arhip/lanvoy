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
	"math"
	"net/netip"
	"os"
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
	"github.com/Alexandru-Arhip/lanvoy/internal/names"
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
// a disk the machine's last inspection found, mirrored onto a second one for
// Proxmox when Mirror names it, with a name and an address the
// plan offers in a subnet, and, for Proxmox, the repository the company
// chooses. RequestedBy is the person who asks, whom the plan's history
// names. Stick is the USB stick waiting on the machine the installer goes
// over, with the address it carries; zero over Redfish.
type InstallParameters struct {
	Machine     int64      `json:"machine"`
	Release     string     `json:"release"`
	Disk        string     `json:"disk"`
	Mirror      string     `json:"mirror,omitempty"`
	Name        string     `json:"name"`
	Subnet      int64      `json:"subnet"`
	Address     netip.Addr `json:"address"`
	Repository  string     `json:"repository,omitempty"`
	RequestedBy int64      `json:"requestedBy,omitempty"`
	Stick       int64      `json:"stick,omitempty"`
}

// Images gives the catalog's images, checked against their publishers'
// signatures before each use, their sizes unchecked, and the company's
// proxy.
type Images interface {
	Path(ctx context.Context, id string) (string, error)
	Size(ctx context.Context, id string) (int64, error)
	Proxy(ctx context.Context) (string, error)
	// Ready returns an image as Path does, with the checksum its publisher
	// lists for it.
	Ready(ctx context.Context, id string) (catalog.Ready, error)
}

// copyRoom is what a copy of an installer adds to its image, at most: its
// answer, and the session that carries it.
const copyRoom = 16 << 20

// offersVirtualMedia reports whether Lanvoy starts a machine from its images
// as virtual media: through a Redfish interface whose last full read found
// a CD.
func (s *Service) offersVirtualMedia(m Machine) bool {
	i := m.Management
	return s.media != nil && i != nil && i.Protocol == Redfish && i.VirtualMedia != nil && *i.VirtualMedia
}

// UseImages has installations take their images from images. Set it before
// the service is used.
func (s *Service) UseImages(images Images) {
	s.images = images
}

// InstallParametersFor gives an installation the next free address of
// subnet, which the plan offers, for person, who asks. On a machine without
// virtual media, where a USB stick waits, the installation goes over the
// stick, at the address it carries.
func (s *Service) InstallParametersFor(ctx context.Context, machine, person int64, release, disk, mirror, name string, subnet int64, repository string) (InstallParameters, error) {
	if s.addresses == nil {
		return InstallParameters{}, errors.New("this Lanvoy keeps no address plan")
	}
	m, err := s.Machine(ctx, machine)
	if err != nil {
		return InstallParameters{}, err
	}
	if !s.offersVirtualMedia(m) {
		k, err := s.waitingStick(ctx, machine)
		if err != nil {
			return InstallParameters{}, err
		}
		if k != nil {
			if subnet != 0 && subnet != k.Subnet {
				return InstallParameters{}, fmt.Errorf("USB stick %d, waiting on %s, carries %s, of another subnet; install in that one", k.ID, m.HostName, k.Address)
			}
			return InstallParameters{Machine: machine, Release: release, Disk: disk, Mirror: mirror, Name: name, Subnet: k.Subnet, Address: k.Address,
				Repository: repository, RequestedBy: person, Stick: k.ID}, nil
		}
	}
	address, err := s.addresses.Offer(ctx, subnet)
	if err != nil {
		return InstallParameters{}, err
	}
	return InstallParameters{Machine: machine, Release: release, Disk: disk, Mirror: mirror, Name: name, Subnet: subnet, Address: address,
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
	mirror     *boot.Disk // Proxmox's second disk; nil for none.
	card       boot.NetworkCard
	n          bootNetwork
	repository string
	keys       []string
	person     int64
	// uuid is the system UUID the installed system must read.
	uuid string
	// stick is the USB stick the installer goes over; nil over Redfish.
	stick *Stick
}

func (a *installation) Steps(ctx context.Context) ([]changes.Step, error) {
	p, err := a.plan(ctx)
	if err != nil {
		return nil, err
	}
	// A stick's boot image runs on the machine already.
	var steps []changes.Step
	if p.stick == nil {
		if steps, err = a.s.offSteps(ctx, p.m); err != nil {
			return nil, err
		}
	}
	if slices.ContainsFunc(p.disks(), func(d boot.Disk) bool { return d.Empty }) {
		steps = append(steps, &confirmEmptyStep{s: a.s, p: p})
	}
	steps = append(steps, &installStep{s: a.s, p: p, name: a.p.Name})
	// A machine a stick brought in, which no change connected, is in no
	// one's scope; the installation, approved for that, gives it to the
	// person who asks.
	var unclaimed bool
	if err := a.s.db.QueryRow(ctx, `
		SELECT connected_by IS NULL AND NOT EXISTS (SELECT FROM accounts.coverage WHERE machine_id = $1)
		FROM live.machines WHERE id = $1`, p.m.ID).Scan(&unclaimed); err != nil {
		return nil, err
	}
	if unclaimed && a.p.RequestedBy != 0 {
		person := names.Person(a.p.RequestedBy)
		steps = append(steps, &scopeStep{s: a.s, person: a.p.RequestedBy, name: person, machine: a.p.Name,
			find: func(context.Context) (int64, error) { return p.m.ID, nil }})
	}
	// What adopting a machine adds, on the machine as it is once installed.
	if a.s.terminalAuthority != nil {
		key, err := a.s.terminalAuthority(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the terminal authority: %w", err)
		}
		steps = append(steps, &builtStep{s: a.s, id: p.m.ID,
			name: fmt.Sprintf("Let %s trust Lanvoy's terminal certificates for the accounts it keeps", a.p.Name),
			build: func(_ context.Context, m Machine) (changes.Step, error) {
				return &trustStep{s: a.s, m: m, key: key}, nil
			}})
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
			name: fmt.Sprintf("Create %s's account, %s, with their keys, on %s", names.Person(account.Person), names.User(account.Person), a.p.Name),
			build: func(ctx context.Context, m Machine) (changes.Step, error) {
				return a.s.accountStep(ctx, account, m)
			}})
	}
	return steps, nil
}

// plan checks what the installation needs, from the machine's last
// inspection, the catalog and the plan.
func (a *installation) plan(ctx context.Context) (planned, error) {
	s, p := a.s, a.p
	var m Machine
	var stick *Stick
	var err error
	if p.Stick != 0 {
		if m, err = s.Machine(ctx, p.Machine); err != nil {
			return planned{}, err
		}
		k, err := s.Stick(ctx, p.Stick)
		switch {
		case err != nil:
			return planned{}, err
		case k.Machine != m.ID:
			return planned{}, fmt.Errorf("USB stick %d waits on another machine than %s", k.ID, m.HostName)
		case !k.Waiting(s.now()):
			return planned{}, fmt.Errorf("USB stick %d has ended; make another, and start %s from it", k.ID, m.HostName)
		case k.Address != p.Address || k.Subnet != p.Subnet:
			return planned{}, fmt.Errorf("USB stick %d carries %s, not %s", k.ID, k.Address, p.Address)
		}
		stick = &k
	} else if m, err = s.startable(ctx, p.Machine); err != nil {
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
	find := func(name string) (*boot.Disk, error) {
		for _, d := range inspection.Report.Disks {
			if d.Name == name {
				return &d, nil
			}
		}
		return nil, fmt.Errorf("%s's last inspection, on %s, found no disk %s", m.HostName, inspection.At.Format(time.RFC3339), name)
	}
	disk, err := find(p.Disk)
	if err != nil {
		return planned{}, err
	}
	var mirror *boot.Disk
	switch {
	case p.Mirror == "":
	case family != install.Proxmox:
		return planned{}, fmt.Errorf("%s installs on one disk; only Proxmox mirrors its system onto a second", r.Name)
	case p.Mirror == p.Disk:
		return planned{}, fmt.Errorf("the disk %s is chosen twice", p.Disk)
	default:
		if mirror, err = find(p.Mirror); err != nil {
			return planned{}, err
		}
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
	var n bootNetwork
	uuid := inspection.Report.UUID
	if stick == nil {
		n, err = s.bootNetwork(ctx, m, p.Subnet, p.Address, card.Name)
		uuid = m.Management.UUID
	} else {
		n, err = s.stickInstall(ctx, *stick, inspection.Report, r)
	}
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
	ready := planned{m: m, release: r, disk: *disk, mirror: mirror, card: *card, n: n, repository: repository, keys: keys, person: p.RequestedBy,
		uuid: uuid, stick: stick}
	// The answer the run writes, but for its keys, so what the installer
	// cannot take is refused before anyone approves erasing a disk.
	proxy, err := s.images.Proxy(ctx)
	if err != nil {
		return planned{}, err
	}
	if err := ready.answer(p.Name, installKeys{}, proxy).Check(); err != nil {
		return planned{}, err
	}
	return ready, nil
}

// disks are the disks the installation takes: its disk, then its mirror.
func (p planned) disks() []boot.Disk {
	if p.mirror == nil {
		return []boot.Disk{p.disk}
	}
	return []boot.Disk{p.disk, *p.mirror}
}

// onDisks names where the system goes: its disk, on ZFS for Proxmox, or
// both disks, as a ZFS mirror.
func (p planned) onDisks() string {
	family, _ := install.FamilyOf(p.release)
	switch {
	case p.mirror != nil:
		return fmt.Sprintf("disks %s and %s, as a ZFS mirror", inspectedDisk(p.disk), inspectedDisk(*p.mirror))
	case family == install.Proxmox:
		return fmt.Sprintf("disk %s, on ZFS", inspectedDisk(p.disk))
	}
	return "disk " + inspectedDisk(p.disk)
}

// emptyDisks names the disks chosen that the last inspection found empty.
func (p planned) emptyDisks() string {
	var names []string
	for _, d := range p.disks() {
		if d.Empty {
			names = append(names, inspectedDisk(d))
		}
	}
	if len(names) == 1 {
		return "disk " + names[0] + " is"
	}
	return "disks " + joinAnd(names) + " are"
}

// stickInstall checks that an installer goes over a stick: the machine's
// boot image started from it, the plan still holds its address for it, and
// the installer, where its image is kept, fits on it.
func (s *Service) stickInstall(ctx context.Context, k Stick, read boot.Report, r catalog.Release) (bootNetwork, error) {
	if read.Medium == nil || !read.Medium.Stick {
		return bootNetwork{}, fmt.Errorf("Lanvoy's boot image did not start from USB stick %d", k.ID) //nolint:staticcheck // Lanvoy is a name.
	}
	if size, err := s.images.Size(ctx, r.ID); err == nil && size+copyRoom > read.Medium.SizeBytes {
		return bootNetwork{}, fmt.Errorf("the stick holds %s, and the installer of %s needs %s; use a stick of at least %s",
			boot.Size(read.Medium.SizeBytes), r.Name, boot.Size(size+copyRoom), boot.Size(size+copyRoom))
	}
	held, err := s.addresses.Holds(ctx, k.Address, stickHolder(k.ID))
	if err != nil {
		return bootNetwork{}, err
	}
	if !held {
		return bootNetwork{}, fmt.Errorf("the plan no longer holds %s for USB stick %d", k.Address, k.ID)
	}
	return s.networkIn(ctx, k.Subnet, k.Address)
}

// inspectedDisk names a disk the boot image read as an engineer recognizes it.
func inspectedDisk(d boot.Disk) string {
	parts := []string{}
	if d.Model != "" {
		parts = append(parts, d.Model)
	}
	if size := sizeAndKind(d.Model, d.SizeBytes, d.Kind); size != "" {
		parts = append(parts, size)
	}
	if d.SerialNumber != "" {
		parts = append(parts, "serial number "+d.SerialNumber)
	}
	return fmt.Sprintf("%s (%s)", d.Name, strings.Join(parts, ", "))
}

// sizeAndKind writes a disk's size in gigabytes, as disks are sold, then its
// kind; the size alone is left out where the disk's model names it.
func sizeAndKind(model string, bytes int64, kind string) string {
	size := strconv.FormatFloat(float64(bytes)/1e9, 'f', 0, 64) + " GB"
	if sizeNamed(model, bytes) {
		size = ""
	}
	return strings.TrimSpace(size + " " + kind)
}

// modelSize is a size a disk's model may name, as "512GB" or "1.92 TB".
var modelSize = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?) ?([GT])B\b`)

// sizeNamed reports whether a disk's model names its size, as "PC711 NVMe
// SK hynix 512GB" does: a figure in gigabytes or terabytes within a tenth of
// what the disk holds, so a model naming another size never hides the disk's
// own.
func sizeNamed(model string, bytes int64) bool {
	for _, m := range modelSize.FindAllStringSubmatch(model, -1) {
		figure, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			continue
		}
		unit := 1e9
		if strings.EqualFold(m[2], "t") {
			unit = 1e12
		}
		if math.Abs(figure*unit-float64(bytes)) <= float64(bytes)/10 {
			return true
		}
	}
	return false
}

// sameDisk reports whether the boot image reads d as the disk chosen: by
// serial number where it has one, otherwise by its name and size.
func sameDisk(d, chosen boot.Disk) bool {
	if chosen.SerialNumber != "" {
		return d.SerialNumber == chosen.SerialNumber
	}
	return d.Name == chosen.Name && d.SizeBytes == chosen.SizeBytes
}

// disksWritten records in the machine's inspection that an installation
// writes to its disks, which then no longer count as empty: installing there
// again needs approval, whether this installation finishes or not.
func (s *Service) disksWritten(ctx context.Context, machine int64, written []boot.Disk) error {
	i, err := s.Inspection(ctx, machine)
	if err != nil || i == nil {
		return err
	}
	for n, d := range i.Report.Disks {
		if slices.ContainsFunc(written, func(w boot.Disk) bool { return sameDisk(d, w) }) {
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
	if k := st.p.stick; k != nil {
		return fmt.Sprintf("Confirm through Lanvoy's boot image, running from USB stick %d at %s, that %s's %s still empty",
			k.ID, k.Address, st.p.m.HostName, st.p.emptyDisks())
	}
	return fmt.Sprintf("Start %s from Lanvoy's boot image as virtual media, at %s, and confirm that its %s still empty",
		st.p.m.HostName, st.p.n.Address, st.p.emptyDisks())
}

func (st *confirmEmptyStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *confirmEmptyStep) Done(context.Context) (bool, error) { return false, nil }

func (st *confirmEmptyStep) Do(ctx context.Context) error {
	var report boot.Report
	var err error
	if k := st.p.stick; k != nil {
		report, err = st.s.readThroughStick(ctx, *k)
	} else {
		report, err = st.s.runBootImage(ctx, st.p.m, st.p.n)
	}
	if err != nil {
		return err
	}
	if err := st.s.recordInspection(ctx, st.p.m.ID, report); err != nil {
		return err
	}
	for _, chosen := range st.p.disks() {
		if !chosen.Empty {
			continue
		}
		i := slices.IndexFunc(report.Disks, func(d boot.Disk) bool { return sameDisk(d, chosen) })
		switch {
		case i < 0:
			return fmt.Errorf("%s's disk %s is gone; inspect it again", st.p.m.HostName, inspectedDisk(chosen))
		case !report.Disks[i].Empty:
			return fmt.Errorf("%s's disk %s is no longer empty; inspect it again and install with approval", st.p.m.HostName, inspectedDisk(report.Disks[i]))
		}
	}
	return nil
}

func (st *confirmEmptyStep) Check(ctx context.Context) error {
	if st.p.stick != nil {
		return nil
	}
	return st.s.settlePower(ctx, st.p.m)
}

// readThroughStick reads a machine again through the boot image waiting on
// it from a stick.
func (s *Service) readThroughStick(ctx context.Context, k Stick) (boot.Report, error) {
	image, err := s.dialStick(ctx, k)
	if err != nil {
		return boot.Report{}, err
	}
	defer func() { _ = image.Close() }()
	return boot.Read(ctx, image)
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
	if k := st.p.stick; k != nil {
		return fmt.Sprintf("Install %s on %s's %s, as %s at %s on %s: write its installer, from a copy of its image with "+
			"Lanvoy's answer, over USB stick %d, start it once, then wait until %s answers over SSH",
			st.p.release.Name, st.p.m.HostName, st.p.onDisks(), st.fqdn(), st.p.n.Address, st.p.card.Name, k.ID, st.name)
	}
	return fmt.Sprintf("Install %s on %s's %s, as %s at %s on %s: start its installer as virtual media, "+
		"from a copy of its image with Lanvoy's answer, then start it from its disk and wait until %s answers over SSH",
		st.p.release.Name, st.p.m.HostName, st.p.onDisks(), st.fqdn(), st.p.n.Address, st.p.card.Name, st.name)
}

// installKeys are the keys an installation makes: Lanvoy's own into the
// installed system, and the system's host key.
type installKeys struct {
	lanvoy, host             ed25519.PrivateKey
	lanvoyPublic, hostPublic ssh.PublicKey
}

func newInstallKeys() (installKeys, error) {
	_, lanvoy, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return installKeys{}, err
	}
	host, err := boot.NewHostKey()
	if err != nil {
		return installKeys{}, err
	}
	lanvoySigner, err := ssh.NewSignerFromKey(lanvoy)
	if err != nil {
		return installKeys{}, err
	}
	hostSigner, err := ssh.NewSignerFromKey(host)
	if err != nil {
		return installKeys{}, err
	}
	return installKeys{lanvoy: lanvoy, host: host, lanvoyPublic: lanvoySigner.PublicKey(), hostPublic: hostSigner.PublicKey()}, nil
}

// answer is the installation's unattended answer.
func (st *installStep) answer(keys installKeys, proxy string) install.Answer {
	return st.p.answer(st.name, keys, proxy)
}

// answer is the unattended answer of the installation planned, as name;
// before its run, which makes its keys, it carries none.
func (p planned) answer(name string, keys installKeys, proxy string) install.Answer {
	a := install.Answer{
		Release: p.release, HostName: name, Domain: p.n.Subnet.Domain,
		Address: p.n.Address, Gateway: p.n.Gateway, DNSServers: p.n.Subnet.DNSServers,
		Card:      install.Card{Name: p.card.Name, MAC: p.card.MAC},
		Disk:      install.Disk{Name: p.disk.Name, SerialNumber: p.disk.SerialNumber, SizeBytes: p.disk.SizeBytes},
		LanvoyKey: keys.lanvoyPublic, EmergencyKeys: p.keys, HostKey: keys.host,
		Repository: p.repository, Proxy: proxy, Restart: p.stick != nil, ScreenConsole: p.stick != nil,
	}
	if m := p.mirror; m != nil {
		a.Mirror = install.Disk{Name: m.Name, SerialNumber: m.SerialNumber, SizeBytes: m.SizeBytes}
	}
	return a
}

// Effects: on a disk that is not empty, the data on it is lost for good.
func (st *installStep) Effects() changes.Effects {
	var destroys []string
	for _, d := range st.p.disks() {
		if !d.Empty {
			destroys = append(destroys, fmt.Sprintf("everything on %s's disk %s", st.p.m.HostName, inspectedDisk(d)))
		}
	}
	if len(destroys) == 0 {
		return changes.Effects{Undoable: true}
	}
	return changes.Effects{Destroys: destroys}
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
	keys, err := newInstallKeys()
	if err != nil {
		return err
	}
	if p.stick != nil {
		return st.overStick(ctx, src, keys, proxy)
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
	if err := s.writeInstaller(ctx, src, c.File, st.answer(keys, proxy)); err != nil {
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
	if err := s.disksWritten(ctx, p.m.ID, p.disks()); err != nil {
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
	key := pem.EncodeToMemory(mustBlock(keys.lanvoy))
	reached, err := s.waitInstalled(limit, p.n.Address.Addr().String(), key, keys.hostPublic)
	if err != nil {
		return fmt.Errorf("%w\n%s", err, tail())
	}
	defer func() { _ = reached.Close() }()
	if err := s.recordBuilt(ctx, p, st.name, reached, key, keys.hostPublic); err != nil {
		return err
	}
	installed = true
	return nil
}

// overStick installs over the USB stick waiting on the machine: Lanvoy
// writes the installer over the stick, through the boot image running from
// memory, which then restarts into it once; the installer restarts the
// machine when done, and the stick, which no longer starts, leaves it to
// its disk. The stick is used up once Lanvoy is about to write over it, and
// then serves this installation alone, whatever happens; a run that fails
// before leaves it waiting on the machine, with its address, for another.
func (st *installStep) overStick(ctx context.Context, src string, keys installKeys, proxy string) error {
	s, p, k := st.s, st.p, *st.p.stick
	if s.media == nil {
		return errors.New("this Lanvoy keeps no room for copies of images")
	}
	c, err := s.media.NewCopy(p.release.ID + ".iso")
	if err != nil {
		return err
	}
	defer func() { _ = s.media.Remove(c) }()
	if err := s.writeInstaller(ctx, src, c.File, st.answer(keys, proxy)); err != nil {
		return err
	}
	tail, stop := s.holdConsole(ctx, p.m, fmt.Sprintf("the installation of %s as %s", p.release.Name, st.name))
	defer stop()
	image, stick, err := s.stickToWrite(ctx, k)
	if err != nil {
		return err
	}
	defer func() { _ = image.Close() }()

	if err := s.useStick(ctx, k, fmt.Sprintf("by the installation of %s as %s on %s", p.release.Name, st.name, p.m.HostName)); err != nil {
		return err
	}
	k.UsedAt = s.now()
	defer func() { _ = s.endStick(context.WithoutCancel(ctx), k, "", "") }()
	if err := s.addresses.Hand(ctx, p.person, p.n.Address.Addr(), stickHolder(k.ID), p.m.ID, p.card.Name); err != nil {
		_ = s.addresses.Release(context.WithoutCancel(ctx), p.person, p.n.Address.Addr(), stickHolder(k.ID))
		return err
	}
	installed := false
	defer func() {
		if !installed {
			_ = s.addresses.TakeBack(context.WithoutCancel(ctx), p.person, p.n.Address.Addr(), p.m.ID)
		}
	}()
	if err := s.disksWritten(ctx, p.m.ID, p.disks()); err != nil {
		return err
	}
	if err := writeOverStick(ctx, image, stick, c.File); err != nil {
		return err
	}
	limit, cancel := context.WithTimeout(ctx, s.installTimeout)
	defer cancel()
	if err := s.waitStickGone(limit, k); err != nil {
		return fmt.Errorf("%w\n%s", err, tail())
	}
	key := pem.EncodeToMemory(mustBlock(keys.lanvoy))
	reached, err := s.waitInstalled(limit, p.n.Address.Addr().String(), key, keys.hostPublic)
	if err != nil {
		return fmt.Errorf("%w\n%s", err, tail())
	}
	defer func() { _ = reached.Close() }()
	if err := s.recordBuilt(ctx, p, st.name, reached, key, keys.hostPublic); err != nil {
		return err
	}
	installed = true
	return nil
}

// stickToWrite reaches the boot image on a stick and returns it, with the
// stick as it reads it, once it still runs from that stick.
func (s *Service) stickToWrite(ctx context.Context, k Stick) (sshconn.Machine, boot.Medium, error) {
	image, err := s.dialStick(ctx, k)
	if err != nil {
		return nil, boot.Medium{}, err
	}
	read, err := boot.Read(ctx, image)
	if err == nil && (read.Medium == nil || !read.Medium.Stick) {
		err = fmt.Errorf("Lanvoy's boot image at %s no longer runs from a USB stick", k.Address) //nolint:staticcheck // Lanvoy is a name.
	}
	if err != nil {
		_ = image.Close()
		return nil, boot.Medium{}, err
	}
	return image, *read.Medium, nil
}

// writeOverStick writes the copy at path over the stick the boot image runs
// from, and restarts the machine into it once.
func writeOverStick(ctx context.Context, image sshconn.Machine, stick boot.Medium, path string) error {
	f, err := os.Open(path) //nolint:gosec // Lanvoy's own copy.
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if err := boot.WriteStick(ctx, image, stick, f, info.Size()); err != nil {
		return err
	}
	return boot.StartOnceFromStick(ctx, image, stick)
}

// waitStickGone waits until the boot image on a stick no longer answers, as
// the machine restarts into the installer, so its host key is never taken
// for another system's at the address both hold.
func (s *Service) waitStickGone(ctx context.Context, k Stick) error {
	for {
		image, err := s.dialStick(ctx, k)
		if ctx.Err() != nil {
			return fmt.Errorf("Lanvoy's boot image on USB stick %d still answers at %s: the machine did not restart into the installer", k.ID, k.Address) //nolint:staticcheck // Lanvoy is a name.
		}
		if err != nil {
			return nil
		}
		_ = image.Close()
		select {
		case <-ctx.Done():
		case <-time.After(s.installPoll):
		}
	}
}

// useStick has a stick serve one installation, which it then alone does: a
// stick past its time, or used already, fails.
func (s *Service) useStick(ctx context.Context, k Stick, detail string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		now := s.now()
		tag, err := tx.Exec(ctx, `
			UPDATE live.sticks SET used_at = $2
			WHERE id = $1 AND used_at IS NULL AND ended_at IS NULL AND expires_at > $2`, k.ID, now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("USB stick %d expired, or served another installation; make another, and start the machine from it", k.ID)
		}
		return s.stickEvent(ctx, tx, k, k.Machine, "used", detail)
	})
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
	if !sameSystem(f.SystemUUID, p.uuid) {
		return fmt.Errorf("the installed system reads system UUID %s, not %s's %s", f.SystemUUID, p.m.HostName, p.uuid)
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
	// A member that left its cluster may start again, installed anew.
	if s.flags != nil {
		_ = s.flags.Clear(ctx, leftFlag(p.m.ID))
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
if [ "$(findmnt -no FSTYPE /)" = zfs ]; then
	disks=$(lsblk -nrpo PKNAME,FSTYPE,LABEL | awk -v pool="${source%%/*}" '$2 == "zfs_member" && $3 == pool {sub("^/dev/", "", $1); print $1}' | sort -u)
else
	disks=$(lsblk -nsro NAME,TYPE "$source" | awk '$2 == "disk" {print $1; exit}')
fi
for disk in $disks; do
	printf 'disk %s %s %s\n' "$disk" "$(lsblk -dnro SERIAL "/dev/$disk" | tr -d ' ')" "$(lsblk -dbnro SIZE "/dev/$disk")"
done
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
	var runsFrom []boot.Disk
	var onCard bool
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
			runsFrom = append(runsFrom, d)
		case len(fields) >= 2 && fields[0] == "card" && fields[1] == st.p.card.MAC:
			for _, a := range fields[2:] {
				onCard = onCard || a == st.p.n.Address.String()
			}
		}
	}
	for _, chosen := range st.p.disks() {
		if !slices.ContainsFunc(runsFrom, func(d boot.Disk) bool { return sameDisk(d, chosen) }) {
			return fmt.Errorf("%s does not run from its disk %s", st.name, inspectedDisk(chosen))
		}
	}
	switch {
	case !onCard:
		return fmt.Errorf("%s does not hold %s on its card %s", st.name, st.p.n.Address, st.p.card.MAC)
	}
	return nil
}

// builtStep runs a step on the machine as its installation recorded it,
// which the preview cannot know yet. find, where set, finds the machine, as
// for a guest the change creates.
type builtStep struct {
	s    *Service
	id   int64
	find func(context.Context) (int64, error)
	name string
	// build makes the step on the machine, with the context the step runs
	// in: the change runs after the request that planned it has ended.
	build func(context.Context, Machine) (changes.Step, error)
}

func (st *builtStep) Name() string { return st.name }

// Effects: it acts on a system the installation has just made, so nothing
// of before is lost.
func (st *builtStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

// step builds the step on the machine as it is now; nil when nothing is
// owed.
func (st *builtStep) step(ctx context.Context) (changes.Step, error) {
	id := st.id
	if st.find != nil {
		var err error
		if id, err = st.find(ctx); err != nil {
			return nil, err
		}
	}
	m, err := st.s.Machine(ctx, id)
	if err != nil {
		return nil, err
	}
	if !m.OSReached {
		return nil, fmt.Errorf("%s has no installed system yet", m.HostName)
	}
	return st.build(ctx, m)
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
	if m.Management == nil {
		return func() string {
			return fmt.Sprintf("The console's last output is not at hand: %s has no management interface Lanvoy reaches.", m.HostName)
		}, func() {}
	}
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
