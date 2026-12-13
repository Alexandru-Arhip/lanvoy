package machines

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/names"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// CreateGuestKind creates a virtual machine or an LXC container on a
// cluster, as design/features/virtual-machines.md describes: from its
// system's cloud image or Proxmox's template, built, so Lanvoy operates it
// from the start.
const CreateGuestKind = "create-guest"

const (
	// guestTimeout bounds a guest's first boot: a cloud image starts in a
	// minute or two.
	guestTimeout = 10 * time.Minute

	// imageStorage is the storage on each member that holds the images
	// guests start from, and virtual machines' seeds: the one Proxmox VE's
	// installer makes, a folder on the member's own disk.
	imageStorage = "local"

	// minMemory and minDisk are the least a guest is given.
	minMemory = 256 << 20
	minDisk   = 1 << 30
)

// GuestChoice is what the engineer chooses of a new guest: its kind, qemu or
// lxc, its system, name, member, empty for the one Lanvoy suggests, its
// processors, memory and disk, in bytes, the storage for its disk, and its
// network: a bridge, and a plan subnet, whose VLAN it takes.
type GuestChoice struct {
	Kind    string
	Release string
	Name    string
	Member  string
	CPUs    int
	Memory  int64
	Disk    int64
	Storage string
	Bridge  string
	Subnet  int64
}

// CreateGuestParameters are a guest to create: the choice, with the member
// that holds it and why, and its address from the plan.
type CreateGuestParameters struct {
	Cluster     int64      `json:"cluster"`
	Kind        string     `json:"kind"`
	Release     string     `json:"release"`
	Name        string     `json:"name"`
	Member      string     `json:"member"`
	Reason      string     `json:"reason"`
	CPUs        int        `json:"cpus"`
	Memory      int64      `json:"memory"`
	Disk        int64      `json:"disk"`
	Storage     string     `json:"storage"`
	Bridge      string     `json:"bridge"`
	Subnet      int64      `json:"subnet"`
	Address     netip.Addr `json:"address"`
	RequestedBy int64      `json:"requestedBy"`
}

// imageKind is the catalog's kind of image a guest of kind starts from.
func imageKind(kind string) string {
	if kind == proxmox.Container {
		return catalog.Template
	}
	return catalog.Cloud
}

// CreateGuestParametersFor checks a choice of guest, places it on the
// member Lanvoy suggests unless one is chosen, and takes the next free
// address of its subnet.
func (s *Service) CreateGuestParametersFor(ctx context.Context, person, cluster int64, choice GuestChoice) (CreateGuestParameters, error) {
	if s.addresses == nil {
		return CreateGuestParameters{}, errors.New("this Lanvoy keeps no address plan")
	}
	p := CreateGuestParameters{
		Cluster: cluster, Kind: choice.Kind, Release: choice.Release, Name: choice.Name, CPUs: choice.CPUs, Memory: choice.Memory,
		Disk: choice.Disk, Storage: choice.Storage, Bridge: choice.Bridge, Subnet: choice.Subnet, RequestedBy: person,
	}
	if err := s.checkGuest(p); err != nil {
		return CreateGuestParameters{}, err
	}
	rooms, suggested, reason, err := s.Room(ctx, cluster, GuestNeeds{Kind: p.Kind, Memory: p.Memory, Disk: p.Disk, Storage: p.Storage, Bridge: p.Bridge})
	if err != nil {
		return CreateGuestParameters{}, err
	}
	switch {
	case choice.Member == "" && suggested == "":
		return CreateGuestParameters{}, fmt.Errorf("no member can hold %s: %s", p.Name, whyNot(rooms))
	case choice.Member == "":
		p.Member, p.Reason = suggested, "which Lanvoy suggests, with the "+reason
	default:
		i := slices.IndexFunc(rooms, func(r MemberRoom) bool { return r.Member == choice.Member })
		switch {
		case i < 0:
			return CreateGuestParameters{}, fmt.Errorf("the cluster has no member %s", choice.Member)
		case !rooms[i].Holds:
			return CreateGuestParameters{}, fmt.Errorf("%s cannot hold %s: %s", choice.Member, p.Name, rooms[i].Why)
		}
		p.Member, p.Reason = choice.Member, "which the engineer chose"
		if choice.Member != suggested {
			p.Reason += fmt.Sprintf(", where Lanvoy suggests %s, with the %s", suggested, reason)
		}
	}
	if p.Address, err = s.addresses.Offer(ctx, p.Subnet); err != nil {
		return CreateGuestParameters{}, err
	}
	return p, nil
}

// whyNot lists why each member cannot hold a guest.
func whyNot(rooms []MemberRoom) string {
	var reasons []string
	for _, r := range rooms {
		reasons = append(reasons, r.Member+": "+r.Why)
	}
	return strings.Join(reasons, "; ")
}

// checkGuest checks what a guest's parameters say alone.
func (s *Service) checkGuest(p CreateGuestParameters) error {
	r, ok := catalog.Find(s.releases, p.Release)
	switch {
	case p.Kind != proxmox.VirtualMachine && p.Kind != proxmox.Container:
		return fmt.Errorf("a guest is a virtual machine, qemu, or a container, lxc, not %q", p.Kind)
	case !ok || r.Distribution == "":
		return fmt.Errorf("the catalog has no system %q", p.Release)
	case !r.Offered(s.now()):
		return fmt.Errorf("%s left the catalog when its support ended", r.Name)
	}
	if _, ok := r.Source(imageKind(p.Kind)); !ok {
		return fmt.Errorf("%s has no %s for a %s", r.Name, imageWord(p.Kind), kindWord(p.Kind))
	}
	switch {
	case !hostNamePattern.MatchString(p.Name):
		return fmt.Errorf("%q is no host name: small letters, digits and hyphens, at most 63", p.Name)
	case p.CPUs < 1:
		return errors.New("a guest needs at least one processor")
	case p.Memory < minMemory || p.Memory%(1<<20) != 0:
		return fmt.Errorf("a guest needs at least %s of memory, in whole MiB", sizeText(minMemory))
	case p.Disk < minDisk || p.Disk%(1<<30) != 0:
		return fmt.Errorf("a guest needs a disk of at least %s, in whole GiB", sizeText(minDisk))
	case p.Kind == proxmox.VirtualMachine && p.Disk < proxmoxImportedMin:
		return fmt.Errorf("a virtual machine's disk holds its cloud image, so it needs at least %s", sizeText(proxmoxImportedMin))
	case p.Storage == "" || p.Bridge == "":
		return errors.New("a guest needs a storage for its disk and a bridge for its card")
	case p.Subnet == 0:
		return errors.New("a guest needs a subnet of the plan for its address")
	}
	return nil
}

