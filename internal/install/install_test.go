package install

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
)

// proxmoxMenu has the shape of the Proxmox installers' menu: an automated
// entry where the image holds auto-installer-mode.toml, and one under the
// advanced options.
const proxmoxMenu = `set timeout-style=menu
if [ -f auto-installer-mode.toml ]; then
    set timeout=10
    menuentry 'Install (Automated)' {
        linux /boot/linux26 ro quiet proxmox-start-auto-installer
        initrd /boot/initrd.img
    }
fi
menuentry 'Install (Graphical)' {
    linux /boot/linux26 ro quiet
    initrd /boot/initrd.img
}
submenu 'Advanced Options' {
    if [ ! -f auto-installer-mode.toml ]; then
        menuentry 'Install (Automated)' {
            linux /boot/linux26 ro quiet proxmox-start-auto-installer
            initrd /boot/initrd.img
        }
    fi
}
`

const sums = `0123456789abcdef0123456789abcdef  ./boot/grub/grub.cfg
fedcba9876543210fedcba9876543210  ./install.amd/vmlinuz
`

func release(t *testing.T, id string) catalog.Release {
	t.Helper()
	r, ok := catalog.Find(catalog.Releases, id)
	if !ok {
		t.Fatalf("the catalog has no %s", id)
	}
	return r
}

func answer(t *testing.T, id string) Answer {
	t.Helper()
	public, _, _ := ed25519.GenerateKey(rand.Reader)
	lanvoyKey, _ := ssh.NewPublicKey(public)
	_, hostKey, _ := ed25519.GenerateKey(rand.Reader)
	emergency, _, _ := ed25519.GenerateKey(rand.Reader)
	emergencyKey, _ := ssh.NewPublicKey(emergency)
	return Answer{
		Release: release(t, id), HostName: "web-1", Domain: "lab.example",
		Address: netip.MustParsePrefix("192.168.150.16/24"), Gateway: netip.MustParseAddr("192.168.150.1"),
		DNSServers: []netip.Addr{netip.MustParseAddr("192.168.150.1"), netip.MustParseAddr("192.168.150.2")},
		Card:       Card{Name: "enp1s0", MAC: "52:54:00:4c:41:06"},
		Disk:       Disk{Name: "nvme0n1", SerialNumber: "PN0001", SizeBytes: 960197124096},
		LanvoyKey:  lanvoyKey, EmergencyKeys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(emergencyKey)))},
		HostKey: hostKey, Repository: NoSubscription,
	}
}

// read pretends to read a publisher's image.
func read(path string) ([]byte, error) {
	switch path {
	case "/boot/grub/grub.cfg":
		return []byte(proxmoxMenu), nil
	case "/md5sum.txt":
		return []byte(sums), nil
	}
	return nil, errors.New("no such file")
}

