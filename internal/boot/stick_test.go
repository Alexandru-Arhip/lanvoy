package boot

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"io"
	"math/big"
	"net/netip"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

func TestAStickCarriesItsTokenAndHowToReachLanvoy(t *testing.T) {
	s, _ := settings(t)
	s.Token, s.Port, s.Pin = "f00dcafe", 8443, "q83vEjRWeJA="
	area, err := s.encode()
	if err != nil {
		t.Fatal(err)
	}
	found := values(t, area)
	if found["token"] != "f00dcafe" || found["lanvoy_port"] != "8443" || found["lanvoy_pin"] != "q83vEjRWeJA=" || found["lanvoy"] != "10.0.10.5" {
		t.Errorf("the stick carries %v", found)
	}
	s.Token = ""
	area, err = s.encode()
	if err != nil {
		t.Fatal(err)
	}
	if found := values(t, area); found["token"] != "" || found["lanvoy_pin"] != "" {
		t.Errorf("a copy for virtual media carries %v", found)
	}
}

func TestAStickNeedsAWayToTellLanvoyAndAPlainToken(t *testing.T) {
	for name, change := range map[string]func(*Settings){
		"no port":             func(s *Settings) { s.Port = 0 },
		"no public key":       func(s *Settings) { s.Pin = "" },
		"no address":          func(s *Settings) { s.Lanvoy = netip.Addr{} },
		"a token for a shell": func(s *Settings) { s.Token = "abc$(reboot)" },
	} {
		s, _ := settings(t)
		s.Token, s.Port, s.Pin = "f00dcafe", 8443, "q83vEjRWeJA="
		change(&s)
		if _, err := s.encode(); err == nil {
			t.Errorf("%s: the stick's settings were taken", name)
		}
	}
}

// certificate makes a self-signed certificate for key.
func certificate(t *testing.T, key *ecdsa.PrivateKey, serial int64) *x509.Certificate {
	t.Helper()
	template := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "lanvoy"},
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

func TestThePinNamesTheKeyNotTheCertificate(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	first, renewed, another := certificate(t, key, 1), certificate(t, key, 2), certificate(t, other, 3)
	if PinOf(first) != PinOf(renewed) {
		t.Error("a certificate renewed with the same key gets another pin")
	}
	if PinOf(first) == PinOf(another) {
		t.Error("another key gets the same pin")
	}
	if len(PinOf(first)) != 44 {
		t.Errorf("the pin %q is no SHA-256 in base64", PinOf(first))
	}
}

// stickMachine plays the boot image for the stick's scripts: it writes what
// it reads to its stick, and reads back what the stick then holds, flipped
// where told to.
type stickMachine struct {
	sshconn.Machine
	stick   []byte
	flip    bool
	scripts []string
}

func (m *stickMachine) Stream(_ context.Context, script string, r io.Reader) ([]byte, error) {
	m.scripts = append(m.scripts, script)
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	copy(m.stick, data)
	if m.flip {
		m.stick[len(data)/2] ^= 1
	}
	sum := sha256.Sum256(m.stick[:len(data)])
	return []byte(hex.EncodeToString(sum[:]) + "\n"), nil
}

func (m *stickMachine) Run(_ context.Context, script string, _ []byte) ([]byte, error) {
	m.scripts = append(m.scripts, script)
	return nil, nil
}

func TestTheInstallerIsWrittenOverTheStickAndReadBack(t *testing.T) {
	installer := bytes.Repeat([]byte("installer"), 1000)
	stick := Medium{Name: "sda", SizeBytes: 16000, Stick: true}
	m := &stickMachine{stick: make([]byte, stick.SizeBytes)}
	if err := WriteStick(t.Context(), m, stick, bytes.NewReader(installer), int64(len(installer))); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m.stick[:len(installer)], installer) {
		t.Error("the stick holds other bytes")
	}
	if script := m.scripts[0]; !strings.Contains(script, "dev=/dev/sda\n") || !strings.Contains(script, "!= 16000 ]") ||
		!strings.Contains(script, "count=9000 ") {
		t.Errorf("the script names another stick or length:\n%s", script)
	}
}

