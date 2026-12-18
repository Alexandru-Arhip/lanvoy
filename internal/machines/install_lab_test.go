//go:build lab && install

package machines

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/install"
	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
	"github.com/Alexandru-Arhip/lanvoy/internal/media"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// labGateway is the lab network's own address, where Lanvoy serves its
// copies to lab-metal's interface and where libvirt answers DNS.
const labGateway = "192.168.150.1"

// labImages are the catalog's images, which the catalog's lab test keeps
// in .dev/images; proxy is the one an installation goes through.
type labImages struct {
	*catalog.Store
	proxy string
}

func (i labImages) Proxy(context.Context) (string, error) { return i.proxy, nil }

// labServe serves, over HTTPS on the lab network, with a certificate of its
// own, what Lanvoy serves machines on its address: the copies of images, to
// lab-metal's interface, and the call of a USB stick's boot image.
func labServe(t *testing.T, svc *Service) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", labGateway+":0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	server, err := media.New(filepath.Join(t.TempDir(), "media"), port)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Lanvoy, in the lab"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IPAddresses: []net.IP{net.ParseIP(labGateway)}}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	routes := http.NewServeMux()
	routes.Handle(media.Path, server)
	routes.Handle(AnnouncePath, svc.AnnounceHandler())
	https := &http.Server{Handler: routes, ReadHeaderTimeout: 10 * time.Second,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}}
	go func() { _ = https.ServeTLS(listener, "", "") }()
	t.Cleanup(func() { _ = https.Close() })
	svc.UseMedia(server)
	svc.UseSticks(t.Context(), port, func() (*x509.Certificate, error) { return cert, nil })
}

// labMetalVirtualMedia restarts lab-metal's Redfish interface offering
// virtual media or not, with its certificate and accounts as they are.
func labMetalVirtualMedia(t *testing.T, offered bool) {
	t.Helper()
	const off = "SUSHY_EMULATOR_VMEDIA_DEVICES = {}\n"
	conf := filepath.Join("..", "..", ".dev", "bmc", "lab-metal", "emulator.conf")
	body, err := os.ReadFile(conf) //nolint:gosec // The lab's own file.
	if err != nil {
		t.Fatalf("lab-metal's interface; run make lab-up: %v", err)
	}
	text := strings.ReplaceAll(string(body), off, "")
	if !offered {
		text += off
	}
	if err := os.WriteFile(conf, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(context.WithoutCancel(t.Context()), "docker", "restart", "lanvoy-lab-bmc-lab-metal").CombinedOutput(); err != nil {
		t.Fatalf("restart lab-metal's interface: %v: %s", err, out)
	}
	labMetalInterfaceAnswers(t)
}

// labMetalInterfaceAnswers waits up to a minute until lab-metal's Redfish
// interface answers, as it does once its container has started.
func labMetalInterfaceAnswers(t *testing.T) {
	t.Helper()
	ctx := context.WithoutCancel(t.Context())
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // The lab's own interface, only asked whether it answers.
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+labMetalInterface+"/redfish/v1/", nil)
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("lab-metal's interface did not answer within a minute of its start")
		}
	}
}

// labMetalBlank makes lab-metal as make lab-up leaves it: switched off,
// defined as the file definition holds, with an empty disk and firmware
// variables of its own.
func labMetalBlank(t *testing.T, definition string) {
	t.Helper()
	if domain(t, "domstate", "lanvoy-lab-metal") != "shut off" {
		virsh(t, "destroy", "lanvoy-lab-metal")
	}
	virsh(t, "define", definition)
	virsh(t, "vol-delete", "--pool", "lanvoy-lab", "lanvoy-lab-metal.qcow2")
	virsh(t, "vol-create-as", "lanvoy-lab", "lanvoy-lab-metal.qcow2", "20G", "--format", "qcow2")
	virsh(t, "start", "--paused", "--reset-nvram", "lanvoy-lab-metal")
	virsh(t, "destroy", "lanvoy-lab-metal")
}

