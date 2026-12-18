// Package install writes the unattended installation of a system from the
// catalog, as design/features/bare-metal.md describes: each publisher's own
// answer, a preseed file for Debian, autoinstall for Ubuntu and an answer
// file for Proxmox, in a copy of the publisher's image that starts the
// installer unattended. The publishers' signed boot loaders and kernels stay
// as they are, so the copy starts with Secure Boot on.
package install

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/md5" //nolint:gosec // The images' own lists of checksums are MD5.
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"

	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
)

// Family is how a system installs unattended.
type Family string

// The families of the catalog's systems.
const (
	Debian  Family = "debian"
	Ubuntu  Family = "ubuntu"
	Proxmox Family = "proxmox"
)

// FamilyOf returns how a release of the catalog installs.
func FamilyOf(r catalog.Release) (Family, bool) {
	switch {
	case r.Distribution == "debian":
		return Debian, true
	case r.Distribution == "ubuntu":
		return Ubuntu, true
	case r.Product == "Proxmox VE" || r.Product == "Proxmox Backup Server":
		return Proxmox, true
	}
	return "", false
}

// The Proxmox repositories an installation takes, as the company chooses.
const (
	Enterprise     = "enterprise"
	NoSubscription = "no-subscription"
)

// Card is the network card the address goes on.
type Card struct {
	Name string
	MAC  string
}

// Disk is the disk the system goes on, as Lanvoy's boot image read it.
type Disk struct {
	Name         string
	SerialNumber string
	SizeBytes    int64
}

// Answer is what one installation sets.
type Answer struct {
	Release    catalog.Release
	HostName   string
	Domain     string
	Address    netip.Prefix
	Gateway    netip.Addr // Invalid when the subnet has none.
	DNSServers []netip.Addr
	Card       Card
	Disk       Disk
	// Mirror is a second disk, which a Proxmox system mirrors its ZFS pool
	// onto; an empty Name for none, a single-disk pool.
	Mirror Disk
	// LanvoyKey is the key Lanvoy signs in to the machine with, as its own
	// account; EmergencyKeys, the company's, as authorized_keys lines.
	LanvoyKey     ssh.PublicKey
	EmergencyKeys []string
	// HostKey is the SSH host key Lanvoy made for the machine.
	HostKey ed25519.PrivateKey
	// Repository is the Proxmox repository the machine takes.
	Repository string
	// Proxy is the company's HTTPS proxy, which Debian's installer fetches
	// through; empty for none.
	Proxy string
	// Restart has the installer restart the machine when done, as from a
	// USB stick, which then starts nothing; otherwise it switches the
	// machine off, so Lanvoy ejects the virtual media first.
	Restart bool
	// ScreenConsole makes the screen the installer's main console, as from
	// a USB stick, where the person who started the machine looks and no
	// management interface may read its serial port; otherwise the serial
	// port is, which serial-over-LAN carries. The installed system's console
	// is the same either way from its first restart on; its first start,
	// during which the finish script runs, keeps the installer's.
	ScreenConsole bool
}

