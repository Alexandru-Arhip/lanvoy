//go:build lab

package machines

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// The console sent away from serial by hand, the files it touched kept to
// put back.
const (
	consoleOffByHand  = `sudo sh -c 'mkdir -p /root/lanvoy-lab && for f in /etc/default/grub /etc/default/grub.d/*.cfg; do [ -f "$f" ] && cp -a "$f" /root/lanvoy-lab/; done; sed -i "s/console=ttyS0[^ \"]*//g" /etc/default/grub /etc/default/grub.d/*.cfg; update-grub >/dev/null 2>&1; systemctl stop serial-getty@ttyS0'`
	consoleBackByHand = `sudo sh -c '[ -d /root/lanvoy-lab ] || exit 0; for f in /root/lanvoy-lab/*; do b=$(basename "$f"); if [ "$b" = grub ]; then cp -a "$f" /etc/default/grub; else cp -a "$f" "/etc/default/grub.d/$b"; fi; done; rm -rf /root/lanvoy-lab; update-grub >/dev/null 2>&1; systemctl start serial-getty@ttyS0'`
)

// labSettingsBack takes off every setting of Lanvoy's that the test made.
const labSettingsBack = `sudo sh -c 'rm -f /etc/systemd/timesyncd.conf.d/50-lanvoy.conf /etc/chrony/sources.d/lanvoy.sources /etc/chrony/sources.d/by-hand.sources; [ ! -f /etc/chrony/chrony.conf ] || sed -i -E "s/^#lanvoy# //" /etc/chrony/chrony.conf; systemctl try-restart systemd-timesyncd chrony; if [ -f /etc/default/grub.d/90-lanvoy-console.cfg ]; then rm -f /etc/default/grub.d/90-lanvoy-console.cfg; update-grub >/dev/null 2>&1; fi'`

