package machines

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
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
	"github.com/Alexandru-Arhip/lanvoy/internal/install"
	"github.com/Alexandru-Arhip/lanvoy/internal/media"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish/redfishtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// stickDialer plays the boot image of a USB stick, and what the stick then
// starts. Once started, the image answers at the address the stick carries,
// with its host key, to Lanvoy's key alone, telling of a machine whose
// stick holds mediumSize bytes. Once Lanvoy writes an installer over the
// stick and restarts, the installer installs the system its answer
// describes, which then answers at its address, unless told it never
// finishes. It reaches the pretend machines otherwise.
type stickDialer struct {
	sshconn.Dialer
	t          *testing.T
	uuid       string
	mediumSize int64
	never      bool
	// linger is how many connections the image still takes once it has
	// restarted into the installer, as it shuts down.
	linger int
	// open, where set, gives the session the image opens.
	open func(hostKey ssh.PublicKey) sshconn.Machine

	mu        sync.Mutex
	settings  map[string]string // What the stick carries; nil until it starts.
	old       map[string]string // What it carried before it restarted.
	lingering int
	written   []byte // What Lanvoy wrote over the stick.
	restarts  int
	switched  bool // The image switched the machine off.
	answers   []copiedAnswer
	installed *pretendMachine
}

// start starts the machine from the image at path, a stick's download.
func (d *stickDialer) start(t *testing.T, path string) map[string]string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(body, []byte("LANVOY-BOOT-SETTINGS-1\n"))
	if at < 0 {
		t.Fatal("the stick carries no settings")
	}
	found := map[string]string{}
	for _, line := range strings.Split(string(body[at:at+8192]), "\n")[1:] {
		if key, value, ok := strings.Cut(line, "="); ok {
			found[key] = value
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.settings, d.switched = found, false
	return found
}

func (d *stickDialer) Dial(ctx context.Context, address, username string, auth sshconn.Auth, hostKey ssh.PublicKey) (sshconn.Machine, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.settings
	if s == nil && d.lingering > 0 {
		s = d.old
		d.lingering--
	}
	if s == nil || d.switched || strings.SplitN(s["address"], "/", 2)[0] != address {
		if d.installed != nil && d.installed.address == address {
			return (&pretendDialer{machines: map[string]*pretendMachine{address: d.installed}}).Dial(ctx, address, username, auth, hostKey)
		}
		if d.restarts > 0 {
			return nil, fmt.Errorf("reach %s: connection refused", address)
		}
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
	return &stickSession{d: d, hostKey: signer.PublicKey()}, nil
}

type stickSession struct {
	d       *stickDialer
	hostKey ssh.PublicKey
}

func (s *stickSession) Run(_ context.Context, script string, _ []byte) ([]byte, error) {
	d := s.d
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case strings.Contains(script, "efibootmgr"):
		return nil, d.restart()
	case strings.Contains(script, "poweroff"):
		d.switched = true
		return nil, nil
	}
	report := strings.ReplaceAll(bootReport, "{uuid}", d.uuid)
	return []byte(strings.Replace(report, `"size": 118120448`, fmt.Sprintf(`"size": %d`, d.mediumSize), 1)), nil
}

func (s *stickSession) Stream(_ context.Context, script string, r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(script, "dd of=") {
		return nil, errors.New("the pretend image streams nothing else")
	}
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	s.d.written = data
	sum := sha256.Sum256(data)
	return []byte(hex.EncodeToString(sum[:]) + "\n"), nil
}

func (s *stickSession) HostKey() ssh.PublicKey { return s.hostKey }
func (s *stickSession) Shell(context.Context, int, int) (sshconn.Shell, error) {
	return nil, errors.New("no shell")
}
func (s *stickSession) Follow(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("nothing to follow")
}
func (s *stickSession) Close() error { return nil }

// restart starts the installer Lanvoy wrote over the stick, which installs
// the system its answer describes. Called with d.mu held.
func (d *stickDialer) restart() error {
	var a copiedAnswer
	if err := json.Unmarshal(d.written, &a); err != nil {
		return fmt.Errorf("the stick holds no installer: %w", err)
	}
	d.restarts++
	d.old, d.settings, d.lingering = d.settings, nil, d.linger
	d.answers = append(d.answers, a)
	if !d.never {
		d.installed = pretendInstalled(d.t, a, d.uuid)
	}
	return nil
}

func (d *stickDialer) restarted() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.restarts
}