// labInstallFixture is Lanvoy as labLanvoy has it, with lab-metal's Redfish
// interface connected, offering virtual media or not, and the company's
// emergency key.
func labInstallFixture(t *testing.T, virtualMedia bool) (*Service, *changes.Engine, int64, Machine, *fakeAddresses) {
	t.Helper()
	if !virtualMedia {
		labMetalVirtualMedia(t, false)
		t.Cleanup(func() { labMetalVirtualMedia(t, true) })
	}
	svc, engine, grace, plan := labLanvoy(t)
	labConnectInterface(t, svc, engine, grace, labMetalInterface)
	mi, err := svc.interfaceAt(t.Context(), labMetalInterface, Redfish)
	if err != nil || mi == nil {
		t.Fatalf("the interface: %v", err)
	}
	if err := svc.readHardware(t.Context(), mi.MachineID); err != nil {
		t.Fatal(err)
	}
	m, err := svc.Machine(t.Context(), mi.MachineID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Management.VirtualMedia == nil || *m.Management.VirtualMedia != virtualMedia {
		t.Fatalf("lab-metal's interface offers virtual media: %v, not %v", m.Management.VirtualMedia, virtualMedia)
	}
	labEmergencyKey(t, engine, grace)
	return svc, engine, grace, m, plan
}

// labLanvoy is Lanvoy as it serves, before it knows lab-metal: the record,
// the plan's lab subnet, the catalog's images and the boot image the make
// target builds.
func labLanvoy(t *testing.T) (*Service, *changes.Engine, int64, *fakeAddresses) {
	t.Helper()
	image := os.Getenv("LANVOY_BOOT_IMAGE")
	if image == "" {
		t.Fatal("LANVOY_BOOT_IMAGE names no boot image; run make lab-install or make lab-pc")
	}
	if state := domain(t, "domstate", "lanvoy-lab-metal"); state != "shut off" {
		t.Fatalf("lab-metal is %s; make lab-up leaves it shut off", state)
	}
	// lab-metal's definition, which sushy-tools rewrites when it starts
	// lab-metal from its CD. lab-metal is blank before, as a run stopped
	// halfway leaves it, and after.
	definition := filepath.Join(t.TempDir(), "lab-metal.xml")
	if err := os.WriteFile(definition, []byte(domain(t, "dumpxml", "lanvoy-lab-metal")), 0o600); err != nil {
		t.Fatal(err)
	}
	labMetalBlank(t, definition)
	t.Cleanup(func() { labMetalBlank(t, definition) })
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, err := secrets.New(key)
	if err != nil {
		t.Fatal(err)
	}
	var grace int64
	if err := db.Core.QueryRow(t.Context(), "INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id").Scan(&grace); err != nil {
		t.Fatal(err)
	}
	svc := New(db.Core, box, sshconn.Client{})
	labUseAssets(svc, db)
	engine := changes.New(db.Core, fakeApprovers{admin: grace}, svc.Kinds())
	plan := newFakeAddresses()
	plan.subnets[2] = fakeSubnet{network: netip.MustParsePrefix("192.168.150.0/24"), gateway: netip.MustParseAddr(labGateway),
		dns: []netip.Addr{netip.MustParseAddr(labGateway)}, domain: "lab"}
	plan.next = netip.MustParseAddr("192.168.150.40")
	svc.UseAddresses(plan)
	// The record knows the subnet, as sticks name it.
	if _, err := db.Core.Exec(t.Context(), "INSERT INTO facts.subnets (id, network) OVERRIDING SYSTEM VALUE VALUES (2, '192.168.150.0/24')"); err != nil {
		t.Fatal(err)
	}
	labServe(t, svc)
	svc.UseBootImage(image)
	svc.UseImages(labImages{Store: catalog.New(db.Core, filepath.Join("..", "..", ".dev", "images"))})
	return svc, engine, grace, plan
}

// labEmergencyKey makes the lab's key the company's emergency key, which
// each installation puts on the system it installs.
func labEmergencyKey(t *testing.T, engine *changes.Engine, grace int64) {
	t.Helper()
	labKey, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_ed25519"))
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(labKey)
	if err != nil {
		t.Fatal(err)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(t.Context(), grace, EmergencyKeysKind, EmergencyKeysParameters{
			Keys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))}})
	})
}