// proxmoxImportedMin is the least a virtual machine's disk holds: the size
// Debian's and Ubuntu's cloud images give it.
const proxmoxImportedMin = 3 << 30

// imageWord names the image a guest of kind starts from.
func imageWord(kind string) string {
	if kind == proxmox.Container {
		return "template"
	}
	return "cloud image"
}

func (s *Service) createGuestAction(raw json.RawMessage) (changes.Action, error) {
	var p CreateGuestParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cluster == 0 || p.Member == "" || !p.Address.IsValid() {
		return nil, errors.New("creating a guest needs its cluster, its member and its address")
	}
	if err := s.checkGuest(p); err != nil {
		return nil, err
	}
	return &createGuest{s: s, p: p}, nil
}

type createGuest struct {
	s *Service
	p CreateGuestParameters
}

// Targets: the cluster, so its reads take the new guest as Lanvoy's own.
func (a *createGuest) Targets() []string { return []string{clusterTarget(a.p.Cluster)} }

func (a *createGuest) Access() bool { return false }

// guestPlan is what the steps of a new guest share.
type guestPlan struct {
	s       *Service
	p       CreateGuestParameters
	cluster string
	release catalog.Release
	image   string // The catalog's ID of its image.
	member  memberRef
	subnet  SubnetFacts
	keys    []string // The company's emergency keys.
	// original is the guest a clone copies, which it takes a new identity
	// from; nil for a guest created from its image.
	original *Machine
}

func (g *guestPlan) kindName() string { return kindWord(g.p.Kind) }

func (g *guestPlan) prefix() netip.Prefix {
	return netip.PrefixFrom(g.p.Address, g.subnet.Network.Bits())
}

func (a *createGuest) Steps(ctx context.Context) ([]changes.Step, error) {
	s, p := a.s, a.p
	c, err := s.operableCluster(ctx, p.Cluster)
	if err != nil {
		return nil, err
	}
	r, _ := catalog.Find(s.releases, p.Release)
	i := slices.IndexFunc(c.Status.Members, func(m MemberStatus) bool { return m.Name == p.Member })
	if i < 0 {
		return nil, fmt.Errorf("the cluster %s has no member %s", c.Name, p.Member)
	}
	member := c.Status.Members[i]
	if member.Machine == 0 {
		return nil, fmt.Errorf("Lanvoy does not reach %s's system, which creating a guest needs", p.Member) //nolint:staticcheck // Lanvoy is a name.
	}
	m, err := s.Machine(ctx, member.Machine)
	if err != nil {
		return nil, err
	}
	if !m.OSReached || !m.Reachable {
		return nil, fmt.Errorf("Lanvoy does not reach %s's system, which creating a guest needs", p.Member) //nolint:staticcheck // Lanvoy is a name.
	}
	// A guest of that name at the address the plan gave this one is this
	// change's own, created by an earlier attempt.
	if taken, err := s.guestNamed(ctx, p.Cluster, p.Name); err != nil {
		return nil, err
	} else if taken != 0 {
		if held, err := s.Machine(ctx, taken); err != nil || held.Address != p.Address.String() {
			return nil, fmt.Errorf("the cluster %s already has a guest called %s", c.Name, p.Name)
		}
	}
	subnet, err := s.addresses.SubnetFor(ctx, p.Subnet)
	if err != nil {
		return nil, err
	}
	if !subnet.Network.Contains(p.Address) {
		return nil, fmt.Errorf("%s is not in the subnet %s", p.Address, subnet.Network)
	}
	keys, err := s.EmergencyKeys(ctx)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, errors.New("the company's emergency keys must be registered before Lanvoy creates a guest")
	}
	g := &guestPlan{s: s, p: p, cluster: c.Name, release: r, image: catalog.ImageID(r.ID, imageKind(p.Kind)),
		member: memberRef{id: m.ID, name: p.Member}, subnet: subnet, keys: keys}
	steps := []changes.Step{
		&allowContentStep{s: s, cluster: p.Cluster, storage: imageStorage, content: g.content()},
		&guestImageStep{g: g},
		&createGuestStep{g: g},
	}
	rest, err := g.buildSteps(ctx)
	if err != nil {
		return nil, err
	}
	return append(steps, rest...), nil
}

// buildSteps are the steps that build a guest once it exists: its first
// start with its seed or setup, the seed taken away, the emergency account,
// the terminal's trust and the engineers' accounts, then a read of its
// cluster.
func (g *guestPlan) buildSteps(ctx context.Context) ([]changes.Step, error) {
	s, p := g.s, g.p
	steps := []changes.Step{&buildGuestStep{g: g}}
	if p.Kind == proxmox.VirtualMachine {
		steps = append(steps, &seedGoneStep{g: g})
	}
	find := func(ctx context.Context) (int64, error) {
		id, err := s.guestNamed(ctx, p.Cluster, p.Name)
		if err == nil && id == 0 {
			err = fmt.Errorf("%s is not recorded as a guest of the cluster %s", p.Name, g.cluster)
		}
		return id, err
	}
	keys := g.keys
	steps = append(steps, &builtStep{s: s, find: find,
		name: fmt.Sprintf("Add the company's %d emergency %s to the account %s, with administrator rights, on %s", len(keys), plural(len(keys), "key", "keys"), EmergencyAccount, p.Name),
		build: func(_ context.Context, m Machine) (changes.Step, error) {
			return &emergencyStep{s: s, m: m, keys: keys}, nil
		}})
	if s.terminalAuthority != nil {
		key, err := s.terminalAuthority(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the terminal authority: %w", err)
		}
		steps = append(steps, &builtStep{s: s, find: find,
			name:  fmt.Sprintf("Let %s trust Lanvoy's terminal certificates for the accounts it keeps", p.Name),
			build: func(_ context.Context, m Machine) (changes.Step, error) { return &trustStep{s: s, m: m, key: key}, nil }})
	}
	accounts, err := s.clusterAccounts(ctx, p.Cluster)
	if err != nil {
		return nil, err
	}
	verb := "Create"
	if g.original != nil {
		// The copy holds the original's accounts already.
		verb = "Keep"
	}
	for _, account := range accounts {
		steps = append(steps, &builtStep{s: s, find: find,
			name: fmt.Sprintf("%s %s's account, %s, with their keys, on %s", verb, names.Person(account.Person), names.User(account.Person), p.Name),
			build: func(ctx context.Context, m Machine) (changes.Step, error) {
				return s.accountStep(ctx, account, m)
			}})
	}
	return append(steps, &readClusterStep{s: s, cluster: p.Cluster, name: g.cluster}), nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// guestNamed returns the machine of the cluster's guest called name; zero
// for none.
func (s *Service) guestNamed(ctx context.Context, cluster int64, name string) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, `
		SELECT id FROM live.machines
		WHERE cluster_id = $1 AND guest_id IS NOT NULL AND gone_at IS NULL AND (guest->>'name' = $2 OR host_name = $2)
		ORDER BY id LIMIT 1`, cluster, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// clusterAccounts returns the accounts of the people whose whole or guests
// scopes on a cluster cover its guests, and who are not disabled: a new
// guest's, as adopting a machine puts them in place.
func (s *Service) clusterAccounts(ctx context.Context, cluster int64) ([]MachineAccount, error) {
	rows, err := s.db.Query(ctx, `
		SELECT a.person_id, a.username,
		       coalesce((SELECT array_agg(k.line ORDER BY k.added_at, k.fingerprint) FROM accounts.ssh_keys k WHERE k.person_id = a.person_id), '{}')
		FROM accounts.accounts a
		WHERE EXISTS (SELECT FROM accounts.scopes sc WHERE sc.person_id = a.person_id AND sc.cluster_id = $1 AND sc.level IN ('whole', 'guests'))
		  AND a.disabled_at IS NULL
		ORDER BY a.username`, cluster)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (MachineAccount, error) {
		a := MachineAccount{Active: true}
		err := row.Scan(&a.Person, &a.Username, &a.Keys)
		return a, err
	})
}

