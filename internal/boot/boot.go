// Package boot is Lanvoy's side of its boot image, as
// design/features/bare-metal.md describes: it fills in a copy of the image
// with one use's settings, and reaches the started image over SSH, with
// the host key Lanvoy made for that use, to read the machine's hardware
// identity, network cards and disks.
package boot

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// ImagePath is where Lanvoy's package puts the boot image.
const ImagePath = "/usr/lib/lanvoy/boot.img"

// The settings area, as boot/build.sh makes it: a marker, then padding,
// 8 KiB in all.
const (
	marker   = "LANVOY-BOOT-SETTINGS-1"
	areaSize = 8192
)

// Settings are what one use of the image needs.
type Settings struct {
	// Address is the machine's, with its prefix.
	Address netip.Prefix
	// Gateway is the subnet's way out; zero where Lanvoy is on the same
	// subnet, which the image then reaches directly.
	Gateway netip.Addr
	// Lanvoy is the Lanvoy machine's address.
	Lanvoy netip.Addr
	// HostKey is the SSH host key Lanvoy made for this use.
	HostKey ed25519.PrivateKey
	// AuthorizedKey is Lanvoy's own key, the only one the image's SSH
	// takes.
	AuthorizedKey ssh.PublicKey
	// Token is a USB stick's, which the image tells Lanvoy once it has
	// started, over HTTPS at Lanvoy's address and Port, trusting only the
	// public key Pin names. A copy started as virtual media carries none,
	// since Lanvoy started it.
	Token string
	Port  int
	Pin   string
}

