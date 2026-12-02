package machines

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/media"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

// Ready gives the image as the catalog does, with its SHA-512 checksum.
func (i fakeImages) Ready(_ context.Context, _ string) (catalog.Ready, error) {
	data, err := os.ReadFile(i.path)
	if err != nil {
		return catalog.Ready{}, err
	}
	sum := sha512.Sum512(data)
	return catalog.Ready{Path: i.path, Name: filepath.Base(i.path), Algorithm: "sha512", Checksum: hex.EncodeToString(sum[:])}, nil
}

// guestRun answers the scripts that creating guests runs: on a member, those
// that hold a virtual machine's console and set a container up; on a guest,
// the wait for cloud-init.
func (p *pretendMachine) guestRun(username string, privileged bool, script string, stdin []byte) ([]byte, bool, error) {
	switch script {
	case asRoot(username, guestConsoleStartScript), asRoot(username, guestConsoleTailScript), asRoot(username, guestConsoleStopScript),
		asRoot(username, containerSetupScript):
	case cloudInitWait:
		if p.cloudInit != "" {
			return []byte("status: error\n" + p.cloudInit), true, errors.New("exit status 1")
		}
		return []byte("status: done\n"), true, nil
	default:
		return nil, false, nil
	}
	if !privileged {
		return nil, true, errors.New("exit status 1: sudo: a password is required")
	}
	line, rest, _ := bytes.Cut(stdin, []byte("\n"))
	id, err := strconv.Atoi(string(line))
	if err != nil {
		return nil, true, fmt.Errorf("exit status 1: no guest ID: %q", line)
	}
	if p.consoles == nil {
		p.consoles = map[int]bool{}
	}
	switch script {
	case asRoot(username, guestConsoleStartScript):
		p.consoles[id] = true
	case asRoot(username, guestConsoleTailScript):
		if !p.consoles[id] {
			return nil, true, nil
		}
		return []byte(p.console), true, nil
	case asRoot(username, guestConsoleStopScript):
		delete(p.consoles, id)
	case asRoot(username, containerSetupScript):
		if p.setUp == nil {
			return nil, true, errors.New("exit status 1: pct: container not set up")
		}
		return nil, true, p.setUp(id, rest)
	}
	return nil, true, nil
}

// guestFixture is a pretend cluster of lab-1 and lab-2, connected, whose
// members hold images on local and guests' disks on local-lvm, with the
// plan, the company's emergency key, an image and Lanvoy's media server.
// Guests Lanvoy starts answer at their addresses as their seed or setup
// built them.
type guestFixture struct {
	*fixture
	pc      *proxmoxtest.Cluster
	cluster Cluster
	plan    *fakeAddresses
	media   *media.Server
	dialer  *pretendDialer
	// silent: guests Lanvoy starts never answer.
	silent atomic.Bool
	// seeds holds the files of each seed a virtual machine started from,
	// by its ID.
	seeds sync.Map
	// setups holds what each container's setup was given, by its ID.
	setups sync.Map
}

func newGuestFixture(t *testing.T) *guestFixture {
	t.Helper()
	f := newFixture(t)
	pc := f.withCluster(t, true)
	pc.Update(func(s *proxmoxtest.State) {
		s.StorageContent = map[string][]string{"local": {"iso", "vztmpl", "backup"}, "local-lvm": {"images", "rootdir"}}
		s.Storage = nil
		for i, m := range s.Members {
			s.Members[i].Bridges = []string{"vmbr0"}
			s.Storage = append(s.Storage,
				proxmox.Storage{Name: "local", Node: m.Name, Type: "dir", Size: 20 << 30, Used: 6 << 30, Content: []string{"iso", "vztmpl", "backup"}},
				proxmox.Storage{Name: "local-lvm", Node: m.Name, Type: "lvmthin", Size: 100 << 30, Used: 10 << 30, Content: []string{"images", "rootdir"}})
		}
	})
	f.connected(t)
	creds := f.debianKey()
	if _, report := f.connectCluster(t, f.lab1.address, &creds); report.State != changes.Succeeded {
		t.Fatalf("connecting the cluster: %+v", report.Steps)
	}
	f.previewAndRun(t, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{publicKey(t, "it-safe")}})
	clusters, _ := f.machines.Clusters(t.Context())
	g := &guestFixture{fixture: f, pc: pc, cluster: clusters[0], plan: newFakeAddresses(), dialer: f.machines.dialer.(*pretendDialer)}
	// The cluster's list lags behind its members until it settles, at each
	// read of the test's.
	pc.Settle()
	pc.Update(func(s *proxmoxtest.State) { s.Lags = true })
	f.machines.UseAddresses(g.plan)
	image := filepath.Join(t.TempDir(), "debian-13-genericcloud-amd64.qcow2")
	if err := os.WriteFile(image, []byte("Debian's cloud image"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.machines.UseImages(fakeImages{path: image})
	server, err := media.New(filepath.Join(t.TempDir(), "media"), 8443)
	if err != nil {
		t.Fatal(err)
	}
	g.media = server
	f.machines.UseMedia(server)
	f.machines.writeSeed = seedAsJSON
	f.machines.guestTimeout, f.machines.guestPoll = 2*time.Second, 10*time.Millisecond
	f.machines.powerTimeout, f.machines.powerPoll = 2*time.Second, 10*time.Millisecond
	for _, m := range []*pretendMachine{f.lab1, f.lab2} {
		m.mu.Lock()
		m.console = "Debian GNU/Linux 13 web ttyS0\n\nweb login: \x1b[0m"
		m.setUp = g.setUpContainer(t)
		m.mu.Unlock()
	}
	// A member fetches from Lanvoy's media server, as from its own address.
	addresses := map[string]string{"lab-1": f.lab1.address, "lab-2": f.lab2.address}
	pc.OnDownload(func(node, address string) ([]byte, error) {
		u, err := url.Parse(address)
		if err != nil {
			return nil, err
		}
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, u.Path, nil)
		r.RemoteAddr = addresses[node] + ":41000"
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			return nil, fmt.Errorf("%d %s", w.Code, strings.TrimSpace(w.Body.String()))
		}
		return w.Body.Bytes(), nil
	})
	pc.OnStart(func(guest proxmoxtest.Guest) { g.started(t, guest) })
	return g
}

