//go:build lab

// Package packaging holds the lab test of Lanvoy's Debian package; the
// package itself is built by build.sh. See CONTRIBUTING.md.
package packaging

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// lab2 is the lab machine the package is installed on; the connector's lab
// tests use lab-1.
const lab2 = "192.168.150.12"

const (
	firstPassword  = "correct horse battery"
	secondPassword = "staple battery horse correct"
)

// TestLabPackage installs the package on a fresh Debian 13 machine with a TPM,
// sets it up at its console, replaces its certificate, restarts the machine,
// upgrades the package, recovers access with the recovery key, moves the disk
// to a machine with another TPM and then to one without, and purges the
// package.
func TestLabPackage(t *testing.T) {
	first := os.Getenv("LANVOY_PACKAGE")
	if first == "" {
		t.Fatal("LANVOY_PACKAGE is not set; run make lab-test")
	}
	m := &machine{t: t}
	newer, newerVersion := rebuildNewer(t, first)

	// Copied where a restart keeps them; Debian keeps /tmp in memory.
	m.copy(first, "/var/tmp/lanvoy-first.deb")
	m.copy(newer, "/var/tmp/lanvoy-newer.deb")
	t.Cleanup(func() { m.runQuietly("sudo apt-get purge -y -q lanvoy; rm -f /var/tmp/lanvoy-*.deb") })

	// Installing puts Lanvoy's console on the machine's screen, seals the data
	// key to the TPM, and leaves Lanvoy waiting for setup.
	m.run("", "sudo apt-get update -q && sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -q /var/tmp/lanvoy-first.deb")
	if command := m.run("", "systemctl show -p ExecStart --value getty@tty1.service"); !strings.Contains(command, "/usr/bin/lanvoy console") {
		t.Errorf("the machine's screen runs %q, want Lanvoy's console", command)
	}
	m.waitForScreen("Set up this Lanvoy machine.")
	if files := m.run("", "sudo ls /var/lib/lanvoy"); files != "data-key.cred" {
		t.Errorf("/var/lib/lanvoy holds %q, want only the sealed key", files)
	}
	m.notServing()

	// Setup at the console starts Lanvoy, with the certificate the console
	// shows the fingerprint of, as its own user.
	grace := newAdmin("grace", firstPassword)
	recoveryKey, shownFingerprint := m.setUp(grace)
	waitForHTTPS(t)
	if served := servedFingerprint(t); served != shownFingerprint {
		t.Errorf("Lanvoy serves the certificate %s, the console shows %s", served, shownFingerprint)
	}
	if user := m.run("", "ps -o user= -C lanvoy | sort -u"); user != "lanvoy" {
		t.Errorf("Lanvoy runs as %q, want lanvoy alone", user)
	}
	grace.signIn(t)

	// The company's certificate, refused with another key, then served once
	// the access change is approved.
	company := newCompanyCertificate(t, lab2)
	if status, body := grace.do(t, http.MethodPost, "/certificate", company.withKey(t, newCompanyCertificate(t, lab2).key)); status != http.StatusUnprocessableEntity {
		t.Errorf("a certificate with another's key: %d %s, want 422", status, body)
	}
	replacement := grace.runChange(t, http.MethodPost, "/certificate", company.withKey(t, company.key))
	if served := servedFingerprint(t); served != company.fingerprint {
		t.Errorf("after the replacement Lanvoy serves %s, want the company's %s", served, company.fingerprint)
	}

	// The TPM unseals the key after a restart, the screen shows where to open
	// Lanvoy, and the company's certificate is still served.
	m.restart()
	waitForHTTPS(t)
	m.waitForScreen("Open Lanvoy in a browser at:")
	grace.signIn(t)
	if served := servedFingerprint(t); served != company.fingerprint {
		t.Errorf("after the restart Lanvoy serves %s, want the company's %s", served, company.fingerprint)
	}

	// Undoing the replacement serves setup's certificate again.
	grace.runChange(t, http.MethodPost, fmt.Sprintf("/changes/%d/undo", replacement), nil)
	if served := servedFingerprint(t); served != shownFingerprint {
		t.Errorf("after the undo Lanvoy serves %s, want setup's %s", served, shownFingerprint)
	}

	// Upgrading keeps the record, the data key and the edited settings.
	m.run("", "echo '# kept across upgrades' | sudo tee -a /etc/lanvoy/lanvoy.env >/dev/null")
	m.run("", "sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -q /var/tmp/lanvoy-newer.deb")
	if got := m.run("", "dpkg-query -W -f '${Version}' lanvoy"); got != newerVersion {
		t.Fatalf("the installed version is %q, want %q", got, newerVersion)
	}
	if !strings.Contains(m.run("", "sudo cat /etc/lanvoy/lanvoy.env"), "# kept across upgrades") {
		t.Error("the upgrade replaced the edited settings")
	}
	waitForHTTPS(t)
	grace.signIn(t)

	// The recovery key restores Grace's access, then creates a new admin.
	before := *grace
	m.restore(recoveryKey, grace, secondPassword)
	if status := before.trySignIn(t); status != http.StatusUnauthorized {
		t.Errorf("the password and authenticator from before the recovery: %d, want 401", status)
	}
	grace.signIn(t)
	ada := newAdmin("ada", secondPassword)
	m.createAdmin(recoveryKey, ada)
	ada.signIn(t)

	// Each recovery is in the history, and shown at the next sign-in until
	// dismissed.
	var entries []struct{ Kind, Who string }
	grace.get(t, "/history", &entries)
	recoveries := 0
	for _, e := range entries {
		if e.Kind == "recovery" && e.Who == "the Lanvoy machine's console" {
			recoveries++
		}
	}
	if recoveries != 2 {
		t.Errorf("the history lists %d recoveries by the console, want 2", recoveries)
	}
	notices := grace.notices(t)
	if len(notices) != 2 || notices[0].Kind != "restored" || notices[1].Kind != "created" {
		t.Fatalf("Grace's notices are %+v, want her access restored, then Ada created", notices)
	}
	grace.dismiss(t, notices[0].ID)
	if left := grace.notices(t); len(left) != 1 {
		t.Errorf("Grace's notices after dismissing one are %+v, want one", left)
	}

	// The same disk in a machine with another TPM reveals no secret: the key
	// stays sealed, Lanvoy does not start, and the record holds the
	// authenticator secret only encrypted.
	original := m.moveDisk(withNewTPM)
	t.Cleanup(func() { m.redefine(original) })
	if _, err := m.try("sudo systemd-creds decrypt --name=data-key /var/lib/lanvoy/data-key.cred - >/dev/null"); err == nil {
		t.Error("another TPM unsealed the data key")
	}
	m.notServing()
	dump := m.run("", "sudo -u postgres pg_dump --data-only lanvoy")
	if strings.Contains(strings.ToLower(dump), hex.EncodeToString(grace.secret)) ||
		strings.Contains(dump, base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(grace.secret)) {
		t.Error("the record holds the authenticator secret in the clear")
	}
	if strings.Contains(dump, "PRIVATE KEY") {
		t.Error("the record holds a certificate's private key in the clear")
	}
	if left, _ := m.try("sudo find /etc/lanvoy /var/lib/lanvoy -name '*.pem'"); left != "" {
		t.Errorf("the disk holds certificate files: %q", left)
	}

	// Without a TPM, Lanvoy does not start, and the package does not install.
	m.moveDisk(withoutTPM)
	if _, err := m.try("test -e /sys/class/tpm/tpm0"); err == nil {
		t.Fatal("the machine still has a TPM")
	}
	m.notServing()

	// Purging deletes the settings, the data, the database and its roles, and
	// gives the screen back to the login prompt.
	m.run("", "sudo apt-get purge -y -q lanvoy")
	if left := m.run("", "ls -d /etc/lanvoy /var/lib/lanvoy 2>/dev/null || true"); left != "" {
		t.Errorf("purging left %q", left)
	}
	left := m.run("", `sudo -u postgres psql -At -c "SELECT (SELECT count(*) FROM pg_database WHERE datname = 'lanvoy') + (SELECT count(*) FROM pg_roles WHERE rolname LIKE 'lanvoy%')"`)
	if left != "0" {
		t.Errorf("purging left %s of the database and its roles", left)
	}
	if command := m.run("", "systemctl show -p ExecStart --value getty@tty1.service"); !strings.Contains(command, "agetty") {
		t.Errorf("after purging, the machine's screen runs %q, want the login prompt", command)
	}

	out, err := m.try("sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -q /var/tmp/lanvoy-first.deb 2>&1")
	if err == nil || !strings.Contains(out, "Lanvoy needs a TPM 2.0") {
		t.Errorf("installing without a TPM: %v\n%s\nwant a refusal that names the TPM", err, out)
	}
	if status, _ := m.try("dpkg-query -W -f '${db:Status-Status}' lanvoy"); status == "installed" {
		t.Error("the refused package is installed")
	}
}

