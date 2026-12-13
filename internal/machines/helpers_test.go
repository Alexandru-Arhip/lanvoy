package machines

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/pbs/pbstest"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish/redfishtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// pretendUser is an account on a pretend machine.
type pretendUser struct {
	password string
	keys     []ssh.PublicKey
	sudo     bool
	comment  string
	expired  bool
}

// pretendMachine is a Debian machine as far as the connector can tell: it
// answers the connector's scripts and keeps the accounts they create.
type pretendMachine struct {
	mu       sync.Mutex
	address  string
	facts    Facts
	hostKey  ssh.Signer
	users    map[string]*pretendUser
	answers  bool
	breakAcc bool // The account script fails.
	// sshd refuses local users, as a DenyUsers line would.
	refuseSignIn bool
	settings     Settings
	imageConsole bool // The machine's own settings send the console to serial.
	archive      map[string]pretendPackage
	installed    map[string]bool // By choice or not.
	running      map[string]bool // Services.
	sourcesFail  string          // apt cannot fetch a source, as apt says.
	pending      []pretendUpdate
	versions     map[string]string // Installed versions of the packages pending.
	dpkgLog      []string          // Upgrades, as the read script prints them.
	dpkgAt       int64
	restartLater bool   // A kernel was installed and awaits a restart.
	silentAfter  bool   // The machine does not answer after a restart.
	failApply    string // What apt says as applying updates fails; empty when it works.
	pendingRuns  int
	network      pretendNetwork
	netconf      pretendNetconf
	slow         bool // Reads wait until the reader gives up.
	reads        int
	// power is the machine's management interface, whose power decides
	// whether the machine answers; a start after it was off is a new boot.
	power  *redfishtest.Interface
	wasOff bool
	// whereInstalled is what installedScript prints: the disk the system
	// runs from, and the addresses on each card.
	whereInstalled string
	// trustedAuthority is the terminal authority sshd trusts; empty for
	// none.
	trustedAuthority string
	// dropsAtPoweroff: the connection ends before poweroff's status
	// arrives.
	dropsAtPoweroff bool
	// cluster is the pretend Proxmox VE cluster the machine is a member of;
	// nil for none. pveVersion is the Proxmox VE it runs; empty for 9.3.1.
	cluster    *proxmoxtest.Cluster
	pveVersion string
	// knownHosts are root's; peers, the machines a join reaches by address;
	// failJoins, how many joins fail before one works; links, the corosync
	// links it was created or joined with.
	knownHosts []string
	peers      map[string]*pretendMachine
	failJoins  int
	// silentJoins, how many joins end well and join nothing, as when
	// corosync does not take the member.
	silentJoins int
	links       []string
	// goesDown: without a management interface, shutting down stops it
	// answering.
	goesDown bool
	// hardware is what readHardwareShell prints of its parts; empty for
	// nothing.
	hardware string
	// sudoLater: sudo is missing for this many checks, as on Proxmox before
	// it fetches sudo.
	sudoLater int
	// console is what a member's guests print on their consoles; consoles,
	// the guests whose console the member holds. setUp, where set, sets up a
	// container from inside, as the member's pct exec runs it. cloudInit is
	// what a guest's cloud-init status says; empty for done.
	console   string
	consoles  map[int]bool
	setUp     func(id int, inside []byte) error
	cloudInit string
	// rootFS is what the machine runs from, as rootScript prints it; empty
	// for ext4 on vda1. replace, where set, replaces a pool's disk, as
	// replaceScript does, from its input; wipe wipes a disk as wipeScript
	// does, and returns its task.
	rootFS  string
	replace func(input []byte) error
	wipe    func(input []byte) (string, error)
	// backup is the pretend Proxmox Backup Server it runs; nil for none.
	// zfsPools are its ZFS pools, and datasets the datastores' datasets
	// created on them, with their mount points.
	backup   *pbstest.Server
	zfsPools []string
	datasets map[string]string
	// units are its system services, by name, and systemState its system's
	// state; with none, the read prints no services.
	units       map[string]*pretendUnit
	systemState string
	// docker is its Docker Engine; nil for none.
	docker *pretendDocker
}

// powered ties a pretend machine to its management interface, powered on.
func (p *pretendMachine) powered(i *redfishtest.Interface) {
	i.Update(func(s *redfishtest.System) { s.Power = management.PowerOn })
	p.mu.Lock()
	defer p.mu.Unlock()
	p.power = i
}