// PinOf names a certificate's public key as the image trusts it: the
// SHA-256 of the key, in base64, as curl's --pinnedpubkey takes it.
func PinOf(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// tokenPattern is what a stick's token may hold, since the image's shell
// reads it; empty for a copy without one.
var tokenPattern = regexp.MustCompile(`^[A-Za-z0-9]{0,128}$`)

// NewHostKey makes a host key for one use of the image.
func NewHostKey() (ed25519.PrivateKey, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	return key, err
}

// encode writes the settings as the image reads them: the marker, which
// keeps a filled copy recognizable, then key=value lines, the keys in
// base64, padded with empty lines to the area's size.
func (s Settings) encode() ([]byte, error) {
	switch {
	case !s.Address.IsValid():
		return nil, errors.New("the boot image needs the machine's address")
	case !s.Gateway.IsValid() && !s.Lanvoy.IsValid():
		return nil, errors.New("the boot image needs a gateway, or Lanvoy's address on its subnet")
	case len(s.HostKey) == 0 || s.AuthorizedKey == nil:
		return nil, errors.New("the boot image needs its host key and Lanvoy's key")
	case s.Token != "" && (!s.Lanvoy.IsValid() || s.Port <= 0 || s.Pin == ""):
		return nil, errors.New("a stick's boot image needs Lanvoy's address, port and public key to tell it has started")
	case !tokenPattern.MatchString(s.Token):
		return nil, errors.New("a stick's token is letters and digits alone")
	}
	block, err := ssh.MarshalPrivateKey(s.HostKey, "")
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\naddress=%s\n", marker, s.Address)
	if s.Gateway.IsValid() {
		fmt.Fprintf(&b, "gateway=%s\n", s.Gateway)
	}
	if s.Lanvoy.IsValid() {
		fmt.Fprintf(&b, "lanvoy=%s\n", s.Lanvoy)
	}
	fmt.Fprintf(&b, "host_key=%s\n", base64.StdEncoding.EncodeToString(pem.EncodeToMemory(block)))
	fmt.Fprintf(&b, "authorized_key=%s\n", base64.StdEncoding.EncodeToString(ssh.MarshalAuthorizedKey(s.AuthorizedKey)))
	if s.Token != "" {
		fmt.Fprintf(&b, "token=%s\nlanvoy_port=%d\nlanvoy_pin=%s\n", s.Token, s.Port, s.Pin)
	}
	if b.Len() > areaSize {
		return nil, fmt.Errorf("the settings take %d bytes, more than the %d the image holds", b.Len(), areaSize)
	}
	return append(b.Bytes(), bytes.Repeat([]byte("\n"), areaSize-b.Len())...), nil
}

// Write copies the image at src to dst, and fills in the copy's settings
// area.
func Write(src, dst string, s Settings) error {
	area, err := s.encode()
	if err != nil {
		return err
	}
	in, err := os.Open(src) //nolint:gosec // Lanvoy's own image, at a path of its own.
	if err != nil {
		return fmt.Errorf("open Lanvoy's boot image: %w", err)
	}
	defer func() { _ = in.Close() }()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".lanvoy-boot-*")
	if err != nil {
		return err
	}
	// After the rename, these find nothing left to undo.
	defer func() { _ = os.Remove(tmp.Name()) }()
	defer func() { _ = tmp.Close() }()
	if _, err := io.Copy(tmp, in); err != nil {
		return fmt.Errorf("copy Lanvoy's boot image: %w", err)
	}
	at, err := find(tmp)
	if err != nil {
		return err
	}
	if _, err := tmp.WriteAt(area, at); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// find returns where the settings area starts in an image, which holds its
// marker once. It reads a chunk at a time, each with the start of the next,
// so a marker across two chunks is found in the first.
func find(f io.ReaderAt) (int64, error) {
	const chunk = 1 << 20
	buf := make([]byte, chunk+len(marker))
	var found []int64
	for offset := int64(0); ; offset += chunk {
		n, err := f.ReadAt(buf, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		// A marker that starts past the chunk is the next chunk's, unless
		// this one ends the image.
		limit := chunk
		if errors.Is(err, io.EOF) {
			limit = n
		}
		for start := 0; start < limit; {
			i := bytes.Index(buf[start:n], []byte(marker))
			if i < 0 || start+i >= limit {
				break
			}
			found = append(found, offset+int64(start+i))
			start += i + 1
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	if len(found) != 1 {
		return 0, fmt.Errorf("the boot image holds its settings area %d times, not once", len(found))
	}
	return found[0], nil
}

// Report is what the started image tells of its machine.
type Report struct {
	UUID         string
	SerialNumber string
	Manufacturer string
	Model        string
	// Reached is the network card through which the image reached the
	// gateway, or Lanvoy: the one an installed system takes its address on.
	Reached      string
	NetworkCards []NetworkCard
	Disks        []Disk
	// Medium is what the image started from; nil where it finds none.
	Medium *Medium `json:",omitempty"`
}

// Medium is what the image started from: a USB stick, or a CD as virtual
// media.
type Medium struct {
	Name      string
	SizeBytes int64
	// Stick: a disk, as a USB stick is, not a CD.
	Stick bool
}

// NetworkCard is one network card's port.
type NetworkCard struct {
	Name string
	MAC  string
}

// Disk is one disk, the boot medium left out.
type Disk struct {
	Name         string
	Model        string
	SerialNumber string
	SizeBytes    int64
	// Kind is NVMe, SSD or HDD.
	Kind      string
	Transport string
	// Empty: no partition table, and no filesystem or other signature. A
	// disk the image cannot read is not empty.
	Empty bool
}

// RetryEvery is how often Lanvoy tries to reach a starting image.
var RetryEvery = 3 * time.Second

// Reach waits until the image answers at address over SSH, showing hostKey,
// signed in as root with Lanvoy's key, then reads what it tells, until ctx
// ends.
func Reach(ctx context.Context, d sshconn.Dialer, address string, hostKey ssh.PublicKey, key []byte) (Report, error) {
	m, err := Dial(ctx, d, address, hostKey, key)
	if err != nil {
		return Report{}, err
	}
	defer func() { _ = m.Close() }()
	return Read(ctx, m)
}

// Dial waits until the image answers at address over SSH, showing hostKey,
// and signs in as root with Lanvoy's key, until ctx ends.
func Dial(ctx context.Context, d sshconn.Dialer, address string, hostKey ssh.PublicKey, key []byte) (sshconn.Machine, error) {
	for {
		m, err := d.Dial(ctx, address, "root", sshconn.Auth{PrivateKey: key}, hostKey)
		if err == nil {
			return m, nil
		}
		if errors.Is(err, sshconn.ErrHostKeyChanged) {
			return nil, fmt.Errorf("another system answers at %s, with a host key other than the one Lanvoy made for its boot image", address)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("the boot image did not answer at %s: %w", address, err)
		case <-time.After(RetryEvery):
		}
	}
}

// Read reads what the started image tells of its machine.
func Read(ctx context.Context, m sshconn.Machine) (Report, error) {
	out, err := m.Run(ctx, readScript, nil)
	if err != nil {
		return Report{}, fmt.Errorf("read the machine through Lanvoy's boot image: %w", err)
	}
	return parse(string(out))
}
