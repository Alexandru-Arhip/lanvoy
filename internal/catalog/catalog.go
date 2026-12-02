// Package catalog keeps what Lanvoy can install, as
// design/features/catalog.md describes: the versions it offers, by its rule
// and the support dates that ship with it, and their installation images,
// downloaded from their publishers and checked against their signatures.
package catalog

import (
	"embed"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
)

// Warning is how long before its support ends a release's machines are
// flagged.
const Warning = 90 * 24 * time.Hour

// Release is a version of a system or a product the catalog offers.
type Release struct {
	// ID names it in Lanvoy's interface and API, such as debian-13.
	ID   string
	Name string
	// Distribution and Version are a system's, as /etc/os-release names
	// them; empty for a product.
	Distribution, Version string
	// Product and Major are a product's, as machines report it, such as
	// Proxmox VE and 9.
	Product, Major string
	// Until is when its publisher's support ends.
	Until time.Time
	// Image is its installer.
	Image Source
	// Cloud is the cloud image a virtual machine starts from, and Template
	// the template an LXC container starts from; nil where the publisher
	// offers none.
	Cloud, Template *Source
}

// Offered reports whether the catalog offers r at now: its support has not
// ended.
func (r Release) Offered(now time.Time) bool { return now.Before(r.Until) }

// The kinds of image a release has.
const (
	Installer = "installer"
	Cloud     = "cloud"
	Template  = "template"
)

// ImageID names a release's image of a kind: an installer by its release's
// ID, as in debian-13, the others with their kind after it, as in
// debian-13-cloud.
func ImageID(release, kind string) string {
	if kind == Installer {
		return release
	}
	return release + "-" + kind
}

// Source returns r's image of a kind; false when it has none.
func (r Release) Source(kind string) (Source, bool) {
	switch kind {
	case Installer:
		return r.Image, true
	case Cloud:
		if r.Cloud != nil {
			return *r.Cloud, true
		}
	case Template:
		if r.Template != nil {
			return *r.Template, true
		}
	}
	return Source{}, false
}

// Source is where one of a release's images comes from, and how its
// publisher signs it.
type Source struct {
	// Directory is the publisher's, ending with a slash.
	Directory string
	// File matches the image's name; its groups are numbers, and the
	// highest name among the matches wins.
	File *regexp.Regexp
	// Sums names the list of checksums, SHA-512 or SHA-256 as its name
	// says; empty when the signature covers the image itself.
	Sums string
	// Index: Sums is Proxmox's index of appliance templates, which gives
	// each template's place under Directory and its SHA-512 checksum.
	Index bool
	// Signature names the signature: of Sums, or of the image, where %s
	// stands for the image's name. Empty for a list of checksums its
	// publisher does not sign, as Debian's for its cloud images, read over
	// HTTPS from the publisher's own server.
	Signature string
	// Key names the publisher's key under keys/; empty with no Signature.
	Key string
}

