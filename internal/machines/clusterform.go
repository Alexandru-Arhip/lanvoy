package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// The actions that form a Proxmox VE cluster and change its members, as
// design/features/virtual-machines.md describes.
const (
	FormClusterKind  = "form-cluster"
	AddMemberKind    = "add-member"
	RemoveMemberKind = "remove-member"
)

// memberRelease is the catalog's release members are installed with.
const memberRelease = "proxmox-ve-9"

// clusterNamePattern is the names Proxmox VE takes for a cluster.
var clusterNamePattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,15}$`)

// MemberSpec is one member to install: the machine, what Lanvoy called it
// when the change was made, its disk, and the second one its system is
// mirrored onto, if any, its host name and its address on the
// main subnet, and, on a cluster's own subnet, the card its bridge goes
// over, when that subnet has no VLAN, and its address there, with its
// prefix length.
type MemberSpec struct {
	Machine        int64      `json:"machine"`
	Label          string     `json:"label,omitempty"`
	Disk           string     `json:"disk"`
	Mirror         string     `json:"mirror,omitempty"`
	Name           string     `json:"name"`
	Address        netip.Addr `json:"address"`
	ClusterCard    string     `json:"clusterCard,omitempty"`
	ClusterAddress string     `json:"clusterAddress,omitempty"`
}

// FormClusterParameters form a cluster: its name, the subnet its members
// take their addresses in, its own subnet for its traffic, none to share the
// main network, the Proxmox repository its members take, and its members,
// the first of which creates it.
type FormClusterParameters struct {
	Name          string       `json:"name"`
	Subnet        int64        `json:"subnet"`
	ClusterSubnet int64        `json:"clusterSubnet,omitempty"`
	Repository    string       `json:"repository"`
	Members       []MemberSpec `json:"members"`
	RequestedBy   int64        `json:"requestedBy,omitempty"`
}

// AddMemberParameters add a member to a connected cluster.
type AddMemberParameters struct {
	Cluster       int64      `json:"cluster"`
	Subnet        int64      `json:"subnet"`
	ClusterSubnet int64      `json:"clusterSubnet,omitempty"`
	Repository    string     `json:"repository"`
	Member        MemberSpec `json:"member"`
	RequestedBy   int64      `json:"requestedBy,omitempty"`
}

// RemoveMemberParameters take a member out of its cluster.
type RemoveMemberParameters struct {
	Cluster     int64 `json:"cluster"`
	Machine     int64 `json:"machine"`
	RequestedBy int64 `json:"requestedBy,omitempty"`
}

// MemberChoice is what an engineer chooses of a member: the machine, its
// disk, its host name, and the card for the cluster's traffic; the plan
// offers its addresses.
type MemberChoice struct {
	Machine int64
	Disk    string
	Mirror  string // Empty for none.
	Name    string
	Card    string
}

// offerMembers offers each member its addresses: on the main subnet, and on
// the cluster's own, apart from those offered already.
func (s *Service) offerMembers(ctx context.Context, subnet, clusterSubnet int64, choices []MemberChoice, besides []netip.Addr) ([]MemberSpec, error) {
	if s.addresses == nil {
		return nil, errors.New("this Lanvoy keeps no address plan")
	}
	var vlan int
	var bits int
	if clusterSubnet != 0 {
		facts, err := s.addresses.SubnetFor(ctx, clusterSubnet)
		if err != nil {
			return nil, err
		}
		vlan, bits = facts.VLAN, facts.Network.Bits()
	}
	specs := make([]MemberSpec, len(choices))
	for i, c := range choices {
		address, err := s.addresses.Offer(ctx, subnet, besides...)
		if err != nil {
			return nil, err
		}
		besides = append(besides, address)
		m, err := s.Machine(ctx, c.Machine)
		if err != nil {
			return nil, err
		}
		specs[i] = MemberSpec{Machine: c.Machine, Label: m.HostName, Disk: c.Disk, Mirror: c.Mirror, Name: c.Name, Address: address}
		if clusterSubnet == 0 {
			continue
		}
		if vlan == 0 && c.Card == "" {
			return nil, fmt.Errorf("choose the card %s's bridge on the cluster's subnet goes over", c.Name)
		}
		clusterAddress, err := s.addresses.Offer(ctx, clusterSubnet, besides...)
		if err != nil {
			return nil, err
		}
		besides = append(besides, clusterAddress)
		specs[i].ClusterAddress = netip.PrefixFrom(clusterAddress, bits).String()
		if vlan == 0 {
			specs[i].ClusterCard = c.Card
		}
	}
	return specs, nil
}

// FormClusterParametersFor forms a cluster of the members chosen, with
// their addresses offered from the plan.
func (s *Service) FormClusterParametersFor(ctx context.Context, person int64, name string, subnet, clusterSubnet int64, repository string, choices []MemberChoice) (FormClusterParameters, error) {
	if len(choices) == 0 {
		return FormClusterParameters{}, errors.New("choose the cluster's members")
	}
	specs, err := s.offerMembers(ctx, subnet, clusterSubnet, choices, nil)
	if err != nil {
		return FormClusterParameters{}, err
	}
	return FormClusterParameters{Name: name, Subnet: subnet, ClusterSubnet: clusterSubnet, Repository: repository, Members: specs, RequestedBy: person}, nil
}

// AddMemberParametersFor adds the member chosen to a cluster, on the
// cluster's own subnet where Lanvoy formed it with one.
func (s *Service) AddMemberParametersFor(ctx context.Context, person, cluster, subnet int64, repository string, choice MemberChoice) (AddMemberParameters, error) {
	clusterSubnet, err := s.clusterSubnet(ctx, cluster)
	if err != nil {
		return AddMemberParameters{}, err
	}
	specs, err := s.offerMembers(ctx, subnet, clusterSubnet, []MemberChoice{choice}, nil)
	if err != nil {
		return AddMemberParameters{}, err
	}
	return AddMemberParameters{Cluster: cluster, Subnet: subnet, ClusterSubnet: clusterSubnet, Repository: repository, Member: specs[0], RequestedBy: person}, nil
}

// clusterSubnet returns the plan subnet a cluster's traffic runs on; zero
// when it shares the main network.
func (s *Service) clusterSubnet(ctx context.Context, cluster int64) (int64, error) {
	var subnet *int64
	err := s.db.QueryRow(ctx, "SELECT cluster_subnet FROM live.clusters WHERE id = $1", cluster).Scan(&subnet)
	if err != nil {
		return 0, ErrNoCluster
	}
	if subnet == nil {
		return 0, nil
	}
	return *subnet, nil
}

func checkMember(m MemberSpec, clusterSubnet int64) error {
	switch {
	case m.Machine == 0 || m.Disk == "" || !m.Address.IsValid():
		return errors.New("a member needs its machine, a disk and its address")
	case m.Mirror == m.Disk:
		return fmt.Errorf("the disk %s is chosen twice", m.Disk)
	case !hostNamePattern.MatchString(m.Name):
		return fmt.Errorf("%q is no host name: small letters, digits and hyphens, at most 63", m.Name)
	case clusterSubnet != 0 && m.ClusterAddress == "":
		return fmt.Errorf("%s needs its address on the cluster's subnet", m.Name)
	}
	return nil
}

func (s *Service) formClusterAction(raw json.RawMessage) (changes.Action, error) {
	var p FormClusterParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if !clusterNamePattern.MatchString(p.Name) {
		return nil, fmt.Errorf("%q is no cluster name: letters, digits and hyphens, at most 15", p.Name)
	}
	if len(p.Members) == 0 {
		return nil, errors.New("a cluster needs at least one member")
	}
	names := map[string]bool{}
	for _, m := range p.Members {
		if err := checkMember(m, p.ClusterSubnet); err != nil {
			return nil, err
		}
		if names[m.Name] {
			return nil, fmt.Errorf("two members are named %s", m.Name)
		}
		names[m.Name] = true
	}
	return &formCluster{s: s, p: p}, nil
}

type formCluster struct {
	s *Service
	p FormClusterParameters
}

func (a *formCluster) Targets() []string {
	targets := make([]string, len(a.p.Members))
	for i, m := range a.p.Members {
		targets[i] = machineTarget(m.Machine)
	}
	return targets
}

func (a *formCluster) Access() bool { return false }

func (a *formCluster) Steps(ctx context.Context) ([]changes.Step, error) {
	if _, ok := catalog.Find(a.s.releases, memberRelease); !ok {
		return nil, errors.New("the catalog offers no Proxmox VE 9")
	}
	var steps []changes.Step
	for _, m := range a.p.Members {
		more, err := a.s.memberSteps(ctx, a.p.Subnet, a.p.ClusterSubnet, a.p.Repository, a.p.RequestedBy, m)
		if err != nil {
			return nil, err
		}
		steps = append(steps, more...)
	}
	first := a.p.Members[0]
	steps = append(steps, &createClusterStep{s: a.s, name: a.p.Name, member: first})
	for i, m := range a.p.Members[1:] {
		steps = append(steps, a.s.joinSteps(memberRef{id: m.Machine, name: m.Name, spec: m}, memberRef{id: first.Machine, name: first.Name},
			a.p.Name, i+2)...)
	}
	steps = append(steps, &formedRecordStep{s: a.s, name: a.p.Name, first: first, clusterSubnet: a.p.ClusterSubnet})
	if a.p.RequestedBy != 0 {
		var name string
		if err := a.s.db.QueryRow(ctx, "SELECT name FROM accounts.people WHERE id = $1", a.p.RequestedBy).Scan(&name); err != nil {
			return nil, fmt.Errorf("find who asks: %w", err)
		}
		steps = append(steps, &formedScopeStep{s: a.s, person: a.p.RequestedBy, name: name, cluster: a.p.Name, first: first.Machine})
	}
	return steps, nil
}

// memberSteps installs a member and gives it its interface on the cluster's
// subnet, if any.
func (s *Service) memberSteps(ctx context.Context, subnet, clusterSubnet int64, repository string, person int64, m MemberSpec) ([]changes.Step, error) {
	install := &memberInstallStep{s: s, spec: m, inst: &installation{s: s, p: InstallParameters{
		Machine: m.Machine, Release: memberRelease, Disk: m.Disk, Mirror: m.Mirror, Name: m.Name, Subnet: subnet, Address: m.Address,
		Repository: repository, RequestedBy: person,
	}}}
	// What the installation needs is checked now, unless the member runs
	// as planned already, as when a change that installed it is retried.
	done, err := install.Done(ctx)
	if err != nil {
		return nil, err
	}
	if !done {
		if _, err := install.inst.Steps(ctx); err != nil {
			return nil, err
		}
	}
	steps := []changes.Step{install}
	if clusterSubnet == 0 {
		return steps, nil
	}
	iface, err := s.clusterInterface(ctx, clusterSubnet, m)
	if err != nil {
		return nil, err
	}
	return append(steps, &builtStep{s: s, id: m.Machine,
		name: fmt.Sprintf("Give %s the %s, for the cluster's traffic; %s restores its settings on its own if Lanvoy cannot reach it on them within %s",
			m.Name, iface.text(), m.Name, durationWords(RevertAfter)),
		build: func(ctx context.Context, built Machine) (changes.Step, error) {
			st, err := s.netStateOf(ctx, built, nil)
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(st.Lanvoy, func(i NetInterface) bool { return i.Name == iface.Name }) {
				return nil, nil
			}
			change := &networkChange{s: s, kind: ConfigureNetworkKind, p: NetworkParameters{
				Machine: built.ID, RequestedBy: person, Before: st.Lanvoy, After: append(slices.Clone(st.Lanvoy), iface),
			}}
			more, err := change.Steps(ctx)
			if err != nil {
				return nil, err
			}
			return more[0], nil
		}}), nil
}

// memberInstallStep installs a member with Proxmox VE: the installation's
// own steps, worked out as it starts. Its name and effects come from what
// the change names alone, so a change whose join failed is retried as it
// was previewed, and a member that runs as planned is not installed again.
type memberInstallStep struct {
	s    *Service
	spec MemberSpec
	inst *installation
}

func (st *memberInstallStep) Name() string {
	return fmt.Sprintf("Install Proxmox VE 9 on %s's %s, as %s at %s, as installing a machine does, unless it runs Proxmox VE so already",
		st.machineName(), st.spec.onDisks(), st.spec.Name, st.spec.Address)
}

// onDisks names where a member's system goes: on ZFS, mirrored when a
// second disk is chosen.
func (m MemberSpec) onDisks() string {
	if m.Mirror != "" {
		return fmt.Sprintf("disks %s and %s, as a ZFS mirror", m.Disk, m.Mirror)
	}
	return fmt.Sprintf("disk %s, on ZFS", m.Disk)
}

// machineName is what Lanvoy called the machine when the change was made,
// which installing it changes.
func (st *memberInstallStep) machineName() string {
	if st.spec.Label != "" {
		return st.spec.Label
	}
	return fmt.Sprintf("machine %d", st.spec.Machine)
}

// Effects: an installation destroys what the disk holds, unless it is
// empty, and stops what runs on the machine, as installing says.
func (st *memberInstallStep) Effects() changes.Effects {
	return changes.Effects{
		Stops:    []string{"whatever runs on " + st.machineName()},
		Destroys: st.spec.destroys(st.machineName()),
	}
}

// destroys is what installing a member destroys: what each disk holds.
func (m MemberSpec) destroys(machine string) []string {
	out := []string{fmt.Sprintf("everything on %s's disk %s, unless it is empty", machine, m.Disk)}
	if m.Mirror != "" {
		out = append(out, fmt.Sprintf("everything on %s's disk %s, unless it is empty", machine, m.Mirror))
	}
	return out
}

// Done reports whether the member runs Proxmox VE as planned: built, under
// its name, at its address, and not a member that left its cluster.
func (st *memberInstallStep) Done(ctx context.Context) (bool, error) {
	m, err := st.s.Machine(ctx, st.spec.Machine)
	if err != nil {
		return false, err
	}
	var left bool
	if err := st.s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM live.flags WHERE subject = $1)", leftFlag(m.ID)).Scan(&left); err != nil {
		return false, err
	}
	runs := slices.ContainsFunc(m.Products, func(p Product) bool { return p.Name == "Proxmox VE" })
	return m.OSReached && m.State == Built && m.HostName == st.spec.Name && m.Address == st.spec.Address.String() && runs && !left, nil
}

func (st *memberInstallStep) Do(ctx context.Context) error {
	steps, err := st.inst.Steps(ctx)
	if err != nil {
		return err
	}
	for _, step := range steps {
		done, err := step.Done(ctx)
		if err != nil {
			return err
		}
		if done {
			continue
		}
		if err := step.Do(ctx); err != nil {
			return err
		}
		if err := step.Check(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (st *memberInstallStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s does not run Proxmox VE as %s at %s", st.machineName(), st.spec.Name, st.spec.Address)
	}
	return err
}

// clusterInterface is a member's interface on the cluster's subnet: a VLAN
// interface on the bridge Proxmox VE's installer puts its main address on,
// for a subnet with a VLAN, or else a bridge over the card chosen.
func (s *Service) clusterInterface(ctx context.Context, clusterSubnet int64, m MemberSpec) (NetInterface, error) {
	facts, err := s.addresses.SubnetFor(ctx, clusterSubnet)
	if err != nil {
		return NetInterface{}, err
	}
	if facts.VLAN != 0 {
		return NetInterface{Kind: "vlan", Name: "vmbr0." + strconv.Itoa(facts.VLAN), Parent: "vmbr0", VLAN: facts.VLAN, Address: m.ClusterAddress}, nil
	}
	if m.ClusterCard == "" {
		return NetInterface{}, fmt.Errorf("choose the card %s's bridge on the cluster's subnet goes over", m.Name)
	}
	return NetInterface{Kind: "bridge", Name: "vmbr1", Port: m.ClusterCard, Address: m.ClusterAddress}, nil
}

// links are a member's corosync links: on the cluster's subnet, with the
// main network as a fallback, or on the main network alone.
func (m MemberSpec) links() (string, string) {
	if m.ClusterAddress == "" {
		return m.Address.String(), ""
	}
	prefix, err := netip.ParsePrefix(m.ClusterAddress)
	if err != nil {
		return m.Address.String(), ""
	}
	return prefix.Addr().String(), m.Address.String()
}

func linksText(m MemberSpec) string {
	link0, link1 := m.links()
	if link1 == "" {
		return "its corosync link at " + link0
	}
	return fmt.Sprintf("its corosync links at %s and, as a fallback, %s", link0, link1)
}

// twoMembers is what a step leaving two members says, as
// design/features/virtual-machines.md asks the preview to.
const twoMembers = "; a cluster of two stops when either member goes down, since neither holds a majority alone"

// The scripts that form a cluster and change its members, each run as root.
// None holds a single quote, so each can run inside sh -c '...'.
const (
	// createClusterScript creates a cluster on its member from its input:
	// the cluster's name, then its link addresses, the second empty for
	// none. A member of that cluster already does nothing.
	createClusterScript = `set -eu