// on reports whether the machine has power, and starts it anew after it was
// off.
func (p *pretendMachine) on() bool {
	if p.power == nil {
		return true
	}
	if p.power.System().Power != management.PowerOn {
		p.wasOff = true
		return false
	}
	if p.wasOff {
		p.wasOff = false
		p.facts.BootID = newHandle()
		p.facts.StartedAt = p.facts.StartedAt.Add(time.Hour)
	}
	return true
}

func newPretendMachine(t *testing.T, address, hostName string, givenKey ssh.PublicKey) *pretendMachine {
	t.Helper()
	hostKey, _ := newSSHKey(t)
	return &pretendMachine{
		address: address,
		facts: Facts{
			SystemUUID:   newHandle(),
			HostName:     hostName,
			Distribution: "debian",
			Version:      "13",
			Kernel:       "6.12.48+deb13-cloud-amd64",
			StartedAt:    time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC),
			TimeZone:     "Etc/UTC",
			BootID:       newHandle(),
		},
		hostKey: hostKey,
		users: map[string]*pretendUser{
			"debian": {password: "correct horse battery", keys: []ssh.PublicKey{givenKey}, sudo: true},
		},
		answers: true,
		settings: Settings{
			TimeDaemon: "timesyncd", TimeServers: []string{"0.debian.pool.ntp.org"}, LanvoyTimeServers: []string{},
			Console: Console{Boot: "grub", Next: true, Now: true, Getty: true},
		},
		imageConsole: true,
		network:      defaultNetwork(),
		archive: map[string]pretendPackage{
			"nginx":             {official: true, deps: []string{"nginx-common"}, services: []string{"nginx.service"}},
			"nginx-common":      {official: true},
			"chrony":            {official: true, services: []string{"chrony.service"}, replaces: []string{"systemd-timesyncd"}},
			"systemd-timesyncd": {official: true, services: []string{"systemd-timesyncd.service"}},
			"htop":              {official: true},
			"openssh-server":    {official: true, services: []string{"ssh.service"}},
			"sudo":              {official: true},
			"docker-ce":         {official: false, services: []string{"docker.service"}},
		},
		installed: map[string]bool{"openssh-server": true, "sudo": true, "systemd-timesyncd": true},
		versions:  map[string]string{},
		running:   map[string]bool{"ssh.service": true, "systemd-timesyncd.service": true},
	}
}

// pretendNetwork is a pretend machine's network, as ip and lldpcli
// report it.
type pretendNetwork struct {
	links     []map[string]any
	addrs     []map[string]any
	routes    []map[string]any
	neighbors []map[string]any
	lldp      string
}

// link returns an ip -j -d link entry.
func link(name, kind string, up bool, extra map[string]any) map[string]any {
	l := map[string]any{"ifname": name, "link_type": "ether", "address": "52:54:00:00:00:01", "flags": []string{"BROADCAST", "MULTICAST"}}
	if up {
		l["flags"] = []string{"BROADCAST", "MULTICAST", "UP", "LOWER_UP"}
	}
	if kind != "" {
		l["linkinfo"] = map[string]any{"info_kind": kind}
	}
	for k, v := range extra {
		l[k] = v
	}
	return l
}

func defaultNetwork() pretendNetwork {
	return pretendNetwork{
		links: []map[string]any{
			link("lo", "", true, map[string]any{"flags": []string{"LOOPBACK", "UP", "LOWER_UP"}, "link_type": "loopback"}),
			link("eth0", "", true, nil),
		},
		addrs: []map[string]any{
			{"ifname": "eth0", "addr_info": []map[string]any{{"family": "inet", "local": "192.168.150.11", "prefixlen": 24}}},
		},
		routes: []map[string]any{
			{"dst": "default", "gateway": "192.168.150.1", "dev": "eth0", "protocol": "dhcp"},
			{"dst": "192.168.150.0/24", "dev": "eth0", "protocol": "kernel"},
		},
		neighbors: []map[string]any{{"dst": "192.168.150.1", "dev": "eth0", "lladdr": "52:54:00:78:3d:6e", "state": []string{"REACHABLE"}}},
	}
}

// pretendUpdate is an update pending on a pretend machine.
type pretendUpdate struct {
	name, to string
	security bool
}

