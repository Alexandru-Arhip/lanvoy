//go:build lab

// Package packaging holds the lab test of Lanvoy's Debian package; the
// package itself is built by build.sh. See CONTRIBUTING.md.
package packaging

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

// lab2 is the lab machine the package is installed on; the connector's lab
// tests use lab-1.
const lab2 = "192.168.150.12"

const (
	adminName     = "Grace Example"
	adminUsername = "grace"
	adminPassword = "correct horse battery"
)

// TestLabPackage installs the package on a fresh Debian 13 machine with a TPM,
// signs in over HTTPS, restarts the machine, upgrades the package, moves its
// disk to a machine with another TPM and then to one without, and purges it.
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

	// Installing gives a Lanvoy that answers over HTTPS, as its own user, with
	// its data key sealed to the TPM and nowhere in the clear.
	m.run("", "sudo apt-get update -q && sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -q /var/tmp/lanvoy-first.deb")
	waitForHTTPS(t)
	if user := m.run("", "ps -o user= -C lanvoy"); strings.TrimSpace(user) != "lanvoy" {
		t.Errorf("the service runs as %q, want lanvoy", user)
	}
	if files := m.run("", "sudo ls /var/lib/lanvoy"); files != "data-key.cred" {
		t.Errorf("/var/lib/lanvoy holds %q, want only the sealed key", files)
	}
	a := createAdmin(t, m)
	a.signIn(t)

	// The TPM unseals the key after a restart.
	m.restart()
	waitForHTTPS(t)
	a.signIn(t)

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
	a.signIn(t)

	// The same disk in a machine with another TPM reveals no secret: the key
	// stays sealed, Lanvoy does not start, and the record holds the
	// authenticator secret only encrypted.
	original := m.moveDisk(withNewTPM)
	t.Cleanup(func() { m.redefine(original) })
	if _, err := m.try("sudo systemd-creds decrypt --name=data-key /var/lib/lanvoy/data-key.cred - >/dev/null"); err == nil {
		t.Error("another TPM unsealed the data key")
	}
	m.refusesToStart()
	dump := m.run("", "sudo -u postgres pg_dump --data-only lanvoy")
	if strings.Contains(strings.ToLower(dump), hex.EncodeToString(a.secret)) ||
		strings.Contains(dump, base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(a.secret)) {
		t.Error("the record holds the authenticator secret in the clear")
	}

	// Without a TPM, Lanvoy does not start, and the package does not install.
	m.moveDisk(withoutTPM)
	if _, err := m.try("test -e /sys/class/tpm/tpm0"); err == nil {
		t.Fatal("the machine still has a TPM")
	}
	m.refusesToStart()

	// Purging deletes the settings, the data, the database and its roles.
	m.run("", "sudo apt-get purge -y -q lanvoy")
	if left := m.run("", "ls -d /etc/lanvoy /var/lib/lanvoy 2>/dev/null || true"); left != "" {
		t.Errorf("purging left %q", left)
	}
	left := m.run("", `sudo -u postgres psql -At -c "SELECT (SELECT count(*) FROM pg_database WHERE datname = 'lanvoy') + (SELECT count(*) FROM pg_roles WHERE rolname LIKE 'lanvoy%')"`)
	if left != "0" {
		t.Errorf("purging left %s of the database and its roles", left)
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

// refusesToStart checks that Lanvoy's service does not run and nothing
// answers over HTTPS.
func (m *machine) refusesToStart() {
	m.t.Helper()
	time.Sleep(15 * time.Second) // Long enough for the service to start, were it able.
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

// admin is the first admin, and the last time step whose code was used.
type admin struct {
	secret   []byte
	lastStep int64
}

// code returns a code no one used yet, waiting for the next step if needed.
func (a *admin) code() string {
	for totp.Step(time.Now()) <= a.lastStep {
		time.Sleep(time.Second)
	}
	a.lastStep = totp.Step(time.Now())
	return totp.Code(a.secret, a.lastStep)
}

// createAdmin creates the first admin as the machine's command line does.
func createAdmin(t *testing.T, m *machine) *admin {
	t.Helper()
	// The command needs the data key, which only systemd unseals.
	cmd := exec.CommandContext(t.Context(), "ssh", m.ssh("debian@"+lab2, "sudo systemd-run --pipe --wait --quiet --collect "+
		"--property=User=lanvoy --property=LoadCredentialEncrypted=data-key:/var/lib/lanvoy/data-key.cred lanvoy create-admin")...)
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start create-admin: %v", err)
	}
	_, _ = fmt.Fprintf(stdin, "%s\n%s\n%s\n%s\n", adminName, adminUsername, adminPassword, adminPassword)

	a := &admin{}
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		link, err := url.Parse(strings.TrimSpace(lines.Text()))
		if err != nil || link.Scheme != "otpauth" {
			continue
		}
		a.secret, err = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(link.Query().Get("secret"))
		if err != nil {
			t.Fatalf("read the secret: %v", err)
		}
		_, _ = fmt.Fprintf(stdin, "%s\n", a.code())
		_ = stdin.Close()
	}
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil || a.secret == nil {
		t.Fatalf("create-admin: %v\n%s", err, stderr.String())
	}
	return a
}

// signIn signs in over HTTPS as Lanvoy's own pages do.
func (a *admin) signIn(t *testing.T) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": adminUsername, "password": adminPassword, "code": a.code()})
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+lab2+"/api/v1/session", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://"+lab2)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("sign in: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		out, _ := io.ReadAll(resp.Body)
		t.Fatalf("sign in: %d %s", resp.StatusCode, out)
	}
}
