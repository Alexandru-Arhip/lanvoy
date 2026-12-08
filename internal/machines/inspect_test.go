package machines

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/boot"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/media"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish/redfishtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// bootReport is what the pretend boot image tells: {uuid} is the system's.
const bootReport = `product_uuid={uuid}
product_serial=MX2041
sys_vendor=Pretend Inc.
product_name=Server 1000
reached=eno1
card=eno1 52:54:00:aa:00:01
card=eno2 52:54:00:aa:00:02
--- lsblk
{"blockdevices": [
 {"name": "sda", "type": "disk", "size": 118120448, "model": "Virtual CD", "serial": null, "tran": "usb", "rota": false, "label": "LANVOY_BOOT", "fstype": "iso9660", "pttype": "gpt"},
 {"name": "nvme0n1", "type": "disk", "size": 960197124096, "model": "Pretend NVMe", "serial": "PN0001", "tran": "nvme", "rota": false, "label": null, "fstype": null, "pttype": null},
 {"name": "sdb", "type": "disk", "size": 4000787030016, "model": "Pretend HDD", "serial": "PH0002", "tran": "sas", "rota": true, "label": null, "fstype": null, "pttype": "gpt",
  "children": [{"name": "sdb1", "type": "part", "size": 4000000000000, "model": null, "serial": null, "tran": null, "rota": true, "label": null, "fstype": "ext4", "pttype": "gpt"}]}
]}
--- signatures
sda iso9660 gpt
nvme0n1
sdb gpt PMBR
`

// bootImageDialer answers as Lanvoy's boot image on the machine of a
// pretend interface while it runs from its CD: at the address the copy it
// fetched carries, with the host key it carries, to the key it names alone.
// It reaches the pretend machines otherwise.
type bootImageDialer struct {
	sshconn.Dialer
	media *media.Server
	i     *redfishtest.Interface
	// from is where the interface fetches the copy from; uuid, the system
	// UUID the image reads.
	from string
	uuid string
	// open, where set, gives the session the image opens, in place of one
	// that reads the machine alone.
	open func(hostKey ssh.PublicKey) sshconn.Machine

	mu      sync.Mutex
	fetched map[string]map[string]string // By the copy's address.
}

// settings fetches a copy as the interface does and reads its settings.
func (d *bootImageDialer) settings(address string) (map[string]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if s, ok := d.fetched[address]; ok {
		return s, nil
	}
	u, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, u.Path, nil)
	r.RemoteAddr = d.from
	w := httptest.NewRecorder()
	d.media.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		return nil, fmt.Errorf("fetching the copy gives %d", w.Code)
	}
	body := w.Body.Bytes()
	at := bytes.Index(body, []byte("LANVOY-BOOT-SETTINGS-1\n"))
	if at < 0 {
		return nil, errors.New("the copy carries no settings")
	}
	found := map[string]string{}
	for _, line := range strings.Split(string(body[at:at+8192]), "\n")[1:] {
		if key, value, ok := strings.Cut(line, "="); ok {
			found[key] = value
		}
	}
	if d.fetched == nil {
		d.fetched = map[string]map[string]string{}
	}
	d.fetched[address] = found
	return found, nil
}

func (d *bootImageDialer) Dial(ctx context.Context, address, username string, auth sshconn.Auth, hostKey ssh.PublicKey) (sshconn.Machine, error) {
	system := d.i.System()
	starts := d.i.Starts()
	if system.Power != management.PowerOn || len(starts) == 0 || starts[len(starts)-1] == "" {
		return d.Dialer.Dial(ctx, address, username, auth, hostKey)
	}
	s, err := d.settings(starts[len(starts)-1])
	if err != nil {
		return nil, fmt.Errorf("reach %s: connection refused (%w)", address, err)
	}
	if strings.SplitN(s["address"], "/", 2)[0] != address {
		return d.Dialer.Dial(ctx, address, username, auth, hostKey)
	}
	pemKey, _ := base64.StdEncoding.DecodeString(s["host_key"])
	signer, err := ssh.ParsePrivateKey(pemKey)
	if err != nil {
		return nil, err
	}
	if hostKey != nil && !bytes.Equal(hostKey.Marshal(), signer.PublicKey().Marshal()) {
		return nil, sshconn.ErrHostKeyChanged
	}
	line, _ := base64.StdEncoding.DecodeString(s["authorized_key"])
	authorized, _, _, _, err := ssh.ParseAuthorizedKey(line)
	if err != nil {
		return nil, err
	}
	key, err := ssh.ParsePrivateKey(auth.PrivateKey)
	if username != "root" || err != nil || !bytes.Equal(key.PublicKey().Marshal(), authorized.Marshal()) {
		return nil, sshconn.ErrAuthFailed
	}
	if d.open != nil {
		return d.open(signer.PublicKey()), nil
	}
	return &bootSession{hostKey: signer.PublicKey(), answer: strings.ReplaceAll(bootReport, "{uuid}", d.uuid)}, nil
}