// observeOnce reads the cluster once its list has caught up with its
// members, as it does within ten seconds.
func (g *guestFixture) observeOnce(t *testing.T) {
	t.Helper()
	g.pc.Settle()
	g.fixture.observeOnce(t)
}

// seedAsJSON writes a seed's files as JSON, which the pretend guest reads.
func seedAsJSON(_ context.Context, files map[string][]byte, dst string) error {
	data, err := json.Marshal(files)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o600)
}

// pretendGuest makes the system a guest's first boot leaves at address,
// reached as Lanvoy's own account with lanvoyKey, showing hostKey.
func (g *guestFixture) pretendGuest(t *testing.T, address, name, uuid string, lanvoyKey ssh.PublicKey, hostKey ssh.Signer) {
	m := newPretendMachine(t, address, name, nil)
	m.facts.SystemUUID = uuid
	m.facts.Virtualization = "kvm"
	if uuid == "" {
		m.facts.Virtualization = "lxc"
	}
	m.hostKey = hostKey
	m.users = map[string]*pretendUser{AccountName: {keys: []ssh.PublicKey{lanvoyKey}, sudo: true}}
	g.dialer.add(m)
}

// started brings up a guest the cluster started: a virtual machine from its
// seed, the first time; on a restart, the system it runs starts anew.
func (g *guestFixture) started(t *testing.T, guest proxmoxtest.Guest) {
	if g.silent.Load() {
		return
	}
	if guest.Kind != proxmox.VirtualMachine {
		return
	}
	seed, ok := g.pc.Volume(guest.Node, imageStorage+":iso/"+seedFile(guest.ID))
	if !ok {
		g.restarted(guest)
		return
	}
	var files map[string][]byte
	if err := json.Unmarshal(seed, &files); err != nil {
		t.Errorf("the seed: %v", err)
		return
	}
	g.seeds.Store(guest.ID, files)
	var user struct {
		Users []struct {
			Keys []string `json:"ssh_authorized_keys"`
		} `json:"users"`
		Keys map[string]string `json:"ssh_keys"`
	}
	if err := json.Unmarshal(bytes.TrimPrefix(files["user-data"], []byte("#cloud-config\n")), &user); err != nil {
		t.Errorf("the seed's user-data: %v", err)
		return
	}
	var network struct {
		Ethernets map[string]struct {
			Addresses []string `json:"addresses"`
		} `json:"ethernets"`
	}
	if err := json.Unmarshal(files["network-config"], &network); err != nil {
		t.Errorf("the seed's network-config: %v", err)
		return
	}
	var meta struct {
		Name string `json:"local-hostname"`
	}
	_ = json.Unmarshal(files["meta-data"], &meta)
	lanvoyKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(user.Users[0].Keys[0]))
	if err != nil {
		t.Errorf("Lanvoy's key in the seed: %v", err)
		return
	}
	hostKey, err := ssh.ParsePrivateKey([]byte(user.Keys["ed25519_private"]))
	if err != nil {
		t.Errorf("the host key in the seed: %v", err)
		return
	}
	prefix := netip.MustParsePrefix(network.Ethernets["lan"].Addresses[0])
	if m := g.dialer.at(prefix.Addr().String()); m != nil && m.facts.HostName == meta.Name {
		g.restarted(guest)
		return
	}
	g.pretendGuest(t, prefix.Addr().String(), meta.Name, guest.UUID, lanvoyKey, hostKey)
}