// pretendPackage is a package in a pretend machine's repositories.
type pretendPackage struct {
	official bool
	deps     []string
	services []string
	replaces []string
}

// updatesRun answers updatesScript: it works out, plans, applies or checks
// the pretend machine's updates, and restarts it.
func (p *pretendMachine) updatesRun(args []string) ([]byte, error) {
	inst := func(u pretendUpdate) string {
		suite := "Debian:13.8/stable"
		if u.security {
			suite = "Debian-Security:13/stable-security"
		}
		if from := p.versions[u.name]; from != "" {
			return fmt.Sprintf("sim=Inst %s [%s] (%s %s [amd64])", u.name, from, u.to, suite)
		}
		return fmt.Sprintf("sim=Inst %s (%s %s [amd64])", u.name, u.to, suite)
	}
	var out []string
	switch args[0] {
	case "pending":
		p.pendingRuns++
		if p.sourcesFail != "" {
			return []byte("update_error=" + p.sourcesFail + "\n"), nil
		}
		for _, u := range p.pending {
			out = append(out, inst(u), "origin="+u.name+"|official")
		}
		out = append(out, "apt_lists_at=1000", fmt.Sprintf("dpkg_at=%d", p.dpkgAt))
	case "plan":
		for _, arg := range args[1:] {
			name, version, _ := strings.Cut(arg, "=")
			for _, u := range p.pending {
				if u.name == name && u.to == version {
					out = append(out, inst(u), "origin="+u.name+"|official")
					for _, unit := range p.archive[u.name].services {
						if p.running[unit] && p.versions[u.name] != "" {
							out = append(out, "service="+unit)
						}
					}
				}
			}
		}
	case "apply":
		if p.failApply != "" {
			return nil, errors.New("exit status 100: " + p.failApply)
		}
		for _, arg := range args[1:] {
			name, version, _ := strings.Cut(arg, "=")
			p.dpkgLog = append(p.dpkgLog, fmt.Sprintf("2026-11-27 10:%02d:00|%s:amd64|%s|%s", len(p.dpkgLog), name, p.versions[name], version))
			p.versions[name] = version
			p.restartLater = p.restartLater || isKernel(name)
			p.pending = slices.DeleteFunc(p.pending, func(u pretendUpdate) bool { return u.name == name })
		}
		p.dpkgAt++
	case "state":
		for _, arg := range args[1:] {
			if name, version, ok := strings.Cut(arg, "="); ok && p.versions[name] == version {
				out = append(out, "current="+name)
			}
		}
	case "restart":
		p.facts.BootID = newHandle()
		p.facts.StartedAt = p.facts.StartedAt.Add(time.Hour)
		p.restartLater = false
		if p.silentAfter {
			p.answers = false
		}
	}
	return []byte(strings.Join(out, "\n") + "\n"), nil
}