var (
	labelPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	macPattern   = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)
	cardPattern  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,14}$`)
	textPattern  = regexp.MustCompile(`^[A-Za-z0-9._:/@+-]*$`)
)

// check checks the whole answer, as Write takes it.
func (a Answer) check() error {
	if err := a.Check(); err != nil {
		return err
	}
	if a.LanvoyKey == nil || len(a.HostKey) == 0 {
		return errors.New("the installation needs Lanvoy's key and the host key Lanvoy made")
	}
	return nil
}

// Check checks the answer as far as it is known before the installation
// runs: all of it but the keys, which the run makes. A preview that calls it
// refuses an answer the installer cannot take, such as Proxmox's without a
// DNS domain, before anyone approves erasing a disk.
func (a Answer) Check() error {
	family, ok := FamilyOf(a.Release)
	switch {
	case !ok:
		return fmt.Errorf("Lanvoy installs no %s", a.Release.Name) //nolint:staticcheck // Lanvoy is a name.
	case !labelPattern.MatchString(a.HostName):
		return fmt.Errorf("%q is no host name: small letters, digits and hyphens, at most 63", a.HostName)
	case a.Domain != "" && !slices.ContainsFunc(strings.Split(a.Domain, "."), labelPattern.MatchString):
		return fmt.Errorf("%q is no DNS domain", a.Domain)
	case !a.Address.IsValid() || !a.Address.Addr().Is4():
		return errors.New("the installation needs an IPv4 address with its prefix")
	case !macPattern.MatchString(a.Card.MAC) || !cardPattern.MatchString(a.Card.Name):
		return fmt.Errorf("the network card %q, %q is not one Lanvoy read", a.Card.Name, a.Card.MAC)
	case a.Disk.Name == "" || !textPattern.MatchString(a.Disk.Name) || !textPattern.MatchString(a.Disk.SerialNumber):
		return fmt.Errorf("the disk %q, serial number %q, is not one Lanvoy read", a.Disk.Name, a.Disk.SerialNumber)
	case a.Mirror.Name != "" && family != Proxmox:
		return fmt.Errorf("%s installs on one disk; only Proxmox mirrors its system onto a second", a.Release.Name)
	case a.Mirror.Name != "" && (!textPattern.MatchString(a.Mirror.Name) || !textPattern.MatchString(a.Mirror.SerialNumber)):
		return fmt.Errorf("the disk %q, serial number %q, is not one Lanvoy read", a.Mirror.Name, a.Mirror.SerialNumber)
	case a.Mirror.Name != "" && a.Mirror.Name == a.Disk.Name:
		return fmt.Errorf("the disk %s is chosen twice", a.Disk.Name)
	case family == Proxmox && a.Domain == "":
		return errors.New("Proxmox needs a full host name: give the subnet a DNS domain in the plan") //nolint:staticcheck // Proxmox is a name.
	case family == Proxmox && len(a.DNSServers) == 0:
		return errors.New("Proxmox needs a DNS server: give the subnet one in the plan") //nolint:staticcheck // Proxmox is a name.
	case family == Proxmox && a.Repository != Enterprise && a.Repository != NoSubscription:
		return errors.New("choose Proxmox's enterprise repository or its no-subscription one")
	case a.Proxy != "" && !textPattern.MatchString(a.Proxy):
		return fmt.Errorf("%q is no proxy address", a.Proxy)
	}
	for _, key := range a.EmergencyKeys {
		if strings.ContainsAny(key, "\n'") {
			return errors.New("an emergency key spans more than one line")
		}
		if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key)); err != nil {
			return fmt.Errorf("an emergency key is no public key: %w", err)
		}
	}
	return nil
}

// fqdn is the machine's full host name, or its host name without a domain.
func (a Answer) fqdn() string {
	if a.Domain == "" {
		return a.HostName
	}
	return a.HostName + "." + a.Domain
}

// console is where the installed system sends its console, and the
// installer where serial-over-LAN may carry it: the screen and the first
// serial port. The last one listed is the main console, where the
// installer's own messages go, its errors included.
const console = "console=tty0 console=ttyS0,115200"

// screenConsole is the installer's console from a USB stick: the same two,
// with the screen last, so the installer's messages show on the screen.
const screenConsole = "console=ttyS0,115200 console=tty0"

// installerConsole is the console the installer starts with.
func (a Answer) installerConsole() string {
	if a.ScreenConsole {
		return screenConsole
	}
	return console
}

// finish is the script each installation runs as root on the installed
// system: Lanvoy's own account and the emergency account, as connecting and
// adopting create them; the host key Lanvoy made; SSH by key alone; the
// console on serial; and, for Proxmox, the repository chosen and sudo, which
// it ships without. Its values arrive in base64, so nothing in them is read
// as shell.
const finish = `#!/bin/sh
# Lanvoy's last steps of this installation. See design/features/bare-metal.md.
set -eu
lanvoy_keys={lanvoy}
emergency_keys={emergency}
host_key={host}
host_key_public={host_public}
repository={repository}
product={product}
proxy={proxy}