// restarted starts the system a guest runs anew.
func (g *guestFixture) restarted(guest proxmoxtest.Guest) {
	for _, address := range []string{"10.20.0.5", "10.20.0.6", "10.20.0.7"} {
		if m := g.dialer.at(address); m != nil && m.facts.HostName == guest.Name {
			m.mu.Lock()
			m.facts.BootID = newHandle()
			m.facts.StartedAt = m.facts.StartedAt.Add(time.Hour)
			m.mu.Unlock()
		}
	}
}

// setUpContainer sets a container up as its setup does, from what it was
// given and the address it was created with.
func (g *guestFixture) setUpContainer(t *testing.T) func(int, []byte) error {
	return func(id int, inside []byte) error {
		if g.silent.Load() {
			return nil
		}
		values := map[string]string{}
		lines := bufio.NewScanner(bytes.NewReader(inside))
		for lines.Scan() {
			if k, v, ok := strings.Cut(lines.Text(), "="); ok && !strings.ContainsAny(k, " \t$") {
				values[k] = v
			}
		}
		g.setups.Store(id, values)
		decode := func(k string) []byte {
			data, _ := base64.StdEncoding.DecodeString(values[k])
			return data
		}
		lanvoyKey, _, _, _, err := ssh.ParseAuthorizedKey(decode("lanvoy_keys"))
		if err != nil {
			return fmt.Errorf("exit status 1: Lanvoy's key: %w", err)
		}
		hostKey, err := ssh.ParsePrivateKey(decode("host_key"))
		if err != nil {
			return fmt.Errorf("exit status 1: the host key: %w", err)
		}
		guest, _ := g.pc.Guest(id)
		_, opts, _ := strings.Cut(guest.Settings["net0"], "ip=")
		ip, _, _ := strings.Cut(opts, ",")
		g.pretendGuest(t, netip.MustParsePrefix(ip).Addr().String(), guest.Name, "", lanvoyKey, hostKey)
		return nil
	}
}

func (g *guestFixture) choice(kind, name string) GuestChoice {
	return GuestChoice{Kind: kind, Release: "debian-13", Name: name, CPUs: 1, Memory: 512 << 20, Disk: 4 << 30,
		Storage: "local-lvm", Bridge: "vmbr0", Subnet: 1}
}

func (g *guestFixture) create(t *testing.T, choice GuestChoice) (changes.Preview, changes.Report) {
	t.Helper()
	p, err := g.machines.CreateGuestParametersFor(t.Context(), g.grace, g.cluster.ID, choice)
	if err != nil {
		t.Fatalf("the guest %s: %v", choice.Name, err)
	}
	return g.previewAndRun(t, CreateGuestKind, p)
}