// labStep runs a change of kind on lab-metal, approved when it needs it,
// and returns its report.
func labStep(t *testing.T, svc *Service, engine *changes.Engine, grace int64, kind string, parameters any) (changes.Preview, changes.Report) {
	t.Helper()
	p, err := engine.Preview(t.Context(), grace, kind, parameters)
	if err != nil {
		t.Fatalf("preview %s: %v", kind, err)
	}
	for _, s := range p.Steps {
		t.Logf("%s: %d. %s %v", kind, s.Position, s.Name, s.Effects)
	}
	if len(p.ApprovalReasons) > 0 {
		if err := engine.Approve(t.Context(), p.ChangeID, grace, "123456", "the lab"); err != nil {
			t.Fatal(err)
		}
	}
	started := time.Now()
	report, err := engine.Start(t.Context(), p.ChangeID, grace)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %s after %s", kind, report.State, time.Since(started).Round(time.Second))
	return p, report
}

func TestLabLabMetalGetsEachSystemOfTheCatalogOverRedfish(t *testing.T) {
	svc, engine, grace, m, plan := labInstallFixture(t, true)
	ctx := t.Context()
	uuid := domain(t, "domuuid", "lanvoy-lab-metal")

	// The inspection finds lab-metal's one card and its empty disk.
	params, err := svc.InspectParametersFor(ctx, m.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, report := labStep(t, svc, engine, grace, InspectKind, params); report.State != changes.Succeeded {
		t.Fatalf("inspecting: %+v", report.Steps)
	}
	inspection, err := svc.Inspection(ctx, m.ID)
	if err != nil || inspection == nil {
		t.Fatalf("inspection: %v, %v", inspection, err)
	}
	r := inspection.Report
	t.Logf("inspected: %+v", r)
	if r.UUID != uuid || r.Reached != "enp1s0" || len(r.Disks) != 1 || r.Disks[0].Name != "vda" || !r.Disks[0].Empty {
		t.Fatalf("the inspection: %+v", r)
	}

	for i, system := range []struct{ release, name, repository string }{
		{"debian-13", "metal-debian", ""},
		{"ubuntu-24.04", "metal-ubuntu", ""},
		{"proxmox-ve-9", "metal-pve", install.NoSubscription},
		{"proxmox-backup-server-4", "metal-pbs", install.NoSubscription},
	} {
		params, err := svc.InstallParametersFor(ctx, m.ID, grace, system.release, "vda", "", system.name, 2, system.repository)
		if err != nil {
			t.Fatal(err)
		}
		p, report := labStep(t, svc, engine, grace, InstallKind, params)
		// The first installation finds the disk empty, and confirms it; each
		// after needs approval, since the disk holds the one before.
		if confirms := strings.Contains(p.Steps[0].Name, "is still empty"); confirms != (i == 0) || (len(p.ApprovalReasons) > 0) == (i == 0) {
			t.Errorf("%s: steps %+v, approval %v", system.release, p.Steps, p.ApprovalReasons)
		}
		if report.State != changes.Succeeded {
			t.Fatalf("installing %s: %+v", system.release, report.Steps)
		}
		if inserted, err := labMetalCD(t, svc, m); err != nil || inserted != "" {
			t.Errorf("%s: the CD holds %q, %v", system.release, inserted, err)
		}
		built, err := svc.Machine(ctx, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %s %s at %s, products %v", system.release, built.Distribution, built.Version, built.Address, built.Products)
		if built.State != Built || built.HostName != system.name || built.Address != params.Address.String() || built.SystemUUID != uuid {
			t.Errorf("%s: the machine is %+v", system.release, built)
		}
		release, _ := catalog.Find(svc.releases, system.release)
		if release.Product != "" && !strings.Contains(listed(describe(built.Products, func(p Product) string { return p.Name })), release.Product) {
			t.Errorf("%s: runs %v", system.release, built.Products)
		}
		if release.Distribution != "" && (built.Distribution != release.Distribution || built.Version != release.Version) {
			t.Errorf("%s: runs %s %s", system.release, built.Distribution, built.Version)
		}
		out, err := svc.runAsLanvoy(ctx, built, "sudo -n sh -c 'cat /etc/default/grub.d/90-lanvoy-console.cfg; sshd -T | grep -i passwordauthentication'", nil)
		if err != nil || !strings.Contains(string(out), "console=ttyS0,115200") || !strings.Contains(string(out), "passwordauthentication no") {
			t.Errorf("%s: the console and SSH: %v: %s", system.release, err, out)
		}
		plan.next = plan.next.Next()
	}
	t.Logf("the plan: %v", plan.entries())
}

func TestLabAnInstallationThatDoesNotFinishFailsWithoutAConsole(t *testing.T) {
	svc, engine, grace, m, plan := labInstallFixture(t, true)
	ctx := t.Context()
	params, err := svc.InspectParametersFor(ctx, m.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, report := labStep(t, svc, engine, grace, InspectKind, params); report.State != changes.Succeeded {
		t.Fatalf("inspecting: %+v", report.Steps)
	}
	// Debian's installer finds no mirror behind a proxy that does not
	// answer, and waits for someone to choose another.
	svc.UseImages(labImages{Store: svc.images.(labImages).Store, proxy: "http://192.0.2.1:3128"})
	svc.installTimeout = 6 * time.Minute
	stuck, err := svc.InstallParametersFor(ctx, m.ID, grace, "debian-13", "vda", "", "metal-stuck", 2, "")
	if err != nil {
		t.Fatal(err)
	}
	_, report := labStep(t, svc, engine, grace, InstallKind, stuck)
	if report.State != changes.Failed {
		t.Fatalf("the installation: %+v", report.Steps)
	}
	reason := report.Steps[len(report.Steps)-1].Reason
	t.Logf("reason: %s", reason)
	for _, want := range []string{"the installer did not finish within 6m0s: " + m.HostName + " is still on", "The console's last output is not at hand", "offers no console"} {
		if !strings.Contains(reason, want) {
			t.Errorf("the reason lacks %q", want)
		}
	}
	if inserted, err := labMetalCD(t, svc, m); err != nil || inserted != "" {
		t.Errorf("the CD holds %q, %v", inserted, err)
	}
	if left, _ := os.ReadDir(svc.media.Dir()); len(left) != 0 {
		t.Errorf("copies are left: %v", left)
	}
	if entries := plan.entries(); entries[len(entries)-1] != "take back "+stuck.Address.String() {
		t.Errorf("the plan: %v", entries)
	}
}

// labMetalCD returns what lab-metal's virtual CD holds.
func labMetalCD(t *testing.T, svc *Service, m Machine) (string, error) {
	t.Helper()
	client, err := svc.dialInterface(t.Context(), m.Management)
	if err != nil {
		return "", err
	}
	defer client.Close()
	return client.InsertedCD(t.Context())
}

// labStick is the USB stick the lab attaches to lab-metal, 8 GiB, in the
// lab's pool.
const labStick = "lanvoy-lab-metal-stick.img"

// labStickOn attaches a writable USB stick of 8 GiB to lab-metal, first in
// its boot order, as someone sets it in a server's firmware, with Secure
// Boot on and Microsoft's keys, as servers ship. The fixture gives lab-metal
// its own definition back; the stick goes when the test ends.
func labStickOn(t *testing.T) {
	t.Helper()
	virsh(t, "vol-create-as", "lanvoy-lab", labStick, "8G", "--format", "raw", "--allocation", "0")
	t.Cleanup(func() {
		if domain(t, "domstate", "lanvoy-lab-metal") != "shut off" {
			virsh(t, "destroy", "lanvoy-lab-metal")
		}
		virsh(t, "vol-delete", "--pool", "lanvoy-lab", labStick)
	})
	out, err := exec.CommandContext(t.Context(), "virsh", "--connect", "qemu:///system", "vol-path", "--pool", "lanvoy-lab", labStick).Output()
	if err != nil {
		t.Fatal(err)
	}
	path := strings.TrimSpace(string(out))
	changed := regexp.MustCompile(`\s*<(loader|nvram)[^>]*>[^<]*</(loader|nvram)>`).ReplaceAllString(domain(t, "dumpxml", "lanvoy-lab-metal"), "")
	for _, edit := range [][2]string{
		{"<feature enabled='no' name='enrolled-keys'/>", "<feature enabled='yes' name='enrolled-keys'/>"},
		{"<feature enabled='no' name='secure-boot'/>", "<feature enabled='yes' name='secure-boot'/>"},
		{"<boot dev='hd'/>", ""},
		{"<target dev='vda' bus='virtio'/>", "<target dev='vda' bus='virtio'/>\n      <boot order='2'/>"},
		{"</devices>", `  <disk type='file' device='disk'>
      <driver name='qemu' type='raw'/>
      <source file='` + path + `'/>
      <target dev='sdb' bus='usb' removable='on'/>
      <boot order='1'/>
    </disk>
  </devices>`},
	} {
		if n := strings.Count(changed, edit[0]); n != 1 {
			t.Fatalf("lab-metal's definition holds %q %d times, not once", edit[0], n)
		}
		changed = strings.Replace(changed, edit[0], edit[1], 1)
	}
	definition := filepath.Join(t.TempDir(), "lab-metal-stick.xml")
	if err := os.WriteFile(definition, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	virsh(t, "define", definition)
	virsh(t, "start", "--paused", "--reset-nvram", "lanvoy-lab-metal")
	virsh(t, "destroy", "lanvoy-lab-metal")
}

// labDownload downloads a stick's image as the person who made it, and
// keeps it until the test ends.
func labDownload(t *testing.T, svc *Service, grace int64, k Stick) string {
	t.Helper()
	image, remove, err := svc.StickImage(t.Context(), grace, k.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	kept := filepath.Join(t.TempDir(), filepath.Base(image))
	if err := os.Rename(image, kept); err != nil {
		t.Fatal(err)
	}
	return kept
}

// labStartFrom writes an image onto lab-metal's stick, and starts lab-metal
// from it.
func labStartFrom(t *testing.T, image string) {
	t.Helper()
	if domain(t, "domstate", "lanvoy-lab-metal") != "shut off" {
		virsh(t, "destroy", "lanvoy-lab-metal")
	}
	virsh(t, "vol-upload", "--pool", "lanvoy-lab", labStick, image)
	virsh(t, "start", "lanvoy-lab-metal")
}

// labStickEvents lists what the history holds of a stick.
func labStickEvents(t *testing.T, svc *Service, k Stick) []string {
	t.Helper()
	rows, err := svc.db.Query(context.WithoutCancel(t.Context()),
		"SELECT event || ': ' || detail FROM history.stick_events WHERE stick_id = $1 ORDER BY id", k.ID)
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
		events = append(events, e)
	}
	return events
}

// labRefused starts lab-metal from a stick's image Lanvoy refuses, and waits
// until the image, having shown why, switches lab-metal off.
func labRefused(t *testing.T, svc *Service, k Stick, image, why string) {
	t.Helper()
	labStartFrom(t, image)
	began := time.Now()
	for domain(t, "domstate", "lanvoy-lab-metal") != "shut off" {
		if time.Since(began) > 6*time.Minute {
			t.Fatalf("lab-metal is still on %s after starting stick %d; its history: %q", time.Since(began).Round(time.Second), k.ID, labStickEvents(t, svc, k))
		}
		time.Sleep(5 * time.Second)
	}
	t.Logf("stick %d: refused, and lab-metal off %s after its start", k.ID, time.Since(began).Round(time.Second))
	events := labStickEvents(t, svc, k)
	if last := events[len(events)-1]; !strings.HasPrefix(last, "refused: at "+k.Address.String()+": "+why) {
		t.Errorf("stick %d's history: %q", k.ID, events)
	}
}

func TestLabLabMetalGetsDebianFromAUSBStick(t *testing.T) {
	svc, engine, grace, m, plan := labInstallFixture(t, false)
	ctx := t.Context()
	uuid := domain(t, "domuuid", "lanvoy-lab-metal")
	labStickOn(t)

	// The stick starts the boot image, which tells Lanvoy; Lanvoy reads
	// lab-metal through it, and the image waits.
	k, err := svc.MakeStick(ctx, grace, 2)
	if err != nil {
		t.Fatal(err)
	}
	first := labDownload(t, svc, grace, k)
	began := time.Now()
	labStartFrom(t, first)
	for {
		if k, err = svc.Stick(ctx, k.ID); err != nil {
			t.Fatal(err)
		}
		if k.Machine != 0 {
			break
		}
		if time.Since(began) > 10*time.Minute {
			t.Fatalf("Lanvoy did not read lab-metal through the stick; its history: %q", labStickEvents(t, svc, k))
		}
		time.Sleep(5 * time.Second)
	}
	t.Logf("stick %d: lab-metal read through it %s after its start", k.ID, time.Since(began).Round(time.Second))
	inspection, err := svc.Inspection(ctx, m.ID)
	if err != nil || inspection == nil {
		t.Fatalf("inspection: %v, %v", inspection, err)
	}
	r := inspection.Report
	t.Logf("inspected: %+v, from %+v", r, r.Medium)
	if k.Machine != m.ID || r.UUID != uuid || r.Medium == nil || !r.Medium.Stick || r.Medium.SizeBytes != 8<<30 ||
		len(r.Disks) != 1 || r.Disks[0].Name != "vda" || !r.Disks[0].Empty {
		t.Fatalf("stick %d started on machine %d, which reads %+v", k.ID, k.Machine, r)
	}

	// Debian installs over the stick, without approval since the disk is
	// empty, and the stick, first in lab-metal's boot order, starts no more.
	params, err := svc.InstallParametersFor(ctx, m.ID, grace, "debian-13", "vda", "", "metal-stick", 2, "")
	if err != nil {
		t.Fatal(err)
	}
	p, report := labStep(t, svc, engine, grace, InstallKind, params)
	if len(p.ApprovalReasons) != 0 || !strings.Contains(p.Steps[0].Name, "running from USB stick") {
		t.Errorf("steps %+v, approval %v", p.Steps, p.ApprovalReasons)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("installing Debian: %+v", report.Steps)
	}
	built, err := svc.Machine(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("built: %s %s at %s", built.Distribution, built.Version, built.Address)
	if built.State != Built || built.HostName != "metal-stick" || built.Address != k.Address.String() || built.Distribution != "debian" {
		t.Errorf("the machine is %+v", built)
	}
	out, err := svc.runAsLanvoy(ctx, built, "sudo -n sh -c 'mokutil --sb-state 2>/dev/null || od -An -tu1 -j4 -N1 /sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c'", nil)
	t.Logf("Secure Boot on the installed system: %s", strings.TrimSpace(string(out)))
	if err != nil || (!strings.Contains(string(out), "SecureBoot enabled") && strings.TrimSpace(string(out)) != "1") {
		t.Errorf("Secure Boot on the installed system: %v: %s", err, out)
	}
	if !strings.Contains(listed(plan.entries()), "hand "+k.Address.String()+" to enp1s0") {
		t.Errorf("the plan: %v", plan.entries())
	}

	// The same stick image, written again, is refused: the stick served an
	// installation.
	labRefused(t, svc, k, first, "this USB stick was used already")

	// A stick past its time is refused, and its address goes back to the
	// plan.
	expired, err := svc.MakeStick(ctx, grace, 2)
	if err != nil {
		t.Fatal(err)
	}
	late := labDownload(t, svc, grace, expired)
	if _, err := svc.db.Exec(ctx, "UPDATE live.sticks SET expires_at = now() - interval '1 minute' WHERE id = $1", expired.ID); err != nil {
		t.Fatal(err)
	}
	labRefused(t, svc, expired, late, "this USB stick expired on")
	if err := svc.EndExpiredSticks(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listed(plan.entries()), fmt.Sprintf("release %s from USB stick %d", expired.Address, expired.ID)) {
		t.Errorf("the plan: %v", plan.entries())
	}
	t.Logf("the plan: %v", plan.entries())
}

// virshOut runs virsh and returns what it printed.
func virshOut(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(context.WithoutCancel(t.Context()), "virsh", append([]string{"--connect", "qemu:///system"}, args...)...).Output()
	if err != nil {
		t.Fatalf("virsh %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}

// labWipeDisks gives lab-metal an NVMe disk and a SATA disk of 1 GiB, each
// holding random data under a GPT written from the host. libvirt has no NVMe
// bus, so the NVMe disk is a SATA one whose device QEMU makes NVMe. The
// fixture gives lab-metal its own definition back; the disks go when the
// test ends.
func labWipeDisks(t *testing.T) map[string]string {
	t.Helper()
	content := filepath.Join(t.TempDir(), "disk.img")
	data := make([]byte, 1<<30)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(content, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sfdisk := exec.CommandContext(t.Context(), "sfdisk", "--quiet", content)
	sfdisk.Stdin = strings.NewReader("label: gpt\n,,L\n")
	if out, err := sfdisk.CombinedOutput(); err != nil {
		t.Fatalf("sfdisk: %v: %s", err, out)
	}
	volumes := map[string]string{"nvme": "lanvoy-lab-metal-nvme.img", "sata": "lanvoy-lab-metal-sata.img"}
	paths := map[string]string{}
	for kind, volume := range volumes {
		virsh(t, "vol-create-as", "lanvoy-lab", volume, "1G", "--format", "raw")
		t.Cleanup(func() {
			if domain(t, "domstate", "lanvoy-lab-metal") != "shut off" {
				virsh(t, "destroy", "lanvoy-lab-metal")
			}
			virsh(t, "vol-delete", "--pool", "lanvoy-lab", volume)
		})
		virsh(t, "vol-upload", "--pool", "lanvoy-lab", volume, content)
		paths[kind] = virshOut(t, "vol-path", "--pool", "lanvoy-lab", volume)
	}
	changed := strings.Replace(domain(t, "dumpxml", "lanvoy-lab-metal"), "<domain type='kvm'>",
		"<domain type='kvm' xmlns:qemu='http://libvirt.org/schemas/domain/qemu/1.0'>", 1)
	changed = strings.Replace(changed, "</devices>", `  <disk type='file' device='disk'>
      <driver name='qemu' type='raw'/>
      <source file='`+paths["nvme"]+`'/>
      <target dev='sdc' bus='sata'/>
      <serial>LANVOYNVME0001</serial>
      <alias name='ua-nvme'/>
    </disk>
    <disk type='file' device='disk'>
      <driver name='qemu' type='raw'/>
      <source file='`+paths["sata"]+`'/>
      <target dev='sdd' bus='sata'/>
      <serial>LANVOYSATA0001</serial>
    </disk>
  </devices>`, 1)
	changed = strings.Replace(changed, "</domain>", `  <qemu:override>
    <qemu:device alias='ua-nvme'>
      <qemu:frontend>
        <qemu:property name='driver' type='string' value='nvme'/>
        <qemu:property name='bus' type='remove'/>
        <qemu:property name='unit' type='remove'/>
      </qemu:frontend>
    </qemu:device>
  </qemu:override>
</domain>`, 1)
	definition := filepath.Join(t.TempDir(), "lab-metal-wipe.xml")
	if err := os.WriteFile(definition, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	virsh(t, "define", definition)
	return volumes
}

func TestLabLabMetalIsWipedOverRedfish(t *testing.T) {
	svc, engine, grace, m, _ := labInstallFixture(t, true)
	ctx := t.Context()
	volumes := labWipeDisks(t)

	params, err := svc.WipeParametersFor(ctx, m.ID, grace, 2)
	if err != nil {
		t.Fatal(err)
	}
	p, report := labStep(t, svc, engine, grace, WipeKind, params)
	if len(p.ApprovalReasons) == 0 {
		t.Error("the wipe needs no approval")
	}
	if report.State != changes.Succeeded {
		t.Fatalf("wiping: %+v", report.Steps)
	}
	did := report.Steps[0].Reason
	t.Logf("wiped: %s", did)
	for _, disk := range []string{"nvme0n1 (", "sda (", "vda ("} {
		if !strings.Contains(did, disk) {
			t.Errorf("the report names no method for %s", strings.TrimSuffix(disk, " ("))
		}
	}
	if strings.Count(did, ", checked at ") != 3 {
		t.Errorf("not every disk was checked: %s", did)
	}
	wiped, err := svc.Machine(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if wiped.WipedAt.IsZero() || wiped.OSReached {
		t.Errorf("the machine: wiped %v, reached %v", wiped.WipedAt, wiped.OSReached)
	}
	if state := domain(t, "domstate", "lanvoy-lab-metal"); state != "shut off" {
		t.Errorf("lab-metal is %s", state)
	}
	if inserted, err := labMetalCD(t, svc, m); err != nil || inserted != "" {
		t.Errorf("the CD holds %q, %v", inserted, err)
	}
	// Wiped, lab-metal stays while its asset is in use, and leaves once it
	// is retired.
	if !wiped.GoneAt.IsZero() {
		t.Error("lab-metal left while its asset is in use")
	}
	a := labAsset(t, svc, m.ID)
	a.State = "retired"
	if err := svc.assets.(*inventory.Service).EditAsset(ctx, grace, a.ID, a.AssetInput); err != nil {
		t.Fatal(err)
	}
	gone, err := svc.Machine(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := svc.Machines(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if gone.GoneAt.IsZero() || gone.Management != nil || len(listed) != 0 || labAsset(t, svc, m.ID).ID != 0 {
		t.Errorf("lab-metal, its asset retired: gone %v, interface %+v, %d machines listed", gone.GoneAt, gone.Management, len(listed))
	}
	// Read from the host, each disk holds zeros, or at least nothing of
	// what it held: no partition table, no stretch of the data.
	for kind, volume := range volumes {
		read := filepath.Join(t.TempDir(), volume)
		virsh(t, "vol-download", "--pool", "lanvoy-lab", volume, read)
		data, err := os.ReadFile(read) //nolint:gosec // The test's own file.
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data[:1<<20], []byte("EFI PART")) {
			t.Errorf("the %s disk still holds its partition table", kind)
		}
		if zero := bytes.Equal(data, make([]byte, len(data))); !zero {
			t.Logf("the %s disk holds other content than zeros", kind)
		}
	}
}