install -d -m 750 /etc/sudoers.d
account() {
	id "$1" >/dev/null 2>&1 || useradd --create-home --shell /bin/bash --comment "$2" "$1"
	usermod --password "*" "$1"
	home=$(getent passwd "$1" | cut -d: -f6)
	install -d -m 700 -o "$1" -g "$1" "$home/.ssh"
	printf "%s" "$3" | base64 -d >"$home/.ssh/authorized_keys"
	chown "$1:$1" "$home/.ssh/authorized_keys"
	chmod 600 "$home/.ssh/authorized_keys"
	printf "%s ALL=(ALL) NOPASSWD:ALL\n" "$1" >"/etc/sudoers.d/$1"
	chmod 440 "/etc/sudoers.d/$1"
}
account lanvoy Lanvoy "$lanvoy_keys"
account emergency "Emergency access" "$emergency_keys"

umask 077
printf "%s" "$host_key" | base64 -d >/etc/ssh/ssh_host_ed25519_key
umask 022
printf "%s" "$host_key_public" | base64 -d >/etc/ssh/ssh_host_ed25519_key.pub
mkdir -p /etc/ssh/sshd_config.d
printf "PasswordAuthentication no\nKbdInteractiveAuthentication no\n" >/etc/ssh/sshd_config.d/10-lanvoy.conf

# The console on serial, as Lanvoy's console setting sends it: through
# GRUB, and, on a system that boots through proxmox-boot-tool, whose
# systemd-boot reads /etc/kernel/cmdline instead, there too, noting what was
# added. Proxmox's installer copies the console Lanvoy started it with into
# its own GRUB setting and /etc/kernel/cmdline; both copies are Lanvoy's, so
# GRUB's comes out, Lanvoy's own setting carrying it, and the other, in the
# installed system's order where a stick's installer had the screen last, is
# what the note names.
install -d -m 755 /etc/default/grub.d
printf "# Lanvoy sends the console to serial.\nGRUB_CMDLINE_LINUX=\"\$GRUB_CMDLINE_LINUX {console}\"\n" >/etc/default/grub.d/90-lanvoy-console.cfg
if [ -f /etc/default/grub.d/installer.cfg ]; then
	sed -i "s| {installer_console}||" /etc/default/grub.d/installer.cfg
fi
update-grub >/dev/null 2>&1 || true
if [ -s /etc/kernel/proxmox-boot-uuids ] && [ -f /etc/kernel/cmdline ]; then
	sed -i "s| {installer_console}| {console}|" /etc/kernel/cmdline
	if ! grep -q "console=ttyS0" /etc/kernel/cmdline; then
		printf "%s {console}\n" "$(cat /etc/kernel/cmdline)" >/etc/kernel/cmdline.new
		mv /etc/kernel/cmdline.new /etc/kernel/cmdline
	fi
	if grep -q " {console}" /etc/kernel/cmdline; then
		printf "%s\n" "{console}" >/etc/kernel/lanvoy-console
	fi
fi
if [ -s /etc/kernel/proxmox-boot-uuids ]; then
	proxmox-boot-tool refresh >/dev/null 2>&1 || true
fi
systemctl enable serial-getty@ttyS0.service >/dev/null 2>&1 || true