type bootSession struct {
	hostKey ssh.PublicKey
	answer  string
}

func (s *bootSession) Run(context.Context, string, []byte) ([]byte, error) {
	return []byte(s.answer), nil
}
func (s *bootSession) Stream(ctx context.Context, script string, r io.Reader) ([]byte, error) {
	stdin, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return s.Run(ctx, script, stdin)
}
func (s *bootSession) HostKey() ssh.PublicKey { return s.hostKey }
func (s *bootSession) Shell(context.Context, int, int) (sshconn.Shell, error) {
	return nil, errors.New("no shell")
}
func (s *bootSession) Follow(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("nothing to follow")
}
func (s *bootSession) Close() error { return nil }

// pretendBootImage writes a boot image as boot/build.sh lays its settings
// area out, among other bytes.
func pretendBootImage(t *testing.T) string {
	t.Helper()
	area := append([]byte("LANVOY-BOOT-SETTINGS-1\n"), bytes.Repeat([]byte("#"), 8192-23)...)
	image := append(append(bytes.Repeat([]byte{0xEB}, 4096), area...), bytes.Repeat([]byte{0x90}, 4096)...)
	path := filepath.Join(t.TempDir(), "boot.img")
	if err := os.WriteFile(path, image, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// metalFixture connects a pretend interface whose system starts from its
// CD, read in full, and serves media; the machine's boot image answers
// through the returned dialer.
func metalFixture(t *testing.T) (*fixture, *redfishtest.Interface, Machine, *bootImageDialer) {
	t.Helper()
	f := interfaceFixture(t)
	i := newInterface(t, "6e1c3a52-7d2f-4b8e-9a01-5c3d2e1f0a9b", "MX2041")
	f.machines.UseAddresses(newFakeAddresses())
	m := f.connectInterface(t, i)
	f.observe(t)
	server, err := media.New(filepath.Join(t.TempDir(), "media"), 8443)
	if err != nil {
		t.Fatal(err)
	}
	f.machines.UseMedia(server)
	f.machines.UseBootImage(pretendBootImage(t))
	f.machines.bootTimeout = 3 * time.Second
	before := boot.RetryEvery
	boot.RetryEvery = 20 * time.Millisecond
	t.Cleanup(func() { boot.RetryEvery = before })
	d := &bootImageDialer{Dialer: f.machines.dialer, media: server, i: i, from: "127.0.0.1:41000", uuid: m.Management.UUID}
	f.machines.dialer = d
	m, err = f.machines.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	return f, i, m, d
}

func inspectParameters(m Machine) InspectParameters {
	return InspectParameters{Machine: m.ID, Subnet: 3, Address: netip.MustParseAddr("127.0.0.31")}
}

func TestInspectingReadsTheMachineThroughItsBootImage(t *testing.T) {
	f, i, m, _ := metalFixture(t)
	if m.Management.VirtualMedia == nil || !*m.Management.VirtualMedia {
		t.Fatalf("the full read found no virtual media: %v", m.Management.VirtualMedia)
	}
	p, report := f.previewAndRun(t, InspectKind, inspectParameters(m))
	if len(p.ApprovalReasons) != 0 {
		t.Errorf("inspecting a machine that is off needs approval: %v", p.ApprovalReasons)
	}
	if len(p.Steps) != 1 || !strings.Contains(p.Steps[0].Name, "at 127.0.0.31/8") {
		t.Errorf("steps: %+v", p.Steps)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("inspecting: %+v", report.Steps)
	}
	found, err := f.machines.Inspection(t.Context(), m.ID)
	if err != nil || found == nil {
		t.Fatalf("inspection: %v, %v", found, err)
	}
	r := found.Report
	if r.UUID != m.Management.UUID || r.SerialNumber != "MX2041" || r.Reached != "eno1" || len(r.NetworkCards) != 2 {
		t.Errorf("identity and cards: %+v", r)
	}
	if len(r.Disks) != 2 || r.Disks[0].Name != "nvme0n1" || !r.Disks[0].Empty || r.Disks[1].Empty {
		t.Errorf("disks: %+v", r.Disks)
	}
	system := i.System()
	if starts := i.Starts(); len(starts) != 1 || !strings.Contains(starts[0], "/media/") {
		t.Errorf("starts: %q", starts)
	}
	if system.CD != "" || system.Power != management.PowerOff {
		t.Errorf("after inspecting, the CD holds %q and the power is %s", system.CD, system.Power)
	}
	if left, _ := os.ReadDir(f.machines.media.Dir()); len(left) != 0 {
		t.Errorf("the copy is left: %v", left)
	}
}

func TestInspectingAMachineThatIsOnCutsItsPowerFirst(t *testing.T) {
	f, i, m, _ := metalFixture(t)
	i.Update(func(s *redfishtest.System) { s.Power = management.PowerOn })
	p, report := f.previewAndRun(t, InspectKind, inspectParameters(m))
	if len(p.Steps) != 2 || !strings.HasPrefix(p.Steps[0].Name, "Force ") || len(p.ApprovalReasons) == 0 {
		t.Errorf("steps %+v, approval %v", p.Steps, p.ApprovalReasons)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("inspecting: %+v", report.Steps)
	}
}

func TestAnotherMachineOnTheBootImageFailsTheInspection(t *testing.T) {
	f, i, m, d := metalFixture(t)
	d.uuid = "11111111-2222-3333-4444-555555555555"
	_, report := f.previewAndRun(t, InspectKind, inspectParameters(m))
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "another machine started from it") {
		t.Fatalf("report: %+v", report.Steps)
	}
	if found, _ := f.machines.Inspection(t.Context(), m.ID); found != nil {
		t.Errorf("a failed inspection is recorded: %+v", found)
	}
	if system := i.System(); system.CD != "" || system.Power != management.PowerOff {
		t.Errorf("after failing, the CD holds %q and the power is %s", system.CD, system.Power)
	}
}

func TestACopyAskedForFromAnotherAddressIsRefusedAndSaid(t *testing.T) {
	f, _, m, d := metalFixture(t)
	d.from = "192.0.2.77:50000"
	_, report := f.previewAndRun(t, InspectKind, inspectParameters(m))
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "asked for from 192.0.2.77:50000") {
		t.Fatalf("report: %+v", report.Steps)
	}
}

func TestOnlyARedfishInterfaceWithVirtualMediaInspects(t *testing.T) {
	f, i, m, _ := metalFixture(t)
	i.Update(func(s *redfishtest.System) { s.NoVirtualMedia = true })
	f.machines.hardwareTried.Delete(m.ID)
	if err := f.machines.readHardware(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	_, err := f.engine.Preview(t.Context(), f.grace, InspectKind, inspectParameters(m))
	if err == nil || !strings.Contains(err.Error(), "offers no CD as virtual media") {
		t.Errorf("preview: %v", err)
	}
	for name, c := range map[string]struct {
		p    InspectParameters
		want string
	}{
		"outside the subnet": {InspectParameters{Machine: m.ID, Subnet: 3, Address: netip.MustParseAddr("10.9.9.9")}, "lies outside 127.0.0.0/8"},
		"a VLAN's subnet":    {InspectParameters{Machine: m.ID, Subnet: 1, Address: netip.MustParseAddr("10.20.0.9")}, "untagged addresses alone"},
	} {
		i.Update(func(s *redfishtest.System) { s.NoVirtualMedia = false })
		_ = f.machines.readHardware(t.Context(), m.ID)
		if _, err := f.engine.Preview(t.Context(), f.grace, InspectKind, c.p); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