func files(t *testing.T, a Answer) map[string][]byte {
	t.Helper()
	if err := a.check(); err != nil {
		t.Fatal(err)
	}
	f, err := a.files(read)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// finishValues decodes the values a finish script carries.
func finishValues(t *testing.T, script []byte) map[string]string {
	t.Helper()
	if out, err := exec.CommandContext(t.Context(), "sh", "-n", "-c", string(script)).CombinedOutput(); err != nil {
		t.Fatalf("the finish script is no shell script: %v: %s", err, out)
	}
	values := map[string]string{}
	for _, name := range []string{"lanvoy_keys", "emergency_keys", "host_key", "host_key_public", "repository", "product", "proxy"} {
		m := regexp.MustCompile(`(?m)^` + name + `='?([^'\n]*)'?$`).FindSubmatch(script)
		if m == nil {
			t.Fatalf("the finish script sets no %s", name)
		}
		value := string(m[1])
		if decoded, err := base64.StdEncoding.DecodeString(value); err == nil && (strings.Contains(name, "key") || name == "proxy") {
			value = string(decoded)
		}
		values[name] = value
	}
	return values
}

func TestTheFinishScriptCarriesTheAccountsAndTheHostKey(t *testing.T) {
	a := answer(t, "debian-13")
	script, err := a.finishScript()
	if err != nil {
		t.Fatal(err)
	}
	v := finishValues(t, []byte(script))
	if v["lanvoy_keys"] != string(ssh.MarshalAuthorizedKey(a.LanvoyKey)) {
		t.Errorf("Lanvoy's key: %q", v["lanvoy_keys"])
	}
	if v["emergency_keys"] != a.EmergencyKeys[0]+"\n" {
		t.Errorf("the emergency keys: %q", v["emergency_keys"])
	}
	key, err := ssh.ParseRawPrivateKey([]byte(v["host_key"]))
	if err != nil || !key.(*ed25519.PrivateKey).Equal(a.HostKey) {
		t.Errorf("the host key: %v", err)
	}
	if v["repository"] != "" || v["product"] != "" || v["proxy"] != "" {
		t.Errorf("Debian takes a Proxmox repository: %q %q %q", v["repository"], v["product"], v["proxy"])
	}
	for _, want := range []string{"account lanvoy Lanvoy", "account emergency", "NOPASSWD:ALL", "PasswordAuthentication no",
		"/etc/default/grub.d/90-lanvoy-console.cfg", "console=tty0 console=ttyS0,115200", "serial-getty@ttyS0"} {
		if !strings.Contains(script, want) {
			t.Errorf("the finish script lacks %q", want)
		}
	}
}

func TestDebianInstallsFromItsPreseedFile(t *testing.T) {
	f := files(t, answer(t, "debian-13"))
	preseed := string(f["/lanvoy/preseed.cfg"])
	for _, want := range []string{
		"d-i netcfg/choose_interface select enp1s0", "d-i netcfg/disable_autoconfig boolean true", "d-i netcfg/get_ipaddress string 192.168.150.16",
		"d-i netcfg/get_netmask string 255.255.255.0", "d-i netcfg/get_gateway string 192.168.150.1",
		"d-i netcfg/get_nameservers string 192.168.150.1 192.168.150.2", "d-i netcfg/get_hostname string web-1",
		"d-i netcfg/get_domain string lab.example", "d-i passwd/root-password-crypted password *\n",
		`[ "$s" = "PN0001" ]`, "\ntasksel tasksel/first multiselect ssh-server\n", "\npopularity-contest popularity-contest/participate boolean false\n", "cp /cdrom/lanvoy/finish.sh",
		"d-i time/zone string Etc/UTC", "update-locale LANG=C.UTF-8", "d-i debian-installer/exit/poweroff boolean true",
		`debconf-set partman-auto/disk "$disk"; debconf-set grub-installer/bootdev "$disk"`,
	} {
		if !strings.Contains(preseed, want) {
			t.Errorf("the preseed file lacks %q", want)
		}
	}
	if strings.Contains(preseed, "grub-installer/bootdev string") {
		t.Error("GRUB goes on a disk the installer chooses")
	}
	menu := string(f["/boot/grub/grub.cfg"])
	if !strings.Contains(menu, "auto=true priority=critical preseed/file=/cdrom/lanvoy/preseed.cfg console=tty0 console=ttyS0,115200 ---") ||
		!strings.Contains(menu, "set default=0") {
		t.Errorf("the menu: %s", menu)
	}
	finishValues(t, f["/lanvoy/finish.sh"])
	sums := string(f["/md5sum.txt"])
	if strings.Contains(sums, "0123456789abcdef0123456789abcdef") || !strings.Contains(sums, "./lanvoy/preseed.cfg") ||
		!strings.Contains(sums, "fedcba9876543210fedcba9876543210  ./install.amd/vmlinuz") {
		t.Errorf("the checksums: %s", sums)
	}
}

func TestDebianFindsADiskWithoutSerialByNameAndSize(t *testing.T) {
	a := answer(t, "debian-13")
	a.Disk = Disk{Name: "vda", SizeBytes: 21474836480}
	a.Gateway = netip.Addr{}
	preseed := string(files(t, a)["/lanvoy/preseed.cfg"])
	for _, want := range []string{`[ -z "" ] && [ "$n" = "vda" ] && [ "$b" = "21474836480" ]`, "d-i netcfg/get_gateway string none"} {
		if !strings.Contains(preseed, want) {
			t.Errorf("the preseed file lacks %q", want)
		}
	}
}

func TestUbuntuInstallsFromAutoinstall(t *testing.T) {
	f := files(t, answer(t, "ubuntu-24.04"))
	userData := f["/lanvoy/user-data"]
	body, ok := bytes.CutPrefix(userData, []byte("#cloud-config\n"))
	if !ok {
		t.Fatalf("user-data is no cloud-config: %s", userData)
	}
	var config struct {
		Autoinstall struct {
			Network struct {
				Ethernets map[string]struct {
					Match       map[string]string `json:"match"`
					Addresses   []string          `json:"addresses"`
					Routes      []map[string]string
					Nameservers struct {
						Addresses []string `json:"addresses"`
						Search    []string `json:"search"`
					} `json:"nameservers"`
				} `json:"ethernets"`
			} `json:"network"`
			Storage struct {
				Layout struct {
					Name  string              `json:"name"`
					Match []map[string]string `json:"match"`
				} `json:"layout"`
			} `json:"storage"`
			UserData     map[string]any `json:"user-data"`
			LateCommands []string       `json:"late-commands"`
			SSH          map[string]any `json:"ssh"`
			Shutdown     string         `json:"shutdown"`
		} `json:"autoinstall"`
	}
	if err := json.Unmarshal(body, &config); err != nil {
		t.Fatal(err)
	}
	ai := config.Autoinstall
	card := ai.Network.Ethernets["enp1s0"]
	if card.Match["macaddress"] != "52:54:00:4c:41:06" || card.Addresses[0] != "192.168.150.16/24" ||
		card.Routes[0]["via"] != "192.168.150.1" || card.Nameservers.Search[0] != "lab.example" {
		t.Errorf("the network: %+v", ai.Network)
	}
	if m := ai.Storage.Layout.Match; ai.Storage.Layout.Name != "lvm" || len(m) != 2 || m[0]["serial"] != "PN0001" || m[1]["serial"] != "*_PN0001" {
		t.Errorf("the storage: %+v", ai.Storage)
	}
	if ai.UserData["hostname"] != "web-1" || ai.UserData["ssh_deletekeys"] != false || ai.SSH["allow-pw"] != false {
		t.Errorf("user-data %+v, ssh %+v", ai.UserData, ai.SSH)
	}
	if ai.Shutdown != "poweroff" {
		t.Errorf("the installer ends with %q, not switching the machine off", ai.Shutdown)
	}
	if len(ai.LateCommands) != 3 || !strings.Contains(ai.LateCommands[1], "curtin in-target") {
		t.Errorf("late commands: %q", ai.LateCommands)
	}
	if menu := string(f["/boot/grub/grub.cfg"]); !strings.Contains(menu, `autoinstall ds=nocloud\;s=/cdrom/lanvoy/ noprompt console=tty0`) {
		t.Errorf("the menu: %s", menu)
	}
	if string(f["/lanvoy/meta-data"]) != "instance-id: lanvoy-web-1\n" {
		t.Errorf("meta-data: %q", f["/lanvoy/meta-data"])
	}
}

func TestUbuntuMatchesItsDiskBySerialAloneOrByPath(t *testing.T) {
	for serial, want := range map[string]string{
		"S4EWNX0N123456": `[{"serial":"S4EWNX0N123456"},{"serial":"*_S4EWNX0N123456"}]`,
		"":               `{"path":"/dev/nvme0n1"}`,
	} {
		a := answer(t, "ubuntu-24.04")
		a.Disk.SerialNumber = serial
		body, _ := bytes.CutPrefix(files(t, a)["/lanvoy/user-data"], []byte("#cloud-config\n"))
		var config struct {
			Autoinstall struct {
				Storage struct {
					Layout struct {
						Match json.RawMessage `json:"match"`
					} `json:"layout"`
				} `json:"storage"`
			} `json:"autoinstall"`
		}
		if err := json.Unmarshal(body, &config); err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		if err := json.Compact(&got, config.Autoinstall.Storage.Layout.Match); err != nil || got.String() != want {
			t.Errorf("serial %q: %s, not %s", serial, got.String(), want)
		}
	}
}

// TestFromAStickEachInstallerRestartsAtItsEnd: nothing ejects a stick, which
// then starts nothing, so the machine goes on to its disk.
func TestFromAStickEachInstallerRestartsAtItsEnd(t *testing.T) {
	for id, check := range map[string]func(map[string][]byte) bool{
		"debian-13": func(f map[string][]byte) bool {
			preseed := string(f["/lanvoy/preseed.cfg"])
			return !strings.Contains(preseed, "exit/poweroff") && strings.Contains(preseed, "finish-install/reboot_in_progress note")
		},
		"ubuntu-24.04": func(f map[string][]byte) bool {
			return bytes.Contains(f["/lanvoy/user-data"], []byte(`"shutdown": "reboot"`))
		},
		"proxmox-ve-9": func(f map[string][]byte) bool {
			return strings.Contains(string(f["/answer.toml"]), `reboot-mode = "reboot"`)
		},
	} {
		a := answer(t, id)
		a.Restart = true
		if f := files(t, a); !check(f) {
			t.Errorf("%s does not restart at its end", id)
		}
	}
}

// TestTheAnswerIsCheckedBeforeItsKeysExist: Check, which a preview calls,
// takes an answer without the keys its run makes, and refuses what the
// installer cannot take.
func TestTheAnswerIsCheckedBeforeItsKeysExist(t *testing.T) {
	t.Parallel()
	a := answer(t, "proxmox-ve-9")
	a.LanvoyKey, a.HostKey = nil, nil
	if err := a.Check(); err != nil {
		t.Errorf("without its keys: %v", err)
	}
	if err := a.check(); err == nil {
		t.Error("written without its keys")
	}
	for name, change := range map[string]func(*Answer){
		"no DNS domain":                func(a *Answer) { a.Domain = "" },
		"no DNS server":                func(a *Answer) { a.DNSServers = nil },
		"a serial number with a space": func(a *Answer) { a.Disk.SerialNumber = "PN 0001" },
	} {
		b := a
		change(&b)
		if err := b.Check(); err == nil {
			t.Errorf("%s: checked", name)
		}
	}
}

func TestProxmoxMirrorsItsSystemOntoASecondDisk(t *testing.T) {
	a := answer(t, "proxmox-ve-9")
	a.Mirror = Disk{Name: "nvme1n1", SerialNumber: "PN0002", SizeBytes: 960197124096}
	toml := string(files(t, a)["/answer.toml"])
	for _, want := range []string{`filesystem = "zfs"`, `zfs.raid = "raid1"`, `disk-list = ["nvme0n1", "nvme1n1"]`} {
		if !strings.Contains(toml, want) {
			t.Errorf("the answer lacks %q:\n%s", want, toml)
		}
	}
	if strings.Contains(toml, "filter.ID_SERIAL_SHORT") {
		t.Errorf("a mirror's answer filters one serial number:\n%s", toml)
	}
	for id, mirror := range map[string]Disk{"debian-13": {Name: "sdb"}, "proxmox-ve-9": {Name: "nvme0n1"}} {
		a := answer(t, id)
		a.Mirror = mirror
		if err := a.check(); err == nil {
			t.Errorf("%s with the mirror %s was taken", id, mirror.Name)
		}
	}
}

// installerGRUB is the GRUB setting Proxmox's installer writes from the
// console it was started with.
const installerGRUB = `GRUB_TERMINAL_INPUT="console serial"
GRUB_TERMINAL_OUTPUT="gfxterm serial"
GRUB_SERIAL_COMMAND="serial --unit=0 --speed=115200"
GRUB_CMDLINE_LINUX="$GRUB_CMDLINE_LINUX console=tty0 console=ttyS0,115200"`

// TestFromAStickEachInstallerShowsItsMessagesOnTheScreen: from a USB stick
// each installer starts with the screen listed last, its main console, so the
// person at the machine sees its messages; otherwise with the serial port.
func TestFromAStickEachInstallerShowsItsMessagesOnTheScreen(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"debian-13", "ubuntu-24.04", "proxmox-ve-9"} {
		for _, stick := range []bool{false, true} {
			a := answer(t, id)
			a.ScreenConsole = stick
			want, other := console, screenConsole
			if stick {
				want, other = screenConsole, console
			}
			if menu := string(files(t, a)["/boot/grub/grub.cfg"]); !strings.Contains(menu, want) || strings.Contains(menu, other) {
				t.Errorf("%s, from a stick %v: the menu:\n%s", id, stick, menu)
			}
		}
	}
}