func TestAVirtualMachineIsCreatedOnTheSuggestedMemberBuiltAndRecorded(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	rooms, suggested, reason, err := g.machines.Room(t.Context(), g.cluster.ID, GuestNeeds{Kind: proxmox.VirtualMachine, Memory: 512 << 20, Disk: 4 << 30, Storage: "local-lvm", Bridge: "vmbr0"})
	if err != nil || suggested != "lab-2" || reason != "most free memory: 4 GiB not given to running guests, against 1536 MiB on lab-1" || len(rooms) != 2 {
		t.Fatalf("the room: %+v, %q, %q, %v", rooms, suggested, reason, err)
	}
	p, report := g.create(t, g.choice(proxmox.VirtualMachine, "app"))
	want := []string{
		"Let the storage local hold disk images to import, beside what it holds, unless it does already",
		"Have lab-2 fetch Debian 13's cloud image from Lanvoy into its storage local, checked against the checksum Debian lists, unless it holds it already",
		"Create the virtual machine app on lab-2, which Lanvoy suggests, with the most free memory: 4 GiB not given to running guests, against 1536 MiB on lab-1: " +
			"1 processor, 512 MiB of memory, a 4 GiB disk on local-lvm from Debian 13's cloud image, and a card on vmbr0 in VLAN 20 for 10.20.0.5/24, with a serial port for its console",
		"Give app its first boot's settings through cloud-init, from a seed Lanvoy makes: its name, 10.20.0.5/24, Lanvoy's own account, a host key Lanvoy makes " +
			"and the guest agent, from its system's repositories; " +
			"start it, holding its console, and wait up to 2 seconds until Lanvoy signs in with that host key and cloud-init has finished",
		"Take app's seed out of it and delete it from lab-2, since it holds the private half of app's host key",
		"Add the company's 1 emergency key to the account emergency, with administrator rights, on app",
		"Read the cluster office again, with its members",
	}
	if got := stepNames(p.Steps); !slices.Equal(got, want) {
		t.Errorf("steps:\n got %q\nwant %q", got, want)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("creating app: %+v", report.Steps)
	}
	guest := g.guest(t, 100+2)
	if guest.HostName != "app" || guest.State != Built || guest.Address != "10.20.0.5" || guest.Cluster.Guest.Node != "lab-2" {
		t.Errorf("app is recorded as %+v, on %+v", guest, guest.Cluster)
	}
	created, _ := g.pc.Guest(102)
	if created.Settings["serial0"] != "socket" || created.Settings["agent"] != "1" || created.Settings["scsi0"] != "local-lvm:0,import-from=local:import/lanvoy-debian-13-cloud-"+g.checksum(t)[:16]+".qcow2,discard=on,iothread=1" ||
		!strings.HasSuffix(created.Settings["net0"], ",bridge=vmbr0,tag=20") || created.Disks[0].Size != 4<<30 {
		t.Errorf("app was created with %+v, disks %+v", created.Settings, created.Disks)
	}
	if created.Settings["ide2"] != "none,media=cdrom" {
		t.Errorf("app keeps its seed: %q", created.Settings["ide2"])
	}
	if _, held := g.pc.Volume("lab-2", "local:iso/"+seedFile(102)); held {
		t.Error("lab-2 keeps app's seed")
	}
	if _, err := g.machines.runAsLanvoy(t.Context(), guest, sudoCheck, nil); err != nil {
		t.Errorf("Lanvoy's own account on app: %v", err)
	}
	if u, ok := g.dialer.at("10.20.0.5").user(EmergencyAccount); !ok || !u.sudo {
		t.Error("app has no emergency account with sudo")
	}
	if got := g.plan.entries(); !slices.Equal(got, []string{"hold 10.20.0.5 for guest app of cluster office", "hand 10.20.0.5 to eth0"}) {
		t.Errorf("the plan: %q", got)
	}
	if left, _ := os.ReadDir(g.media.Dir()); len(left) != 0 {
		t.Errorf("the media server keeps %d copies", len(left))
	}
	g.observeOnce(t)
	if got := g.outsideChanges(t, guest.ID); len(got) != 0 {
		t.Errorf("app's outside changes: %q", got)
	}

	// A second one, on lab-2 too, takes the image lab-2 holds.
	if _, report := g.create(t, g.choice(proxmox.VirtualMachine, "app2")); report.State != changes.Succeeded {
		t.Fatalf("creating app2: %+v", report.Steps)
	}
	downloads := 0
	for _, s := range g.pc.Sent() {
		if strings.HasSuffix(s.Path, "/download-url") {
			downloads++
		}
	}
	if downloads != 1 {
		t.Errorf("lab-2 downloaded the image %d times", downloads)
	}
}

// checksum is the SHA-512 checksum of the fixture's image.
func (g *guestFixture) checksum(t *testing.T) string {
	t.Helper()
	ready, err := g.machines.images.Ready(t.Context(), "debian-13-cloud")
	if err != nil {
		t.Fatal(err)
	}
	return ready.Checksum
}

func TestAContainerIsCreatedFromItsTemplateAndBuiltFromInside(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	choice := g.choice(proxmox.Container, "cache")
	choice.Member = "lab-1"
	p, report := g.create(t, choice)
	if report.State != changes.Succeeded {
		t.Fatalf("creating cache: %+v", report.Steps)
	}
	names := stepNames(p.Steps)
	if names[0] != "Let the storage local hold container templates, beside what it holds, unless it does already" ||
		names[1] != "Have lab-1 fetch Debian 13's template from Lanvoy into its storage local, checked against the checksum Proxmox signs, unless it holds it already" ||
		!strings.HasPrefix(names[2], "Create the container cache on lab-1, which the engineer chose, where Lanvoy suggests lab-2, with the most free memory") ||
		!strings.HasSuffix(names[2], ", unprivileged") ||
		!strings.HasPrefix(names[3], "Start cache, then give it Lanvoy's own account, with sudo from its system's repositories, and a host key Lanvoy makes, through the setup Lanvoy runs inside it from lab-1") {
		t.Errorf("steps: %q", names)
	}
	created, _ := g.pc.Guest(102)
	if created.Settings["unprivileged"] != "1" || created.Settings["features"] != "nesting=1" ||
		created.Settings["net0"] != "name=eth0,bridge=vmbr0,tag=20,ip=10.20.0.5/24,gw=10.20.0.1" || created.Settings["rootfs"] != "local-lvm:4" {
		t.Errorf("cache was created with %+v", created.Settings)
	}
	guest := g.guest(t, 102)
	if guest.State != Built || guest.Cluster.Guest.Kind != proxmox.Container {
		t.Errorf("cache is recorded as %+v", guest)
	}
}