export LC_ALL=C.UTF-8
read -r name
read -r link0
read -r link1 || true
if [ -e /etc/pve/corosync.conf ]; then
  if grep -Eq "^[[:space:]]*cluster_name: $name\$" /etc/pve/corosync.conf; then exit 0; fi
  echo "it belongs to another cluster already" >&2
  exit 3
fi
if [ -n "$link1" ]; then pvecm create "$name" --link0 "$link0" --link1 "$link1"; else pvecm create "$name" --link0 "$link0"; fi
`
	// rootKeyScript prints the key root signs in to the other members
	// with, which Proxmox VE makes as it installs.
	rootKeyScript = `cat /root/.ssh/id_rsa.pub`

	// authorizeScript lets the key it reads sign in as root on every member,
	// in the keys Proxmox VE shares across a cluster; trustedKeyScript
	// fails unless it may.
	authorizeScript = `set -eu
key=$(cat)
file=/etc/pve/priv/authorized_keys
if ! grep -qxF "$key" "$file" 2>/dev/null; then printf "%s\n" "$key" >>"$file"; fi
`
	trustedKeyScript = `key=$(cat)
grep -qxF "$key" /etc/pve/priv/authorized_keys`

	// knownHostScript has root trust the host key line it reads;
	// knownHostCheckScript fails unless it does.
	knownHostScript = `set -eu