// packagesRun answers packagesScript: it plans, applies or checks the plan
// its arguments name, as apt would on a small archive.
func (p *pretendMachine) packagesRun(args []string) ([]byte, error) {
	mode := args[0]
	var install, auto, remove []string
	for _, t := range args[1:] {
		switch t[0] {
		case '+':
			install = append(install, t[1:])
		case '~':
			auto = append(auto, t[1:])
		case '-':
			remove = append(remove, t[1:])
		}
	}
	// What apt would install and remove.
	var added, removed []string
	var unknown string
	for _, n := range slices.Concat(install, auto) {
		pkg, ok := p.archive[n]
		if !ok {
			unknown = n
			continue
		}
		for _, d := range append([]string{n}, pkg.deps...) {
			if _, here := p.installed[d]; !here && !slices.Contains(added, d) {
				added = append(added, d)
			}
		}
		for _, r := range pkg.replaces {
			if _, here := p.installed[r]; here {
				removed = append(removed, r)
			}
		}
	}
	for _, n := range remove {
		if _, here := p.installed[n]; !here {
			continue
		}
		removed = append(removed, n)
		// The dependencies it brought go with it, as --auto-remove does.
		for _, d := range p.archive[n].deps {
			if manual, here := p.installed[d]; here && !manual {
				removed = append(removed, d)
			}
		}
	}
	var out []string
	switch mode {
	case "plan":
		if p.sourcesFail != "" {
			return []byte("update_error=" + p.sourcesFail + "\n"), nil
		}
		if unknown != "" {
			return []byte("sim=E: Unable to locate package " + unknown + "\n"), nil
		}
		for _, n := range removed {
			out = append(out, "sim=Remv "+n+" [1.0]")
		}
		for _, n := range added {
			out = append(out, "sim=Inst "+n+" (1.0 Debian:13/stable [amd64])")
		}
		origin := func(n string) string {
			if p.archive[n].official {
				return "official"
			}
			return "other"
		}
		for _, n := range slices.Concat(added, remove) {
			out = append(out, "origin="+n+"|"+origin(n))
		}
		for _, n := range removed {
			for _, unit := range p.archive[n].services {
				if p.running[unit] {
					out = append(out, "service=stops|"+unit)
				}
			}
			if p.installed[n] {
				out = append(out, "manual="+n)
			}
		}
		for _, n := range slices.Concat(install, auto) {
			if _, here := p.installed[n]; here {
				out = append(out, "installed="+n)
			}
		}
	case "apply":
		for _, n := range removed {
			delete(p.installed, n)
			for _, unit := range p.archive[n].services {
				delete(p.running, unit)
			}
		}
		for _, n := range added {
			p.installed[n] = false
			for _, unit := range p.archive[n].services {
				p.running[unit] = true
			}
		}
		for _, n := range install {
			p.installed[n] = true
		}
		for _, n := range auto {
			p.installed[n] = false
		}
	case "state":
		for _, n := range slices.Concat(install, auto, remove) {
			if manual, here := p.installed[n]; here {
				out = append(out, "installed="+n)
				if manual {
					out = append(out, "manual="+n)
				}
			}
		}
	}
	return []byte(strings.Join(out, "\n") + "\n"), nil
}

func (p *pretendMachine) user(name string) (pretendUser, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	u, ok := p.users[name]
	if !ok {
		return pretendUser{}, false
	}
	return *u, true
}

func (p *pretendMachine) setHostKey(t *testing.T) {
	t.Helper()
	key, _ := newSSHKey(t)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hostKey = key
}

// pretendDialer reaches pretend machines by address.
type pretendDialer struct {
	mu       sync.Mutex
	machines map[string]*pretendMachine
}

// add makes p reachable at its address, while machines are reached.
func (d *pretendDialer) add(p *pretendMachine) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.machines[p.address] = p
}

// at returns the machine at address; nil for none.
func (d *pretendDialer) at(address string) *pretendMachine {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.machines[address]
}

func (d *pretendDialer) Dial(_ context.Context, address, username string, auth sshconn.Auth, hostKey ssh.PublicKey) (sshconn.Machine, error) {
	d.mu.Lock()
	p, ok := d.machines[address]
	d.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("reach %s: no route to host", address)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.answers || !p.on() {
		return nil, fmt.Errorf("reach %s: connection timed out", address)
	}
	shown := p.hostKey.PublicKey()
	if hostKey != nil && !bytes.Equal(hostKey.Marshal(), shown.Marshal()) {
		return nil, sshconn.ErrHostKeyChanged
	}
	u, ok := p.users[username]
	if !ok || u.expired {
		return nil, sshconn.ErrAuthFailed
	}
	signedIn := auth.Password != "" && auth.Password == u.password
	if len(auth.PrivateKey) > 0 {
		signer, err := ssh.ParsePrivateKey(auth.PrivateKey)
		if err != nil {
			return nil, err
		}
		for _, k := range u.keys {
			if bytes.Equal(k.Marshal(), signer.PublicKey().Marshal()) {
				signedIn = true
			}
		}
	}
	if !signedIn {
		return nil, sshconn.ErrAuthFailed
	}
	return &pretendSession{machine: p, username: username, hostKey: shown}, nil
}

type pretendSession struct {
	machine  *pretendMachine
	username string
	hostKey  ssh.PublicKey
}

func (s *pretendSession) Stream(ctx context.Context, script string, r io.Reader) ([]byte, error) {
	stdin, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return s.Run(ctx, script, stdin)
}