func TestTheConsoleProxmoxsInstallerCopiesBecomesLanvoys(t *testing.T) {
	t.Parallel()
	const own = "root=ZFS=rpool/ROOT/pve-1 boot=zfs"
	for name, c := range map[string]struct {
		grub, cmdline string
		stick         bool
	}{
		"copied by the installer": {installerGRUB, own + " " + console + "\n", false},
		// From a stick, the installer copies the screen last, as it started.
		"copied by the installer from a stick": {strings.ReplaceAll(installerGRUB, console, screenConsole), own + " " + screenConsole + "\n", true},
		"not copied":                           {"", own + "\n", false},
	} {
		a := answer(t, "proxmox-ve-9")
		a.ScreenConsole = c.stick
		script, err := a.finishScript()
		if err != nil {
			t.Fatal(err)
		}
		start, end := strings.Index(script, "# The console on serial"), strings.Index(script, "\nif [ \"$repository\"")
		if start < 0 || end < start {
			t.Fatal("the finish script has no console section before its repository")
		}
		section := script[start:end]
		root := t.TempDir()
		bin := filepath.Join(root, "bin")
		for _, dir := range []string{bin, filepath.Join(root, "etc", "kernel"), filepath.Join(root, "etc", "default", "grub.d")} {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				t.Fatal(err)
			}
		}
		for _, tool := range []string{"proxmox-boot-tool", "update-grub", "systemctl"} {
			if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // A test's stub runs.
				t.Fatal(err)
			}
		}
		etc := func(path string) string { return filepath.Join(root, "etc", path) }
		write := func(path, text string) {
			t.Helper()
			if err := os.WriteFile(etc(path), []byte(text), 0o644); err != nil { //nolint:gosec // A test's file.
				t.Fatal(err)
			}
		}
		read := func(path string) string {
			data, _ := os.ReadFile(etc(path))
			return string(data)
		}
		write("kernel/proxmox-boot-uuids", "1234-ABCD\n")
		write("kernel/cmdline", c.cmdline)
		if c.grub != "" {
			write("default/grub.d/installer.cfg", c.grub)
		}
		cmd := exec.CommandContext(t.Context(), "sh", "-eu", "-c", strings.ReplaceAll(section, "/etc/", root+"/etc/"))
		cmd.Env = append(os.Environ(), "PATH="+bin+":/usr/bin:/bin")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
		if got := read("kernel/cmdline"); got != own+" "+console+"\n" {
			t.Errorf("%s: the command line: %q", name, got)
		}
		if got := read("kernel/lanvoy-console"); got != console+"\n" {
			t.Errorf("%s: the note: %q", name, got)
		}
		if grub := read("default/grub.d/installer.cfg"); strings.Contains(grub, "console=") || c.grub != "" && !strings.Contains(grub, "GRUB_SERIAL_COMMAND") {
			t.Errorf("%s: the installer's GRUB setting: %q", name, grub)
		}
		if !strings.Contains(read("default/grub.d/90-lanvoy-console.cfg"), console) {
			t.Errorf("%s: Lanvoy's GRUB setting is missing", name)
		}
	}
}

