package boot

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// settings returns one use's settings, and Lanvoy's private key.
func settings(t *testing.T) (Settings, ed25519.PrivateKey) {
	t.Helper()
	hostKey, err := NewHostKey()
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
	return Settings{
		Address: netip.MustParsePrefix("10.0.20.31/24"), Gateway: netip.MustParseAddr("10.0.20.1"),
		Lanvoy: netip.MustParseAddr("10.0.10.5"), HostKey: hostKey, AuthorizedKey: lanvoyKey,
	}, private
}

// image writes a pretend image: random bytes, with the settings area as
// boot/build.sh makes it at offset, across a chunk boundary.
func image(t *testing.T, size, offset int) (string, []byte) {
	t.Helper()
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	area := append([]byte(marker+"\n"), bytes.Repeat([]byte("#"), areaSize-len(marker)-1)...)
	copy(data[offset:], area)
	path := filepath.Join(t.TempDir(), "lanvoy-boot.img")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, data
}

// values reads the settings a copy carries, as the image's scripts do.
func values(t *testing.T, area []byte) map[string]string {
	t.Helper()
	lines := strings.Split(strings.TrimRight(string(area), "\n"), "\n")
	if lines[0] != marker {
		t.Fatalf("the settings start with %q, not the marker", lines[0])
	}
	found := map[string]string{}
	for _, line := range lines[1:] {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("line %q is no key=value", line)
		}
		found[key] = value
	}
	return found
}

func TestWriteFillsTheSettingsAreaOfACopy(t *testing.T) {
	const offset = 1<<20 - 10
	src, original := image(t, 3<<20, offset)
	s, _ := settings(t)
	dst := filepath.Join(t.TempDir(), "copy.img")
	if err := Write(src, dst, s); err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(copied) != len(original) {
		t.Fatalf("the copy holds %d bytes, the image %d", len(copied), len(original))
	}
	if !bytes.Equal(copied[:offset], original[:offset]) || !bytes.Equal(copied[offset+areaSize:], original[offset+areaSize:]) {
		t.Error("the copy differs from the image outside the settings area")
	}
	if unchanged, _ := os.ReadFile(src); !bytes.Equal(unchanged, original) {
		t.Error("Write changed the image itself")
	}
	area := copied[offset : offset+areaSize]
	found := values(t, area)
	if found["address"] != "10.0.20.31/24" || found["gateway"] != "10.0.20.1" || found["lanvoy"] != "10.0.10.5" {
		t.Errorf("the copy carries %v", found)
	}
	pemKey, err := base64.StdEncoding.DecodeString(found["host_key"])
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.ParseRawPrivateKey(pemKey)
	if err != nil {
		t.Fatal(err)
	}
	if key, ok := hostKey.(*ed25519.PrivateKey); !ok || !key.Equal(s.HostKey) {
		t.Error("the copy carries another host key")
	}
	authorized, err := base64.StdEncoding.DecodeString(found["authorized_key"])
	if err != nil {
		t.Fatal(err)
	}
	if key, _, _, _, err := ssh.ParseAuthorizedKey(authorized); err != nil || !bytes.Equal(key.Marshal(), s.AuthorizedKey.Marshal()) {
		t.Errorf("the copy carries another key for Lanvoy: %v", err)
	}
}

func TestWriteFillsACopyAgain(t *testing.T) {
	src, _ := image(t, 2<<20, 4096)
	first, _ := settings(t)
	filled := filepath.Join(t.TempDir(), "first.img")
	if err := Write(src, filled, first); err != nil {
		t.Fatal(err)
	}
	second, _ := settings(t)
	second.Gateway = netip.Addr{}
	again := filepath.Join(t.TempDir(), "second.img")
	if err := Write(filled, again, second); err != nil {
		t.Fatal(err)
	}
	copied, _ := os.ReadFile(again)
	if found := values(t, copied[4096:4096+areaSize]); found["gateway"] != "" || found["lanvoy"] != "10.0.10.5" {
		t.Errorf("the copy filled again carries %v", found)
	}
}

func TestWriteRefusesAnImageWithoutOneSettingsArea(t *testing.T) {
	s, _ := settings(t)
	none := filepath.Join(t.TempDir(), "none.img")
	if err := os.WriteFile(none, bytes.Repeat([]byte{0}, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	twice, data := image(t, 2<<20, 100)
	copy(data[1<<20+5:], marker)
	if err := os.WriteFile(twice, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{"no area": none, "two areas": twice} {
		dst := filepath.Join(t.TempDir(), "copy.img")
		if err := Write(src, dst, s); err == nil {
			t.Errorf("%s: Write took the image", name)
		}
		if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: Write left a copy", name)
		}
		if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(dst), ".lanvoy-boot-*")); len(leftovers) != 0 {
			t.Errorf("%s: Write left %v", name, leftovers)
		}
	}
}

func TestFindsAnAreaThatEndsTheImage(t *testing.T) {
	// The marker starts past the first chunk, in the bytes read with it.
	src, _ := image(t, 1<<20+areaSize+2, 1<<20+2)
	f, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if at, err := find(f); err != nil || at != 1<<20+2 {
		t.Errorf("find gives %d, %v", at, err)
	}
}