line=$(cat)
install -d -m 700 /root/.ssh
if ! grep -qxF "$line" /root/.ssh/known_hosts 2>/dev/null; then printf "%s\n" "$line" >>/root/.ssh/known_hosts; fi
`
	knownHostCheckScript = `line=$(cat)
grep -qxF "$line" /root/.ssh/known_hosts`

	// joinScript joins its member to the cluster of the member its input
	// names first, over SSH, with the link addresses that follow.
	joinScript = `set -eu
export LC_ALL=C.UTF-8
read -r peer
read -r link0
read -r link1 || true
if [ -e /etc/pve/corosync.conf ]; then
  echo "it belongs to a cluster already" >&2
  exit 3
fi
if [ -n "$link1" ]; then pvecm add "$peer" --use_ssh 1 --link0 "$link0" --link1 "$link1"; else pvecm add "$peer" --use_ssh 1 --link0 "$link0"; fi
`

	// delnodeScript takes the member its input names out of the cluster, on
	// another member: the remaining member's expected votes go to 1 first
	// when the input's second line says it is alone, then its root key
	// leaves the shared keys and its folder /etc/pve/nodes.
	delnodeScript = `set -eu
export LC_ALL=C.UTF-8
read -r name
read -r alone
if [ "$alone" = yes ]; then pvecm expected 1; fi
if grep -Eq "^[[:space:]]*name: $name\$" /etc/pve/corosync.conf; then pvecm delnode "$name"; fi
if [ -f /etc/pve/priv/authorized_keys ]; then
  grep -v " root@$name\$" /etc/pve/priv/authorized_keys >/root/lanvoy-keys || true
  cat /root/lanvoy-keys >/etc/pve/priv/authorized_keys
  rm -f /root/lanvoy-keys