func TestEachGuestImagesChecksumIsCreditedToWhoListsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ kind, release, want string }{
		{proxmox.VirtualMachine, "debian-13", "Debian lists"},
		{proxmox.VirtualMachine, "ubuntu-24.04", "Ubuntu signs"},
		{proxmox.Container, "debian-13", "Proxmox signs"},
		{proxmox.Container, "ubuntu-24.04", "Proxmox signs"},
	} {
		if got := publisherWord(c.kind, c.release); got != c.want {
			t.Errorf("%s from %s: %q, want %q", c.kind, c.release, got, c.want)
		}
	}
}

func TestAFirstBootThatNeverFinishesFailsWithTheConsolesLastOutput(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.silent.Store(true)
	_, report := g.create(t, g.choice(proxmox.VirtualMachine, "app"))
	if report.State != changes.Failed {
		t.Fatalf("a guest that never answers: %s", report.State)
	}
	failed := report.Steps[3]
	if !strings.Contains(failed.Reason, "app did not answer at 10.20.0.5 within 2 seconds of its start") ||
		!strings.HasSuffix(failed.Reason, "The console's last output:\nDebian GNU/Linux 13 web ttyS0\nweb login:") {
		t.Errorf("the failure says %q", failed.Reason)
	}
	g.lab2.mu.Lock()
	held := len(g.lab2.consoles)
	g.lab2.mu.Unlock()
	if held != 0 {
		t.Error("lab-2 still holds the console")
	}

	// Retried, with a guest that answers, it starts anew and is built.
	g.silent.Store(false)
	report, err := g.engine.Retry(t.Context(), report.ChangeID, g.grace)
	if err != nil || report.State != changes.Succeeded {
		t.Fatalf("the retry: %v %+v", err, report.Steps)
	}

	// A cloud-init that ends in an error fails the step too.
	h := newGuestFixture(t)
	for _, m := range []*pretendMachine{h.lab1, h.lab2} {
		m.mu.Lock()
		m.setUp = nil
		m.mu.Unlock()
	}
	h.pc.OnStart(func(guest proxmoxtest.Guest) {
		h.started(t, guest)
		if m := h.dialer.at("10.20.0.5"); m != nil {
			m.mu.Lock()
			m.cloudInit = "the module write_files failed"
			m.mu.Unlock()
		}
	})
	_, report = h.create(t, h.choice(proxmox.VirtualMachine, "app"))
	if report.State != changes.Failed || !strings.Contains(report.Steps[3].Reason, "cloud-init did not finish on app") {
		t.Errorf("a cloud-init that failed: %s %+v", report.State, report.Steps)
	}
}

func TestAGuestIsShutDownStartedRestartedAndForceStopped(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	if _, report := g.create(t, g.choice(proxmox.VirtualMachine, "app")); report.State != changes.Succeeded {
		t.Fatalf("creating app: %+v", report.Steps)
	}
	g.observeOnce(t)
	app := g.guest(t, 102)
	before := g.dialer.at("10.20.0.5").facts.BootID
	for _, c := range []struct {
		kind  string
		step  string
		state string
	}{
		{ShutDownKind, "Shut down the virtual machine app through its cluster, asking its operating system, and wait up to 2 seconds until it stops; Lanvoy never stops it by force on its own", "stopped"},
		{PowerOnKind, "Start the virtual machine app through its cluster, and wait until its operating system answers", "running"},
		{RestartKind, "Restart the virtual machine app through its cluster, asking its operating system, and wait until its operating system answers again", "running"},
		{ForceOffKind, "Stop the virtual machine app through its cluster, without asking its operating system", "stopped"},
	} {
		var params any = PowerParameters{Machines: []int64{app.ID}}
		if c.kind == RestartKind {
			params = RestartParameters{Machines: []int64{app.ID}}
		}
		p, report := g.previewAndRun(t, c.kind, params)
		if got := stepNames(p.Steps); !slices.Equal(got, []string{c.step}) {
			t.Errorf("%s: %q", c.kind, got)
		}
		if report.State != changes.Succeeded {
			t.Fatalf("%s: %+v", c.kind, report.Steps)
		}
		if guest, _ := g.pc.Guest(102); guest.State != c.state {
			t.Errorf("after %s, app is %s", c.kind, guest.State)
		}
		if c.kind == RestartKind && g.dialer.at("10.20.0.5").facts.BootID == before {
			t.Error("app did not start anew")
		}
	}
	if got := g.outsideChanges(t, app.ID); len(got) != 0 {
		t.Errorf("app's outside changes: %q", got)
	}
	// A guest that ignores the request to shut down is never stopped by
	// force.
	g.previewAndRun(t, PowerOnKind, PowerParameters{Machines: []int64{app.ID}})
	g.pc.Update(func(s *proxmoxtest.State) { s.IgnoresShutdown = map[int]bool{102: true} })
	_, report := g.previewAndRun(t, ShutDownKind, PowerParameters{Machines: []int64{app.ID}})
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "Lanvoy never stops it by force on its own: stop it if it hangs") {
		t.Errorf("a guest that ignores the request: %+v", report.Steps)
	}
	if guest, _ := g.pc.Guest(102); guest.State != "running" {
		t.Errorf("app was stopped: %s", guest.State)
	}
}