// allowContentStep lets a storage hold a kind of content beside what it
// holds, for every member.
type allowContentStep struct {
	s       *Service
	cluster int64
	storage string
	content string
}

func (st *allowContentStep) what() string {
	if st.content == "vztmpl" {
		return "container templates"
	}
	return "disk images to import"
}

func (st *allowContentStep) Name() string {
	return fmt.Sprintf("Let the storage %s hold %s, beside what it holds, unless it does already", st.storage, st.what())
}

func (st *allowContentStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *allowContentStep) held(ctx context.Context) ([]string, error) {
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	return client.StorageContent(ctx, st.storage)
}

func (st *allowContentStep) Done(ctx context.Context) (bool, error) {
	content, err := st.held(ctx)
	return slices.Contains(content, st.content), err
}

func (st *allowContentStep) Do(ctx context.Context) error {
	content, err := st.held(ctx)
	if err != nil {
		return err
	}
	client, err := st.s.clusterClient(ctx, st.cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	return client.SetStorageContent(ctx, st.storage, append(content, st.content))
}

func (st *allowContentStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the storage %s does not hold %s", st.storage, st.what())
	}
	return err
}

// guestImageStep has the member fetch the guest's image from Lanvoy, checked
// against the checksum its publisher lists, into its image storage, where it
// stays for the next guest. Its name there holds the start of its checksum,
// so a newer build is a file of its own.
type guestImageStep struct {
	g *guestPlan
}

// content is the kind of content the guest's image is in its storage.
func (g *guestPlan) content() string {
	if g.p.Kind == proxmox.Container {
		return "vztmpl"
	}
	return "import"
}

// volume names the image's file on the member, from its checksum, and its
// volume there.
func (g *guestPlan) volume(ready catalog.Ready) (string, string) {
	extension := ".qcow2"
	if g.p.Kind == proxmox.Container {
		extension = ".tar.zst"
	}
	file := "lanvoy-" + g.image + "-" + ready.Checksum[:16] + extension
	return file, imageStorage + ":" + g.content() + "/" + file
}

func (st *guestImageStep) Name() string {
	g := st.g
	return fmt.Sprintf("Have %s fetch %s's %s from Lanvoy into its storage %s, checked against the checksum %s, unless it holds it already",
		g.p.Member, g.release.Name, imageWord(g.p.Kind), imageStorage, publisherWord(g.p.Kind, g.p.Release))
}

// publisherWord says who lists the checksum of a guest's image: Proxmox, in
// its signed index of templates, for a container; Debian, unsigned, for its
// cloud images; Ubuntu, signed, for its own.
func publisherWord(kind, release string) string {
	switch {
	case kind == proxmox.Container:
		return "Proxmox signs"
	case strings.HasPrefix(release, "debian"):
		return "Debian lists"
	}
	return "Ubuntu signs"
}

func (st *guestImageStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *guestImageStep) ready(ctx context.Context) (catalog.Ready, error) {
	if st.g.s.images == nil {
		return catalog.Ready{}, errors.New("this Lanvoy keeps no catalog of images")
	}
	ready, err := st.g.s.images.Ready(ctx, st.g.image)
	if err == nil && len(ready.Checksum) < 16 {
		err = fmt.Errorf("%s's %s has no checksum to check it against", st.g.release.Name, imageWord(st.g.p.Kind))
	}
	return ready, err
}

func (st *guestImageStep) held(ctx context.Context, volid string) (bool, error) {
	client, err := st.g.s.clusterClient(ctx, st.g.p.Cluster)
	if err != nil {
		return false, err
	}
	defer client.Close()
	volumes, err := client.Volumes(ctx, st.g.p.Member, imageStorage, st.g.content())
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(volumes, func(v proxmox.Volume) bool { return v.ID == volid }), nil
}

func (st *guestImageStep) Done(ctx context.Context) (bool, error) {
	ready, err := st.ready(ctx)
	if err != nil {
		return false, err
	}
	_, volid := st.g.volume(ready)
	return st.held(ctx, volid)
}

func (st *guestImageStep) Do(ctx context.Context) error {
	s, g := st.g.s, st.g
	ready, err := st.ready(ctx)
	if err != nil {
		return err
	}
	file, _ := g.volume(ready)
	if s.media == nil {
		return errors.New("this Lanvoy serves no images to machines")
	}
	c, err := s.media.NewCopy(file)
	if err != nil {
		return err
	}
	defer func() { _ = s.media.Remove(c) }()
	if err := linkOrCopy(ready.Path, c.File); err != nil {
		return err
	}
	m, err := s.Machine(ctx, g.member.id)
	if err != nil {
		return err
	}
	to, err := netip.ParseAddr(m.Address)
	if err != nil {
		return fmt.Errorf("%s has no address to serve the image to: %w", g.p.Member, err)
	}
	address, err := s.media.Offer(c, to)
	if err != nil {
		return err
	}
	client, err := s.clusterClient(ctx, g.p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	err = client.DownloadURL(ctx, g.p.Member, imageStorage, proxmox.Download{
		URL: address, Content: g.content(), Filename: file, Algorithm: ready.Algorithm, Checksum: ready.Checksum,
	})
	if err != nil {
		if refused := s.media.Refused(c); len(refused) > 0 {
			return fmt.Errorf("%w; Lanvoy refused the image to %s, since it serves it to %s alone", err, strings.Join(refused, ", "), to)
		}
		return err
	}
	return nil
}

func (st *guestImageStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s does not hold %s's %s", st.g.p.Member, st.g.release.Name, imageWord(st.g.p.Kind))
	}
	return err
}