func TestProxmoxInstallsFromItsAnswerFile(t *testing.T) {
	for id, product := range map[string]string{"proxmox-ve-9": "pve", "proxmox-backup-server-4": "pbs"} {
		a := answer(t, id)
		a.Proxy = "http://proxy.example:3128"
		f := files(t, a)
		toml := string(f["/answer.toml"])
		for _, want := range []string{
			`fqdn = "web-1.lab.example"`, `mailto = "root@web-1.lab.example"`, `cidr = "192.168.150.16/24"`,
			`dns = "192.168.150.1"`, `gateway = "192.168.150.1"`, `filter.ID_NET_NAME_MAC = "*5254004c4106"`,
			`filesystem = "zfs"`, `zfs.raid = "raid0"`, `filter.ID_SERIAL_SHORT = "PN0001"`, `source = "from-iso"`, `timezone = "UTC"`,
			`reboot-mode = "power-off"`, `ordering = "before-network"`,
		} {
			if !strings.Contains(toml, want) {
				t.Errorf("%s: the answer lacks %q", id, want)
			}
		}
		if !regexp.MustCompile(`root-password = "[A-Za-z0-9]{24}"`).MatchString(toml) {
			t.Errorf("%s: no random root password: %s", id, toml)
		}
		if menu := string(f["/boot/grub/grub.cfg"]); strings.Count(menu, "proxmox-start-auto-installer console=tty0 console=ttyS0,115200") != 2 {
			t.Errorf("%s: the menu: %s", id, menu)
		}
		if string(f["/auto-installer-mode.toml"]) != "mode = \"iso\"\n" {
			t.Errorf("%s: the mode: %q", id, f["/auto-installer-mode.toml"])
		}
		v := finishValues(t, f["/proxmox-first-boot"])
		if v["repository"] != NoSubscription || v["product"] != product || v["proxy"] != a.Proxy {
			t.Errorf("%s: the repository %q of %q, the proxy %q", id, v["repository"], v["product"], v["proxy"])
		}
		for _, want := range []string{"systemd-run --no-block --unit=lanvoy-sudo", "--property=After=network-online.target",
			"--property=Restart=on-failure", "apt-get install -y sudo", `Acquire::http::Proxy "%s";`} {
			if !strings.Contains(string(f["/proxmox-first-boot"]), want) {
				t.Errorf("%s: the first start lacks %q", id, want)
			}
		}
		if _, ok := f["/md5sum.txt"]; ok {
			t.Errorf("%s: Proxmox's image gets a list of checksums", id)
		}
	}
}

