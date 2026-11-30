package machines

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/boot"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/media"
)

// InspectKind starts a machine from Lanvoy's boot image as virtual media and
// reads its hardware, network cards and disks, as
// design/features/bare-metal.md describes.
const InspectKind = "inspect-machine"

// bootImageTimeout bounds a start from the boot image until Lanvoy reaches
// it: the firmware's own checks, then the image's start.
const bootImageTimeout = 15 * time.Minute

// InspectParameters name the machine, and the address its boot image takes:
// one the plan offers in the chosen subnet.
type InspectParameters struct {
	Machine int64      `json:"machine"`
	Subnet  int64      `json:"subnet"`
	Address netip.Addr `json:"address"`
}

// Inspection is what Lanvoy's boot image last read of a machine, and when.
type Inspection struct {
	At     time.Time
	Report boot.Report
}

// UseMedia has the service serve copies of images through m, to the
// management interfaces that fetch them. Set it before the service is used.
func (s *Service) UseMedia(m *media.Server) {
	s.media = m
}

// UseBootImage has the service start machines from the boot image at path,
// in place of the one Lanvoy's package installs. Set it before the service
// is used.
func (s *Service) UseBootImage(path string) {
	s.bootImage = path
}

// InspectParametersFor gives a machine's boot image the next free address of
// subnet, which the plan offers.
func (s *Service) InspectParametersFor(ctx context.Context, machine, subnet int64) (InspectParameters, error) {
	if s.addresses == nil {
		return InspectParameters{}, errors.New("this Lanvoy keeps no address plan")
	}
	address, err := s.addresses.Offer(ctx, subnet)
	if err != nil {
		return InspectParameters{}, err
	}
	return InspectParameters{Machine: machine, Subnet: subnet, Address: address}, nil
}

func (s *Service) inspectAction(raw json.RawMessage) (changes.Action, error) {
	var p InspectParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Machine == 0 || p.Subnet == 0 || !p.Address.IsValid() {
		return nil, errors.New("inspecting a machine needs the machine, a subnet and the address its boot image takes there")
	}
	return &inspect{s: s, p: p}, nil
}

type inspect struct {
	s *Service
	p InspectParameters
}

func (a *inspect) Targets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *inspect) Access() bool { return false }

func (a *inspect) Steps(ctx context.Context) ([]changes.Step, error) {
	m, err := a.s.startable(ctx, a.p.Machine)
	if err != nil {
		return nil, err
	}
	n, err := a.s.bootNetwork(ctx, m, a.p.Subnet, a.p.Address, "")
	if err != nil {
		return nil, err
	}
	steps, err := a.s.offSteps(ctx, m)
	if err != nil {
		return nil, err
	}
	return append(steps, &inspectStep{s: a.s, m: m, n: n}), nil
}

// startable returns a machine Lanvoy can start from an image of its own:
// through a Redfish interface that answers and offers a CD as virtual media.
func (s *Service) startable(ctx context.Context, id int64) (Machine, error) {
	m, err := s.switchable(ctx, id)
	if err != nil {
		return Machine{}, err
	}
	i := m.Management
	switch {
	case s.media == nil:
		return Machine{}, errors.New("this Lanvoy serves no media to management interfaces")
	case i.Protocol != Redfish:
		return Machine{}, fmt.Errorf("%s's management interface speaks IPMI, which installs nothing; connect it over Redfish", m.HostName)
	case i.VirtualMedia == nil:
		return Machine{}, fmt.Errorf("%s's management interface has not been read in full yet; try again after its next full read", m.HostName)
	case !*i.VirtualMedia:
		return Machine{}, fmt.Errorf("%s's management interface offers no CD as virtual media, which some vendors sell as a license", m.HostName)
	}
	return m, nil
}

// bootNetwork is the network a machine's boot image comes up on: its
// address in a subnet of the plan, the gateway it probes, and Lanvoy's own
// address on the route to it.
type bootNetwork struct {
	Address netip.Prefix
	Gateway netip.Addr
	Lanvoy  netip.Addr
	Subnet  SubnetFacts
}