// rebuildNewer repacks the package with a higher version, as the next build
// would carry.
func rebuildNewer(t *testing.T, path string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	if out, err := exec.CommandContext(t.Context(), "dpkg-deb", "--raw-extract", path, root).CombinedOutput(); err != nil {
		t.Fatalf("extract the package: %v %s", err, out)
	}
	if err := os.Chmod(root, 0o755); err != nil { //nolint:gosec // The package root stands for the machine's /.
		t.Fatalf("set the root's mode: %v", err)
	}
	control := filepath.Join(root, "DEBIAN", "control")
	data, err := os.ReadFile(control)
	if err != nil {
		t.Fatalf("read the control file: %v", err)
	}
	var version string
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "Version: "); ok {
			version = v + "+newer"
			data = bytes.Replace(data, []byte(line), []byte("Version: "+version), 1)
		}
	}
	if err := os.WriteFile(control, data, 0o644); err != nil { //nolint:gosec // A control file is public.
		t.Fatalf("write the control file: %v", err)
	}
	newer := filepath.Join(dir, "lanvoy-newer.deb")
	if out, err := exec.CommandContext(t.Context(), "dpkg-deb", "--root-owner-group", "--build", root, newer).CombinedOutput(); err != nil {
		t.Fatalf("build the newer package: %v %s", err, out)
	}
	return newer, version
}