func TestSettingsNeedTheAddressAWayToLanvoyAndTheKeys(t *testing.T) {
	for name, change := range map[string]func(*Settings){
		"no address":                       func(s *Settings) { s.Address = netip.Prefix{} },
		"no gateway, nor Lanvoy's address": func(s *Settings) { s.Lanvoy = netip.Addr{} },
		"no host key":                      func(s *Settings) { s.HostKey = nil },
		"no key for Lanvoy":                func(s *Settings) { s.AuthorizedKey = nil },
		"Lanvoy on the subnet, no gateway": nil,
	} {
		s, _ := settings(t)
		s.Gateway = netip.Addr{}
		if change != nil {
			change(&s)
		}
		_, err := s.encode()
		if (err == nil) != (change == nil) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestReadLeavesTheBootStickOut(t *testing.T) {
	out, err := os.ReadFile("testdata/lab-metal-usb.txt")
	if err != nil {
		t.Fatal(err)
	}
	r, err := parse(string(out))
	if err != nil {
		t.Fatal(err)
	}
	want := Report{
		UUID: "33ac388e-a0c1-4a53-9f4d-001ebb3b1cb8", SerialNumber: "33AC388EA0C14A539F4D001EBB3B1CB8",
		Manufacturer: "QEMU", Model: "Ubuntu 24.04 PC (Q35 + ICH9, 2009)", Reached: "enp1s0",
		NetworkCards: []NetworkCard{{Name: "enp1s0", MAC: "52:54:00:4c:41:06"}},
		Disks:        []Disk{{Name: "vda", SizeBytes: 20 << 30, Kind: "HDD", Transport: "virtio", Empty: true}},
		Medium:       &Medium{Name: "sda", SizeBytes: 118120448, Stick: true},
	}
	if !reflect.DeepEqual(r, want) {
		t.Errorf("read %+v\nwant %+v", r, want)
	}
}

func TestReadTellsKindsAndWhatIsNotEmpty(t *testing.T) {
	out, err := os.ReadFile("testdata/server.txt")
	if err != nil {
		t.Fatal(err)
	}
	r, err := parse(string(out))
	if err != nil {
		t.Fatal(err)
	}
	want := Report{
		UUID: "4c4c4544-0042-3510-8051-b4c04f4e3232", SerialNumber: "B5QN22", Manufacturer: "Dell Inc.", Model: "PowerEdge R650",
		Reached:      "eno2",
		NetworkCards: []NetworkCard{{Name: "eno1", MAC: "b0:7b:25:a1:00:01"}, {Name: "eno2", MAC: "b0:7b:25:a1:00:02"}},
		Disks: []Disk{
			{Name: "sda", Model: "ST4000NM000A", SerialNumber: "WS20ABCD", SizeBytes: 4000787030016, Kind: "HDD", Transport: "sas", Empty: true},
			// A signature without a partition table.
			{Name: "sdb", Model: "MZ7LH960", SerialNumber: "S45NNE0M", SizeBytes: 960197124096, Kind: "SSD", Transport: "sata"},
			// A disk wipefs could not read.
			{Name: "sdc", Model: "MZ7LH960", SerialNumber: "S45NNE0N", SizeBytes: 960197124096, Kind: "SSD", Transport: "sata"},
			{Name: "nvme0n1", Model: "Dell Ent NVMe P5600 MU U.2 1.6TB", SerialNumber: "PHAB1234", SizeBytes: 1920383410176, Kind: "NVMe", Transport: "nvme"},
		},
		// Virtual media's CD, apart from the disks.
		Medium: &Medium{Name: "sr0", SizeBytes: 118120448},
	}
	if !reflect.DeepEqual(r, want) {
		t.Errorf("read %+v\nwant %+v", r, want)
	}
}

// TestTheReadWaitsForTheImagesMedium: the image may answer before its USB
// stick appears; 30 seconds after its start, nothing is waited for.
func TestTheReadWaitsForTheImagesMedium(t *testing.T) {
	// The stubs count lsblk's listings in a file, since a pipeline runs
	// them in a subshell; the clock moves a second at each.
	stubs := `set -eu
count=$1 first=$2 start=$3 label=$4
lsblk() {
	echo x >>"$count"
	if [ "$first" -gt 0 ] && [ "$(wc -l <"$count")" -ge "$first" ]; then
		printf '\n%s\n\n' "$label"
	else
		printf '\n\n'
	fi
}
cut() { echo $((start + $(wc -l <"$count"))); }
sleep() { :; }
`
	for _, c := range []struct {
		name  string
		first int // the listing that shows the label first; 0 for none
		start int // the seconds since the image started
		label string
		want  int // listings
	}{
		{"a stick appearing", 3, 3, "LANVOY_BOOT", 3},
		{"a stick's boot partition appearing", 2, 3, "LANVOYBOOT", 2},
		{"another label", 1, 3, "LANVOY_BOOT_OLD", 27},
		{"no medium past 30 seconds", 0, 45, "", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			count := filepath.Join(t.TempDir(), "count")
			cmd := exec.CommandContext(ctx, "sh", "-c", stubs+mediumScript, "sh", count, fmt.Sprint(c.first), fmt.Sprint(c.start), c.label)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			listed, err := os.ReadFile(count)
			if err != nil {
				t.Fatal(err)
			}
			if n := bytes.Count(listed, []byte("\n")); n != c.want {
				t.Errorf("%d listings, want %d", n, c.want)
			}
		})
	}
	for label := range bootLabels {
		if !strings.Contains(mediumScript, label) {
			t.Errorf("the wait ignores the label %s", label)
		}
	}
	if !strings.Contains(readScript, "\n"+mediumScript+"\nudevadm settle --timeout=10 || true\necho '--- lsblk'\n") {
		t.Error("the read lists the disks without waiting for the medium and udev")
	}
}

func TestReadNeedsTheSystemUUID(t *testing.T) {
	if _, err := parse("product_uuid=\n--- lsblk\n{\"blockdevices\": []}\n--- signatures\n"); err == nil {
		t.Error("parse took a machine without a UUID")
	}
}

// startImage answers SSH as a started image does: with hostKey, to Lanvoy's
// key alone, telling the lab-metal fixture to any command. It returns its
// address.
func startImage(t *testing.T, hostKey ed25519.PrivateKey, authorized ssh.PublicKey) string {
	t.Helper()
	signer, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if bytes.Equal(key.Marshal(), authorized.Marshal()) {
			return nil, nil
		}
		return nil, errors.New("not Lanvoy's key")
	}}
	config.AddHostKey(signer)
	answer, err := os.ReadFile("testdata/lab-metal-usb.txt")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_, chans, reqs, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for c := range chans {
					channel, requests, err := c.Accept()
					if err != nil {
						return
					}
					for req := range requests {
						if req.Type != "exec" {
							_ = req.Reply(false, nil)
							continue
						}
						_ = req.Reply(true, nil)
						_, _ = channel.Write(answer)
						_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
						_ = channel.Close()
					}
				}
			}()
		}
	}()
	return listener.Addr().String()
}