if [ "$repository" = no-subscription ]; then
	for file in /etc/apt/sources.list.d/*-enterprise.sources /etc/apt/sources.list.d/ceph.sources; do
		if [ -f "$file" ] && ! grep -q "^Enabled:" "$file"; then
			printf "Enabled: false\n" >>"$file"
		fi
	done
	printf "Types: deb\nURIs: http://download.proxmox.com/debian/%s\nSuites: trixie\nComponents: %s-no-subscription\nSigned-By: /usr/share/keyrings/proxmox-archive-keyring.gpg\n" \
		"$product" "$product" >/etc/apt/sources.list.d/proxmox.sources
fi

if [ -n "$product" ]; then
	# Proxmox ships without sudo: once the network is up, fetch it from
	# Debian's mirrors, again every 30 seconds until it is installed.
	if [ -n "$proxy" ]; then
		printf 'Acquire::http::Proxy "%s";\n' "$(printf "%s" "$proxy" | base64 -d)" >/etc/apt/apt.conf.d/80lanvoy-proxy
	fi
	systemd-run --no-block --unit=lanvoy-sudo --description="Install sudo for Lanvoy" \
		--property=After=network-online.target --property=Wants=network-online.target \
		--property=Restart=on-failure --property=RestartSec=30 --setenv=DEBIAN_FRONTEND=noninteractive \
		/bin/sh -c "apt-get update || true; apt-get install -y sudo"
fi
`

// finishScript fills finish in for this installation.
func (a Answer) finishScript() (string, error) {
	block, err := ssh.MarshalPrivateKey(a.HostKey, "")
	if err != nil {
		return "", err
	}
	signer, err := ssh.NewSignerFromKey(a.HostKey)
	if err != nil {
		return "", err
	}
	b64 := func(s []byte) string { return base64.StdEncoding.EncodeToString(s) }
	emergency := strings.Join(a.EmergencyKeys, "\n")
	if emergency != "" {
		emergency += "\n"
	}
	product := ""
	switch a.Release.Product {
	case "Proxmox VE":
		product = "pve"
	case "Proxmox Backup Server":
		product = "pbs"
	}
	repository, proxy := a.Repository, a.Proxy
	if product == "" {
		repository, proxy = "", ""
	}
	return strings.NewReplacer(
		"{lanvoy}", b64(ssh.MarshalAuthorizedKey(a.LanvoyKey)),
		"{emergency}", "'"+b64([]byte(emergency))+"'",
		"{host}", b64(pem.EncodeToMemory(block)),
		"{host_public}", b64(ssh.MarshalAuthorizedKey(signer.PublicKey())),
		"{repository}", "'"+repository+"'",
		"{product}", "'"+product+"'",
		"{proxy}", "'"+b64([]byte(proxy))+"'",
		"{installer_console}", a.installerConsole(),
		"{console}", console,
	).Replace(finish), nil
}

// netmask writes a prefix length as a dotted IPv4 mask.
func netmask(bits int) string {
	mask := uint32(0xffffffff) << (32 - bits)
	return fmt.Sprintf("%d.%d.%d.%d", mask>>24, mask>>16&0xff, mask>>8&0xff, mask&0xff)
}

func addresses(list []netip.Addr) []string {
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = a.String()
	}
	return out
}

// findDisk prints the chosen disk as the installer finds it: by serial
// number where the disk has one, otherwise by its name and size, which the
// boot image read.
const findDisk = `for d in /sys/block/*; do n=${d##*/}; ` +
	`s=$(udevadm info --query=property --name="/dev/$n" 2>/dev/null | sed -n "s/^ID_SERIAL_SHORT=//p"); ` +
	`b=$(( $(cat "$d/size") * 512 )); ` +
	`if [ -n "{serial}" ] && [ "$s" = "{serial}" ] || [ -z "{serial}" ] && [ "$n" = "{name}" ] && [ "$b" = "{size}" ]; then echo "/dev/$n"; fi; done`

// preseed is Debian's answer.
func (a Answer) preseed() string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("# Debian's unattended installation, written by Lanvoy.")
	line("d-i debian-installer/locale string en_US.UTF-8")
	line("d-i keyboard-configuration/xkb-keymap select us")
	line("d-i netcfg/choose_interface select %s", a.Card.Name)
	line("d-i netcfg/disable_autoconfig boolean true")
	line("d-i netcfg/get_ipaddress string %s", a.Address.Addr())
	line("d-i netcfg/get_netmask string %s", netmask(a.Address.Bits()))
	if a.Gateway.IsValid() {
		line("d-i netcfg/get_gateway string %s", a.Gateway)
	} else {
		line("d-i netcfg/get_gateway string none")
		line("d-i netcfg/no_default_route boolean true")
	}
	line("d-i netcfg/get_nameservers string %s", strings.Join(addresses(a.DNSServers), " "))
	line("d-i netcfg/confirm_static boolean true")
	line("d-i netcfg/get_hostname string %s", a.HostName)
	line("d-i netcfg/get_domain string %s", a.Domain)
	line("d-i netcfg/hostname string %s", a.HostName)
	line("d-i hw-detect/load_firmware boolean true")
	line("d-i mirror/country string manual")
	line("d-i mirror/http/hostname string deb.debian.org")
	line("d-i mirror/http/directory string /debian")
	line("d-i mirror/http/proxy string %s", a.Proxy)
	line("d-i passwd/root-login boolean true")
	// Root keeps no password: the installer reads "!" as no answer and
	// asks for one, while "*" matches no password and is taken as given.
	line("d-i passwd/root-password-crypted password *")
	line("d-i passwd/make-user boolean false")
	line("d-i clock-setup/utc boolean true")
	line("d-i time/zone string Etc/UTC")
	line("d-i clock-setup/ntp boolean true")
	disk := strings.NewReplacer("{serial}", a.Disk.SerialNumber, "{name}", a.Disk.Name, "{size}", strconv.FormatInt(a.Disk.SizeBytes, 10)).Replace(findDisk)
	// GRUB goes on the chosen disk too: the installer's own choice may be
	// another disk, or the USB stick it started from, whose table it fails
	// to read.
	line(`d-i partman/early_command string disk=$(%s); [ -n "$disk" ] || { echo "Lanvoy: the chosen disk is missing" >&2; exit 1; }; `+
		`debconf-set partman-auto/disk "$disk"; debconf-set grub-installer/bootdev "$disk"`, disk)
	line("d-i partman-auto/method string regular")
	line("d-i partman-auto/choose_recipe select atomic")
	line("d-i partman-auto/purge_lvm_from_device boolean true")
	line("d-i partman-lvm/device_remove_lvm boolean true")
	line("d-i partman-md/device_remove_md boolean true")
	line("d-i partman-lvm/confirm boolean true")
	line("d-i partman-lvm/confirm_nooverwrite boolean true")
	line("d-i partman-partitioning/confirm_write_new_label boolean true")
	line("d-i partman/choose_partition select finish")
	line("d-i partman/confirm boolean true")
	line("d-i partman/confirm_nooverwrite boolean true")
	line("d-i partman-efi/non_efi_system boolean true")
	line("d-i apt-setup/cdrom/set-first boolean false")
	line("d-i apt-setup/non-free-firmware boolean true")
	line("d-i apt-setup/services-select multiselect security, updates")
	// The installed system's own packages ask these, so they are preseeded
	// under those packages' names, not the installer's.
	line("tasksel tasksel/first multiselect ssh-server")
	line("d-i pkgsel/include string sudo")
	line("d-i pkgsel/upgrade select none")
	line("popularity-contest popularity-contest/participate boolean false")
	line("d-i grub-installer/only_debian boolean true")
	line("d-i preseed/late_command string cp /cdrom/lanvoy/finish.sh /target/root/lanvoy-finish.sh && " +
		"in-target sh -c 'update-locale LANG=C.UTF-8; sh /root/lanvoy-finish.sh' && rm /target/root/lanvoy-finish.sh")
	line("d-i finish-install/reboot_in_progress note")
	if !a.Restart {
		line("d-i debian-installer/exit/poweroff boolean true")
	}
	return b.String()
}

// userData is Ubuntu's answer: cloud-config, written as JSON, which YAML
// reads.
func (a Answer) userData() ([]byte, error) {
	ethernet := map[string]any{
		"match": map[string]string{"macaddress": a.Card.MAC},
		"dhcp4": false, "dhcp6": false,
		"addresses": []string{a.Address.String()},
	}
	if a.Gateway.IsValid() {
		ethernet["routes"] = []map[string]string{{"to": "default", "via": a.Gateway.String()}}
	}
	if len(a.DNSServers) > 0 {
		ns := map[string]any{"addresses": addresses(a.DNSServers)}
		if a.Domain != "" {
			ns["search"] = []string{a.Domain}
		}
		ethernet["nameservers"] = ns
	}
	// Subiquity matches udev's ID_SERIAL, which is the serial number alone
	// for some disks and follows the model and an underscore for most; check
	// lets no glob character into a serial number.
	var match any = map[string]string{"path": "/dev/" + a.Disk.Name}
	if serial := a.Disk.SerialNumber; serial != "" {
		match = []map[string]string{{"serial": serial}, {"serial": "*_" + serial}}
	}
	shutdown := "poweroff"
	if a.Restart {
		shutdown = "reboot"
	}
	apt := map[string]any{"geoip": false, "fallback": "offline-install"}
	if a.Proxy != "" {
		apt["proxy"] = a.Proxy
	}
	config := map[string]any{"autoinstall": map[string]any{
		"version":              1,
		"locale":               "C.UTF-8",
		"keyboard":             map[string]string{"layout": "us"},
		"timezone":             "Etc/UTC",
		"refresh-installer":    map[string]bool{"update": false},
		"source":               map[string]string{"id": "ubuntu-server"},
		"network":              map[string]any{"version": 2, "ethernets": map[string]any{a.Card.Name: ethernet}},
		"apt":                  apt,
		"ssh":                  map[string]any{"install-server": true, "allow-pw": false},
		"storage":              map[string]any{"layout": map[string]any{"name": "lvm", "match": match}},
		"interactive-sections": []string{},
		"user-data": map[string]any{
			"hostname": a.HostName, "fqdn": a.fqdn(), "prefer_fqdn_over_hostname": false,
			"disable_root": true, "ssh_deletekeys": false, "ssh_pwauth": false, "users": []string{},
		},
		"late-commands": []string{
			"cp /cdrom/lanvoy/finish.sh /target/root/lanvoy-finish.sh",
			"curtin in-target --target=/target -- sh /root/lanvoy-finish.sh",
			"rm /target/root/lanvoy-finish.sh",
		},
		"shutdown": shutdown,
	}}
	body, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte("#cloud-config\n"), append(body, '\n')...), nil
}

// tomlString writes s as a TOML basic string.
func tomlString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// answerTOML is Proxmox's answer file, for its installers' automated mode.
func (a Answer) answerTOML(rootPassword string) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("# Proxmox's unattended installation, written by Lanvoy.")
	line("[global]")
	line(`keyboard = "en-us"`)
	line(`country = "us"`)
	line("fqdn = %s", tomlString(a.fqdn()))
	line("mailto = %s", tomlString("root@"+a.fqdn()))
	line(`timezone = "UTC"`)
	line("root-password = %s", tomlString(rootPassword))
	if a.Restart {
		line(`reboot-mode = "reboot"`)
	} else {
		line(`reboot-mode = "power-off"`)
	}
	line("")
	line("[network]")
	line(`source = "from-answer"`)
	line("cidr = %s", tomlString(a.Address.String()))
	line("dns = %s", tomlString(a.DNSServers[0].String()))
	if a.Gateway.IsValid() {
		line("gateway = %s", tomlString(a.Gateway.String()))
	}
	line("filter.ID_NET_NAME_MAC = %s", tomlString("*"+strings.ReplaceAll(a.Card.MAC, ":", "")))
	line("")
	// ZFS, on one disk or mirrored on two, as
	// design/features/storage-and-backups.md says. Two disks go by name,
	// since a filter names one serial number.
	line("[disk-setup]")
	line(`filesystem = "zfs"`)
	switch {
	case a.Mirror.Name != "":
		line(`zfs.raid = "raid1"`)
		line("disk-list = [%s, %s]", tomlString(a.Disk.Name), tomlString(a.Mirror.Name))
	case a.Disk.SerialNumber != "":
		line(`zfs.raid = "raid0"`)
		line("filter.ID_SERIAL_SHORT = %s", tomlString(a.Disk.SerialNumber))
	default:
		line(`zfs.raid = "raid0"`)
		line("disk-list = [%s]", tomlString(a.Disk.Name))
	}
	line("")
	line("[first-boot]")
	line(`source = "from-iso"`)
	// Before the network, so SSH starts with the host key Lanvoy made.
	line(`ordering = "before-network"`)
	return b.String()
}

// Debian's and Ubuntu's menus, which start the installer at once.
const (
	debianMenu = `# Debian's unattended installation, written by Lanvoy.
