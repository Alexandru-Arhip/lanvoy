//go:build lab

package boot

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// The lab's parts the boot image's test uses, beside the image make lab-boot
// builds and names in LANVOY_BOOT_IMAGE: lab-metal, its address and
// card; the lab network's own address, where the test serves the image; the
// storage pool; and lab-metal's Redfish interface, sushy-tools, which keeps
// an inserted CD in the pool under the image's name and lab-metal's UUID.
const (
	labMetal   = "lanvoy-lab-metal"
	labAddress = "192.168.150.16/24"
	labMAC     = "52:54:00:4c:41:06"
	labGateway = "192.168.150.1"
	labPool    = "lanvoy-lab"
	labRedfish = "https://192.168.150.1:8016"
	labStick   = "lanvoy-lab-metal-stick.img"
	labCD      = "lanvoy-boot-img-"
)

func virsh(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(context.WithoutCancel(t.Context()), "virsh", append([]string{"--connect", "qemu:///system"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("virsh %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// define gives lab-metal a definition.
func define(t *testing.T, definition string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "lab-metal.xml")
	if err := os.WriteFile(file, []byte(definition), 0o600); err != nil {
		t.Fatal(err)
	}
	virsh(t, "define", file)
}

// switchOff switches lab-metal off, where it is on.
func switchOff(t *testing.T) {
	t.Helper()
	if virsh(t, "domstate", labMetal) != "shut off" {
		virsh(t, "destroy", labMetal)
	}
}

// labStart checks lab-metal is off, as make lab-up leaves it, and keeps its
// definition: when the test ends, lab-metal is switched off and defined as
// it was. Each cleanup the test adds switches it off first.
func labStart(t *testing.T) string {
	t.Helper()
	if state := virsh(t, "domstate", labMetal); state != "shut off" {
		t.Fatalf("lab-metal is %s; make lab-up leaves it shut off", state)
	}
	original := virsh(t, "dumpxml", "--inactive", labMetal)
	t.Cleanup(func() {
		switchOff(t)
		define(t, original)
	})
	return original
}

// labCopy fills in a copy of the image for lab-metal, and returns it, the
// host key Lanvoy trusts there, and Lanvoy's key to sign in with.
func labCopy(t *testing.T) (string, ssh.PublicKey, []byte) {
	t.Helper()
	image := os.Getenv("LANVOY_BOOT_IMAGE")
	if image == "" {
		t.Fatal("LANVOY_BOOT_IMAGE names no boot image; run make lab-boot")
	}
	hostKey, err := NewHostKey()
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	lanvoyKey, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(t.TempDir(), "lanvoy-boot.img")
	if err := Write(image, copied, Settings{
		Address: netip.MustParsePrefix(labAddress), Gateway: netip.MustParseAddr(labGateway),
		Lanvoy: netip.MustParseAddr(labGateway), HostKey: hostKey, AuthorizedKey: lanvoyKey,
	}); err != nil {
		t.Fatal(err)
	}
	return copied, hostSigner.PublicKey(), pem.EncodeToMemory(block)
}

// labReach waits for the started image and checks what it tells of
// lab-metal: its UUID as libvirt gives it, its serial number as its
// management interfaces report it, its network card, its empty disk, and
// the medium it started from, apart from the disks: a USB stick, or a CD.
func labReach(t *testing.T, hostKey ssh.PublicKey, key []byte, stick bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	address, _, _ := strings.Cut(labAddress, "/")
	started := time.Now()
	r, err := Reach(ctx, sshconn.Client{}, address, hostKey, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("reached after %s: %+v, from %+v", time.Since(started).Round(time.Second), r, r.Medium)
	labCardsNamed(ctx, t, address, hostKey, key, r)
	want := "the CD"
	if stick {
		want = "the USB stick"
	}
	if r.Medium == nil || r.Medium.Stick != stick {
		t.Errorf("the medium %+v, want %s", r.Medium, want)
	}
	uuid := virsh(t, "domuuid", labMetal)
	if r.UUID != uuid {
		t.Errorf("UUID %s, libvirt's %s", r.UUID, uuid)
	}
	if serial := strings.ToUpper(strings.ReplaceAll(uuid, "-", "")); r.SerialNumber != serial {
		t.Errorf("serial number %q, the management interfaces' %q", r.SerialNumber, serial)
	}
	if len(r.NetworkCards) != 1 || r.NetworkCards[0].MAC != labMAC || r.Reached != r.NetworkCards[0].Name {
		t.Errorf("network cards: %+v, reached through %q", r.NetworkCards, r.Reached)
	}
	if len(r.Disks) != 1 || r.Disks[0].SizeBytes != 20<<30 || !r.Disks[0].Empty {
		t.Errorf("disks: %+v", r.Disks)
	}
}

// kernelName is a name the kernel gives a network card before udev names it.
var kernelName = regexp.MustCompile(`^eth[0-9]+$`)

// journalTime reads the seconds since the start that begin a journal line.
var journalTime = regexp.MustCompile(`^\[ *([0-9]+\.[0-9]+)\]`)

// labCardsNamed checks that the image brought no card up before udev named
// it: udev renames a card only while it is down, so one brought up sooner
// keeps its kernel name. The journal tells when the kernel renamed each card
// and when the network script found the names ready.
func labCardsNamed(ctx context.Context, t *testing.T, address string, hostKey ssh.PublicKey, key []byte, r Report) {
	t.Helper()
	for _, c := range r.NetworkCards {
		if kernelName.MatchString(c.Name) {
			t.Errorf("the card %s keeps the name the kernel gave it: %+v", c.MAC, c)
		}
	}
	m, err := Dial(ctx, sshconn.Client{}, address, hostKey, key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	out, err := m.Run(ctx, `journalctl -b -o short-monotonic --no-pager | grep -E "renamed from eth[0-9]+|udev has named the network cards|is already up, cannot rename" || true`, nil)
	if err != nil {
		t.Fatalf("read the image's journal: %v", err)
	}
	at := func(line string) float64 {
		found := journalTime.FindStringSubmatch(line)
		if found == nil {
			t.Fatalf("a journal line without its time: %q", line)
		}
		seconds, _ := strconv.ParseFloat(found[1], 64)
		return seconds
	}
	var renamed []float64
	ready := -1.0
	for line := range strings.Lines(string(out)) {
		switch {
		case strings.Contains(line, "is already up, cannot rename"):
			t.Errorf("udev could not name a card: %s", strings.TrimSpace(line))
		case strings.Contains(line, "renamed from"):
			renamed = append(renamed, at(line))
		case strings.Contains(line, "udev has named the network cards"):
			ready = at(line)
		}
	}
	t.Logf("the kernel renamed cards at %v seconds; the network script found them named at %v", renamed, ready)
	if ready < 0 || len(renamed) != len(r.NetworkCards) {
		t.Fatalf("the journal tells of %d cards renamed, of %d, and of the names ready at %v:\n%s", len(renamed), len(r.NetworkCards), ready, out)
	}
	for _, when := range renamed {
		if when > ready {
			t.Errorf("the network script went on at %v seconds, before a card was renamed at %v", ready, when)
		}
	}
}

func TestLabBootImageStartsFromAUSBStick(t *testing.T) {
	original := labStart(t)
	copied, hostKey, key := labCopy(t)
	info, err := os.Stat(copied)
	if err != nil {
		t.Fatal(err)
	}
	// libvirt's QEMU reads the stick from the lab's pool.
	virsh(t, "vol-create-as", labPool, labStick, fmt.Sprint(info.Size()), "--format", "raw")
	t.Cleanup(func() {
		switchOff(t)
		virsh(t, "vol-delete", "--pool", labPool, labStick)
	})
	virsh(t, "vol-upload", "--pool", labPool, labStick, copied)
	path := virsh(t, "vol-path", "--pool", labPool, labStick)

	// The stick goes first in lab-metal's boot order, as someone sets it in
	// a server's firmware; QEMU's firmware starts only what the order
	// names. Secure Boot is on, with Microsoft's keys, as servers ship:
	// libvirt picks the firmware anew, with variables of its own, which go
	// back to lab-metal's own when the test ends.
	changed := regexp.MustCompile(`\s*<(loader|nvram)[^>]*>[^<]*</(loader|nvram)>`).ReplaceAllString(original, "")
	t.Cleanup(func() {
		switchOff(t)
		define(t, original)
		virsh(t, "start", "--paused", "--reset-nvram", labMetal)
		virsh(t, "destroy", labMetal)
	})
	for _, edit := range [][2]string{
		{"<feature enabled='no' name='enrolled-keys'/>", "<feature enabled='yes' name='enrolled-keys'/>"},
		{"<feature enabled='no' name='secure-boot'/>", "<feature enabled='yes' name='secure-boot'/>"},
		{"<boot dev='hd'/>", ""},
		{"<target dev='vda' bus='virtio'/>", "<target dev='vda' bus='virtio'/>\n      <boot order='2'/>"},
		{"</devices>", fmt.Sprintf(`  <disk type='file' device='disk'>
      <driver name='qemu' type='raw'/>
      <source file='%s'/>
      <target dev='sdb' bus='usb' removable='on'/>
      <readonly/>
      <boot order='1'/>
    </disk>
  </devices>`, path)},
	} {
		if n := strings.Count(changed, edit[0]); n != 1 {
			t.Fatalf("lab-metal's definition holds %q %d times, not once", edit[0], n)
		}
		changed = strings.Replace(changed, edit[0], edit[1], 1)
	}
	define(t, changed)
	virsh(t, "start", "--reset-nvram", labMetal)
	labReach(t, hostKey, key, true)

	// The firmware started the image with Secure Boot enforced.
	address, _, _ := strings.Cut(labAddress, "/")
	m, err := sshconn.Client{}.Dial(t.Context(), address, "root", sshconn.Auth{PrivateKey: key}, hostKey)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	out, err := m.Run(t.Context(), "od -An -tu1 -j4 -N1 /sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != "1" {
		t.Errorf("Secure Boot reads %q, not on", out)
	}
}

// redfish asks lab-metal's Redfish interface, as the lab's account; it
// takes sushy-tools' own certificate, as only a test may. It outlives the
// test, for its cleanup.
func redfish(t *testing.T, method, path string, body any) map[string]any {
	t.Helper()
	password, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_bmc_password"))
	if err != nil {
		t.Fatalf("the lab interfaces' password; run make lab-up: %v", err)
	}
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(context.WithoutCancel(t.Context()), method, labRedfish+path, payload)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("admin", strings.TrimSpace(string(password)))
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // The lab's own interface.
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode >= 300 {
		t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, out)
	}
	var decoded map[string]any
	_ = json.Unmarshal(out, &decoded)
	return decoded
}

// link returns the address a Redfish resource gives for name.
func link(resource map[string]any, name string) string {
	l, _ := resource[name].(map[string]any)
	id, _ := l["@odata.id"].(string)
	return id
}

func TestLabBootImageStartsAsVirtualMedia(t *testing.T) {
	labStart(t)
	copied, hostKey, key := labCopy(t)
	// The test serves the copy on the lab network, where sushy-tools
	// fetches it.
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", labGateway+":0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.FileServer(http.Dir(filepath.Dir(copied))), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	url := fmt.Sprintf("http://%s/%s", listener.Addr(), filepath.Base(copied))

	// Interfaces list virtual media under the system, or under its manager.
	system := "/redfish/v1/Systems/" + virsh(t, "domuuid", labMetal)
	resource := redfish(t, http.MethodGet, system, nil)
	collection := link(resource, "VirtualMedia")
	if collection == "" {
		links, _ := resource["Links"].(map[string]any)
		managers, _ := links["ManagedBy"].([]any)
		if len(managers) == 0 {
			t.Fatal("lab-metal's system names no manager")
		}
		collection = link(redfish(t, http.MethodGet, link(map[string]any{"m": managers[0]}, "m"), nil), "VirtualMedia")
	}
	var cd string
	members, _ := redfish(t, http.MethodGet, collection, nil)["Members"].([]any)
	for _, m := range members {
		path := link(map[string]any{"m": m}, "m")
		if types, _ := redfish(t, http.MethodGet, path, nil)["MediaTypes"].([]any); strings.Contains(fmt.Sprint(types), "CD") {
			cd = path
			break
		}
	}
	if cd == "" {
		t.Fatalf("lab-metal's interface offers no CD among %v", members)
	}
	t.Cleanup(func() {
		switchOff(t)
		redfish(t, http.MethodPost, cd+"/Actions/VirtualMedia.EjectMedia", map[string]any{})
		for _, line := range strings.Split(virsh(t, "vol-list", "--pool", labPool), "\n") {
			if fields := strings.Fields(line); len(fields) > 0 && strings.HasPrefix(fields[0], labCD) {
				virsh(t, "vol-delete", "--pool", labPool, fields[0])
			}
		}
	})
	redfish(t, http.MethodPost, cd+"/Actions/VirtualMedia.InsertMedia", map[string]any{"Image": url, "Inserted": true, "WriteProtected": true})
	redfish(t, http.MethodPatch, system, map[string]any{"Boot": map[string]any{"BootSourceOverrideTarget": "Cd", "BootSourceOverrideEnabled": "Once"}})
	redfish(t, http.MethodPost, system+"/Actions/ComputerSystem.Reset", map[string]any{"ResetType": "On"})
	labReach(t, hostKey, key, false)
}