// bootNetwork checks that address is one of subnet's that the machine may
// take, on its card iface where it keeps it, and that the machine reaches
// Lanvoy from there.
func (s *Service) bootNetwork(ctx context.Context, m Machine, subnet int64, address netip.Addr, iface string) (bootNetwork, error) {
	if s.addresses == nil {
		return bootNetwork{}, errors.New("this Lanvoy keeps no address plan")
	}
	facts, err := s.addresses.SubnetFor(ctx, subnet)
	if err != nil {
		return bootNetwork{}, err
	}
	if !facts.Network.Contains(address) {
		return bootNetwork{}, fmt.Errorf("%s lies outside %s", address, facts.Network)
	}
	if facts.VLAN != 0 {
		return bootNetwork{}, fmt.Errorf("%s is VLAN %d's; Lanvoy's boot image takes untagged addresses alone", facts.Network, facts.VLAN)
	}
	if err := s.addresses.Usable(ctx, address, m.ID, iface); err != nil {
		return bootNetwork{}, err
	}
	lanvoy, err := media.LocalAddress(address)
	if err != nil {
		return bootNetwork{}, err
	}
	if !facts.Gateway.IsValid() && !facts.Network.Contains(lanvoy) {
		return bootNetwork{}, fmt.Errorf("%s has no gateway in the plan, and Lanvoy, at %s, is outside it", facts.Network, lanvoy)
	}
	return bootNetwork{Address: netip.PrefixFrom(address, facts.Network.Bits()), Gateway: facts.Gateway, Lanvoy: lanvoy, Subnet: facts}, nil
}

// offSteps switch a machine off before it starts from an image of Lanvoy's:
// cleanly through its operating system where Lanvoy acts on it, otherwise by
// cutting the power. A machine that is off needs none.
func (s *Service) offSteps(ctx context.Context, m Machine) ([]changes.Step, error) {
	power, err := s.power(ctx, m)
	if err != nil {
		return nil, err
	}
	switch {
	case power == management.PowerOff:
		return nil, nil
	case throughOS(m):
		return []changes.Step{&shutDownStep{s: s, m: m, throughOS: true}}, nil
	}
	return []changes.Step{&forceOffStep{s: s, m: m}}, nil
}

// inspectStep starts a machine from the boot image, reads it, and records
// what it read.
type inspectStep struct {
	s     *Service
	m     Machine
	n     bootNetwork
	began time.Time
}

func (st *inspectStep) Name() string {
	return fmt.Sprintf("Start %s from Lanvoy's boot image as virtual media, at %s, read its hardware, network cards and disks, and switch it off",
		st.m.HostName, st.n.Address)
}

// Effects: the boot image runs from memory and writes nothing to the disks.
func (st *inspectStep) Effects() changes.Effects {
	return changes.Effects{Undoable: true}
}

// Done: an inspection is done only by inspecting.
func (st *inspectStep) Done(context.Context) (bool, error) { return false, nil }

func (st *inspectStep) Do(ctx context.Context) error {
	st.began = st.s.now()
	report, err := st.s.runBootImage(ctx, st.m, st.n)
	if err != nil {
		return err
	}
	return st.s.recordInspection(ctx, st.m.ID, report)
}

func (st *inspectStep) Check(ctx context.Context) error {
	found, err := st.s.Inspection(ctx, st.m.ID)
	if err != nil {
		return err
	}
	if found == nil || found.At.Before(st.began) {
		return fmt.Errorf("no inspection of %s is recorded", st.m.HostName)
	}
	return st.s.settlePower(ctx, st.m)
}

// Inspection returns what the boot image last read of a machine, or nil.
func (s *Service) Inspection(ctx context.Context, machine int64) (*Inspection, error) {
	var i Inspection
	err := s.db.QueryRow(ctx, "SELECT inspected_at, report FROM live.inspections WHERE machine_id = $1", machine).Scan(&i.At, &i.Report)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the inspection: %w", err)
	}
	return &i, nil
}