// machine runs commands on lab-2 over SSH, with the lab's key, and changes
// its hardware through libvirt.
type machine struct {
	t *testing.T
}

// domain is lab-2's name in libvirt.
const domain = "lanvoy-lab-2"

// ctx is the test's context, kept alive through the cleanup that restores
// lab-2; the test's timeout still ends everything.
func (m *machine) ctx() context.Context {
	return context.WithoutCancel(m.t.Context())
}

func (m *machine) ssh(args ...string) []string {
	return append([]string{
		"-i", "../.dev/lab_ed25519", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5",
		"-o", "UserKnownHostsFile=../.dev/lab_known_hosts", "-o", "LogLevel=ERROR",
	}, args...)
}

// try runs a command and returns what it printed and whether it failed.
func (m *machine) try(command string) (string, error) {
	cmd := exec.CommandContext(m.ctx(), "ssh", m.ssh("debian@"+lab2, command)...)
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			err = fmt.Errorf("%w: %s", err, exit.Stderr)
		}
	}
	return strings.TrimSpace(string(out)), err
}

// run runs a command, with stdin as its input, and returns what it printed.
func (m *machine) run(stdin, command string) string {
	m.t.Helper()
	cmd := exec.CommandContext(m.ctx(), "ssh", m.ssh("debian@"+lab2, command)...)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		m.t.Fatalf("%s: %v\n%s%s", command, err, out, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// runQuietly runs a command whose failure does not matter, as when cleaning up.
func (m *machine) runQuietly(command string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	_ = exec.CommandContext(ctx, "ssh", m.ssh("debian@"+lab2, command)...).Run()
}

func (m *machine) copy(from, to string) {
	m.t.Helper()
	args := m.ssh(from, "debian@"+lab2+":"+to)
	if out, err := exec.CommandContext(m.ctx(), "scp", args...).CombinedOutput(); err != nil {
		m.t.Fatalf("copy %s: %v %s", from, err, out)
	}
}

// restart restarts the machine and waits until it answers again.
func (m *machine) restart() {
	m.t.Helper()
	boot := m.run("", "cat /proc/sys/kernel/random/boot_id")
	m.runQuietly("sudo systemctl reboot")
	m.waitForBoot(boot)
}

// waitForBoot waits until the machine answers over SSH from a boot other than
// the one given.
func (m *machine) waitForBoot(previous string) {
	m.t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		boot, err := m.try("cat /proc/sys/kernel/random/boot_id")
		if err == nil && boot != previous {
			return
		}
		if time.Now().After(deadline) {
			m.t.Fatalf("lab-2 did not start again within 3 minutes: %v", err)
		}
		time.Sleep(3 * time.Second)
	}
}

// virsh changes lab-2 through libvirt and returns what it printed.
func (m *machine) virsh(args ...string) string {
	m.t.Helper()
	args = append([]string{"--connect", "qemu:///system"}, args...)
	out, err := exec.CommandContext(m.ctx(), "virsh", args...).CombinedOutput()
	if err != nil {
		m.t.Fatalf("virsh %s: %v %s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// tpmDevice is the virtual TPM in lab/machine.xml.
var tpmDevice = regexp.MustCompile(`(?s)\s*<tpm .*?</tpm>`)

// withNewTPM keeps the machine's TPM device, whose state libvirt makes anew.
func withNewTPM(definition string) string { return definition }

// withoutTPM takes the TPM device out of the machine.
func withoutTPM(definition string) string { return tpmDevice.ReplaceAllString(definition, "") }

// moveDisk stops the machine and starts its disk in a machine changed by
// change, always with a new TPM state, as if the disk were moved to another
// machine. It returns the machine's definition from before.
func (m *machine) moveDisk(change func(string) string) string {
	m.t.Helper()
	original := m.virsh("dumpxml", "--inactive", domain)
	m.redefine(change(original))
	return original
}

// redefine stops the machine, forgets its TPM state and firmware variables,
// and starts it again as definition describes.
func (m *machine) redefine(definition string) {
	m.t.Helper()
	boot, _ := m.try("cat /proc/sys/kernel/random/boot_id")
	m.stop()
	m.virsh("undefine", "--nvram", "--tpm", domain)
	dir, err := os.MkdirTemp("", "lanvoy-lab-")
	if err != nil {
		m.t.Fatalf("make a folder: %v", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "machine.xml")
	if err := os.WriteFile(path, []byte(definition), 0o600); err != nil {
		m.t.Fatalf("write the definition: %v", err)
	}
	m.virsh("define", path)
	m.virsh("start", domain)
	m.waitForBoot(boot)
}

// stop shuts the machine down, so what it wrote reaches its disk, and forces
// it off after two minutes.
func (m *machine) stop() {
	m.t.Helper()
	state := func() string { return strings.TrimSpace(m.virsh("domstate", domain)) }
	if state() == "shut off" {
		return
	}
	m.virsh("shutdown", domain)
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		if state() == "shut off" {
			return
		}
	}
	m.virsh("destroy", domain)
}

// notServing checks that Lanvoy's service does not run and nothing answers
// over HTTPS.
func (m *machine) notServing() {
	m.t.Helper()
	time.Sleep(15 * time.Second) // Long enough for the service to start, were it about to.
	if state, _ := m.try("systemctl is-active lanvoy"); state == "active" {
		m.t.Error("Lanvoy runs")
	}
	req, _ := http.NewRequestWithContext(m.ctx(), http.MethodGet, "https://"+lab2+"/api/v1/session", nil)
	if resp, err := client.Do(req); err == nil {
		_ = resp.Body.Close()
		m.t.Errorf("Lanvoy answers over HTTPS with %d", resp.StatusCode)
	}
}

// client speaks HTTPS to lab-2, which serves a development build's
// self-signed certificate.
var client = &http.Client{
	Timeout:   10 * time.Second,
	Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, //nolint:gosec // The lab's self-signed certificate.
}

// waitForHTTPS waits until Lanvoy answers on port 443, as it does before
// anyone signs in.
func waitForHTTPS(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+lab2+"/api/v1/session", nil)
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusUnauthorized {
				return
			}
			err = fmt.Errorf("status %d", resp.StatusCode)
		}
		if time.Now().After(deadline) {
			t.Fatalf("Lanvoy does not answer over HTTPS on %s: %v", lab2, err)
		}
		time.Sleep(time.Second)
	}
}

// waitForScreen waits until the machine's screen shows text.
func (m *machine) waitForScreen(text string) {
	m.t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		// The screen's text, 80 columns to a row, without line breaks.
		screen, err := m.try("sudo cat /dev/vcs1")
		if err == nil && strings.Contains(screen, text) {
			return
		}
		if time.Now().After(deadline) {
			m.t.Fatalf("the machine's screen does not show %q: %v", text, err)
		}
		time.Sleep(2 * time.Second)
	}
}