func (s *pretendSession) Run(ctx context.Context, script string, stdin []byte) ([]byte, error) {
	p := s.machine
	if script == readScript {
		p.mu.Lock()
		p.reads++
		slow := p.slow
		p.mu.Unlock()
		if slow {
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	u := p.users[s.username]
	privileged := s.username == "root" || u.sudo
	if out, ok, err := p.clusterRun(s.username, privileged, script, stdin); ok {
		return out, err
	}
	if out, ok, err := p.backupRun(s.username, privileged, script, stdin); ok {
		return out, err
	}
	if out, ok, err := p.servicesRun(privileged, script, stdin); ok {
		return out, err
	}
	if out, ok, err := p.dockerRun(privileged, script, stdin); ok {
		return out, err
	}
	if rest, ok := strings.CutPrefix(script, "sudo -n sh -s -- "); ok && string(stdin) == netconfScript {
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		return p.netconfRun(strings.Fields(rest))
	}
	switch script {
	case rootScript:
		return []byte(cmpOr(p.rootFS, "ext4 /dev/vda1") + "\n"), nil
	case asRoot(AccountName, replaceScript):
		switch {
		case !privileged:
			return nil, errors.New("exit status 1: sudo: a password is required")
		case p.replace == nil:
			return nil, errors.New("exit status 127: zpool: not found")
		}
		return nil, p.replace(stdin)
	case asRoot(AccountName, wipeScript):
		switch {
		case !privileged:
			return nil, errors.New("exit status 1: sudo: a password is required")
		case p.wipe == nil:
			return nil, errors.New("exit status 127: pvesh: not found")
		}
		upid, err := p.wipe(stdin)
		if err != nil {
			return nil, fmt.Errorf("exit status 2: %w", err)
		}
		return []byte(upid + "\n"), nil
	}
	if script == readNetworkShell {
		return p.networkOutput(), nil
	}
	if script == readResolversShell {
		return p.resolversOutput(), nil
	}
	if rest, ok := strings.CutPrefix(script, "sudo -n sh -s -- "); ok && string(stdin) == updatesScript {
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		return p.updatesRun(strings.Fields(rest))
	}
	if rest, ok := strings.CutPrefix(script, "sudo -n sh -s -- "); ok && string(stdin) == packagesScript {
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		return p.packagesRun(strings.Fields(rest))
	}
	switch script {
	case poweroffScript:
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		if p.power != nil {
			p.power.Update(func(s *redfishtest.System) { s.Power = management.PowerOff })
		} else if p.goesDown {
			p.answers = false
		}
		if p.dropsAtPoweroff {
			return nil, fmt.Errorf("%w", &ssh.ExitMissingError{})
		}
		return nil, nil
	case readScript:
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		f := p.facts
		out := fmt.Appendf(nil, "system_uuid=%s\nserial_number=%s\nhost_name=%s\ndistribution=%s\nversion=%s\nkernel=%s\nstarted=%d\ntime_zone=%s\nboot_id=%s\n",
			strings.ToUpper(f.SystemUUID), f.SerialNumber, f.HostName, f.Distribution, f.Version, f.Kernel, f.StartedAt.Unix(), f.TimeZone, f.BootID)
		// As readHardwareShell prints them.
		out = fmt.Appendf(out, "virtualization=%s\nmaker=%s\nmodel=%s\n%s", f.Virtualization, f.Maker, f.Model, p.hardware)
		// As the read script prints them: each user, then that they were read.
		names := slices.Sorted(maps.Keys(p.users))
		for _, name := range names {
			u := p.users[name]
			expires := ""
			if u.expired {
				expires = "1"
			}
			var keys []string
			for _, k := range u.keys {
				keys = append(keys, ssh.FingerprintSHA256(k))
			}
			out = fmt.Appendf(out, "user=%s|%s|%s|%s\n", name, u.comment, expires, strings.Join(keys, ","))
		}
		out = append(out, "users_read=yes\n"...)
		st := p.settings
		yes := func(b bool) string {
			if b {
				return "yes"
			}
			return "no"
		}
		getty := "inactive"
		if st.Console.Getty {
			getty = "active"
		}
		out = fmt.Appendf(out, "time_daemon=%s\ntime_servers=%s\ntime_lanvoy=%s\nconsole=%s %s %s %s %s\nsettings_read=yes\n",
			st.TimeDaemon, strings.Join(st.TimeServers, " "), strings.Join(st.LanvoyTimeServers, " "),
			st.Console.Boot, yes(st.Console.Next), yes(st.Console.Now), getty, yes(st.Console.Lanvoy))
		for _, name := range slices.Sorted(maps.Keys(p.installed)) {
			if !p.installed[name] {
				continue
			}
			origin := "other"
			if p.archive[name].official {
				origin = "official"
			}
			out = fmt.Appendf(out, "origin=%s|%s\n", name, origin)
		}
		out = append(out, "proxmox_repositories=\npackages_read=yes\n"...)
		restart := "no"
		if p.restartLater {
			restart = "yes"
		}
		out = fmt.Appendf(out, "apt_lists_at=1000\ndpkg_at=%d\nrestart_needed=%s\nupdates_itself=yes\n", p.dpkgAt, restart)
		for _, line := range p.dpkgLog {
			out = fmt.Appendf(out, "dpkg_upgrade=%s\n", line)
		}
		out = append(out, "updates_read=yes\n"...)
		out = append(out, p.networkOutput()...)
		out = append(out, p.resolversOutput()...)
		out = append(out, p.servicesOutput()...)
		out = append(out, p.dockerOutput()...)
		// As the read script prints them: every product, empty when absent.
		for _, product := range products {
			version := ""
			for _, installed := range f.Products {
				if installed.Name == product.name {
					version = installed.Version
				}
			}
			out = fmt.Appendf(out, "%s=%s\n", product.key, version)
		}
		return out, nil
	case asRoot(s.username, lanvoyAccountScript), asRoot(s.username, emergencyAccountScript):
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		if p.breakAcc {
			return nil, errors.New("exit status 1: useradd: cannot lock /etc/passwd")
		}
		name := AccountName
		if script == asRoot(s.username, emergencyAccountScript) {
			name = EmergencyAccount
		}
		var keys []ssh.PublicKey
		for line := range strings.Lines(string(stdin)) {
			key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
			if err != nil {
				return nil, fmt.Errorf("exit status 1: no key: %w", err)
			}
			keys = append(keys, key)
		}
		p.users[name] = &pretendUser{keys: keys, sudo: true}
		return nil, nil
	case emergencyStateScript:
		e, ok := p.users[EmergencyAccount]
		if !ok {
			return nil, nil
		}
		out := "nosudo\n"
		if e.sudo {
			out = "sudo\n"
		}
		for _, k := range e.keys {
			out += string(ssh.MarshalAuthorizedKey(k))
		}
		return []byte(out), nil
	case installedScript:
		return []byte(p.whereInstalled), nil
	case asRoot(AccountName, trustedScript):
		if p.trustedAuthority == "" {
			return []byte("0\n"), nil
		}
		return []byte(p.trustedAuthority + "\n1\n"), nil
	case asRoot(AccountName, trustScript):
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		p.trustedAuthority = strings.TrimSpace(string(stdin))
		return nil, nil
	case zoneKnownScript:
		zone := strings.TrimSpace(string(stdin))
		if !slices.Contains([]string{"Etc/UTC", "Europe/Bucharest", "America/New_York"}, zone) {
			return nil, errors.New("exit status 1")
		}
		return nil, nil
	case setZoneScript:
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		p.facts.TimeZone = strings.TrimSpace(string(stdin))
		return nil, nil
	case sudoCheck:
		if p.sudoLater > 0 {
			p.sudoLater--
			return nil, errors.New("exit status 127: sh: 1: sudo: not found")
		}
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		return nil, nil
	case asRoot(AccountName, accountScript):
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		lines := strings.Split(string(stdin), "\n")
		for len(lines) < 4 {
			lines = append(lines, "")
		}
		user, previous, comment, state := lines[0], lines[1], lines[2], lines[3]
		if old, ok := p.users[previous]; ok && previous != "" && previous != user {
			if !strings.HasSuffix(old.comment, LanvoyMark) {
				return nil, fmt.Errorf("exit status 3: a user %s exists on this machine, and Lanvoy does not keep it", previous)
			}
			if _, taken := p.users[user]; taken {
				return nil, fmt.Errorf("exit status 3: a user %s exists on this machine already", user)
			}
			p.users[user] = old
			delete(p.users, previous)
		}
		u, exists := p.users[user]
		if exists && !strings.HasSuffix(u.comment, LanvoyMark) {
			return nil, fmt.Errorf("exit status 3: a user %s exists on this machine, and Lanvoy does not keep it", user)
		}
		if !exists {
			if state != "active" {
				return nil, nil
			}
			u = &pretendUser{}
			p.users[user] = u
		}
		u.comment = comment
		if state != "active" {
			u.expired, u.sudo, u.keys = true, false, nil
			return nil, nil
		}
		u.expired, u.sudo, u.keys = false, true, nil
		for _, line := range lines[4:] {
			if strings.TrimSpace(line) == "" {
				continue
			}
			key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
			if err != nil {
				return nil, fmt.Errorf("exit status 1: no key: %w", err)
			}
			u.keys = append(u.keys, key)
		}
		return nil, nil
	case asRoot(AccountName, userScript):
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		lines := strings.Split(string(stdin), "\n")
		for len(lines) < 2 {
			lines = append(lines, "")
		}
		user, comment := lines[0], lines[1]
		u, exists := p.users[user]
		if exists && !strings.HasSuffix(u.comment, LanvoyMark) {
			return nil, fmt.Errorf("exit status 3: a user %s exists on this machine, and Lanvoy does not keep it", user)
		}
		if !exists {
			u = &pretendUser{}
			p.users[user] = u
		}
		u.comment, u.expired, u.keys = comment, false, nil
		keys, err := pretendKeys(lines[2:])
		if err != nil {
			return nil, err
		}
		u.keys = keys
		return nil, nil
	case signInCheck:
		lines := strings.Split(string(stdin), "\n")
		u, ok := p.users[lines[0]]
		keys, err := pretendKeys(lines[1:])
		switch {
		case err != nil:
			return nil, err
		case !ok || u.expired:
			return nil, fmt.Errorf("exit status 3: %s cannot sign in: there is no such user, or it has expired", lines[0])
		case p.refuseSignIn:
			return nil, fmt.Errorf("exit status 3: %s cannot sign in: sshd denies it", lines[0])
		case !slices.EqualFunc(keys, u.keys, func(a, b ssh.PublicKey) bool { return bytes.Equal(a.Marshal(), b.Marshal()) }):
			return nil, fmt.Errorf("exit status 3: %s cannot sign in: its keys are not the ones Lanvoy put there", lines[0])
		}
		return nil, nil
	case asRoot(AccountName, lockUserScript), asRoot(AccountName, removeUserScript):
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		user := strings.TrimSpace(string(stdin))
		u, exists := p.users[user]
		switch {
		case !exists:
			return nil, nil
		case !strings.HasSuffix(u.comment, LanvoyMark):
			return nil, fmt.Errorf("exit status 3: a user %s exists on this machine, and Lanvoy does not keep it", user)
		case script == asRoot(AccountName, lockUserScript):
			u.expired = true
		default:
			delete(p.users, user)
		}
		return nil, nil
	case asRoot(AccountName, renameScript):
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		lines := strings.Split(string(stdin), "\n")
		p.facts.HostName = lines[1]
		return nil, nil
	case nameStateScript:
		return []byte(p.facts.HostName + "\nyes\n"), nil
	case asRoot(AccountName, timesyncdScript), asRoot(AccountName, chronyScript):
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		servers := strings.Fields(string(stdin))
		p.settings.LanvoyTimeServers = append([]string{}, servers...)
		p.settings.TimeServers = append([]string{}, servers...)
		if len(servers) == 0 {
			p.settings.TimeServers = []string{"0.debian.pool.ntp.org"}
		}
		return nil, nil
	case asRoot(AccountName, consoleOnScript):
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		p.settings.Console.Next, p.settings.Console.Getty, p.settings.Console.Lanvoy = true, true, true
		return nil, nil
	case asRoot(AccountName, consoleOffScript):
		if !privileged {
			return nil, errors.New("exit status 1: sudo: a password is required")
		}
		if p.settings.Console.Lanvoy {
			p.settings.Console.Lanvoy, p.settings.Console.Next = false, p.imageConsole
		}
		return nil, nil
	case userStateScript:
		u, ok := p.users[strings.TrimSpace(string(stdin))]
		switch {
		case !ok:
			return []byte("absent\n"), nil
		case u.expired:
			return []byte("expired\n" + u.comment + "\n"), nil
		}
		return []byte("active\n" + u.comment + "\n"), nil
	}
	return nil, fmt.Errorf("the pretend machine does not know the script %q", script)
}

// pretendKeys reads authorized_keys lines, skipping empty ones.
func pretendKeys(lines []string) ([]ssh.PublicKey, error) {
	var keys []ssh.PublicKey
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			return nil, fmt.Errorf("exit status 1: no key: %w", err)
		}
		keys = append(keys, key)
	}
	return keys, nil
}