// lanvoyCertificate makes a certificate as Lanvoy serves one.
func lanvoyCertificate(t *testing.T) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "lanvoy"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// sticksFor sets a fixture up to make USB sticks, at the plan's addresses
// from 127.0.0.41, with the company's emergency key and images; d plays
// their boot image.
func (f *fixture) sticksFor(t *testing.T, d *stickDialer) *x509.Certificate {
	t.Helper()
	plan := newFakeAddresses()
	plan.next = netip.MustParseAddr("127.0.0.41")
	f.machines.UseAddresses(plan)
	// The record knows the subnet the pretend plan offers, as sticks name it.
	if _, err := f.db.Core.Exec(t.Context(), "INSERT INTO facts.subnets (id, network) OVERRIDING SYSTEM VALUE VALUES (3, '127.0.0.0/8')"); err != nil {
		t.Fatal(err)
	}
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
	cert := lanvoyCertificate(t)
	f.machines.UseSticks(t.Context(), 8443, func() (*x509.Certificate, error) { return cert, nil })
	f.previewAndRun(t, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{publicKey(t, "it-safe")}})
	image := filepath.Join(t.TempDir(), "debian-13.iso")
	if err := os.WriteFile(image, []byte("the publisher's image"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.machines.UseImages(fakeImages{path: image})
	f.machines.writeInstaller = answerAsCopy
	f.machines.installTimeout, f.machines.installPoll = 2*time.Second, 20*time.Millisecond
	d.Dialer = f.machines.dialer
	f.machines.dialer = d
	return cert
}

// stickFixture connects a pretend interface that offers no virtual media,
// read in full, and makes sticks for it.
func stickFixture(t *testing.T) (*fixture, Machine, *stickDialer) {
	t.Helper()
	f := interfaceFixture(t)
	i := newInterface(t, "6e1c3a52-7d2f-4b8e-9a01-5c3d2e1f0a9b", "MX2041")
	i.Update(func(s *redfishtest.System) { s.NoVirtualMedia = true })
	m := f.connectInterface(t, i)
	d := &stickDialer{t: t, uuid: m.Management.UUID, mediumSize: 8e9}
	f.sticksFor(t, d)
	f.observe(t)
	m, err := f.machines.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	return f, m, d
}

// startStick makes a stick for grace, downloads it, and starts a machine
// from it; it returns once Lanvoy has read the machine, and gives the
// stick's settings.
func (f *fixture) startStick(t *testing.T, d *stickDialer) (Stick, map[string]string) {
	t.Helper()
	k, err := f.machines.MakeStick(t.Context(), f.grace, 3)
	if err != nil {
		t.Fatal(err)
	}
	path, remove, err := f.machines.StickImage(t.Context(), f.grace, k.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	settings := d.start(t, path)
	refusal, err := f.machines.Announce(t.Context(), settings["token"])
	if err != nil || refusal != "" {
		t.Fatalf("the stick was refused: %q, %v", refusal, err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; {
		if k, err = f.machines.Stick(t.Context(), k.ID); err != nil {
			t.Fatal(err)
		}
		if k.Machine != 0 {
			return k, settings
		}
		if time.Now().After(deadline) {
			t.Fatalf("Lanvoy did not read the stick's machine: %v", f.stickEvents(t, k.ID))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// stickEvents lists what the history holds of a stick.
func (f *fixture) stickEvents(t *testing.T, id int64) []string {
	t.Helper()
	rows, err := f.db.Core.Query(t.Context(), "SELECT event || ' ' || detail FROM history.stick_events WHERE stick_id = $1 ORDER BY id", id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []string
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			t.Fatal(err)
		}
		events = append(events, strings.TrimSpace(e))
	}
	return events
}

func TestAStickCarriesItsAddressTokenAndLanvoysKey(t *testing.T) {
	f, _, d := stickFixture(t)
	k, err := f.machines.MakeStick(t.Context(), f.grace, 3)
	if err != nil {
		t.Fatal(err)
	}
	if k.Address != netip.MustParseAddr("127.0.0.41") || !k.ExpiresAt.Equal(k.MadeAt.Add(24*time.Hour)) {
		t.Errorf("the stick: %+v", k)
	}
	if got := f.machines.addresses.(*fakeAddresses).entries(); fmt.Sprint(got) != "[hold 127.0.0.41 for USB stick "+fmt.Sprint(k.ID)+"]" {
		t.Errorf("the plan: %v", got)
	}
	path, remove, err := f.machines.StickImage(t.Context(), f.grace, k.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	s := d.start(t, path)
	cert, _ := f.machines.sticks.certificate()
	if s["address"] != "127.0.0.41/8" || s["lanvoy"] != "127.0.0.1" || s["lanvoy_port"] != "8443" || s["lanvoy_pin"] != boot.PinOf(cert) ||
		len(s["token"]) != 64 {
		t.Errorf("the stick carries %v", s)
	}
	again, removeAgain, err := f.machines.StickImage(t.Context(), f.grace, k.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer removeAgain()
	second := d.start(t, again)
	firstKey, _ := base64.StdEncoding.DecodeString(s["host_key"])
	secondKey, _ := base64.StdEncoding.DecodeString(second["host_key"])
	a, errA := ssh.ParsePrivateKey(firstKey)
	b, errB := ssh.ParsePrivateKey(secondKey)
	if errA != nil || errB != nil || !bytes.Equal(a.PublicKey().Marshal(), b.PublicKey().Marshal()) ||
		second["token"] != s["token"] || second["address"] != s["address"] {
		t.Error("a second download gives another stick")
	}
	if _, _, err := f.machines.StickImage(t.Context(), f.grace+1000, k.ID); !errors.Is(err, ErrNotYourStick) {
		t.Errorf("someone else downloads the stick: %v", err)
	}
	if events := f.stickEvents(t, k.ID); len(events) != 3 || !strings.HasPrefix(events[0], "made at 127.0.0.41, valid until ") ||
		events[1] != "downloaded" {
		t.Errorf("the history: %q", events)
	}
}

func TestAMachineWithoutVirtualMediaGetsDebianFromAUSBStick(t *testing.T) {
	f, m, d := stickFixture(t)
	d.linger = 3
	if m.Management.VirtualMedia == nil || *m.Management.VirtualMedia {
		t.Fatalf("the interface offers virtual media: %v", m.Management.VirtualMedia)
	}
	k, settings := f.startStick(t, d)
	if k.Machine != m.ID {
		t.Fatalf("the stick started on machine %d, not %d", k.Machine, m.ID)
	}
	read, err := f.machines.Inspection(t.Context(), m.ID)
	if err != nil || read == nil || read.Report.Medium == nil || !read.Report.Medium.Stick || len(read.Report.Disks) != 2 {
		t.Fatalf("the inspection: %+v, %v", read, err)
	}
	p, err := f.machines.InstallParametersFor(t.Context(), m.ID, f.grace, "debian-13", "nvme0n1", "", "web-1", 3, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Stick != k.ID || p.Address != k.Address {
		t.Fatalf("the installation goes over stick %d at %s", p.Stick, p.Address)
	}
	preview, report := f.previewAndRun(t, InstallKind, p)
	if len(preview.ApprovalReasons) != 0 {
		t.Errorf("installing on an empty disk needs approval: %v", preview.ApprovalReasons)
	}
	if len(preview.Steps) != 2 || !strings.Contains(preview.Steps[0].Name, "running from USB stick") ||
		!strings.Contains(preview.Steps[0].Name, "nvme0n1") || !strings.Contains(preview.Steps[1].Name, fmt.Sprintf("over USB stick %d, start it once", k.ID)) ||
		!strings.Contains(preview.Steps[1].Name, "as web-1.lab.example at 127.0.0.41/8 on eno1") {
		t.Errorf("steps: %+v", preview.Steps)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("installing: %+v", report.Steps)
	}
	built, err := f.machines.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if built.State != Built || !built.OSReached || built.Address != "127.0.0.41" || built.HostName != "web-1" {
		t.Errorf("the machine: state %s, reached %v, at %s, called %s", built.State, built.OSReached, built.Address, built.HostName)
	}
	if d.restarted() != 1 || len(d.answers) != 1 || !d.answers[0].Restart || !d.answers[0].ScreenConsole || d.answers[0].Disk.SerialNumber != "PN0001" {
		t.Errorf("after %d restarts, the answers: %+v", d.restarted(), d.answers)
	}
	plan := fmt.Sprint(f.machines.addresses.(*fakeAddresses).entries())
	if !strings.Contains(plan, "hand 127.0.0.41 to eno1") || strings.Contains(plan, "take back") || strings.Contains(plan, "release") {
		t.Errorf("the plan: %v", plan)
	}
	if left, _ := os.ReadDir(f.machines.media.Dir()); len(left) != 0 {
		t.Errorf("copies are left: %v", left)
	}
	if waiting, _ := f.machines.Sticks(t.Context()); len(waiting) != 0 {
		t.Errorf("sticks still wait: %+v", waiting)
	}
	refusal, err := f.machines.Announce(t.Context(), settings["token"])
	if err != nil || !strings.Contains(refusal, "was used already") {
		t.Errorf("the stick, started again, gets %q, %v", refusal, err)
	}
	events := f.stickEvents(t, k.ID)
	if len(events) != 5 || events[2] != "started on "+m.HostName || !strings.HasPrefix(events[3], "used by the installation of Debian 13 as web-1") ||
		!strings.HasPrefix(events[4], "refused at 127.0.0.41: this USB stick was used already") {
		t.Errorf("the history: %q", events)
	}
	if n := f.count(t, "SELECT count(*) FROM history.entries WHERE kind = 'USB stick' AND person_id = $1", f.grace); n != 5 {
		t.Errorf("the history lists %d of the stick's events", n)
	}
	if diskEmpty(t, f, m, "nvme0n1") {
		t.Error("the disk still counts as empty")
	}
}

func TestAStickPastItsTimeIsRefusedGivesItsAddressBackAndSwitchesOff(t *testing.T) {
	f, m, d := stickFixture(t)
	k, settings := f.startStick(t, d)
	later := time.Now().Add(25 * time.Hour)
	f.machines.now = func() time.Time { return later }
	refusal, err := f.machines.Announce(t.Context(), settings["token"])
	if err != nil || !strings.Contains(refusal, "this USB stick expired on ") {
		t.Errorf("the stick gets %q, %v", refusal, err)
	}
	if waiting, err := f.machines.waitingStick(t.Context(), m.ID); err != nil || waiting != nil {
		t.Errorf("a stick past its time still waits: %+v, %v", waiting, err)
	}
	if err := f.machines.EndExpiredSticks(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	switched := d.switched
	d.mu.Unlock()
	if !switched {
		t.Error("the machine the stick waited on is still on")
	}
	if !strings.Contains(fmt.Sprint(f.machines.addresses.(*fakeAddresses).entries()), fmt.Sprintf("release 127.0.0.41 from USB stick %d", k.ID)) {
		t.Errorf("the plan: %v", f.machines.addresses.(*fakeAddresses).entries())
	}
	if _, _, err := f.machines.StickImage(t.Context(), f.grace, k.ID); err == nil {
		t.Error("an ended stick downloads")
	}
	events := f.stickEvents(t, k.ID)
	if last := events[len(events)-1]; last != "expired its address back to the plan; the machine it waited on switched off" {
		t.Errorf("the history: %q", events)
	}
	var token []byte
	if err := f.db.Core.QueryRow(t.Context(), "SELECT token FROM live.sticks WHERE id = $1", k.ID).Scan(&token); err != nil || token != nil {
		t.Errorf("the ended stick keeps its token: %v", err)
	}
}

func TestAMachineAStickBringsInIsInNoScopeUntilItIsBuilt(t *testing.T) {
	f := interfaceFixture(t)
	inv := f.withAssets(t)
	d := &stickDialer{t: t, uuid: "4c4c4544-0042-3510-8051-b4c04f4e3232", mediumSize: 8e9}
	f.sticksFor(t, d)
	k, _ := f.startStick(t, d)
	m, err := f.machines.Machine(t.Context(), k.Machine)
	if err != nil {
		t.Fatal(err)
	}
	if m.State != Observed || m.HostName != "MX2041" || m.Management != nil || m.OSReached {
		t.Errorf("the machine: %+v", m)
	}
	// The boot image starts on hardware alone: the machine has its asset.
	a := assetOf(t, inv, m.ID)
	if !m.Physical() || a.Name != "MX2041" || a.SerialNumber != "MX2041" {
		t.Errorf("the asset of a machine a stick brought in: %+v", a)
	}
	if n := f.count(t, "SELECT count(*) FROM accounts.scopes WHERE machine_id = $1", m.ID); n != 0 {
		t.Errorf("%d scopes on a machine a stick brought in", n)
	}
	p, err := f.machines.InstallParametersFor(t.Context(), m.ID, f.grace, "debian-13", "nvme0n1", "", "web-1", 3, "")
	if err != nil {
		t.Fatal(err)
	}
	preview, report := f.previewAndRun(t, InstallKind, p)
	if len(preview.ApprovalReasons) == 0 {
		t.Error("installing on a machine in no one's scope needs no approval")
	}
	if last := preview.Steps[len(preview.Steps)-1].Name; !strings.HasPrefix(last, "Give ") || !strings.HasSuffix(last, ", who asked, the whole scope on web-1") {
		t.Errorf("steps: %+v", preview.Steps)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("installing: %+v", report.Steps)
	}
	if n := f.count(t, "SELECT count(*) FROM accounts.scopes WHERE machine_id = $1 AND person_id = $2 AND level = 'whole'", m.ID, f.grace); n != 1 {
		t.Error("who asked holds no whole scope on the built machine")
	}
	if built := assetOf(t, inv, m.ID); built.ID != a.ID {
		t.Errorf("the built machine's asset: %d, before %d", built.ID, a.ID)
	}
}

func TestAMachineSomeoneConnectedIsNotGivenAwayByAStick(t *testing.T) {
	f, m, d := stickFixture(t)
	if _, err := f.db.Superuser.Exec(t.Context(), "DELETE FROM accounts.scopes WHERE machine_id = $1", m.ID); err != nil {
		t.Fatal(err)
	}
	f.startStick(t, d)
	p, err := f.machines.InstallParametersFor(t.Context(), m.ID, f.grace, "debian-13", "nvme0n1", "", "web-1", 3, "")
	if err != nil {
		t.Fatal(err)
	}
	preview, err := f.engine.Preview(t.Context(), f.grace, InstallKind, p)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range preview.Steps {
		if strings.Contains(s.Name, "whole scope") {
			t.Errorf("the installation gives the machine away: %s", s.Name)
		}
	}
}

func TestAStickTooSmallForTheInstallerIsRefusedBeforeAnythingIsWritten(t *testing.T) {
	f, m, d := stickFixture(t)
	d.mediumSize = 4 << 20
	f.startStick(t, d)
	p, err := f.machines.InstallParametersFor(t.Context(), m.ID, f.grace, "debian-13", "nvme0n1", "", "web-1", 3, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Preview(t.Context(), f.grace, InstallKind, p); err == nil || !strings.Contains(err.Error(), "the stick holds 4 MB, and the installer of Debian 13 needs 17 MB") {
		t.Errorf("the preview gives %v", err)
	}
}

func TestAnInstallationFromAStickThatDoesNotFinishFailsAndUsesTheStickUp(t *testing.T) {
	f, m, d := stickFixture(t)
	d.never = true
	k, settings := f.startStick(t, d)
	p, err := f.machines.InstallParametersFor(t.Context(), m.ID, f.grace, "debian-13", "nvme0n1", "", "web-1", 3, "")
	if err != nil {
		t.Fatal(err)
	}
	_, report := f.previewAndRun(t, InstallKind, p)
	if report.State != changes.Failed || !strings.Contains(report.Steps[1].Reason, "the installed system did not answer at 127.0.0.41 within 2s") {
		t.Fatalf("installing: %+v", report.Steps)
	}
	if !strings.Contains(fmt.Sprint(f.machines.addresses.(*fakeAddresses).entries()), "take back 127.0.0.41") {
		t.Errorf("the plan: %v", f.machines.addresses.(*fakeAddresses).entries())
	}
	if refusal, _ := f.machines.Announce(t.Context(), settings["token"]); !strings.Contains(refusal, "was used already") {
		t.Errorf("the stick, started again, gets %q", refusal)
	}
	if _, err := f.machines.Stick(t.Context(), k.ID); err != nil {
		t.Fatal(err)
	}
	if diskEmpty(t, f, m, "nvme0n1") {
		t.Error("the disk an installation started on counts as empty")
	}
}

func TestAnInstallationFromAStickThatFailsBeforeWritingLeavesTheStickForAnother(t *testing.T) {
	f, m, d := stickFixture(t)
	k, _ := f.startStick(t, d)
	p, err := f.machines.InstallParametersFor(t.Context(), m.ID, f.grace, "debian-13", "nvme0n1", "", "web-1", 3, "")
	if err != nil {
		t.Fatal(err)
	}
	// The copy of the installer fails, as one whose answer lacks what the
	// installer needs does.
	f.machines.writeInstaller = func(context.Context, string, string, install.Answer) error {
		return errors.New("the copy failed")
	}
	_, report := f.previewAndRun(t, InstallKind, p)
	if report.State != changes.Failed || !strings.Contains(report.Steps[1].Reason, "the copy failed") {
		t.Fatalf("installing: %+v", report.Steps)
	}
	kept, err := f.machines.Stick(t.Context(), k.ID)
	if err != nil {
		t.Fatal(err)
	}
	var used int
	if err := f.machines.db.QueryRow(t.Context(), "SELECT count(*) FROM history.stick_events WHERE stick_id = $1 AND event = 'used'", k.ID).Scan(&used); err != nil {
		t.Fatal(err)
	}
	if !kept.UsedAt.IsZero() || !kept.EndedAt.IsZero() || used != 0 || d.restarted() != 0 {
		t.Errorf("the stick: used %v, ended %v, %d used events, %d restarts", kept.UsedAt, kept.EndedAt, used, d.restarted())
	}
	if plan := fmt.Sprint(f.machines.addresses.(*fakeAddresses).entries()); strings.Contains(plan, "hand ") || strings.Contains(plan, "take back") || strings.Contains(plan, "release") {
		t.Errorf("the plan: %v", plan)
	}

	// Another try goes over the same stick, at its address.
	f.machines.writeInstaller = answerAsCopy
	p, err = f.machines.InstallParametersFor(t.Context(), m.ID, f.grace, "debian-13", "nvme0n1", "", "web-1", 3, "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Stick != k.ID || p.Address != k.Address {
		t.Fatalf("the second try goes over stick %d at %s", p.Stick, p.Address)
	}
	if _, report := f.previewAndRun(t, InstallKind, p); report.State != changes.Succeeded {
		t.Fatalf("installing again: %+v", report.Steps)
	}
	built, err := f.machines.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if built.State != Built || built.Address != k.Address.String() || d.restarted() != 1 {
		t.Errorf("the machine: state %s at %s, after %d restarts", built.State, built.Address, d.restarted())
	}
}

func TestTheImageIsAnsweredOverHTTPS(t *testing.T) {
	f, _, d := stickFixture(t)
	_, settings := f.startStick(t, d)
	handler := f.machines.AnnounceHandler()
	post := func(form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, AnnouncePath, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := post(url.Values{"token": {settings["token"]}}); w.Code != http.StatusAccepted {
		t.Errorf("a stick still waiting gets %d: %s", w.Code, w.Body)
	}
	if w := post(url.Values{"token": {"f00d"}}); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "no such USB stick") {
		t.Errorf("an unknown stick gets %d: %s", w.Code, w.Body)
	}
	if w := post(url.Values{}); w.Code != http.StatusBadRequest {
		t.Errorf("no token gets %d", w.Code)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, AnnouncePath, nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("a GET gets %d", w.Code)
	}
}

// diskEmpty reports whether the machine's last inspection counts a disk as
// empty.
func diskEmpty(t *testing.T, f *fixture, m Machine, name string) bool {
	t.Helper()
	i, err := f.machines.Inspection(t.Context(), m.ID)
	if err != nil || i == nil {
		t.Fatalf("the inspection: %v", err)
	}
	for _, d := range i.Report.Disks {
		if d.Name == name {
			return d.Empty
		}
	}
	t.Fatalf("no disk %s", name)
	return false
}