func date(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func ubuntu(version string) Source {
	return Source{
		Directory: "https://releases.ubuntu.com/" + version + "/",
		File:      regexp.MustCompile(`^ubuntu-` + regexp.QuoteMeta(version) + `(?:\.(\d+))?-live-server-amd64\.iso$`),
		Sums:      "SHA256SUMS", Signature: "SHA256SUMS.gpg", Key: "ubuntu-cd.asc",
	}
}

func proxmox(product, major string) Source {
	return Source{
		Directory: "https://enterprise.proxmox.com/iso/",
		File:      regexp.MustCompile(`^` + product + `_` + major + `\.(\d+)-(\d+)\.iso$`),
		Signature: "%s.asc", Key: "proxmox-trixie.asc",
	}
}

// ubuntuCloud is an Ubuntu release's cloud image, under its code name, whose
// checksums Ubuntu signs with its cloud images' key, not its CD key.
func ubuntuCloud(version, codename string) *Source {
	return &Source{
		Directory: "https://cloud-images.ubuntu.com/releases/" + codename + "/release/",
		File:      regexp.MustCompile(`^ubuntu-` + regexp.QuoteMeta(version) + `-server-cloudimg-amd64\.img$`),
		Sums:      "SHA256SUMS", Signature: "SHA256SUMS.gpg", Key: "ubuntu-cloud.asc",
	}
}

// standard is the standard LXC template Proxmox publishes for a system,
// whose name ends with the template's version: file matches what comes
// between the system's name and _amd64.tar.zst.
func standard(system, version string) *Source {
	return &Source{
		Directory: "https://download.proxmox.com/images/",
		File:      regexp.MustCompile(`^` + regexp.QuoteMeta(system) + `-standard_` + version + `_amd64\.tar\.zst$`),
		Sums:      "aplinfo-pve-9.dat", Index: true, Signature: "aplinfo-pve-9.dat.asc", Key: "proxmox-trixie.asc",
	}
}

// Releases is the catalog: Debian while its regular security support lasts,
// Ubuntu LTS while its standard support lasts, and the current major version
// of Proxmox VE and Proxmox Backup Server, with their installers; each
// system with its cloud image, and its standard template where Proxmox VE 9
// has one. Debian 13's date is an estimate, one year after Debian 14, which
// is not yet released; Proxmox has ended each earlier version's support with
// its Debian release's, and until it publishes dates for these, they take
// Debian 13's.
var Releases = []Release{
	{ID: "debian-13", Name: "Debian 13", Distribution: "debian", Version: "13", Until: date(2028, 8, 9), Image: Source{
		Directory: "https://cdimage.debian.org/debian-cd/current/amd64/iso-cd/",
		File:      regexp.MustCompile(`^debian-13\.(\d+)\.(\d+)-amd64-netinst\.iso$`),
		Sums:      "SHA512SUMS", Signature: "SHA512SUMS.sign", Key: "debian-cd.asc",
	}, Cloud: &Source{
		Directory: "https://cloud.debian.org/images/cloud/trixie/latest/",
		File:      regexp.MustCompile(`^debian-13-genericcloud-amd64\.qcow2$`),
		Sums:      "SHA512SUMS",
	}, Template: standard("debian-13", `13\.(\d+)-(\d+)`)},
	{ID: "ubuntu-22.04", Name: "Ubuntu 22.04 LTS", Distribution: "ubuntu", Version: "22.04", Until: date(2027, 6, 1), Image: ubuntu("22.04"),
		Cloud: ubuntuCloud("22.04", "jammy")},
	{ID: "ubuntu-24.04", Name: "Ubuntu 24.04 LTS", Distribution: "ubuntu", Version: "24.04", Until: date(2029, 5, 31), Image: ubuntu("24.04"),
		Cloud: ubuntuCloud("24.04", "noble"), Template: standard("ubuntu-24.04", `24\.04-(\d+)`)},
	{ID: "ubuntu-26.04", Name: "Ubuntu 26.04 LTS", Distribution: "ubuntu", Version: "26.04", Until: date(2031, 5, 29), Image: ubuntu("26.04"),
		Cloud: ubuntuCloud("26.04", "resolute"), Template: standard("ubuntu-26.04", `26\.04-(\d+)`)},
	{ID: "proxmox-ve-9", Name: "Proxmox VE 9", Product: "Proxmox VE", Major: "9", Until: date(2028, 8, 9), Image: proxmox("proxmox-ve", "9")},
	{ID: "proxmox-backup-server-4", Name: "Proxmox Backup Server 4", Product: "Proxmox Backup Server", Major: "4", Until: date(2028, 8, 9), Image: proxmox("proxmox-backup-server", "4")},
}

// System returns the release of a distribution's version, in releases.
func System(releases []Release, distribution, version string) (Release, bool) {
	for _, r := range releases {
		if r.Distribution == distribution && r.Version == version {
			return r, true
		}
	}
	return Release{}, false
}

// ProductOf returns the release of a product's version, by its major
// number, in releases.
func ProductOf(releases []Release, product, version string) (Release, bool) {
	major := version
	for k, c := range version {
		if c == '.' {
			major = version[:k]
			break
		}
	}
	for _, r := range releases {
		if r.Product == product && r.Major == major {
			return r, true
		}
	}
	return Release{}, false
}

// Find returns the release named id, in releases.
func Find(releases []Release, id string) (Release, bool) {
	for _, r := range releases {
		if r.ID == id {
			return r, true
		}
	}
	return Release{}, false
}

//go:embed keys/*.asc
var keyFiles embed.FS

// fingerprints pins each key Lanvoy ships to the one its publisher names:
// the Debian CD signing key, the Ubuntu CD Image Automatic Signing Key, the
// UEC Image Automatic Signing Key that signs Ubuntu's cloud images, and the
// Proxmox Trixie Release Key, which signs Proxmox's installers and its
// index of templates.
var fingerprints = map[string]string{
	"debian-cd.asc":      "DF9B9C49EAA9298432589D76DA87E80D6294BE9B",
	"ubuntu-cd.asc":      "843938DF228D22F7B3742BC0D94AA3F0EFE21092",
	"ubuntu-cloud.asc":   "D2EB44626FDDC30B513D5BB71A5D6C4C7DB87C81",
	"proxmox-trixie.asc": "24B30F06ECC1836A4E5EFECBA7BCD1420BFE778E",
}

// shippedKey reads a publisher's key that ships with Lanvoy, and fails
// unless it is the one pinned.
func shippedKey(name string) (openpgp.EntityList, error) {
	return pinnedKey(name, fingerprints[name])
}

// pinnedKey reads a key that ships with Lanvoy, and fails unless its
// fingerprint is fingerprint.
func pinnedKey(name, fingerprint string) (openpgp.EntityList, error) {
	f, err := keyFiles.Open("keys/" + name)
	if err != nil {
		return nil, fmt.Errorf("Lanvoy ships no key %s", name) //nolint:staticcheck // Lanvoy is a name.
	}
	defer func() { _ = f.Close() }()
	list, err := openpgp.ReadArmoredKeyRing(f)
	if err != nil {
		return nil, fmt.Errorf("read the key %s: %w", name, err)
	}
	if len(list) != 1 || fingerprint == "" || fmt.Sprintf("%X", list[0].PrimaryKey.Fingerprint) != fingerprint {
		return nil, fmt.Errorf("the key %s is not the one its publisher names", name)
	}
	return list, nil
}

// newer reports whether the image name a is a newer point release than b,
// both matching file: by their numbers, in order.
func newer(file *regexp.Regexp, a, b string) bool {
	x, y := file.FindStringSubmatch(a), file.FindStringSubmatch(b)
	for k := 1; k < len(x) && k < len(y); k++ {
		m, _ := strconv.Atoi(x[k])
		n, _ := strconv.Atoi(y[k])
		if m != n {
			return m > n
		}
	}
	return false
}