// linkOrCopy makes dst a copy of src: a hard link where both are on one file
// system, since an image is large, and else a copy.
func linkOrCopy(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src) //nolint:gosec // The catalog's own image.
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // The media server's own copy.
	if err != nil {
		return err
	}
	if _, err := out.ReadFrom(in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// holder names the plan's hold on a new guest's address until the guest is
// recorded.
func (g *guestPlan) holder() string {
	return fmt.Sprintf("guest %s of cluster %s", g.p.Name, g.cluster)
}

// createGuestStep creates the guest from its image, stopped: a virtual
// machine with its disk imported from the cloud image, grown to its size,
// and a serial port; a container from its template, unprivileged, with its
// address. It records the guest at once, so the cluster's reads find it
// Lanvoy's.
type createGuestStep struct {
	g *guestPlan
}

func (st *createGuestStep) Name() string {
	g := st.g
	vlan := ""
	if g.subnet.VLAN != 0 {
		vlan = fmt.Sprintf(" in VLAN %d", g.subnet.VLAN)
	}
	what := fmt.Sprintf("Create the %s %s on %s, %s: %d %s, %s of memory, a %s disk on %s from %s's %s, and a card on %s%s for %s",
		g.kindName(), g.p.Name, g.p.Member, g.p.Reason, g.p.CPUs, plural(g.p.CPUs, "processor", "processors"), sizeText(g.p.Memory),
		sizeText(g.p.Disk), g.p.Storage, g.release.Name, imageWord(g.p.Kind), g.p.Bridge, vlan, g.prefix())
	if g.p.Kind == proxmox.VirtualMachine {
		return what + ", with a serial port for its console"
	}
	return what + ", unprivileged"
}

func (st *createGuestStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

// find returns the guest on its member now, from the member's own list,
// since the cluster's lags behind a guest just created; false when it does
// not exist.
func (g *guestPlan) find(ctx context.Context, client *proxmox.Client) (proxmox.GuestResources, bool, error) {
	guests, err := client.NodeGuests(ctx, g.p.Member, g.p.Kind)
	if err != nil {
		return proxmox.GuestResources{}, false, err
	}
	for _, res := range guests {
		if res.Name == g.p.Name {
			return res, true, nil
		}
	}
	return proxmox.GuestResources{}, false, nil
}

func (st *createGuestStep) Done(ctx context.Context) (bool, error) {
	client, err := st.g.s.clusterClient(ctx, st.g.p.Cluster)
	if err != nil {
		return false, err
	}
	defer client.Close()
	_, found, err := st.g.find(ctx, client)
	return found, err
}

func (st *createGuestStep) Do(ctx context.Context) error {
	s, g := st.g.s, st.g
	ready, err := (&guestImageStep{g: g}).ready(ctx)
	if err != nil {
		return err
	}
	_, volid := g.volume(ready)
	client, err := s.clusterClient(ctx, g.p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	id, err := client.NextID(ctx)
	if err != nil {
		return err
	}
	if held, err := s.addresses.Holds(ctx, g.p.Address, g.holder()); err != nil {
		return err
	} else if !held {
		if err := s.addresses.Hold(ctx, g.p.RequestedBy, g.p.Address, g.holder(), "the address of "+g.p.Name+", a guest Lanvoy creates"); err != nil {
			return err
		}
	}
	settings := g.settings(id, volid)
	if err := client.Create(ctx, g.p.Member, g.p.Kind, settings); err != nil {
		// Nothing holds the address yet but the plan.
		_ = s.addresses.Release(context.WithoutCancel(ctx), g.p.RequestedBy, g.p.Address, g.holder())
		return fmt.Errorf("create %s: %w", g.p.Name, err)
	}
	return s.recordNewGuest(ctx, client, g, id)
}

// growImported grows a virtual machine's disk, imported at its cloud
// image's size, to the size chosen, unless it has that size.
func (g *guestPlan) growImported(ctx context.Context, client *proxmox.Client, id int) error {
	if g.p.Kind != proxmox.VirtualMachine {
		return nil
	}
	cfg, err := client.Config(ctx, g.p.Member, g.p.Kind, id)
	if err != nil {
		return err
	}
	for _, d := range cfg.Disks {
		if d.Name == "scsi0" && d.Size < g.p.Disk {
			if err := client.Resize(ctx, g.p.Member, g.p.Kind, id, "scsi0", strconv.FormatInt(g.p.Disk>>30, 10)+"G"); err != nil {
				return fmt.Errorf("grow %s's disk to %s: %w", g.p.Name, sizeText(g.p.Disk), err)
			}
		}
	}
	return nil
}

// settings are what the API creates the guest with.
func (g *guestPlan) settings(id int, volid string) url.Values {
	net := "bridge=" + g.p.Bridge
	if g.subnet.VLAN != 0 {
		net += ",tag=" + strconv.Itoa(g.subnet.VLAN)
	}
	v := url.Values{
		"vmid": {strconv.Itoa(id)}, "cores": {strconv.Itoa(g.p.CPUs)}, "memory": {strconv.FormatInt(g.p.Memory>>20, 10)},
	}
	if g.p.Kind == proxmox.VirtualMachine {
		v.Set("name", g.p.Name)
		v.Set("ostype", "l26")
		v.Set("scsihw", "virtio-scsi-single")
		v.Set("scsi0", g.p.Storage+":0,import-from="+volid+",discard=on,iothread=1")
		v.Set("boot", "order=scsi0")
		v.Set("net0", "virtio,"+net)
		v.Set("serial0", "socket")
		v.Set("agent", "1")
		return v
	}
	ip := "ip=" + g.prefix().String()
	if g.subnet.Gateway.IsValid() {
		ip += ",gw=" + g.subnet.Gateway.String()
	}
	v.Set("hostname", g.p.Name)
	v.Set("ostemplate", volid)
	v.Set("rootfs", g.p.Storage+":"+strconv.FormatInt(g.p.Disk>>30, 10))
	v.Set("net0", "name=eth0,"+net+","+ip)
	v.Set("swap", "0")
	v.Set("unprivileged", "1")
	v.Set("features", "nesting=1")
	if len(g.subnet.DNSServers) > 0 {
		var servers []string
		for _, a := range g.subnet.DNSServers {
			servers = append(servers, a.String())
		}
		v.Set("nameserver", strings.Join(servers, " "))
	}
	if g.subnet.Domain != "" {
		v.Set("searchdomain", g.subnet.Domain)
	}
	return v
}

// recordNewGuest records a guest Lanvoy has just created as a machine of
// its cluster, observed until it is built; a read of the cluster that found
// it first has recorded it already.
func (s *Service) recordNewGuest(ctx context.Context, client *proxmox.Client, g *guestPlan, id int) error {
	cfg, err := client.Config(ctx, g.p.Member, g.p.Kind, id)
	if err != nil {
		return fmt.Errorf("read %s as created: %w", g.p.Name, err)
	}
	guest := Guest{Kind: g.p.Kind, ID: id, Name: g.p.Name, Node: g.p.Member, State: "stopped", CPUs: g.p.CPUs, Memory: g.p.Memory,
		Cards: cfg.Cards, Disks: cfg.Disks, ReadAt: s.now()}
	// The cluster's list gives the guest's identifier, once it lists it; a
	// later read fills it in otherwise.
	if r, err := client.Resources(ctx); err == nil {
		for _, res := range r.Guests {
			if res.ID == id && res.Kind == g.p.Kind {
				guest.UID = res.UID
			}
		}
	}
	host := g.member.id
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO live.machines (system_uuid, address, state, connected_at, connected_by, host_name, distribution, version, kernel, time_zone,
			                           cluster_id, guest_id, guest_kind, guest, host_id)
			VALUES ($1, $2, $3, $4, $5, $6, '', '', '', '', $7, $8, $9, $10, $11)
			ON CONFLICT (cluster_id, guest_id) WHERE guest_id IS NOT NULL AND gone_at IS NULL DO NOTHING`,
			s.freeUUID(ctx, tx, cfg.UUID, 0), g.p.Address.String(), Observed, s.now(), g.p.RequestedBy, g.p.Name, g.p.Cluster, id, g.p.Kind, guest, host)
		if err != nil {
			return err
		}
		// A read of the cluster that found it first left its address out.
		_, err = tx.Exec(ctx, "UPDATE live.machines SET address = $3 WHERE cluster_id = $1 AND guest_id = $2 AND gone_at IS NULL AND address = ''",
			g.p.Cluster, id, g.p.Address.String())
		return err
	})
}

func (st *createGuestStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the cluster %s has no %s %s", st.g.cluster, st.g.kindName(), st.g.p.Name)
	}
	return err
}

// buildGuestStep gives the guest its first boot's settings and starts it,
// then waits until Lanvoy signs in with the host key it made, and records
// it built. A virtual machine takes them from its seed, through cloud-init,
// with its console held; a container, from a setup Lanvoy runs inside it.
type buildGuestStep struct {
	g *guestPlan
}

func (st *buildGuestStep) Name() string {
	g := st.g
	if g.original != nil {
		return st.cloneName()
	}
	if g.p.Kind == proxmox.VirtualMachine {
		return fmt.Sprintf("Give %s its first boot's settings through cloud-init, from a seed Lanvoy makes: its name, %s, Lanvoy's own account, a host key Lanvoy makes "+
			"and the guest agent, from its system's repositories; "+
			"start it, holding its console, and wait up to %s until Lanvoy signs in with that host key and cloud-init has finished",
			g.p.Name, g.prefix(), durationWords(g.s.guestTimeout))
	}
	return fmt.Sprintf("Start %s, then give it Lanvoy's own account, with sudo from its system's repositories, and a host key Lanvoy makes, "+
		"through the setup Lanvoy runs inside it from %s, and wait up to %s until Lanvoy signs in with that host key",
		g.p.Name, g.p.Member, durationWords(g.s.guestTimeout))
}

// Effects: the guest is new, so nothing of before is lost.
func (st *buildGuestStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *buildGuestStep) Done(ctx context.Context) (bool, error) {
	id, err := st.g.s.guestNamed(ctx, st.g.p.Cluster, st.g.p.Name)
	if err != nil || id == 0 {
		return false, err
	}
	m, err := st.g.s.Machine(ctx, id)
	if err != nil {
		return false, err
	}
	return m.OSReached && m.State == Built, nil
}

func (st *buildGuestStep) Do(ctx context.Context) error {
	s, g := st.g.s, st.g
	client, err := s.clusterClient(ctx, g.p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	res, found, err := g.find(ctx, client)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the cluster %s has no %s %s", g.cluster, g.kindName(), g.p.Name)
	}
	// A guest started by an earlier attempt starts again, with new keys.
	if state, err := client.State(ctx, g.p.Member, g.p.Kind, res.ID); err == nil && state == "running" {
		if err := client.Power(ctx, g.p.Member, g.p.Kind, res.ID, proxmox.Stop, nil); err != nil {
			return fmt.Errorf("stop %s before it starts anew: %w", g.p.Name, err)
		}
	}
	// An earlier attempt may have stopped after the guest was created.
	if err := s.recordNewGuest(ctx, client, g, res.ID); err != nil {
		return err
	}
	if err := g.growImported(ctx, client, res.ID); err != nil {
		return err
	}
	keys, err := newInstallKeys()
	if err != nil {
		return err
	}
	key := pem.EncodeToMemory(mustBlock(keys.lanvoy))
	member, err := s.Machine(ctx, g.member.id)
	if err != nil {
		return err
	}
	timeout := s.guestTimeout
	limit, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var reached sshconn.Machine
	if g.p.Kind == proxmox.VirtualMachine {
		if err := st.seed(ctx, client, res.ID, keys); err != nil {
			return err
		}
		if err := client.Power(ctx, g.p.Member, g.p.Kind, res.ID, proxmox.Start, nil); err != nil {
			return fmt.Errorf("start %s: %w", g.p.Name, err)
		}
		tail, stop := s.holdGuestConsole(ctx, member, res.ID)
		defer stop()
		if reached, err = s.waitGuest(limit, g, key, keys.hostPublic); err != nil {
			return fmt.Errorf("%w\n%s", err, tail())
		}
		defer func() { _ = reached.Close() }()
		if out, err := reached.Run(limit, cloudInitWait, nil); err != nil {
			return fmt.Errorf("cloud-init did not finish on %s: %w\n%s\n%s", g.p.Name, err, strings.TrimSpace(string(out)), tail())
		}
	} else {
		if err := client.Power(ctx, g.p.Member, g.p.Kind, res.ID, proxmox.Start, nil); err != nil {
			return fmt.Errorf("start %s: %w", g.p.Name, err)
		}
		setup, err := containerSetup(keys, s.proxy(ctx), g.original != nil)
		if err != nil {
			return err
		}
		if out, err := s.runAsLanvoy(limit, member, asRoot(AccountName, containerSetupScript), append([]byte(strconv.Itoa(res.ID)+"\n"), setup...)); err != nil {
			return fmt.Errorf("set up %s from %s: %w\n%s", g.p.Name, g.p.Member, err, strings.TrimSpace(string(out)))
		}
		if reached, err = s.waitGuest(limit, g, key, keys.hostPublic); err != nil {
			return err
		}
		defer func() { _ = reached.Close() }()
	}
	return s.recordGuestBuilt(ctx, g, res.ID, reached, key, keys.hostPublic)
}

// cloudInitWait waits until cloud-init has finished its first boot; it
// fails when cloud-init ended in an error, and passes when it recovered
// from one.
const cloudInitWait = `status=0
cloud-init status --wait --long || status=$?
[ "$status" -eq 0 ] || [ "$status" -eq 2 ]`

// proxy is the company's proxy, which a container's setup fetches sudo
// through; empty for none.
func (s *Service) proxy(ctx context.Context) string {
	if s.images == nil {
		return ""
	}
	proxy, _ := s.images.Proxy(ctx)
	return proxy
}

// seed writes the virtual machine's seed for cloud-init, puts it into the
// member's image storage through the API, and gives it to the virtual
// machine as its CD.
func (st *buildGuestStep) seed(ctx context.Context, client *proxmox.Client, id int, keys installKeys) error {
	g := st.g
	cfg, err := client.Config(ctx, g.p.Member, g.p.Kind, id)
	if err != nil {
		return err
	}
	if len(cfg.Cards) == 0 {
		return fmt.Errorf("%s has no network card", g.p.Name)
	}
	files, err := g.seedFiles(cfg.Cards[0].MAC, keys, g.s.proxy(ctx))
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "lanvoy-seed-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "seed.iso")
	if err := g.s.writeSeed(ctx, files, path); err != nil {
		return fmt.Errorf("write %s's seed: %w", g.p.Name, err)
	}
	data, err := os.ReadFile(path) //nolint:gosec // Lanvoy's own file.
	if err != nil {
		return err
	}
	file := seedFile(id)
	if err := client.Upload(ctx, g.p.Member, imageStorage, "iso", file, data); err != nil {
		return fmt.Errorf("put %s's seed on %s: %w", g.p.Name, g.p.Member, err)
	}
	return client.SetConfig(ctx, g.p.Member, g.p.Kind, id, url.Values{"ide2": {imageStorage + ":iso/" + file + ",media=cdrom"}})
}

// seedFile names a virtual machine's seed in the image storage.
func seedFile(id int) string { return fmt.Sprintf("lanvoy-seed-%d.iso", id) }

// seedFiles are a virtual machine's seed for cloud-init's NoCloud source,
// each in JSON, which its YAML reads: meta-data, with a new instance ID, so
// a seed made again runs again, and a clone takes a new identity; user-data,
// with its name, Lanvoy's own account with sudo, and the host key Lanvoy
// made, as an installation sets them, and the guest agent, from the
// system's repositories, through the company's proxy where there is one;
// network-config, with its address on its card, which its MAC address
// picks, so a clone, whose cards have new ones, never takes the original's.
func (g *guestPlan) seedFiles(mac string, keys installKeys, proxy string) (map[string][]byte, error) {
	var instance [8]byte
	_, _ = rand.Read(instance[:])
	meta, err := json.Marshal(map[string]string{"instance-id": "lanvoy-" + hex.EncodeToString(instance[:]), "local-hostname": g.p.Name})
	if err != nil {
		return nil, err
	}
	host, err := ssh.MarshalPrivateKey(keys.host, "")
	if err != nil {
		return nil, err
	}
	user := map[string]any{
		"hostname": g.p.Name, "manage_etc_hosts": true, "ssh_pwauth": false, "disable_root": true,
		"package_update": true, "packages": []string{"qemu-guest-agent"},
		"runcmd": [][]string{{"systemctl", "start", "qemu-guest-agent"}},
		"users": []map[string]any{{
			"name": AccountName, "gecos": "Lanvoy", "shell": "/bin/bash", "lock_passwd": true,
			"ssh_authorized_keys": []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(keys.lanvoyPublic)))},
		}},
		// The key given is the one type to have; cloud-init makes none it has.
		"ssh_deletekeys": true, "ssh_genkeytypes": []string{"ed25519"},
		"ssh_keys": map[string]string{
			"ed25519_private": string(pem.EncodeToMemory(host)),
			"ed25519_public":  strings.TrimSpace(string(ssh.MarshalAuthorizedKey(keys.hostPublic))),
		},
	}
	writeFiles := []map[string]any{
		{"path": "/etc/sudoers.d/" + AccountName, "permissions": "0440", "content": AccountName + " ALL=(ALL) NOPASSWD:ALL\n"},
		{"path": "/etc/ssh/sshd_config.d/10-lanvoy.conf", "permissions": "0644", "content": "PasswordAuthentication no\nKbdInteractiveAuthentication no\n"},
	}
	if g.original != nil {
		// A copy takes a new machine ID early in its first boot, and its
		// account of Lanvoy's the new key alone, once cloud-init has added it
		// beside the original's.
		user["bootcmd"] = [][]string{{"cloud-init-per", "instance", "lanvoy-machine-id", "sh", "-c",
			"rm -f /etc/machine-id /var/lib/dbus/machine-id && systemd-machine-id-setup"}}
		writeFiles = append(writeFiles, map[string]any{
			"path": "/home/" + AccountName + "/.ssh/authorized_keys", "permissions": "0600", "owner": AccountName + ":" + AccountName, "defer": true,
			"content": string(ssh.MarshalAuthorizedKey(keys.lanvoyPublic)),
		})
	}
	user["write_files"] = writeFiles
	if g.subnet.Domain != "" {
		user["fqdn"] = g.p.Name + "." + g.subnet.Domain
	}
	if proxy != "" {
		user["apt"] = map[string]string{"http_proxy": proxy, "https_proxy": proxy}
	}
	userData, err := json.Marshal(user)
	if err != nil {
		return nil, err
	}
	ethernet := map[string]any{"match": map[string]string{"macaddress": strings.ToLower(mac)}, "addresses": []string{g.prefix().String()}}
	if g.subnet.Gateway.IsValid() {
		ethernet["routes"] = []map[string]string{{"to": "default", "via": g.subnet.Gateway.String()}}
	}
	if len(g.subnet.DNSServers) > 0 || g.subnet.Domain != "" {
		ns := map[string]any{}
		var servers []string
		for _, a := range g.subnet.DNSServers {
			servers = append(servers, a.String())
		}
		if len(servers) > 0 {
			ns["addresses"] = servers
		}
		if g.subnet.Domain != "" {
			ns["search"] = []string{g.subnet.Domain}
		}
		ethernet["nameservers"] = ns
	}
	network, err := json.Marshal(map[string]any{"version": 2, "ethernets": map[string]any{"lan": ethernet}})
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		"meta-data":      meta,
		"user-data":      append([]byte("#cloud-config\n"), userData...),
		"network-config": network,
	}, nil
}

// writeSeedISO writes a seed's files as an ISO image labeled cidata, which
// cloud-init's NoCloud source looks for.
func writeSeedISO(ctx context.Context, files map[string][]byte, dst string) error {
	dir, err := os.MkdirTemp("", "lanvoy-cidata-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			return err
		}
	}
	out, err := exec.CommandContext(ctx, "xorriso", "-as", "mkisofs", "-output", dst, "-volid", "cidata", "-joliet", "-rock", dir).CombinedOutput() //nolint:gosec // Lanvoy's own paths.
	if err != nil {
		return fmt.Errorf("xorriso: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// containerSetupScript runs on the member as root: it reads the container's
// ID, then runs the rest of what it reads inside the container, as root
// there.
const containerSetupScript = `set -eu
read -r id
exec pct exec "$id" -- sh -s`

// containerSetup is what a container runs to be built, as an installation
// leaves a system: Lanvoy's own account with sudo, and the host key Lanvoy
// made, once its network is up, with a new machine ID for a clone. Sudo and
// the SSH server come from the system's repositories, through the company's
// proxy, where the template lacks them.
func containerSetup(keys installKeys, proxy string, newIdentity bool) ([]byte, error) {
	host, err := ssh.MarshalPrivateKey(keys.host, "")
	if err != nil {
		return nil, err
	}
	b64 := func(data []byte) string { return base64.StdEncoding.EncodeToString(data) }
	identity := "0"
	if newIdentity {
		identity = "1"
	}
	values := strings.NewReplacer(
		"{lanvoy}", b64(ssh.MarshalAuthorizedKey(keys.lanvoyPublic)),
		"{host}", b64(pem.EncodeToMemory(host)),
		"{host_public}", b64(ssh.MarshalAuthorizedKey(keys.hostPublic)),
		"{proxy}", shellQuote(proxy),
		"{new_identity}", identity,
	)
	return []byte(values.Replace(containerSetupInside)), nil
}

// shellQuote quotes text for the shell.
func shellQuote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

const containerSetupInside = `set -eu
export DEBIAN_FRONTEND=noninteractive LC_ALL=C.UTF-8
lanvoy_keys={lanvoy}
host_key={host}
host_key_public={host_public}
proxy={proxy}
new_identity={new_identity}
tries=0
until ip -4 route show default | grep -q default; do
	tries=$((tries + 1))
	if [ "$tries" -ge 60 ]; then
		echo "the container's network has no default route" >&2
		exit 1
	fi
	sleep 1
done
if ! command -v sudo >/dev/null 2>&1 || ! command -v sshd >/dev/null 2>&1; then
	if [ -n "$proxy" ]; then
		export http_proxy="$proxy" https_proxy="$proxy"
	fi
	apt-get update -q >/dev/null
	apt-get install -y -q sudo openssh-server >/dev/null
fi
install -d -m 750 /etc/sudoers.d
id lanvoy >/dev/null 2>&1 || useradd --create-home --shell /bin/bash --comment Lanvoy lanvoy
usermod --password "*" lanvoy
home=$(getent passwd lanvoy | cut -d: -f6)
install -d -m 700 -o lanvoy -g lanvoy "$home/.ssh"
printf "%s" "$lanvoy_keys" | base64 -d >"$home/.ssh/authorized_keys"
chown lanvoy:lanvoy "$home/.ssh/authorized_keys"
chmod 600 "$home/.ssh/authorized_keys"
printf "lanvoy ALL=(ALL) NOPASSWD:ALL\n" >/etc/sudoers.d/lanvoy
chmod 440 /etc/sudoers.d/lanvoy
rm -f /etc/ssh/ssh_host_*
umask 077
printf "%s" "$host_key" | base64 -d >/etc/ssh/ssh_host_ed25519_key
umask 022
printf "%s" "$host_key_public" | base64 -d >/etc/ssh/ssh_host_ed25519_key.pub
mkdir -p /etc/ssh/sshd_config.d
printf "PasswordAuthentication no\nKbdInteractiveAuthentication no\n" >/etc/ssh/sshd_config.d/10-lanvoy.conf
if [ "$new_identity" = 1 ]; then
	rm -f /etc/machine-id /var/lib/dbus/machine-id
	systemd-machine-id-setup >/dev/null 2>&1 || dbus-uuidgen --ensure=/etc/machine-id
fi
systemctl enable ssh >/dev/null 2>&1 || true
systemctl restart ssh
`

// waitGuest tries to reach the guest at its address, as Lanvoy's own
// account, with the host key Lanvoy made, until it answers and sudo works
// there, or ctx ends.
func (s *Service) waitGuest(ctx context.Context, g *guestPlan, key []byte, hostKey ssh.PublicKey) (sshconn.Machine, error) {
	address := g.p.Address.String()
	for {
		m, err := s.dialer.Dial(ctx, address, AccountName, sshconn.Auth{PrivateKey: key}, hostKey)
		if err == nil {
			if _, err = m.Run(ctx, sudoCheck, nil); err == nil {
				return m, nil
			}
			_ = m.Close()
		}
		if errors.Is(err, sshconn.ErrHostKeyChanged) {
			return nil, fmt.Errorf("another system answers at %s, with another host key than the one Lanvoy made for %s", address, g.p.Name)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%s did not answer at %s within %s of its start: %w", g.p.Name, address, durationWords(s.guestTimeout), err)
		case <-time.After(s.guestPoll):
		}
	}
}

// recordGuestBuilt records the guest as built: its system as it reads now,
// at its address, with Lanvoy's key for it and the host key Lanvoy made,
// and hands it the address the plan held for it.
func (s *Service) recordGuestBuilt(ctx context.Context, g *guestPlan, id int, m sshconn.Machine, key []byte, hostKey ssh.PublicKey) error {
	f, err := read(ctx, m)
	if err != nil {
		return fmt.Errorf("read %s: %w", g.p.Name, err)
	}
	if f.HostName != g.p.Name {
		return fmt.Errorf("the guest's system is called %s, not %s", f.HostName, g.p.Name)
	}
	var machine int64
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			UPDATE live.machines
			SET system_uuid = coalesce($3, system_uuid), address = $4, read_at = $5,
			    host_name = $6, distribution = $7, version = $8, kernel = $9, started_at = $10, time_zone = $11, boot_id = $12,
			    products = $13, local_users = $14, settings = $15, packages = $16, network = $17, state = $18,
			    reachable = true, missed_reads = 0, read_error = ''
			WHERE cluster_id = $1 AND guest_id = $2 AND gone_at IS NULL RETURNING id`,
			g.p.Cluster, id, s.freeUUID(ctx, tx, f.SystemUUID, 0), g.p.Address.String(), s.now(),
			f.HostName, f.Distribution, f.Version, f.Kernel, f.StartedAt, f.TimeZone, f.BootID, f.Products, f.Users, f.Settings, f.Packages, f.Network,
			Built).Scan(&machine); err != nil {
			return fmt.Errorf("the guest %s is not recorded: %w", g.p.Name, err)
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO live.machine_access (machine_id, username, private_key, host_key) VALUES ($1, $2, $3, $4)
			ON CONFLICT (machine_id) DO UPDATE SET username = EXCLUDED.username, private_key = EXCLUDED.private_key, host_key = EXCLUDED.host_key`,
			machine, AccountName, s.box.Seal(key, keyPlace(machine)), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey))))
		return err
	})
	if err != nil {
		return fmt.Errorf("record %s: %w", g.p.Name, err)
	}
	s.notify(machine)
	card := "eth0"
	for _, i := range f.Network.Interfaces {
		if slices.Contains(i.Addresses, g.prefix().String()) {
			card = i.Name
		}
	}
	return s.addresses.Hand(ctx, g.p.RequestedBy, g.p.Address, g.holder(), machine, card)
}

func (st *buildGuestStep) Check(ctx context.Context) error {
	s, g := st.g.s, st.g
	id, err := s.guestNamed(ctx, g.p.Cluster, g.p.Name)
	if err != nil {
		return err
	}
	m, err := s.Machine(ctx, id)
	if err != nil {
		return err
	}
	if !m.OSReached || m.State != Built {
		return fmt.Errorf("%s is not recorded as built", g.p.Name)
	}
	if _, err := s.runAsLanvoy(ctx, m, sudoCheck, nil); err != nil {
		return fmt.Errorf("Lanvoy's own account on %s cannot use sudo: %w", g.p.Name, err) //nolint:staticcheck // Lanvoy is a name.
	}
	return nil
}

// The scripts that hold a virtual machine's console on its member, as root
// there: a reader on the serial port's socket, the one qm terminal uses,
// writes what the console prints to a file only root reads, which Lanvoy
// reads from when the first boot fails, then removes. Each reads the
// virtual machine's ID.
const (
	guestConsoleStartScript = `set -eu
read -r id
mkdir -p /run/lanvoy
chmod 700 /run/lanvoy
socket="/var/run/qemu-server/$id.serial0"
for try in 1 2 3 4 5 6 7 8 9 10; do
	if [ -S "$socket" ]; then break; fi
	sleep 1
done
rm -f "/run/lanvoy/console-$id.log"
setsid socat -u "UNIX-CONNECT:$socket" "OPEN:/run/lanvoy/console-$id.log,creat,append" </dev/null >/dev/null 2>&1 &
echo "$!" >"/run/lanvoy/console-$id.pid"`
	guestConsoleTailScript = `read -r id
tail -n 200 "/run/lanvoy/console-$id.log" 2>/dev/null || true`
	guestConsoleStopScript = `read -r id
if [ -f "/run/lanvoy/console-$id.pid" ]; then kill "$(cat "/run/lanvoy/console-$id.pid")" 2>/dev/null || true; fi
rm -f "/run/lanvoy/console-$id.pid" "/run/lanvoy/console-$id.log"`
)

// holdGuestConsole holds a virtual machine's console from its member, for
// as long as Lanvoy needs it, keeping what it prints; tail returns its last
// lines, or why there are none.
func (s *Service) holdGuestConsole(ctx context.Context, member Machine, id int) (tail func() string, stop func()) {
	stdin := []byte(strconv.Itoa(id) + "\n")
	if _, err := s.runAsLanvoy(ctx, member, asRoot(AccountName, guestConsoleStartScript), stdin); err != nil {
		return func() string { return "The console's last output is not at hand: " + err.Error() + "." }, func() {}
	}
	return func() string {
			out, err := s.runAsLanvoy(context.WithoutCancel(ctx), member, asRoot(AccountName, guestConsoleTailScript), stdin)
			if err != nil {
				return "The console's last output is not at hand: " + err.Error() + "."
			}
			lines := &consoleTail{}
			lines.Write(out)
			return "The console's last output:\n" + lines.String()
		}, func() {
			_, _ = s.runAsLanvoy(context.WithoutCancel(ctx), member, asRoot(AccountName, guestConsoleStopScript), stdin)
		}
}

// seedGoneStep takes a virtual machine's seed away once it is built: the
// seed held the private half of its host key.
type seedGoneStep struct {
	g *guestPlan
}

func (st *seedGoneStep) Name() string {
	return fmt.Sprintf("Take %s's seed out of it and delete it from %s, since it holds the private half of %s's host key", st.g.p.Name, st.g.p.Member, st.g.p.Name)
}

func (st *seedGoneStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

// state reports whether the guest still has its seed as its CD, and whether
// the member's storage still holds it.
func (st *seedGoneStep) state(ctx context.Context, client *proxmox.Client) (id int, attached, held bool, err error) {
	res, found, err := st.g.find(ctx, client)
	if err != nil || !found {
		return 0, false, false, err
	}
	file := seedFile(res.ID)
	volumes, err := client.Volumes(ctx, st.g.p.Member, imageStorage, "iso")
	if err != nil {
		return res.ID, false, false, err
	}
	held = slices.ContainsFunc(volumes, func(v proxmox.Volume) bool { return v.ID == imageStorage+":iso/"+file })
	raw, err := client.RawConfig(ctx, st.g.p.Member, st.g.p.Kind, res.ID)
	if err != nil {
		return res.ID, false, held, err
	}
	return res.ID, strings.Contains(raw["ide2"], file), held, nil
}

func (st *seedGoneStep) Done(ctx context.Context) (bool, error) {
	client, err := st.g.s.clusterClient(ctx, st.g.p.Cluster)
	if err != nil {
		return false, err
	}
	defer client.Close()
	_, attached, held, err := st.state(ctx, client)
	return !attached && !held, err
}

func (st *seedGoneStep) Do(ctx context.Context) error {
	g := st.g
	client, err := g.s.clusterClient(ctx, g.p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	id, attached, held, err := st.state(ctx, client)
	if err != nil {
		return err
	}
	if attached {
		if err := client.SetConfig(ctx, g.p.Member, g.p.Kind, id, url.Values{"ide2": {"none,media=cdrom"}}); err != nil {
			return fmt.Errorf("take the seed out of %s: %w", g.p.Name, err)
		}
	}
	if held {
		if err := client.DeleteVolume(ctx, g.p.Member, imageStorage, imageStorage+":iso/"+seedFile(id)); err != nil {
			return fmt.Errorf("delete %s's seed: %w", g.p.Name, err)
		}
	}
	return nil
}

func (st *seedGoneStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s's seed is still in it, or on %s", st.g.p.Name, st.g.p.Member)
	}
	return err
}