func TestAStickThatReadsBackOtherBytesFails(t *testing.T) {
	installer := bytes.Repeat([]byte("installer"), 1000)
	m := &stickMachine{stick: make([]byte, 16000), flip: true}
	err := WriteStick(t.Context(), m, Medium{Name: "sda", SizeBytes: 16000, Stick: true}, bytes.NewReader(installer), int64(len(installer)))
	if err == nil || !strings.Contains(err.Error(), "reads back other bytes") {
		t.Errorf("WriteStick gives %v", err)
	}
}

func TestAnInstallerTooLargeOrCutShortIsNotWritten(t *testing.T) {
	installer := bytes.Repeat([]byte("installer"), 1000)
	m := &stickMachine{stick: make([]byte, 8000)}
	err := WriteStick(t.Context(), m, Medium{Name: "sda", SizeBytes: 8000, Stick: true}, bytes.NewReader(installer), int64(len(installer)))
	if err == nil || !strings.Contains(err.Error(), "use a stick of at least") || len(m.scripts) != 0 {
		t.Errorf("WriteStick gives %v, after %d scripts", err, len(m.scripts))
	}
	m = &stickMachine{stick: make([]byte, 16000)}
	err = WriteStick(t.Context(), m, Medium{Name: "sda", SizeBytes: 16000, Stick: true}, bytes.NewReader(installer[:5000]), int64(len(installer)))
	if err == nil || !strings.Contains(err.Error(), "ended after 5000 of its 9000 bytes") {
		t.Errorf("WriteStick gives %v", err)
	}
}

func TestOnlyAStickIsWrittenOrStartedFrom(t *testing.T) {
	cd := Medium{Name: "sr0", SizeBytes: 1 << 30}
	m := &stickMachine{stick: make([]byte, 100)}
	if err := WriteStick(t.Context(), m, cd, strings.NewReader("x"), 1); err == nil {
		t.Error("a CD was written over")
	}
	if err := StartOnceFromStick(t.Context(), m, cd); err == nil {
		t.Error("a CD was started from")
	}
	if err := StartOnceFromStick(t.Context(), m, Medium{Name: "sda;reboot", SizeBytes: 1 << 30, Stick: true}); err == nil {
		t.Error("a name for a shell was taken")
	}
	if len(m.scripts) != 0 {
		t.Errorf("%d scripts ran", len(m.scripts))
	}
}

func TestTheStickIsStartedOnceThroughBootNext(t *testing.T) {
	m := &stickMachine{}
	if err := StartOnceFromStick(t.Context(), m, Medium{Name: "sdb", SizeBytes: 8 << 30, Stick: true}); err != nil {
		t.Fatal(err)
	}
	script := m.scripts[0]
	for _, want := range []string{"dev=/dev/sdb\n", `mv "$loader" "$dir/lanvoy.efi"`, "--create-only --file-dev-path", "--bootnext", "systemctl --no-block reboot"} {
		if !strings.Contains(script, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
}

// TestTheCardReachedIsTheOneHoldingTheAddressNow: udev may rename a card
// after the image put its address on it.
func TestTheCardReachedIsTheOneHoldingTheAddressNow(t *testing.T) {
	ip := `ip() { printf '%s\n' "1: lo    inet 127.0.0.1/8 scope host lo" ` +
		`"2: enp1s0    inet 192.168.150.40/24 brd 192.168.150.255 scope global enp1s0" ` +
		`"2: enp1s0    inet6 fe80::5054:ff:fe4c:4106/64 scope link"; }; address=192.168.150.40/24; `
	out, err := exec.CommandContext(t.Context(), "sh", "-c", ip+reachedScript).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "enp1s0" {
		t.Errorf("the card reached: %q, %v", out, err)
	}
	if !strings.Contains(readScript, `reached=%s\n' "$(`+reachedScript+`)"`) {
		t.Error("the read takes the card reached otherwise")
	}
}

// TestTheStickScriptsAreShell parses each script as the image's shell does.
func TestTheStickScriptsAreShell(t *testing.T) {
	for name, script := range map[string]string{"write": writeStickScript, "start once": startOnceScript, "read": readScript} {
		if out, err := exec.CommandContext(t.Context(), "sh", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Errorf("%s: %v: %s", name, err, out)
		}
	}
}