set timeout=1
set default=0
menuentry "Install {name} unattended, as Lanvoy wrote it" {
	linux /install.amd/vmlinuz auto=true priority=critical preseed/file=/cdrom/lanvoy/preseed.cfg {console} ---
	initrd /install.amd/initrd.gz
}
`
	// noprompt: the live system switches off without asking for the CD
	// to be taken out.
	ubuntuMenu = `# Ubuntu's unattended installation, written by Lanvoy.
set timeout=1
set default=0
menuentry "Install {name} unattended, as Lanvoy wrote it" {
	set gfxpayload=keep
	linux /casper/vmlinuz autoinstall ds=nocloud\;s=/cdrom/lanvoy/ noprompt {console} ---
	initrd /casper/initrd
}
`
)

// proxmoxMode has Proxmox's own menu start its automated installer, with
// the answer in the image, as proxmox-auto-install-assistant writes it.
const proxmoxMode = "mode = \"iso\"\n"

// files returns what the copy adds or replaces, by path in the image. read
// reads a file of the publisher's image.
func (a Answer) files(read func(path string) ([]byte, error)) (map[string][]byte, error) {
	family, _ := FamilyOf(a.Release)
	script, err := a.finishScript()
	if err != nil {
		return nil, err
	}
	menu := func(text string) []byte {
		return []byte(strings.NewReplacer("{name}", a.Release.Name, "{console}", a.installerConsole()).Replace(text))
	}
	files := map[string][]byte{}
	switch family {
	case Debian:
		files["/lanvoy/preseed.cfg"] = []byte(a.preseed())
		files["/lanvoy/finish.sh"] = []byte(script)
		files["/boot/grub/grub.cfg"] = menu(debianMenu)
	case Ubuntu:
		userData, err := a.userData()
		if err != nil {
			return nil, err
		}
		files["/lanvoy/user-data"] = userData
		files["/lanvoy/meta-data"] = []byte("instance-id: lanvoy-" + a.HostName + "\n")
		files["/lanvoy/finish.sh"] = []byte(script)
		files["/boot/grub/grub.cfg"] = menu(ubuntuMenu)
	case Proxmox:
		grub, err := read("/boot/grub/grub.cfg")
		if err != nil {
			return nil, err
		}
		if !bytes.Contains(grub, []byte("proxmox-start-auto-installer")) {
			return nil, fmt.Errorf("%s's image starts no automated installer", a.Release.Name)
		}
		files["/boot/grub/grub.cfg"] = bytes.ReplaceAll(grub, []byte("proxmox-start-auto-installer"),
			[]byte("proxmox-start-auto-installer "+a.installerConsole()))
		files["/auto-installer-mode.toml"] = []byte(proxmoxMode)
		files["/answer.toml"] = []byte(a.answerTOML(randomPassword()))
		files["/proxmox-first-boot"] = []byte(script)
	}
	// The images' own lists of checksums cover the files replaced, so a
	// check of the copy finds it whole.
	if family != Proxmox {
		sums, err := read("/md5sum.txt")
		if err == nil {
			files["/md5sum.txt"] = updateSums(sums, files)
		}
	}
	return files, nil
}

// updateSums sets the MD5 sums of the files replaced in an image's
// md5sum.txt, and adds those of the files added.
func updateSums(sums []byte, files map[string][]byte) []byte {
	lines := strings.Split(strings.TrimRight(string(sums), "\n"), "\n")
	seen := map[string]bool{}
	for i, l := range lines {
		_, path, ok := strings.Cut(l, "  ")
		if content, replaced := files[strings.TrimPrefix(path, ".")]; ok && replaced {
			sum := md5.Sum(content) //nolint:gosec // The list's own sum.
			lines[i] = hex.EncodeToString(sum[:]) + "  " + path
			seen[strings.TrimPrefix(path, ".")] = true
		}
	}
	paths := make([]string, 0, len(files))
	for path := range files {
		if !seen[path] && path != "/md5sum.txt" {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	for _, path := range paths {
		sum := md5.Sum(files[path]) //nolint:gosec // The list's own sum.
		lines = append(lines, hex.EncodeToString(sum[:])+"  ."+path)
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

// randomPassword returns a password nobody keeps, for an installer that
// requires one: 24 random letters and digits.
func randomPassword() string {
	const letters = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	b := make([]byte, 24)
	_, _ = rand.Read(b) // crypto/rand.Read never fails.
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	return string(b)
}

// Write makes a copy of the publisher's image at src, at dst, carrying the
// answer and starting the installer unattended. The copy is the image
// itself, with a session of xorriso's appended that adds and replaces
// files, as Proxmox's own assistant writes it: the image's boot records
// and partitions stay byte for byte, which a rebuilt image would not keep
// for every publisher.
func Write(ctx context.Context, src, dst string, a Answer) error {
	if err := a.check(); err != nil {
		return err
	}
	work, err := os.MkdirTemp(filepath.Dir(dst), ".lanvoy-install-*")
	if err != nil {
		return err
	}
	defer removeAll(work)
	read := func(path string) ([]byte, error) {
		local := filepath.Join(work, "read", filepath.FromSlash(path))
		out, err := exec.CommandContext(ctx, "xorriso", "-osirrox", "on", "-indev", src, "-extract", path, local).CombinedOutput() //nolint:gosec // The catalog's image and Lanvoy's own paths.
		if err != nil {
			return nil, fmt.Errorf("read %s from %s: %w: %s", path, filepath.Base(src), err, lastLine(out))
		}
		return os.ReadFile(local) //nolint:gosec // Lanvoy's own work folder.
	}
	files, err := a.files(read)
	if err != nil {
		return err
	}
	args := []string{"-dev", dst, "-boot_image", "any", "keep"}
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for i, path := range paths {
		local := filepath.Join(work, "add", strconv.Itoa(i))
		if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(local, files[path], 0o600); err != nil {
			return err
		}
		args = append(args, "-map", local, path)
	}
	if err := copyImage(src, dst); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, "xorriso", args...).CombinedOutput(); err != nil { //nolint:gosec // Lanvoy's own paths.
		_ = os.Remove(dst)
		return fmt.Errorf("add the answer to the copy of %s: %w: %s", filepath.Base(src), err, lastLine(out))
	}
	return nil
}

// copyImage copies an image: as a clone of its blocks where the file system
// shares them, as Btrfs does, so the copy takes almost no space, and byte for
// byte otherwise.
func copyImage(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // The catalog's own image.
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // Lanvoy's own media folder.
	if err != nil {
		return err
	}
	if unix.IoctlFileClone(int(out.Fd()), int(in.Fd())) != nil {
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			_ = os.Remove(dst)
			return fmt.Errorf("copy %s: %w", filepath.Base(src), err)
		}
	}
	return out.Close()
}

// removeAll removes a work folder, whose files read from an image keep the
// image's read-only modes.
func removeAll(dir string) {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0o700) //nolint:gosec // Lanvoy's own work folder, removed next.
		}
		return nil
	})
	_ = os.RemoveAll(dir)
}

func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return lines[len(lines)-1]
}