func TestAGuestsMemoryAndDiskGrowRestartingItOnlyWhereNeeded(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	if _, report := g.create(t, g.choice(proxmox.VirtualMachine, "app")); report.State != changes.Succeeded {
		t.Fatalf("creating app: %+v", report.Steps)
	}
	g.observeOnce(t)
	app := g.guest(t, 102)
	if _, err := g.machines.ChangeGuestParametersFor(t.Context(), app.ID, 1, 512<<20, 2<<30); err == nil || !strings.Contains(err.Error(), "disks only grow") {
		t.Errorf("shrinking the disk: %v", err)
	}
	p, err := g.machines.ChangeGuestParametersFor(t.Context(), app.ID, 1, 1<<30, 0)
	if err != nil {
		t.Fatal(err)
	}
	preview, report := g.previewAndRun(t, ChangeGuestKind, p)
	want := []string{
		"Give app 1 processor and 1 GiB of memory, in place of 1 and 512 MiB; its cluster holds them until it restarts",
		"Restart the virtual machine app through its cluster so it takes its new processors and memory, asking its operating system, and wait until its operating system answers again",
	}
	if got := stepNames(preview.Steps); !slices.Equal(got, want) {
		t.Errorf("steps:\n got %q\nwant %q", got, want)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("growing app's memory: %+v", report.Steps)
	}
	if guest, _ := g.pc.Guest(102); guest.Memory != 1<<30 || len(guest.Pending) != 0 {
		t.Errorf("app's memory: %d, pending %v", guest.Memory, guest.Pending)
	}
	g.observeOnce(t)
	// The disk grows while it runs.
	p, err = g.machines.ChangeGuestParametersFor(t.Context(), app.ID, 1, 1<<30, 8<<30)
	if err != nil {
		t.Fatal(err)
	}
	preview, report = g.previewAndRun(t, ChangeGuestKind, p)
	if got := stepNames(preview.Steps); !slices.Equal(got, []string{"Grow app's disk scsi0 on local-lvm from 4 GiB to 8 GiB, without stopping it"}) || report.State != changes.Succeeded {
		t.Errorf("growing app's disk: %q %+v", got, report.Steps)
	}
	if guest, _ := g.pc.Guest(102); guest.Disks[0].Size != 8<<30 {
		t.Errorf("app's disk: %+v", guest.Disks)
	}
	if got := g.outsideChanges(t, app.ID); len(got) != 0 {
		t.Errorf("app's outside changes: %q", got)
	}
}

func TestAGuestIsDeletedWithItsDisksAndForgotten(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	if _, report := g.create(t, g.choice(proxmox.VirtualMachine, "app")); report.State != changes.Succeeded {
		t.Fatalf("creating app: %+v", report.Steps)
	}
	g.observeOnce(t)
	app := g.guest(t, 102)
	p, report := g.previewAndRun(t, DeleteGuestKind, DeleteGuestParameters{Machine: app.ID, RequestedBy: g.grace})
	want := []string{
		"Stop the virtual machine app through its cluster, since it is deleted, unless it has stopped, without asking its operating system",
		"Delete the virtual machine app, ID 102, from its cluster with its disks: scsi0, 4 GiB on local-lvm",
		"Forget app: it leaves the machines list, and its addresses go back to the plan",
	}
	if got := stepNames(p.Steps); !slices.Equal(got, want) {
		t.Errorf("steps:\n got %q\nwant %q", got, want)
	}
	if !slices.Contains(p.Steps[1].Effects.Destroys, "app and its disks: scsi0, 4 GiB on local-lvm; it cannot be undone") {
		t.Errorf("the effects: %+v", p.Steps[1].Effects)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("deleting app: %+v", report.Steps)
	}
	if _, ok := g.pc.Guest(102); ok {
		t.Error("the cluster still holds app")
	}
	if got := g.plan.entries(); got[len(got)-1] != "take back 10.20.0.5" {
		t.Errorf("the plan: %q", got)
	}
	// A read before the cluster's list catches up does not bring it back.
	g.fixture.observeOnce(t)
	if id, _ := g.machines.guestNamed(t.Context(), g.cluster.ID, "app"); id != 0 {
		t.Errorf("app came back at a read the cluster's list lagged behind: %d", id)
	}
	g.observeOnce(t)
	if got := g.outsideChanges(t, app.ID); len(got) != 0 {
		t.Errorf("app's outside changes: %q", got)
	}
	if id, _ := g.machines.guestNamed(t.Context(), g.cluster.ID, "app"); id != 0 {
		t.Errorf("app is still a guest: %d", id)
	}
}