// TestLabSettings renames the Debian and Ubuntu lab machines, restarts the
// Ubuntu one to find its new name kept, refuses to rename the Proxmox one,
// sets the time servers of all three and gives the distribution's back,
// and sends their console to serial after it was taken off by hand.
func TestLabSettings(t *testing.T) {
	svc, engine, grace, given := labFixture(t)
	ctx := t.Context()
	lab := []struct{ name, address, newName string }{
		{"lab-1", "192.168.150.11", "web-1"},
		{"lab-3", "192.168.150.15", "web-3"},
		{"lab-pve", "192.168.150.14", ""},
	}
	emergency, _ := newSSHKey(t)
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, EmergencyKeysKind, EmergencyKeysParameters{
			Keys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(emergency.PublicKey()))) + " lab-emergency"},
		})
	})
	ids := map[string]int64{}
	var all []int64
	for _, l := range lab {
		m := labConnectOn(t, svc, engine, grace, given, l.address)
		labRun(t, engine, grace, func() (changes.Preview, error) {
			return engine.Preview(ctx, grace, AdoptKind, MachineParameters{Machine: m.ID})
		})
		ids[l.name] = m.ID
		all = append(all, m.ID)
	}
	// Whatever a failed run left, each machine ends as the image made it.
	for _, l := range lab {
		t.Cleanup(func() {
			session, err := (sshconn.Client{}).Dial(context.Background(), l.address, "debian", given.auth(), nil)
			if err == nil {
				_, _ = session.Run(context.Background(), labSettingsBack, nil)
				_ = session.Close()
			}
		})
	}
	byHand := func(address, script string) string {
		t.Helper()
		session, err := (sshconn.Client{}).Dial(context.WithoutCancel(ctx), address, "debian", given.auth(), nil)
		if err != nil {
			t.Fatalf("sign in to %s as debian: %v", address, err)
		}
		defer func() { _ = session.Close() }()
		out, err := session.Run(context.WithoutCancel(ctx), script, nil)
		if err != nil {
			t.Fatalf("%s on %s: %v %s", script, address, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run := func(kind string, params any) changes.Report {
		t.Helper()
		return labRun(t, engine, grace, func() (changes.Preview, error) { return engine.Preview(ctx, grace, kind, params) })
	}
	undo := func(change int64) {
		t.Helper()
		labRun(t, engine, grace, func() (changes.Preview, error) { return engine.Undo(ctx, change, grace) })
	}
	settingsOf := func(name string) *Settings {
		t.Helper()
		m, err := svc.Machine(ctx, ids[name])
		if err != nil || m.Settings == nil {
			t.Fatalf("the settings of %s: %+v, %v", name, m.Settings, err)
		}
		return m.Settings
	}

	// Names: Debian and Ubuntu take a new one and keep it across a restart;
	// Proxmox is refused.
	var renames []int64
	for _, l := range lab[:2] {
		t.Cleanup(func() {
			session, err := (sshconn.Client{}).Dial(context.Background(), l.address, "debian", given.auth(), nil)
			if err == nil {
				_, _ = session.Run(context.Background(), "sudo sed -i 's/\\b"+l.newName+"\\b/"+l.name+"/g' /etc/hosts; sudo hostnamectl set-hostname "+l.name, nil)
				_ = session.Close()
			}
		})
		params, err := svc.RenameParametersFor(ctx, ids[l.name], l.newName)
		if err != nil {
			t.Fatalf("the parameters: %v", err)
		}
		renames = append(renames, run(RenameKind, params).ChangeID)
		if got := byHand(l.address, "hostname; getent hosts $(hostname) >/dev/null && echo resolves"); got != l.newName+"\nresolves" {
			t.Errorf("%s answers %q, want %s, resolving", l.name, got, l.newName)
		}
	}
	before := byHand(lab[1].address, "cat /proc/sys/kernel/random/boot_id")
	session, err := (sshconn.Client{}).Dial(ctx, lab[1].address, "debian", given.auth(), nil)
	if err != nil {
		t.Fatalf("sign in to lab-3: %v", err)
	}
	_, _ = session.Run(ctx, "sudo systemctl reboot", nil)
	_ = session.Close()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		if s, err := (sshconn.Client{}).Dial(ctx, lab[1].address, "debian", given.auth(), nil); err == nil {
			out, err := s.Run(ctx, "cat /proc/sys/kernel/random/boot_id; hostname", nil)
			_ = s.Close()
			if lines := strings.Fields(string(out)); err == nil && len(lines) == 2 && lines[0] != before {
				if lines[1] != "web-3" {
					t.Errorf("after a restart lab-3 is named %s, want web-3", lines[1])
				}
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("lab-3 did not come back within 3 minutes")
		}
		time.Sleep(3 * time.Second)
	}
	if _, err := engine.Preview(ctx, grace, RenameKind, RenameParameters{Machine: ids["lab-pve"], From: "lab-pve", To: "pve-1"}); err == nil || !strings.Contains(err.Error(), "runs Proxmox") {
		t.Errorf("renaming lab-pve: %v", err)
	}
	for _, change := range renames {
		undo(change)
	}
	for _, l := range lab[:2] {
		if got := byHand(l.address, "hostname"); got != l.name {
			t.Errorf("after the undo %s is named %s", l.name, got)
		}
	}

	// Time servers replace the distribution's, then give them back.
	params, err := svc.TimeServersParametersFor(ctx, all, []string{"192.168.150.1"})
	if err != nil {
		t.Fatalf("the parameters: %v", err)
	}
	servers := run(TimeServersKind, params).ChangeID
	for _, l := range lab {
		if got := settingsOf(l.name).TimeServers; !slices.Equal(got, []string{"192.168.150.1"}) {
			t.Errorf("%s uses the time servers %q", l.name, got)
		}
	}
	if got := byHand(lab[0].address, "timedatectl show-timesync --property=SystemNTPServers --value"); got != "192.168.150.1" {
		t.Errorf("timesyncd on lab-1 reports %q", got)
	}
	if got := byHand(lab[2].address, "chronyc -N -c sources | cut -d, -f3 | sort -u"); got != "192.168.150.1" {
		t.Errorf("chrony on lab-pve reports %q", got)
	}
	undo(servers)
	for _, l := range lab {
		if got := settingsOf(l.name); len(got.LanvoyTimeServers) != 0 || len(got.TimeServers) == 0 || slices.Contains(got.TimeServers, "192.168.150.1") {
			t.Errorf("after the undo %s uses %q, with %q from Lanvoy", l.name, got.TimeServers, got.LanvoyTimeServers)
		}
	}

	// The console, taken off serial by hand, is an outside change; Lanvoy
	// sends it back, then takes its part off once the machine's own is back.
	for _, l := range lab {
		t.Cleanup(func() {
			session, err := (sshconn.Client{}).Dial(context.Background(), l.address, "debian", given.auth(), nil)
			if err == nil {
				_, _ = session.Run(context.Background(), consoleBackByHand, nil)
				_ = session.Close()
			}
		})
		byHand(l.address, consoleOffByHand)
	}
	byHand(lab[2].address, "echo server 192.168.150.2 iburst | sudo tee /etc/chrony/sources.d/by-hand.sources >/dev/null")
	t.Cleanup(func() {
		session, err := (sshconn.Client{}).Dial(context.Background(), lab[2].address, "debian", given.auth(), nil)
		if err == nil {
			_, _ = session.Run(context.Background(), "sudo rm -f /etc/chrony/sources.d/by-hand.sources", nil)
			_ = session.Close()
		}
	})
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatalf("observe: %v", err)
	}
	for _, l := range lab {
		var n int
		if err := svc.db.QueryRow(ctx, `
			SELECT count(*) FROM history.outside_changes
			WHERE machine_id = $1 AND fact = 'console' AND after = 'on until the next restart, without a login prompt'`, ids[l.name]).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s records %d outside changes to its console, %v", l.name, n, err)
		}
	}
	var after string
	if err := svc.db.QueryRow(ctx, "SELECT after FROM history.outside_changes WHERE machine_id = $1 AND fact = 'time servers'", ids["lab-pve"]).Scan(&after); err != nil || !strings.Contains(after, "192.168.150.2") {
		t.Errorf("lab-pve records the time servers changed by hand as %q, %v", after, err)
	}
	run(ConsoleKind, ConsoleParameters{Machines: all, On: true})
	for _, l := range lab {
		if got := settingsOf(l.name).Console; !got.On() || !got.Lanvoy {
			t.Errorf("the console of %s reads %q", l.name, got.text())
		}
		if got := byHand(l.address, "sudo grep -m1 -E '^[[:space:]]*linux[[:space:]]' /boot/grub/grub.cfg | grep -o 'console=ttyS0[^ ]*'; systemctl is-active serial-getty@ttyS0"); got != "console=ttyS0,115200\nactive" {
			t.Errorf("%s boots next with %q", l.name, got)
		}
		byHand(l.address, consoleBackByHand)
	}
	run(ConsoleKind, ConsoleParameters{Machines: all, On: false})
	for _, l := range lab {
		if got := settingsOf(l.name).Console; !got.On() || got.Lanvoy {
			t.Errorf("with Lanvoy's part off, the console of %s reads %q, want the machine's own", l.name, got.text())
		}
	}
}