fi
rm -rf "/etc/pve/nodes/$name"
`
)

// memberRef names a member for the steps that act on it: its machine, its
// name in the cluster, and, for one joining, its addresses.
type memberRef struct {
	id   int64
	name string
	spec MemberSpec
}

// machine returns the member's machine, which must answer over SSH.
func (s *Service) memberNow(ctx context.Context, m memberRef) (Machine, error) {
	machine, err := s.Machine(ctx, m.id)
	if err != nil {
		return Machine{}, err
	}
	if !machine.OSReached {
		return Machine{}, fmt.Errorf("%s has no system Lanvoy reaches", m.name)
	}
	return machine, nil
}

// lookAt reads the cluster a member belongs to, through Lanvoy's own
// account on it.
func (s *Service) lookAt(ctx context.Context, m Machine) (clusterSight, error) {
	out, err := s.runAsLanvoy(ctx, m, asRoot(AccountName, clusterLookScript), nil)
	if err != nil {
		return clusterSight{}, fmt.Errorf("read the cluster on %s: %w", m.HostName, err)
	}
	return parseClusterLook(m.Address, out)
}

func hasMember(st proxmox.Status, name string) bool {
	return slices.ContainsFunc(st.Members, func(m proxmox.Member) bool { return m.Name == name })
}

// createClusterStep creates the cluster on its first member. The join that
// leaves two members says what a cluster of two means.
type createClusterStep struct {
	s      *Service
	name   string
	member MemberSpec
}

func (st *createClusterStep) Name() string {
	return fmt.Sprintf("Create the Proxmox VE cluster %s on %s, with %s", st.name, st.member.Name, linksText(st.member))
}

// Effects: a cluster is not taken apart again.
func (st *createClusterStep) Effects() changes.Effects { return changes.Effects{} }

func (st *createClusterStep) Done(ctx context.Context) (bool, error) {
	m, err := st.s.memberNow(ctx, memberRef{id: st.member.Machine, name: st.member.Name})
	if err != nil {
		return false, err
	}
	seen, err := st.s.lookAt(ctx, m)
	if err != nil {
		return false, err
	}
	return !seen.status.Standalone && seen.status.Name == st.name, nil
}

func (st *createClusterStep) Do(ctx context.Context) error {
	m, err := st.s.memberNow(ctx, memberRef{id: st.member.Machine, name: st.member.Name})
	if err != nil {
		return err
	}
	link0, link1 := st.member.links()
	if _, err := st.s.runAsLanvoy(ctx, m, asRoot(AccountName, createClusterScript), []byte(st.name+"\n"+link0+"\n"+link1+"\n")); err != nil {
		return fmt.Errorf("create the cluster on %s: %w", st.member.Name, err)
	}
	return nil
}

func (st *createClusterStep) Check(ctx context.Context) error {
	return st.s.awaitCluster(ctx, st.member.Machine, st.member.Name, st.name, st.member.Name)
}

// awaitCluster waits until the member on machine reads the cluster with
// the member named, holding its majority, as corosync takes a moment.
func (s *Service) awaitCluster(ctx context.Context, machine int64, on, cluster, member string) error {
	var last error
	deadline := time.Now().Add(s.joinTimeout)
	for {
		m, err := s.memberNow(ctx, memberRef{id: machine, name: on})
		if err != nil {
			return err
		}
		seen, err := s.lookAt(ctx, m)
		switch {
		case err != nil:
			last = err
		case seen.status.Standalone || seen.status.Name != cluster:
			last = fmt.Errorf("%s is in no cluster %s", on, cluster)
		case !hasMember(seen.status, member):
			last = fmt.Errorf("the cluster %s does not list %s", cluster, member)
		case !seen.status.Quorate:
			last = fmt.Errorf("the cluster %s does not hold its majority", cluster)
		default:
			return nil
		}
		if !time.Now().Before(deadline) {
			return last
		}
		if err := sleepCtx(ctx, s.joinPoll); err != nil {
			return err
		}
	}
}

// joinSteps have a member join the cluster through its peer: root's keys
// in place, then the join, which leaves members in the cluster.
func (s *Service) joinSteps(joiner, peer memberRef, cluster string, members int) []changes.Step {
	return []changes.Step{
		&rootTrustStep{s: s, joiner: joiner, peer: peer},
		&joinStep{s: s, joiner: joiner, peer: peer, cluster: cluster, members: members},
	}
}

// rootTrustStep lets the joining member's root sign in to the cluster's
// members over SSH, and has it trust its peer's host key, which Lanvoy made
// when it installed the peer, so pvecm joins over SSH with no password.
type rootTrustStep struct {
	s            *Service
	joiner, peer memberRef
}

func (st *rootTrustStep) Name() string {
	return fmt.Sprintf("Let root on %s sign in to the cluster's members over SSH with its key, and trust %s's host key, which Lanvoy made",
		st.joiner.name, st.peer.name)
}

// Effects: a cluster's members trust each other's root keys from then on.
func (st *rootTrustStep) Effects() changes.Effects { return changes.Effects{} }

// lines returns the joining member's root key and the line that trusts its
// peer's host key at its address.
func (st *rootTrustStep) lines(ctx context.Context) (joiner, peer Machine, key, known string, err error) {
	if joiner, err = st.s.memberNow(ctx, st.joiner); err != nil {
		return
	}
	if peer, err = st.s.memberNow(ctx, st.peer); err != nil {
		return
	}
	out, err := st.s.runAsLanvoy(ctx, joiner, asRoot(AccountName, rootKeyScript), nil)
	if err != nil {
		err = fmt.Errorf("read root's key on %s: %w", joiner.HostName, err)
		return
	}
	key = strings.TrimSpace(string(out))
	var hostKey string
	if err = st.s.db.QueryRow(ctx, "SELECT host_key FROM live.machine_access WHERE machine_id = $1", peer.ID).Scan(&hostKey); err != nil {
		return
	}
	if _, _, _, _, perr := ssh.ParseAuthorizedKey([]byte(hostKey)); perr != nil {
		err = fmt.Errorf("read %s's host key: %w", peer.HostName, perr)
		return
	}
	known = peer.Address + " " + strings.TrimSpace(hostKey)
	return
}

func (st *rootTrustStep) Done(ctx context.Context) (bool, error) {
	joiner, peer, key, known, err := st.lines(ctx)
	if err != nil {
		return false, err
	}
	if _, err := st.s.runAsLanvoy(ctx, peer, asRoot(AccountName, trustedKeyScript), []byte(key)); err != nil {
		return false, nil
	}
	_, err = st.s.runAsLanvoy(ctx, joiner, asRoot(AccountName, knownHostCheckScript), []byte(known))
	return err == nil, nil
}

func (st *rootTrustStep) Do(ctx context.Context) error {
	joiner, peer, key, known, err := st.lines(ctx)
	if err != nil {
		return err
	}
	if _, err := st.s.runAsLanvoy(ctx, peer, asRoot(AccountName, authorizeScript), []byte(key)); err != nil {
		return fmt.Errorf("let %s's root sign in to %s: %w", joiner.HostName, peer.HostName, err)
	}
	if _, err := st.s.runAsLanvoy(ctx, joiner, asRoot(AccountName, knownHostScript), []byte(known)); err != nil {
		return fmt.Errorf("have %s trust %s's host key: %w", joiner.HostName, peer.HostName, err)
	}
	return nil
}

func (st *rootTrustStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("root on %s is not trusted on %s yet", st.joiner.name, st.peer.name)
	}
	return err
}

// joinStep joins a member to the cluster through its peer, and checks the
// cluster lists it and holds its majority before the next join.
type joinStep struct {
	s            *Service
	joiner, peer memberRef
	cluster      string
	members      int
}

func (st *joinStep) Name() string {
	name := fmt.Sprintf("Join %s to the cluster %s through %s, with %s, and check that the cluster lists it and holds its majority",
		st.joiner.name, st.cluster, st.peer.name, linksText(st.joiner.spec))
	if st.members == 2 {
		name += twoMembers
	}
	return name
}

// Effects: a member is taken out of a cluster only by removing it.
func (st *joinStep) Effects() changes.Effects { return changes.Effects{} }

func (st *joinStep) Done(ctx context.Context) (bool, error) {
	m, err := st.s.memberNow(ctx, st.joiner)
	if err != nil {
		return false, err
	}
	seen, err := st.s.lookAt(ctx, m)
	if err != nil {
		return false, err
	}
	return !seen.status.Standalone && seen.status.Name == st.cluster && hasMember(seen.status, st.joiner.name), nil
}

func (st *joinStep) Do(ctx context.Context) error {
	joiner, err := st.s.memberNow(ctx, st.joiner)
	if err != nil {
		return err
	}
	peer, err := st.s.memberNow(ctx, st.peer)
	if err != nil {
		return err
	}
	link0, link1 := st.joiner.spec.links()
	if _, err := st.s.runAsLanvoy(ctx, joiner, asRoot(AccountName, joinScript), []byte(peer.Address+"\n"+link0+"\n"+link1+"\n")); err != nil {
		return fmt.Errorf("join %s to the cluster %s: %w", st.joiner.name, st.cluster, err)
	}
	return nil
}

func (st *joinStep) Check(ctx context.Context) error {
	return st.s.awaitCluster(ctx, st.peer.id, st.peer.name, st.cluster, st.joiner.name)
}

// formedRecordStep records the cluster just formed, as connecting it does,
// with Lanvoy's own account on its API.
type formedRecordStep struct {
	s             *Service
	name          string
	first         MemberSpec
	clusterSubnet int64
}

func (st *formedRecordStep) Name() string {
	return fmt.Sprintf("Record the cluster %s, trusting its certificate authority, and create Lanvoy's own account on its Proxmox VE API, %s, with the Administrator role and an API token",
		st.name, APIUser)
}

func (st *formedRecordStep) Effects() changes.Effects { return changes.Effects{} }

// steps returns connecting's own steps, on the cluster as its first member
// reads it now.
func (st *formedRecordStep) steps(ctx context.Context) (*clusterRecordStep, *apiAccountStep, error) {
	m, err := st.s.memberNow(ctx, memberRef{id: st.first.Machine, name: st.first.Name})
	if err != nil {
		return nil, nil, err
	}
	c := &connectCluster{s: st.s, p: ConnectClusterParameters{Address: m.Address}}
	seen, err := c.look(ctx)
	if err != nil {
		return nil, nil, err
	}
	return &clusterRecordStep{c: c, seen: seen}, &apiAccountStep{c: c, seen: seen}, nil
}

func (st *formedRecordStep) Done(ctx context.Context) (bool, error) {
	record, account, err := st.steps(ctx)
	if err != nil {
		return false, err
	}
	if done, err := record.Done(ctx); err != nil || !done {
		return false, err
	}
	return account.Done(ctx)
}

func (st *formedRecordStep) Do(ctx context.Context) error {
	record, account, err := st.steps(ctx)
	if err != nil {
		return err
	}
	if err := record.Do(ctx); err != nil {
		return err
	}
	if st.clusterSubnet != 0 {
		if _, err := st.s.db.Exec(ctx, "UPDATE live.clusters SET cluster_subnet = $2 WHERE platform_id = $1",
			record.seen.status.ID, st.clusterSubnet); err != nil {
			return fmt.Errorf("record the cluster's subnet: %w", err)
		}
	}
	return account.Do(ctx)
}

func (st *formedRecordStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the cluster %s is not recorded, or refuses Lanvoy's API token", st.name)
	}
	return err
}

// formedScopeStep gives the person who asked the whole scope on the cluster
// just formed.
type formedScopeStep struct {
	s       *Service
	person  int64
	name    string
	cluster string
	first   int64
}

func (st *formedScopeStep) Name() string {
	return fmt.Sprintf("Give %s, who asked, the whole scope on the cluster %s", st.name, st.cluster)
}

func (st *formedScopeStep) Effects() changes.Effects { return changes.Effects{} }

func (st *formedScopeStep) scope(ctx context.Context) (*clusterScopeStep, error) {
	var platformID string
	if err := st.s.db.QueryRow(ctx, `
		SELECT c.platform_id FROM live.machines m JOIN live.clusters c ON c.id = m.cluster_id WHERE m.id = $1`, st.first).Scan(&platformID); err != nil {
		return nil, fmt.Errorf("find the cluster %s: %w", st.cluster, err)
	}
	return &clusterScopeStep{s: st.s, person: st.person, name: st.name, cluster: st.cluster, platformID: platformID}, nil
}

func (st *formedScopeStep) Done(ctx context.Context) (bool, error) {
	sc, err := st.scope(ctx)
	if err != nil {
		return false, nil
	}
	return sc.Done(ctx)
}

func (st *formedScopeStep) Do(ctx context.Context) error {
	sc, err := st.scope(ctx)
	if err != nil {
		return err
	}
	return sc.Do(ctx)
}

func (st *formedScopeStep) Check(ctx context.Context) error {
	sc, err := st.scope(ctx)
	if err != nil {
		return err
	}
	return sc.Check(ctx)
}

func (s *Service) addMemberAction(raw json.RawMessage) (changes.Action, error) {
	var p AddMemberParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cluster == 0 {
		return nil, errors.New("adding a member needs its cluster")
	}
	if err := checkMember(p.Member, p.ClusterSubnet); err != nil {
		return nil, err
	}
	return &addMember{s: s, p: p}, nil
}

type addMember struct {
	s *Service
	p AddMemberParameters
}

func (a *addMember) Targets() []string {
	return []string{clusterTarget(a.p.Cluster), machineTarget(a.p.Member.Machine)}
}

func (a *addMember) Access() bool { return false }

// operableCluster returns a cluster a change can act on now: read, answering
// and holding its majority.
func (s *Service) operableCluster(ctx context.Context, id int64) (Cluster, error) {
	c, err := s.Cluster(ctx, id)
	if err != nil {
		return Cluster{}, err
	}
	switch {
	case c.Status == nil:
		return Cluster{}, fmt.Errorf("the cluster %s has not been read yet", c.Name)
	case !c.Reachable:
		return Cluster{}, fmt.Errorf("the cluster %s has not answered since %s; a change on it waits until it does", c.Name, c.ReadAt.Format(time.RFC3339))
	case !c.Status.Majority:
		return Cluster{}, fmt.Errorf("the cluster %s has lost its majority, and refuses every change until most of its members answer again", c.Name)
	}
	return c, nil
}

// peerOf returns a member of the cluster other than except that Lanvoy
// reaches, for a step that acts through one.
func (s *Service) peerOf(ctx context.Context, c Cluster, except int64) (memberRef, error) {
	for _, m := range c.Status.Members {
		if m.Machine == 0 || m.Machine == except || !m.Online {
			continue
		}
		machine, err := s.Machine(ctx, m.Machine)
		if err != nil {
			return memberRef{}, err
		}
		if machine.OSReached && machine.Reachable {
			return memberRef{id: machine.ID, name: m.Name}, nil
		}
	}
	return memberRef{}, fmt.Errorf("Lanvoy reaches no other member of the cluster %s that answers", c.Name) //nolint:staticcheck // Lanvoy is a name.
}

func (a *addMember) Steps(ctx context.Context) ([]changes.Step, error) {
	c, err := a.s.operableCluster(ctx, a.p.Cluster)
	if err != nil {
		return nil, err
	}
	peer, err := a.s.peerOf(ctx, c, a.p.Member.Machine)
	if err != nil {
		return nil, err
	}
	steps, err := a.s.memberSteps(ctx, a.p.Subnet, a.p.ClusterSubnet, a.p.Repository, a.p.RequestedBy, a.p.Member)
	if err != nil {
		return nil, err
	}
	// A lone host is a cluster of one, which Proxmox VE makes a cluster it
	// can join before the second member joins, under the host's name, its
	// traffic on the main network, as the host has no other.
	if c.Status.Standalone {
		if a.p.ClusterSubnet != 0 {
			return nil, fmt.Errorf("%s is a lone host, whose cluster's traffic shares the main network; add the member without a subnet of its own", c.Name)
		}
		if !clusterNamePattern.MatchString(c.Name) {
			return nil, fmt.Errorf("%s is a lone host whose name Proxmox VE takes for no cluster: letters, digits and hyphens, at most 15", c.Name)
		}
		host, err := a.s.Machine(ctx, peer.id)
		if err != nil {
			return nil, err
		}
		address, err := netip.ParseAddr(host.Address)
		if err != nil {
			return nil, fmt.Errorf("read %s's address: %w", host.HostName, err)
		}
		steps = append(steps, &createClusterStep{s: a.s, name: c.Name,
			member: MemberSpec{Machine: host.ID, Name: peer.name, Address: address}})
	}
	steps = append(steps, a.s.joinSteps(memberRef{id: a.p.Member.Machine, name: a.p.Member.Name, spec: a.p.Member}, peer,
		c.Name, len(c.Status.Members)+1)...)
	return append(steps, &readClusterStep{s: a.s, cluster: c.ID, name: c.Name}), nil
}

// readClusterStep reads the cluster again, so its members show at once.
type readClusterStep struct {
	s       *Service
	cluster int64
	name    string
}

func (st *readClusterStep) Name() string {
	return fmt.Sprintf("Read the cluster %s again, with its members", st.name)
}

func (st *readClusterStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *readClusterStep) Done(context.Context) (bool, error) { return false, nil }

func (st *readClusterStep) Do(ctx context.Context) error { return st.s.observeCluster(ctx, st.cluster) }

func (st *readClusterStep) Check(ctx context.Context) error {
	c, err := st.s.Cluster(ctx, st.cluster)
	if err == nil && !c.Reachable {
		err = fmt.Errorf("the cluster %s does not answer: %s", st.name, c.ReadError)
	}
	return err
}

func (s *Service) removeMemberAction(raw json.RawMessage) (changes.Action, error) {
	var p RemoveMemberParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cluster == 0 || p.Machine == 0 {
		return nil, errors.New("removing a member needs its cluster and its machine")
	}
	return &removeMember{s: s, p: p}, nil
}

type removeMember struct {
	s *Service
	p RemoveMemberParameters
}

func (a *removeMember) Targets() []string {
	return []string{clusterTarget(a.p.Cluster), machineTarget(a.p.Machine)}
}

func (a *removeMember) Access() bool { return false }

func (a *removeMember) Steps(ctx context.Context) ([]changes.Step, error) {
	c, err := a.s.operableCluster(ctx, a.p.Cluster)
	if err != nil {
		return nil, err
	}
	m, err := a.s.Machine(ctx, a.p.Machine)
	if err != nil {
		return nil, err
	}
	if m.Cluster == nil || m.Cluster.ID != c.ID || m.Cluster.Member == "" {
		return nil, fmt.Errorf("%s is no member of the cluster %s", m.HostName, c.Name)
	}
	if len(c.Status.Members) < 2 {
		return nil, fmt.Errorf("%s is the cluster's only member; a cluster of one has no other to take it out", m.HostName)
	}
	name := m.Cluster.Member
	held, err := a.s.guestsOn(ctx, c.ID, name)
	if err != nil {
		return nil, err
	}
	if len(held) > 0 {
		return nil, fmt.Errorf("%s holds %s; move or delete them before removing it", name, joinNames(held))
	}
	peer, err := a.s.peerOf(ctx, c, m.ID)
	if err != nil {
		return nil, err
	}
	var off changes.Step
	if m.Management != nil {
		off = &shutDownStep{s: a.s, m: m, throughOS: throughOS(m)}
	} else {
		off = &memberOffStep{s: a.s, m: m}
	}
	left := len(c.Status.Members) - 1
	return []changes.Step{
		off,
		&delnodeStep{s: a.s, peer: peer, name: name, cluster: c.Name, left: left},
		&leftStep{s: a.s, m: m, cluster: c.Name, clusterID: c.ID},
	}, nil
}

// guestsOn lists the guests the cluster holds on a member now, as its API
// reads them.
func (s *Service) guestsOn(ctx context.Context, cluster int64, member string) ([]string, error) {
	client, err := s.clusterClient(ctx, cluster)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	r, err := client.Resources(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the cluster's guests: %w", err)
	}
	var held []string
	for _, g := range r.Guests {
		if g.Node == member {
			// The cluster's list names a guest made a moment ago only once
			// its member reports it.
			name := g.Name
			if name == "" {
				name = "guest"
			}
			held = append(held, fmt.Sprintf("%s %d", name, g.ID))
		}
	}
	return held, nil
}

// memberOffStep shuts a member without a management interface down through
// its system, and waits until it no longer answers.
type memberOffStep struct {
	s *Service
	m Machine
}

func (st *memberOffStep) Name() string {
	return fmt.Sprintf("Shut down %s through its operating system, and wait until it no longer answers", st.m.HostName)
}

func (st *memberOffStep) Effects() changes.Effects {
	return changes.Effects{Stops: []string{everything(st.m, "")}}
}

func (st *memberOffStep) answers(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, st.s.readTimeout)
	defer cancel()
	session, err := st.s.dialAsLanvoy(ctx, st.m)
	if err != nil {
		return false
	}
	_ = session.Close()
	return true
}

func (st *memberOffStep) Done(ctx context.Context) (bool, error) { return !st.answers(ctx), nil }

func (st *memberOffStep) Do(ctx context.Context) error {
	var missing *ssh.ExitMissingError
	if _, err := st.s.runAsLanvoy(ctx, st.m, poweroffScript, nil); err != nil && !errors.As(err, &missing) {
		return fmt.Errorf("ask %s's operating system to shut down: %w", st.m.HostName, err)
	}
	return st.s.waitFor(ctx, func(ctx context.Context) bool { return !st.answers(ctx) }, func() error {
		return fmt.Errorf("%s still answered %s after it was asked to shut down", st.m.HostName, st.s.powerTimeout)
	})
}

func (st *memberOffStep) Check(ctx context.Context) error {
	if st.answers(ctx) {
		return fmt.Errorf("%s still answers", st.m.HostName)
	}
	return nil
}

// delnodeStep takes a member that is off out of its cluster, through
// another member.
type delnodeStep struct {
	s       *Service
	peer    memberRef
	name    string
	cluster string
	left    int
}

func (st *delnodeStep) Name() string {
	name := fmt.Sprintf("Take %s out of the cluster %s through %s: delete it from the cluster, its root key from the members' keys and its folder from /etc/pve/nodes, and check that the cluster holds its majority",
		st.name, st.cluster, st.peer.name)
	if st.left == 1 {
		name = fmt.Sprintf("Take %s out of the cluster %s through %s, which takes 1 expected vote first, as the member that remains: delete it from the cluster, its root key from the members' keys and its folder from /etc/pve/nodes, and check that the cluster holds its majority",
			st.name, st.cluster, st.peer.name)
	}
	if st.left == 2 {
		name += twoMembers
	}
	return name
}

// Effects: a member out of its cluster joins again only once installed anew.
func (st *delnodeStep) Effects() changes.Effects { return changes.Effects{} }

func (st *delnodeStep) Done(ctx context.Context) (bool, error) {
	m, err := st.s.memberNow(ctx, st.peer)
	if err != nil {
		return false, err
	}
	seen, err := st.s.lookAt(ctx, m)
	if err != nil {
		return false, err
	}
	return !hasMember(seen.status, st.name) && seen.status.Quorate, nil
}

func (st *delnodeStep) Do(ctx context.Context) error {
	m, err := st.s.memberNow(ctx, st.peer)
	if err != nil {
		return err
	}
	alone := "no"
	if st.left == 1 {
		alone = "yes"
	}
	if _, err := st.s.runAsLanvoy(ctx, m, asRoot(AccountName, delnodeScript), []byte(st.name+"\n"+alone+"\n")); err != nil {
		return fmt.Errorf("take %s out of the cluster %s: %w", st.name, st.cluster, err)
	}
	return nil
}

func (st *delnodeStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the cluster %s still lists %s, or does not hold its majority", st.cluster, st.name)
	}
	return err
}

// leftFlag is the flag of a machine that left its cluster, off.
func leftFlag(machine int64) string { return fmt.Sprintf("left cluster:%d", machine) }

// leftStep records that the member left its cluster, and flags it until it
// is installed anew or wiped, as starting it as it is would disturb the
// cluster.
type leftStep struct {
	s         *Service
	m         Machine
	cluster   string
	clusterID int64
}

func (st *leftStep) Name() string {
	return fmt.Sprintf("Record that %s left the cluster %s, and flag it until it is installed anew or wiped: started as it is, it would disturb the cluster",
		st.m.HostName, st.cluster)
}

func (st *leftStep) Effects() changes.Effects { return changes.Effects{} }

func (st *leftStep) Done(ctx context.Context) (bool, error) {
	var member bool
	err := st.s.db.QueryRow(ctx, "SELECT member_name IS NOT NULL FROM live.machines WHERE id = $1", st.m.ID).Scan(&member)
	return !member, err
}

func (st *leftStep) Do(ctx context.Context) error {
	err := pgx.BeginFunc(ctx, st.s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE live.machines SET cluster_id = NULL, member_name = NULL, maintenance_since = NULL, maintenance_change = NULL
			WHERE id = $1`, st.m.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM live.maintenance_guests WHERE member_id = $1", st.m.ID)
		return err
	})
	if err != nil {
		return err
	}
	if st.s.flags != nil {
		if err := st.s.flags.Raise(ctx, leftFlag(st.m.ID), flags.Attention, fmt.Sprintf(
			"%s left the cluster %s and is off: install it anew or wipe it before starting it, since started as it is it would disturb the cluster.",
			st.m.HostName, st.cluster)); err != nil {
			return err
		}
	}
	st.s.notify(st.m.ID)
	st.s.notifyCluster(st.clusterID)
	return nil
}

func (st *leftStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s is still recorded as a member", st.m.HostName)
	}
	return err
}