// lateDialer fails its first attempts, as an image still starting does.
type lateDialer struct {
	sshconn.Dialer
	failures int
	attempts int
}

func (d *lateDialer) Dial(ctx context.Context, address, username string, auth sshconn.Auth, hostKey ssh.PublicKey) (sshconn.Machine, error) {
	d.attempts++
	if d.attempts <= d.failures {
		return nil, errors.New("connection refused")
	}
	return d.Dialer.Dial(ctx, address, username, auth, hostKey)
}

func privateKeyPEM(t *testing.T, key ed25519.PrivateKey) []byte {
	t.Helper()
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block)
}

func TestReachWaitsForTheImageAndReadsIt(t *testing.T) {
	retry(t, time.Millisecond)
	s, private := settings(t)
	address := startImage(t, s.HostKey, s.AuthorizedKey)
	hostKey, _ := ssh.NewSignerFromKey(s.HostKey)
	d := &lateDialer{Dialer: sshconn.Client{}, failures: 3}
	r, err := Reach(t.Context(), d, address, hostKey.PublicKey(), privateKeyPEM(t, private))
	if err != nil {
		t.Fatal(err)
	}
	if d.attempts != 4 || r.UUID != "33ac388e-a0c1-4a53-9f4d-001ebb3b1cb8" || len(r.Disks) != 1 {
		t.Errorf("after %d attempts, read %+v", d.attempts, r)
	}
}

func TestReachRefusesAnotherHostKeyAtOnce(t *testing.T) {
	retry(t, time.Hour)
	s, private := settings(t)
	other, _ := NewHostKey()
	address := startImage(t, other, s.AuthorizedKey)
	hostKey, _ := ssh.NewSignerFromKey(s.HostKey)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err := Reach(ctx, sshconn.Client{}, address, hostKey.PublicKey(), privateKeyPEM(t, private))
	if err == nil || !strings.Contains(err.Error(), "another system answers") {
		t.Errorf("Reach gives %v", err)
	}
}

func TestReachGivesUpWhenItsTimeEnds(t *testing.T) {
	retry(t, time.Millisecond)
	s, private := settings(t)
	hostKey, _ := ssh.NewSignerFromKey(s.HostKey)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	d := &lateDialer{Dialer: sshconn.Client{}, failures: 1 << 30}
	_, err := Reach(ctx, d, "127.0.0.1:1", hostKey.PublicKey(), privateKeyPEM(t, private))
	if err == nil || !strings.Contains(err.Error(), "did not answer") || d.attempts < 2 {
		t.Errorf("after %d attempts, Reach gives %v", d.attempts, err)
	}
}

// retry sets how often Reach tries, for one test.
func retry(t *testing.T, every time.Duration) {
	t.Helper()
	before := RetryEvery
	RetryEvery = every
	t.Cleanup(func() { RetryEvery = before })
}