func TestMembersWithinAMiBOfFreeMemoryAreTiedAndTheFirstByNameIsSuggested(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	// lab-1's db stops, leaving it 3584 MiB; lab-2 gets a few bytes more.
	g.pc.Update(func(s *proxmoxtest.State) {
		s.Guests[0].State = "stopped"
		for i, m := range s.Members {
			if m.Name == "lab-2" {
				s.Members[i].Memory = 3584<<20 + 1000
			}
		}
	})
	g.observeOnce(t)
	needs := GuestNeeds{Kind: proxmox.VirtualMachine, Memory: 512 << 20, Disk: 4 << 30, Storage: "local-lvm", Bridge: "vmbr0"}
	rooms, suggested, reason, err := g.machines.Room(t.Context(), g.cluster.ID, needs)
	if err != nil || suggested != "lab-1" || rooms[1].Free != 3584<<20+1000 ||
		reason != "most free memory: 3584 MiB not given to running guests, tied with lab-2, first by name" {
		t.Fatalf("the room: %+v, %q, %q, %v", rooms, suggested, reason, err)
	}
}

func TestAMemberThatCannotHoldAGuestSaysWhy(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.pc.Update(func(s *proxmoxtest.State) { s.Members[1].Bridges = []string{"vmbr1"} })
	// A stopped guest is given nothing: lab-1's db stops.
	g.pc.Update(func(s *proxmoxtest.State) { s.Guests[0].State = "stopped" })
	g.observeOnce(t)
	rooms, suggested, _, err := g.machines.Room(t.Context(), g.cluster.ID, GuestNeeds{Kind: proxmox.VirtualMachine, Memory: 4 << 30, Disk: 4 << 30, Storage: "local-lvm", Bridge: "vmbr0"})
	if err != nil || suggested != "lab-1" || rooms[0].Free != 3584<<20 {
		t.Fatalf("the room: %+v %q %v", rooms, suggested, err)
	}
	if rooms[0].Member != "lab-1" || !rooms[0].Short || rooms[1].Why != "it has no bridge vmbr0" {
		t.Errorf("the members: %+v", rooms)
	}
	choice := g.choice(proxmox.VirtualMachine, "app")
	choice.Member = "lab-2"
	if _, err := g.machines.CreateGuestParametersFor(t.Context(), g.grace, g.cluster.ID, choice); err == nil || err.Error() != "lab-2 cannot hold app: it has no bridge vmbr0" {
		t.Errorf("a member that cannot hold it: %v", err)
	}
	choice.Storage = "ceph"
	choice.Member = ""
	if _, err := g.machines.CreateGuestParametersFor(t.Context(), g.grace, g.cluster.ID, choice); err == nil ||
		err.Error() != "no member can hold app: lab-2: it has no storage ceph; lab-1: it has no storage ceph" {
		t.Errorf("a storage no member has: %v", err)
	}
	for _, c := range []struct {
		change func(*GuestChoice)
		want   string
	}{
		{func(c *GuestChoice) { c.Kind = "docker" }, `a guest is a virtual machine, qemu, or a container, lxc, not "docker"`},
		{func(c *GuestChoice) { c.Kind, c.Release = proxmox.Container, "ubuntu-22.04" }, "Ubuntu 22.04 LTS has no template for a container"},
		{func(c *GuestChoice) { c.Name = "App" }, `"App" is no host name`},
		{func(c *GuestChoice) { c.Memory = 100 << 20 }, "at least 256 MiB of memory"},
		{func(c *GuestChoice) { c.Disk = 2 << 30 }, "a virtual machine's disk holds its cloud image, so it needs at least 3 GiB"},
		{func(c *GuestChoice) { c.Name = "db" }, "the cluster office already has a guest called db"},
	} {
		choice := g.choice(proxmox.VirtualMachine, "app")
		c.change(&choice)
		p, err := g.machines.CreateGuestParametersFor(t.Context(), g.grace, g.cluster.ID, choice)
		if err == nil {
			_, err = g.engine.Preview(t.Context(), g.grace, CreateGuestKind, p)
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", choice, err, c.want)
		}
	}
}