func (s *pretendSession) HostKey() ssh.PublicKey { return s.hostKey }

func (s *pretendSession) Shell(context.Context, int, int) (sshconn.Shell, error) {
	return nil, errors.New("the pretend machine has no shell")
}

func (s *pretendSession) Follow(_ context.Context, script string) (io.ReadCloser, error) {
	return s.machine.follow(script)
}
func (s *pretendSession) Close() error { return nil }

// fakeApprovers lets one admin approve with one code.
type fakeApprovers struct{ admin int64 }

func (a fakeApprovers) MayApprove(_ context.Context, personID int64, _ []string) (bool, error) {
	return personID == a.admin, nil
}

// ScopeReasons: the machines tests give everyone every scope.
func (a fakeApprovers) ScopeReasons(context.Context, int64, []string) ([]string, error) {
	return nil, nil
}

func (a fakeApprovers) ConfirmSecondFactor(_ context.Context, personID int64, code string) error {
	if personID != a.admin || code != "123456" {
		return errors.New("the code is wrong")
	}
	return nil
}

func newSSHKey(t *testing.T) (ssh.Signer, []byte) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatalf("make a signer: %v", err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatalf("encode the key: %v", err)
	}
	return signer, pem.EncodeToMemory(block)
}

// clock is a time that moves only when a test moves it.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type fixture struct {
	db       *recordtest.DB
	clock    *clock
	machines *Service
	engine   *changes.Engine
	lab1     *pretendMachine
	lab2     *pretendMachine
	givenKey []byte // The private key of the debian user on both.
	grace    int64  // An admin.
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, err := secrets.New(key)
	if err != nil {
		t.Fatalf("new box: %v", err)
	}
	signer, private := newSSHKey(t)
	lab1 := newPretendMachine(t, "192.168.150.11", "lab-1", signer.PublicKey())
	lab2 := newPretendMachine(t, "192.168.150.12", "lab-2", signer.PublicKey())
	dialer := &pretendDialer{machines: map[string]*pretendMachine{lab1.address: lab1, lab2.address: lab2}}

	f := &fixture{
		db: db, clock: &clock{now: time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)},
		lab1: lab1, lab2: lab2, givenKey: private,
	}
	f.machines = New(db.Core, box, dialer)
	f.machines.now = f.clock.Now
	f.machines.joinTimeout, f.machines.joinPoll = 3*time.Second, 10*time.Millisecond
	if err := db.Core.QueryRow(t.Context(),
		"INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id").Scan(&f.grace); err != nil {
		t.Fatalf("add Grace: %v", err)
	}
	f.engine = changes.New(db.Core, fakeApprovers{admin: f.grace}, f.machines.Kinds())
	return f
}