func TestAnAnswerNeedsWhatItsInstallerNeeds(t *testing.T) {
	for name, change := range map[string]func(*Answer){
		"a host name with a capital":    func(a *Answer) { a.HostName = "Web-1" },
		"an IPv6 address":               func(a *Answer) { a.Address = netip.MustParsePrefix("2001:db8::5/64") },
		"a MAC address in capitals":     func(a *Answer) { a.Card.MAC = "52:54:00:4C:41:06" },
		"a disk name with a space":      func(a *Answer) { a.Disk.Name = "sda b" },
		"no host key":                   func(a *Answer) { a.HostKey = nil },
		"Proxmox without a domain":      func(a *Answer) { a.Release, a.Domain = release(t, "proxmox-ve-9"), "" },
		"Proxmox without a DNS server":  func(a *Answer) { a.Release, a.DNSServers = release(t, "proxmox-ve-9"), nil },
		"Proxmox without a repository":  func(a *Answer) { a.Release, a.Repository = release(t, "proxmox-ve-9"), "" },
		"an emergency key on two lines": func(a *Answer) { a.EmergencyKeys = []string{a.EmergencyKeys[0] + "\nx"} },
	} {
		a := answer(t, "debian-13")
		change(&a)
		if err := a.check(); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

// TestWriteKeepsTheImageBootableAndAddsTheAnswer makes a small image that
// starts as a CD, as the publishers' do, and copies it with xorriso.
func TestWriteKeepsTheImageBootableAndAddsTheAnswer(t *testing.T) {
	if _, err := exec.LookPath("xorriso"); err != nil {
		t.Fatal("xorriso is missing; install it, as CONTRIBUTING.md says")
	}
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	for path, content := range map[string]string{
		"boot/grub/grub.cfg": "the publisher's menu\n", "boot/efi.img": strings.Repeat("\x00", 64*1024),
		"md5sum.txt": sums, "install.amd/vmlinuz": "kernel\n",
	} {
		if err := os.MkdirAll(filepath.Join(tree, filepath.Dir(path)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tree, path), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(dir, "publisher.iso")
	if out, err := exec.CommandContext(t.Context(), "xorriso", "-as", "mkisofs", "-quiet", "-o", src, "-V", "PUBLISHER",
		"-e", "boot/efi.img", "-no-emul-boot", tree).CombinedOutput(); err != nil {
		t.Fatalf("make the publisher's image: %v: %s", err, out)
	}
	dst := filepath.Join(dir, "copy.iso")
	a := answer(t, "debian-13")
	if err := Write(t.Context(), src, dst, a); err != nil {
		t.Fatal(err)
	}
	// The publisher's system area, its partition table and boot code, stays
	// byte for byte.
	original, _ := os.ReadFile(src)
	copied, _ := os.ReadFile(dst)
	if len(copied) < 32768 || !bytes.Equal(original[:32768], copied[:32768]) {
		t.Error("the copy's system area differs from the publisher's")
	}
	out, err := exec.CommandContext(t.Context(), "xorriso", "-indev", dst, "-report_el_torito", "plain").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "El Torito boot img :   1  UEFI") {
		t.Errorf("the copy starts no longer: %v: %s", err, out)
	}
	extracted := filepath.Join(dir, "out")
	if out, err := exec.CommandContext(t.Context(), "xorriso", "-osirrox", "on", "-indev", dst, "-extract", "/", extracted).CombinedOutput(); err != nil {
		t.Fatalf("read the copy: %v: %s", err, out)
	}
	for path, want := range map[string]string{"lanvoy/preseed.cfg": "d-i netcfg/get_ipaddress string 192.168.150.16",
		"boot/grub/grub.cfg": "preseed/file=/cdrom/lanvoy/preseed.cfg", "install.amd/vmlinuz": "kernel"} {
		got, err := os.ReadFile(filepath.Join(extracted, path))
		if err != nil || !strings.Contains(string(got), want) {
			t.Errorf("%s: %v, %q", path, err, got)
		}
	}
	if original, _ := os.ReadFile(filepath.Join(tree, "boot/grub/grub.cfg")); string(original) != "the publisher's menu\n" {
		t.Error("the publisher's image changed")
	}
}
