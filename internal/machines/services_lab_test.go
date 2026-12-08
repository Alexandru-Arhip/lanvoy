//go:build lab

package machines

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// labByHand runs a script as debian on a lab machine, as someone signed in
// there would, outside Lanvoy.
func labByHand(t *testing.T, address, script string, stdin []byte) string {
	t.Helper()
	labKey, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_ed25519"))
	if err != nil {
		t.Fatalf("read the lab's key: %v", err)
	}
	ctx := context.WithoutCancel(t.Context())
	session, err := (sshconn.Client{}).Dial(ctx, address, "debian", sshconn.Auth{PrivateKey: labKey}, nil)
	if err != nil {
		t.Fatalf("sign in as debian at %s: %v", address, err)
	}
	defer func() { _ = session.Close() }()
	out, err := session.Run(ctx, script, stdin)
	if err != nil {
		t.Fatalf("by hand on %s: %s: %v", address, script, err)
	}
	return string(out)
}

func TestLabTheServicesOfDebianUbuntuAndProxmox(t *testing.T) {
	for _, c := range []struct{ name, address string }{
		{"lab-1", labAddress},
		{"lab-3", "192.168.150.15"},
		{"lab-pve", "192.168.150.14"},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, m := labConnectAtWith(t, c.address)
			// Connecting reads them already.
			if m.Services == nil || len(m.Services.Units) == 0 {
				t.Fatalf("%s's services are not read: %+v", c.name, m.Services)
			}
			// Each daemon systemd runs is shown running, and each shown
			// running runs, as read one after the other. A person's own
			// systemd, user@ and their number, is none of the machine's.
			if err := svc.ObserveOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			m, _ = svc.Machine(t.Context(), m.ID)
			running := strings.Fields(labByHand(t, c.address,
				"systemctl list-units --type=service --state=running --no-legend --plain | awk '{print $1}'", nil))
			t.Logf("%s: the system %s, %d services", c.name, m.Services.State, len(m.Services.Units))
			for _, u := range m.Services.Units {
				t.Logf("%s: %s, starts at boot %s", u.Unit, u.State(), u.AtBoot())
			}
			for _, unit := range running {
				if u, ok := m.Services.Unit(unit); !strings.HasPrefix(unit, "user@") && (!ok || u.State() != ServiceRunning) {
					t.Errorf("%s runs %s, which Lanvoy shows as %+v", c.name, unit, u)
				}
			}
			for _, u := range m.Services.Units {
				if strings.HasPrefix(u.Unit, "user@") {
					t.Errorf("Lanvoy shows %s, a person's own service manager, on %s", u.Unit, c.name)
				}
				if u.State() == ServiceRunning && u.Sub == "running" && !slices.Contains(running, u.Unit) {
					t.Errorf("Lanvoy shows %s running on %s, which systemd does not list", u.Unit, c.name)
				}
			}
			// Nothing a cloud image or Proxmox runs at boot is flagged.
			for _, u := range m.Services.Units {
				if message := labFlag(t, svc, serviceFlag(m.ID, u.Unit)); message != "" {
					t.Errorf("%s is flagged: %s", u.Unit, message)
				}
			}
		})
	}
}

// labConnectAtWith connects a lab machine, with its services flagged, and
// returns it as read.
func labConnectAtWith(t *testing.T, address string) (*Service, Machine) {
	t.Helper()
	svc, _, _, m := labConnectAt(t, address)
	svc.UseFlags(flags.New(svc.db))
	m, err := svc.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	return svc, m
}

// labEchoUnit logs a line every 2 seconds, until a file makes it refuse to
// start.
const labEchoUnit = `[Unit]
Description=The lab's echo, which Lanvoy reads and restarts

[Service]
ExecStartPre=/bin/sh -c 'test ! -e /run/lanvoy-lab-echo-broken || { echo "the lab broke me"; exit 1; }'
ExecStart=/bin/sh -c 'while true; do echo "tick $(date +%%s%%N)"; sleep 2; done'

[Install]
WantedBy=multi-user.target
`

// labCrashUnit starts, and dies a second later, which systemd restarts.
const labCrashUnit = `[Unit]
Description=The lab's crash, which dies a second after it starts

[Service]
ExecStart=/bin/sh -c 'echo "up for a second"; sleep 1; exit 3'
Restart=on-failure
RestartSec=1

[Install]
WantedBy=multi-user.target
`

