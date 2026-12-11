//go:build lab

package machines

import (
	"context"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/history"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// TestLabUpdates reads the pending updates of the Debian, Ubuntu and
// Proxmox lab machines, finds one installed by hand, applies the security
// updates on lab-1 and lab-3 with a restart after each, and all of them on
// lab-pve.
func TestLabUpdates(t *testing.T) {
	svc, engine, grace, given := labFixture(t)
	svc.UseFlags(flags.New(svc.db))
	ctx := t.Context()
	lab := []struct{ name, address string }{
		{"lab-1", "192.168.150.11"},
		{"lab-3", "192.168.150.15"},
		{"lab-pve", "192.168.150.14"},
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
	// The machines' own updates wait while the test runs, so they do not
	// take its updates first.
	for _, l := range lab {
		byHand(l.address, "sudo systemctl stop apt-daily-upgrade.timer apt-daily-upgrade.service")
		t.Cleanup(func() {
			session, err := (sshconn.Client{}).Dial(context.Background(), l.address, "debian", given.auth(), nil)
			if err == nil {
				_, _ = session.Run(context.Background(), "sudo systemctl start apt-daily-upgrade.timer", nil)
				_ = session.Close()
			}
		})
	}
	emergency, _ := newSSHKey(t)
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, EmergencyKeysKind, EmergencyKeysParameters{
			Keys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(emergency.PublicKey()))) + " lab-emergency"},
		})
	})
	ids := map[string]int64{}
	for _, l := range lab {
		m := labConnectOn(t, svc, engine, grace, given, l.address)
		labRun(t, engine, grace, func() (changes.Preview, error) {
			return engine.Preview(ctx, grace, AdoptKind, MachineParameters{Machine: m.ID})
		})
		ids[l.name] = m.ID
	}
	machine := func(name string) Machine {
		t.Helper()
		m, err := svc.Machine(ctx, ids[name])
		if err != nil || m.Updates == nil {
			t.Fatalf("%s: %+v, %v", name, m.Updates, err)
		}
		return m
	}

	// A read works out the updates waiting, marks the security ones and
	// flags the machines that have them.
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatalf("observe: %v", err)
	}
	svc.pendingWork.Wait()
	for _, name := range []string{"lab-1", "lab-3"} {
		u := machine(name).Updates
		t.Logf("%s: %d waiting, %d security, updates itself %t", name, len(u.Pending), u.SecurityCount(), u.UpdatesItself)
		if u.SecurityCount() == 0 || !u.UpdatesItself || u.Error != "" {
			t.Errorf("%s records %+v", name, u)
		}
	}
	// lab-pve may have some too, from packages published after its disk was
	// built.
	securityFlagged := func(name string) func(flags.Flag) bool {
		return func(f flags.Flag) bool {
			return strings.HasPrefix(f.Message, name+" has ") && strings.Contains(f.Message, "security update")
		}
	}
	list, _ := flags.New(svc.db).List(ctx)
	for _, name := range []string{"lab-1", "lab-3"} {
		if !slices.ContainsFunc(list, securityFlagged(name)) {
			t.Errorf("no flag for %s's security updates in %+v", name, list)
		}
	}

	// One installed by hand is an outside change: the first that upgrades a
	// package the machine has, since a new kernel comes as a package new to
	// it, which apt-get does not install as an upgrade.
	pending := machine("lab-1").Updates.Pending
	at := slices.IndexFunc(pending, func(u Update) bool { return u.From != "" })
	if at < 0 {
		t.Fatalf("no update on lab-1 upgrades a package it has: %+v", pending)
	}
	first := pending[at]
	byHand(lab[0].address, "sudo DEBIAN_FRONTEND=noninteractive apt-get -q -y install --only-upgrade "+first.Name+" >/dev/null")
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatalf("observe: %v", err)
	}
	svc.pendingWork.Wait()
	entries, _ := history.List(ctx, svc.db, history.Filter{Thing: history.Thing{Kind: history.MachineThing, ID: ids["lab-1"]}})
	if !slices.ContainsFunc(entries, func(e history.Entry) bool {
		return e.Kind == history.OutsideChange && strings.HasPrefix(e.Summary, "updates: ") && strings.Contains(e.Summary, first.Name+" "+first.To)
	}) {
		t.Errorf("no outside change for %s updated by hand", first.Name)
	}

	// The security updates on lab-1 and lab-3, each restarted after its own;
	// lab-3's kernel needs it.
	boots := map[string]string{"lab-1": machine("lab-1").BootID, "lab-3": machine("lab-3").BootID}
	chosen := func(name string) []Package {
		t.Helper()
		facts, err := svc.readNow(ctx, machine(name))
		if err != nil || facts.Packages == nil {
			t.Fatalf("read the packages of %s: %v", name, err)
		}
		return facts.Packages.Chosen
	}
	chosenBefore := chosen("lab-3")
	params, err := svc.UpdatesParametersFor(ctx, []int64{ids["lab-1"], ids["lab-3"]}, true, true)
	if err != nil {
		t.Fatalf("the parameters: %v", err)
	}
	report := labRun(t, engine, grace, func() (changes.Preview, error) { return engine.Preview(ctx, grace, UpdatesKind, params) })
	if n := len(report.Steps); n != 4 {
		t.Errorf("the updates took %d steps, want 4", n)
	}
	for _, name := range []string{"lab-1", "lab-3"} {
		m := machine(name)
		if m.Updates.SecurityCount() != 0 || m.Updates.RestartNeeded || m.BootID == boots[name] {
			t.Errorf("after the updates %s records %+v, restarted %t", name, m.Updates, m.BootID != boots[name])
		}
	}
	if after := chosen("lab-3"); !slices.Equal(after, chosenBefore) {
		t.Errorf("the updates changed the packages installed by choice on lab-3: %d before, %d after", len(chosenBefore), len(after))
	}
	if got := byHand(lab[1].address, "uname -r; ls /boot/vmlinuz-* | sed 's|/boot/vmlinuz-||' | sort -V | tail -n 1"); len(strings.Fields(got)) != 2 || strings.Fields(got)[0] != strings.Fields(got)[1] {
		t.Errorf("lab-3 runs %q, want its newest kernel", got)
	}
	list, _ = flags.New(svc.db).List(ctx)
	for _, name := range []string{"lab-1", "lab-3"} {
		if slices.ContainsFunc(list, securityFlagged(name)) {
			t.Errorf("%s's security flag stays: %+v", name, list)
		}
	}

	// Every update on lab-pve, without a restart.
	params, err = svc.UpdatesParametersFor(ctx, []int64{ids["lab-pve"]}, false, false)
	if err != nil {
		t.Fatalf("the parameters: %v", err)
	}
	if len(params.Machines[0].Install) > 0 {
		labRun(t, engine, grace, func() (changes.Preview, error) { return engine.Preview(ctx, grace, UpdatesKind, params) })
	}
	if u := machine("lab-pve").Updates; slices.ContainsFunc(u.Pending, func(p Update) bool { return p.Official }) {
		t.Errorf("after the updates lab-pve still has %+v", u.Pending)
	}
	if list, _ := flags.New(svc.db).List(ctx); slices.ContainsFunc(list, func(f flags.Flag) bool { return strings.Contains(f.Message, "security update") }) {
		t.Errorf("a security flag stays: %+v", list)
	}

	// Lanvoy's own updates and restarts are no outside changes.
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatalf("observe: %v", err)
	}
	svc.pendingWork.Wait()
	for _, name := range []string{"lab-1", "lab-3", "lab-pve"} {
		var n int
		if err := svc.db.QueryRow(ctx, `
			SELECT count(*) FROM history.outside_changes
			WHERE machine_id = $1 AND fact IN ('updates', 'restart', 'kernel') AND recorded_at > now() - interval '30 minutes'
			  AND NOT (fact = 'updates' AND after LIKE $2)`, ids[name], "%"+first.Name+" "+first.To+"%").Scan(&n); err != nil || n != 0 {
			t.Errorf("%s records %d outside changes from Lanvoy's own updates, %v", name, n, err)
		}
	}
}