// give keeps lab-1's debian credentials and returns their handle.
func (f *fixture) give(t *testing.T, c Credentials) string {
	t.Helper()
	handle, err := f.machines.GiveCredentials(t.Context(), c)
	if err != nil {
		t.Fatalf("give credentials: %v", err)
	}
	return handle
}

func (f *fixture) debianKey() Credentials {
	return Credentials{Username: "debian", PrivateKey: f.givenKey}
}

// previewConnect previews connecting lab-1 with the given handle.
func (f *fixture) previewConnect(t *testing.T, handle string) (changes.Preview, error) {
	t.Helper()
	return f.engine.Preview(t.Context(), f.grace, ConnectKind, ConnectParameters{Address: f.lab1.address, Credentials: handle})
}

// connect previews, approves and starts connecting lab-1.
func (f *fixture) connect(t *testing.T, c Credentials) changes.Report {
	t.Helper()
	return f.connectAt(t, f.lab1.address, c)
}

// connectAt previews, approves and starts connecting the machine at address.
func (f *fixture) connectAt(t *testing.T, address string, c Credentials) changes.Report {
	t.Helper()
	p, err := f.engine.Preview(t.Context(), f.grace, ConnectKind, ConnectParameters{Address: address, Credentials: f.give(t, c)})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if err := f.engine.Approve(t.Context(), p.ChangeID, f.grace, "123456", "connecting the lab"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	report, err := f.engine.Start(t.Context(), p.ChangeID, f.grace)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return report
}

func (f *fixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.db.Superuser.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}