func TestLabAServicesLogsAndRestarts(t *testing.T) {
	svc, engine, grace, m := labConnectAt(t, labAddress)
	svc.UseFlags(flags.New(svc.db))
	ctx := t.Context()
	// A restart changes the machine through its system, which takes it
	// adopted, which takes the company's emergency keys.
	emergency, _ := newSSHKey(t)
	keyLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(emergency.PublicKey()))) + " lab-emergency"
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{keyLine}})
	})
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, AdoptKind, MachineParameters{Machine: m.ID})
	})
	labByHand(t, labAddress, "sudo tee /etc/systemd/system/lanvoy-lab-echo.service >/dev/null", []byte(labEchoUnit))
	labByHand(t, labAddress, "sudo tee /etc/systemd/system/lanvoy-lab-crash.service >/dev/null", []byte(labCrashUnit))
	labByHand(t, labAddress, "sudo systemctl daemon-reload && sudo systemctl enable --now lanvoy-lab-echo.service 2>&1 && sudo systemctl enable lanvoy-lab-crash.service 2>&1", nil)
	t.Cleanup(func() {
		labByHand(t, labAddress, `sudo systemctl disable --now lanvoy-lab-echo.service lanvoy-lab-crash.service 2>&1
sudo rm -f /etc/systemd/system/lanvoy-lab-echo.service /etc/systemd/system/lanvoy-lab-crash.service /run/lanvoy-lab-echo-broken
sudo systemctl daemon-reload
sudo systemctl reset-failed 2>&1 || true`, nil)
	})
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatal(err)
	}
	m, _ = svc.Machine(ctx, m.ID)
	if u, ok := m.Services.Unit("lanvoy-lab-echo.service"); !ok || u.State() != ServiceRunning || u.AtBoot() != "yes" {
		t.Fatalf("the echo, as read: %+v %v", u, ok)
	}

	// Its log: the latest lines, then a new one.
	time.Sleep(3 * time.Second)
	opened := time.Now().UnixNano()
	stream, err := svc.ServiceLogs(ctx, m.ID, "lanvoy-lab-echo.service")
	if err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 300)
	go func() {
		scanner := bufio.NewScanner(stream)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()
	// The latest lines come first, each tick written before the reading
	// opened; then a tick written after it.
	var latest []string
	deadline := time.After(20 * time.Second)
	for live := false; !live; {
		select {
		case line := <-lines:
			latest = append(latest, line)
			_, tick, ok := strings.Cut(line, "tick ")
			n, err := strconv.ParseInt(tick, 10, 64)
			live = ok && err == nil && n > opened
		case <-deadline:
			t.Fatalf("no tick written after the reading opened came within 20 seconds: %q", latest)
		}
	}
	t.Logf("the echo's log, %d lines, ending %q", len(latest), latest[max(0, len(latest)-3):])
	if len(latest) < 2 {
		t.Errorf("the log gave no latest lines before the new one: %q", latest)
	}
	_ = stream.Close()
	// Closing the stream stops journalctl on the machine.
	time.Sleep(time.Second)
	// The bracket keeps the shell running pgrep out of what it counts.
	if left := labByHand(t, labAddress, "pgrep -fc '[j]ournalctl -u lanvoy-lab-echo.service' || true", nil); strings.TrimSpace(left) != "0" {
		t.Errorf("%s journalctl processes follow the echo after the reading closed", strings.TrimSpace(left))
	}

	// A restart, previewed without approval, starts it again.
	pid := func() string {
		return strings.TrimSpace(labByHand(t, labAddress, "systemctl show lanvoy-lab-echo.service -p MainPID --value", nil))
	}
	before := pid()
	params, err := svc.RestartServiceParametersFor(ctx, m.ID, "lanvoy-lab-echo.service")
	if err != nil {
		t.Fatal(err)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) {
		p, err := engine.Preview(ctx, grace, RestartServiceKind, params)
		if err == nil && len(p.ApprovalReasons) != 0 {
			t.Errorf("the restart needs approval: %q", p.ApprovalReasons)
		}
		return p, err
	})
	if after := pid(); after == before || after == "0" {
		t.Errorf("the echo's main process is %s, before %s", after, before)
	}

	// Broken, it fails to start: the step fails with its log, and it is
	// flagged.
	labByHand(t, labAddress, "sudo touch /run/lanvoy-lab-echo-broken", nil)
	p, err := engine.Preview(ctx, grace, RestartServiceKind, params)
	if err != nil {
		t.Fatal(err)
	}
	report, err := engine.Start(ctx, p.ChangeID, grace)
	if err != nil {
		t.Fatal(err)
	}
	reason := report.Steps[0].Reason
	t.Logf("the broken echo's restart: %s", reason)
	if report.State != changes.Failed || !strings.Contains(reason, "restarting it failed") || !strings.Contains(reason, "the lab broke me") {
		t.Errorf("the broken echo's restart: %s %q", report.State, reason)
	}
	if message := labFlag(t, svc, serviceFlag(m.ID, "lanvoy-lab-echo.service")); !strings.Contains(message, "failed") {
		t.Errorf("the broken echo's flag: %q", message)
	}
	// Mended, a retry restarts it, and the flag clears.
	labByHand(t, labAddress, "sudo rm -f /run/lanvoy-lab-echo-broken", nil)
	if retried, err := engine.Retry(ctx, report.ChangeID, grace); err != nil || retried.State != changes.Succeeded {
		t.Fatalf("the retry: %v %+v", err, retried.Steps)
	}
	if message := labFlag(t, svc, serviceFlag(m.ID, "lanvoy-lab-echo.service")); message != "" {
		t.Errorf("the echo stays flagged: %q", message)
	}

	// A daemon that dies a second after it starts fails its restart, which
	// waits 5 seconds.
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatal(err)
	}
	p, err = engine.Preview(ctx, grace, RestartServiceKind, RestartServiceParameters{Machine: m.ID, Unit: "lanvoy-lab-crash.service"})
	if err != nil {
		t.Fatal(err)
	}
	report, err = engine.Start(ctx, p.ChangeID, grace)
	if err != nil {
		t.Fatal(err)
	}
	reason = report.Steps[0].Reason
	t.Logf("the crash's restart: %s", reason)
	if report.State != changes.Failed || !strings.Contains(reason, "up for a second") {
		t.Errorf("the crash's restart: %s %q", report.State, reason)
	}
}