func TestAGuestThatAnswersWithAnotherHostKeyIsRefused(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.silent.Store(true)
	impostor, _ := newSSHKey(t)
	lanvoy, _ := newSSHKey(t)
	g.pretendGuest(t, "10.20.0.5", "app", "", lanvoy.PublicKey(), impostor)
	_, report := g.create(t, g.choice(proxmox.VirtualMachine, "app"))
	if report.State != changes.Failed || !strings.Contains(report.Steps[3].Reason, "another system answers at 10.20.0.5, with another host key than the one Lanvoy made for app") {
		t.Errorf("an impostor: %s %+v", report.State, report.Steps)
	}
}

func TestWhileAChangeHoldsAClusterOrAGuestItsReadsAreTheChanges(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	ctx := t.Context()
	g.observeOnce(t)
	db := g.guest(t, 100)
	hold := func(targets ...string) {
		var changeID int64
		if err := g.db.Core.QueryRow(ctx, `
			INSERT INTO history.changes (requested_by, action, parameters, targets, access)
			VALUES ($1, 'create-guest', '{}', $2, false) RETURNING id`, g.grace, targets).Scan(&changeID); err != nil {
			t.Fatal(err)
		}
		if _, err := g.db.Core.Exec(ctx, "INSERT INTO history.change_runs (change_id, attempt, started_by) VALUES ($1, 1, $2)", changeID, g.grace); err != nil {
			t.Fatal(err)
		}
		for _, target := range targets {
			if _, err := g.db.Core.Exec(ctx, "INSERT INTO engine.locks (target, change_id, attempt) VALUES ($1, $2, 1)", target, changeID); err != nil {
				t.Fatal(err)
			}
		}
	}
	// A guest that appears while a change holds the cluster is the change's,
	// and one a change holds that goes is the change's to forget.
	hold(clusterTarget(g.cluster.ID), machineTarget(db.ID))
	g.pc.Update(func(s *proxmoxtest.State) {
		s.Guests = append(slices.DeleteFunc(s.Guests, func(x proxmoxtest.Guest) bool { return x.ID == 100 }),
			proxmoxtest.Guest{ID: 102, Kind: proxmox.Container, Name: "new", Node: "lab-2", State: "stopped", CPUs: 1, Memory: 256 << 20})
	})
	g.observeOnce(t)
	added := g.guest(t, 102)
	if got := g.outsideChanges(t, added.ID); len(got) != 0 {
		t.Errorf("a guest that appeared while a change held the cluster: %q", got)
	}
	if got := g.outsideChanges(t, db.ID); len(got) != 0 {
		t.Errorf("a guest a change holds went at a read: %q", got)
	}
	// Once the change lets go, both are outside changes again.
	if _, err := g.db.Core.Exec(ctx, "DELETE FROM engine.locks"); err != nil {
		t.Fatal(err)
	}
	g.pc.Update(func(s *proxmoxtest.State) {
		s.Guests = append(s.Guests, proxmoxtest.Guest{ID: 103, Kind: proxmox.Container, Name: "newer", Node: "lab-2", State: "stopped", CPUs: 1, Memory: 256 << 20})
	})
	g.observeOnce(t)
	if got := g.outsideChanges(t, g.guest(t, 103).ID); len(got) != 1 {
		t.Errorf("a guest created by hand: %q", got)
	}
	if got := g.outsideChanges(t, db.ID); len(got) != 1 || !strings.HasSuffix(got[0], "deleted") {
		t.Errorf("a guest deleted by hand: %q", got)
	}
}

func TestAGuestWhoseDiskFailedToGrowIsGrownOnRetry(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.pc.Update(func(s *proxmoxtest.State) { s.Fail = map[string]int{"/nodes/lab-2/qemu/102/resize": 500} })
	_, report := g.create(t, g.choice(proxmox.VirtualMachine, "app"))
	if report.State != changes.Failed || !strings.Contains(report.Steps[3].Reason, "grow app's disk to 4 GiB") {
		t.Fatalf("a disk that does not grow: %s %+v", report.State, report.Steps)
	}
	if id, _ := g.machines.guestNamed(t.Context(), g.cluster.ID, "app"); id == 0 {
		t.Error("app, created, is not recorded")
	}
	g.pc.Update(func(s *proxmoxtest.State) { s.Fail = nil })
	report, err := g.engine.Retry(t.Context(), report.ChangeID, g.grace)
	if err != nil || report.State != changes.Succeeded {
		t.Fatalf("the retry: %v %+v", err, report.Steps)
	}
	if guest, _ := g.pc.Guest(102); guest.Disks[0].Size != 4<<30 {
		t.Errorf("app's disk: %+v", guest.Disks)
	}
}