func (s *Service) recordInspection(ctx context.Context, machine int64, report boot.Report) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO live.inspections (machine_id, inspected_at, report) VALUES ($1, $2, $3)
		ON CONFLICT (machine_id) DO UPDATE SET inspected_at = EXCLUDED.inspected_at, report = EXCLUDED.report`,
		machine, s.now(), report)
	if err != nil {
		return fmt.Errorf("record the inspection: %w", err)
	}
	s.notify(machine)
	return nil
}

// runBootImage starts a machine from a copy of the boot image, filled in for
// this one use, waits until it answers, and returns what it read. Whatever
// happens, the machine ends switched off, its CD empty, and the copy gone.
func (s *Service) runBootImage(ctx context.Context, m Machine, n bootNetwork) (boot.Report, error) {
	ctx, cancel := context.WithTimeout(ctx, s.bootTimeout)
	defer cancel()
	hostKey, err := boot.NewHostKey()
	if err != nil {
		return boot.Report{}, err
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return boot.Report{}, err
	}
	lanvoyKey, err := ssh.NewPublicKey(public)
	if err != nil {
		return boot.Report{}, err
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		return boot.Report{}, err
	}
	signer, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		return boot.Report{}, err
	}

	c, err := s.media.NewCopy("lanvoy-boot.img")
	if err != nil {
		return boot.Report{}, err
	}
	defer func() { _ = s.media.Remove(c) }()
	if err := boot.Write(s.bootImage, c.File, boot.Settings{
		Address: n.Address, Gateway: n.Gateway, Lanvoy: n.Lanvoy, HostKey: hostKey, AuthorizedKey: lanvoyKey,
	}); err != nil {
		return boot.Report{}, err
	}
	client, err := s.dialInterface(ctx, m.Management)
	if err != nil {
		return boot.Report{}, err
	}
	defer client.Close()
	address, err := s.offerTo(ctx, m.Management, c)
	if err != nil {
		return boot.Report{}, err
	}
	defer func() { s.endStart(ctx, m, client) }()

	if err := client.InsertCD(ctx, address); err != nil {
		return boot.Report{}, err
	}
	if err := client.BootOnceFromCD(ctx); err != nil {
		return boot.Report{}, err
	}
	if err := client.Switch(ctx, powerUp); err != nil {
		return boot.Report{}, err
	}
	report, err := boot.Reach(ctx, s.dialer, n.Address.Addr().String(), signer.PublicKey(), pem.EncodeToMemory(block))
	if err != nil {
		return boot.Report{}, s.unfetched(c, m, err)
	}
	if !sameSystem(report.UUID, m.Management.UUID) {
		return boot.Report{}, fmt.Errorf("the boot image at %s reads system UUID %s, not %s's %s: another machine started from it",
			n.Address.Addr(), report.UUID, m.HostName, m.Management.UUID)
	}
	return report, nil
}

// offerTo offers a copy to a management interface's own address, and
// returns the address it fetches the copy from.
func (s *Service) offerTo(ctx context.Context, i *ManagementInterface, c media.Copy) (string, error) {
	host := i.Address
	if h, _, err := net.SplitHostPort(i.Address); err == nil {
		host = h
	}
	to, err := netip.ParseAddr(host)
	if err != nil {
		found, lookupErr := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if lookupErr != nil || len(found) == 0 {
			return "", fmt.Errorf("find the address of the management interface %s: %w", host, errors.Join(lookupErr, err))
		}
		to = found[0]
	}
	return s.media.Offer(c, to)
}

// unfetched explains a start that never answered, where the interface asked
// for the copy from another address than its own.
func (s *Service) unfetched(c media.Copy, m Machine, err error) error {
	if refused := s.media.Refused(c); len(refused) > 0 {
		return fmt.Errorf("%w; the copy was asked for from %s, which is not %s's management interface, so it was refused",
			err, strings.Join(slices.Compact(refused), ", "), m.HostName)
	}
	return err
}

// endStart switches a machine that ran from an image of Lanvoy's off and
// empties its CD, beyond the change's own end.
func (s *Service) endStart(ctx context.Context, m Machine, client managementClient) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.powerTimeout)
	defer cancel()
	_ = client.Switch(ctx, forceOff)
	_ = s.waitFor(ctx, s.powerIs(m, management.PowerOff), func() error { return nil })
	_ = client.EjectCD(ctx)
}

// sameSystem reports whether two system UUIDs name one machine, in any of
// the byte orders interfaces and firmware write them in.
func sameSystem(a, b string) bool {
	return a != "" && slices.Contains(uuidSpellings(strings.ToLower(b)), strings.ToLower(a))
}
