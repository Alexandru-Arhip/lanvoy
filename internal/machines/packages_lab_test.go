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
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// otherRepository makes a repository of the lab's own on the machine, with
// one package, which no distribution's key signs.
const otherRepository = `sudo sh -c 'set -e
mkdir -p /srv/lanvoy-lab-repo/pkg/DEBIAN
printf "Package: lanvoy-lab-other\nVersion: 1.0\nArchitecture: all\nMaintainer: Lanvoy lab <lab@lanvoy.invalid>\nDescription: A package from another repository\n" > /srv/lanvoy-lab-repo/pkg/DEBIAN/control
dpkg-deb --build /srv/lanvoy-lab-repo/pkg /srv/lanvoy-lab-repo/lanvoy-lab-other_1.0_all.deb >/dev/null
cd /srv/lanvoy-lab-repo && apt-ftparchive packages . > Packages
echo "deb [trusted=yes] file:/srv/lanvoy-lab-repo ./" > /etc/apt/sources.list.d/lanvoy-lab-other.list
apt-get -q update >/dev/null'`

// labPackagesBack takes away what the test installed and the repository it
// made, whatever a failed run left: each package apart, since a machine
// knows only some of them.
const labPackagesBack = `sudo sh -c 'export DEBIAN_FRONTEND=noninteractive
for p in nginx nginx-common htop lanvoy-lab-other; do
  dpkg-query -W "$p" >/dev/null 2>&1 && apt-get -q -y purge "$p" >/dev/null 2>&1
done
rm -rf /srv/lanvoy-lab-repo /etc/apt/sources.list.d/lanvoy-lab-other.list /etc/apt/sources.list.d/lanvoy-lab-unreachable.list
for f in /etc/apt/sources.list.d/*enterprise*.sources; do [ -f "$f" ] || continue; grep -q "^Enabled:" "$f" || printf "Enabled: no\n" >> "$f"; done
apt-get -q update >/dev/null 2>&1; true'`

// timesyncdBack gives lab-1 systemd-timesyncd back, if chrony replaced it.
const timesyncdBack = `sudo sh -c 'export DEBIAN_FRONTEND=noninteractive
if dpkg-query -W -f "\${db:Status-Abbrev}" chrony 2>/dev/null | grep -q "^ii"; then apt-get -q -y install systemd-timesyncd chrony- >/dev/null 2>&1; fi; true'`

// TestLabPackages installs and removes packages on the Debian, Ubuntu and
// Proxmox lab machines, undoes a removal and a package that replaces
// another, finds a package installed by hand, refuses a package from
// another repository, and refuses every change while a Proxmox enterprise
// repository refuses the machine.
func TestLabPackages(t *testing.T) {
	svc, engine, grace, given := labFixture(t)
	svc.UseFlags(flags.New(svc.db))
	ctx := t.Context()
	lab := []struct{ name, address string }{
		{"lab-1", "192.168.150.11"},
		{"lab-3", "192.168.150.15"},
		{"lab-pve", "192.168.150.14"},
	}
	back := func(address, script string) {
		session, err := (sshconn.Client{}).Dial(context.Background(), address, "debian", given.auth(), nil)
		if err == nil {
			_, _ = session.Run(context.Background(), script, nil)
			_ = session.Close()
		}
	}
	// Each machine starts and ends as the lab made it; lab-1 keeps
	// systemd-timesyncd, which chrony replaces there.
	for _, l := range lab {
		back(l.address, labPackagesBack)
		t.Cleanup(func() { back(l.address, labPackagesBack) })
	}
	t.Cleanup(func() { back(lab[0].address, timesyncdBack) })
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
	run := func(params PackagesParameters, err error) changes.Report {
		t.Helper()
		if err != nil {
			t.Fatalf("the parameters: %v", err)
		}
		return labRun(t, engine, grace, func() (changes.Preview, error) { return engine.Preview(ctx, grace, PackagesKind, params) })
	}
	state := func(address, pkg string) string {
		t.Helper()
		return byHand(address, "dpkg-query -W -f '${db:Status-Abbrev}' "+pkg+" 2>/dev/null; true")
	}

	if m, _ := svc.Machine(ctx, ids["lab-pve"]); m.Packages == nil || !slices.Equal(m.Packages.Proxmox, []string{"pbs-no-subscription", "pve-no-subscription"}) {
		t.Errorf("lab-pve uses the Proxmox repositories %+v", m.Packages)
	}

	// nginx on all three, its service running; removed with its service
	// stopping, configuration kept; then the removal undone.
	params, err := svc.InstallPackagesParametersFor(ctx, all, []string{"nginx"})
	installed := run(params, err)
	if len(installed.Steps) != 3 {
		t.Errorf("installing took %d steps, want 3", len(installed.Steps))
	}
	for _, l := range lab {
		if got := byHand(l.address, "systemctl is-active nginx"); got != "active" {
			t.Errorf("nginx on %s is %s", l.name, got)
		}
	}
	params, err = svc.RemovePackagesParametersFor(ctx, all, []string{"nginx"})
	p, perr := engine.Preview(ctx, grace, PackagesKind, params)
	if err != nil || perr != nil || len(p.ApprovalReasons) == 0 || !slices.Contains(p.Steps[0].Effects.Stops, "nginx.service on lab-1") {
		t.Fatalf("the removal's preview: %+v, %q, %v %v", p.Steps, p.ApprovalReasons, err, perr)
	}
	removed := run(params, err)
	for _, l := range lab {
		if got := state(l.address, "nginx-common"); got != "rc" {
			t.Errorf("after the removal nginx-common on %s is %q, want removed with its configuration kept", l.name, got)
		}
	}
	labRun(t, engine, grace, func() (changes.Preview, error) { return engine.Undo(ctx, removed.ChangeID, grace) })
	for _, l := range lab {
		if got := byHand(l.address, "systemctl is-active nginx"); got != "active" {
			t.Errorf("after the undo nginx on %s is %s", l.name, got)
		}
	}

	// chrony replaces systemd-timesyncd on lab-1; undoing gives it back.
	params, err = svc.InstallPackagesParametersFor(ctx, []int64{ids["lab-1"]}, []string{"chrony"})
	chrony := run(params, err)
	if got := chrony.Steps[0].Name; got != "Install chrony on lab-1, also removing systemd-timesyncd" {
		t.Errorf("the step reads %q", got)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) { return engine.Undo(ctx, chrony.ChangeID, grace) })
	if got := byHand(lab[0].address, "systemctl is-active systemd-timesyncd; dpkg-query -W -f '${db:Status-Abbrev}' chrony 2>/dev/null; true"); !strings.HasPrefix(got, "active") || strings.Contains(got, "ii") {
		t.Errorf("after the undo lab-1 answers %q, want timesyncd active and chrony gone", got)
	}

	// A package installed by hand is an outside change.
	byHand(lab[1].address, "sudo DEBIAN_FRONTEND=noninteractive apt-get -q -y install htop >/dev/null")
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatalf("observe: %v", err)
	}
	var n int
	if err := svc.db.QueryRow(ctx, "SELECT count(*) FROM history.outside_changes WHERE machine_id = $1 AND fact = 'package htop' AND after = 'installed'", ids["lab-3"]).Scan(&n); err != nil || n != 1 {
		t.Errorf("lab-3 records %d outside changes for htop, %v", n, err)
	}

	// A package from another repository is not installed, nor removed once
	// installed by hand.
	byHand(lab[0].address, otherRepository)
	if _, err := svc.InstallPackagesParametersFor(ctx, []int64{ids["lab-1"]}, []string{"lanvoy-lab-other"}); err == nil || !strings.Contains(err.Error(), "not official") {
		t.Errorf("installing from another repository: %v", err)
	}
	byHand(lab[0].address, "sudo DEBIAN_FRONTEND=noninteractive apt-get -q -y install lanvoy-lab-other >/dev/null")
	if facts, err := svc.readNow(ctx, Machine{ID: ids["lab-1"], Address: lab[0].address}); err != nil || facts.Packages == nil ||
		!slices.Contains(facts.Packages.Chosen, Package{Name: "lanvoy-lab-other", Origin: "other"}) {
		t.Errorf("lab-1 reads lanvoy-lab-other as %+v, %v", facts.Packages, err)
	}
	if _, err := svc.RemovePackagesParametersFor(ctx, []int64{ids["lab-1"]}, []string{"lanvoy-lab-other"}); err == nil || !strings.Contains(err.Error(), "from another repository") {
		t.Errorf("removing a package of another repository: %v", err)
	}

	// A source that does not answer stops every package change too, though
	// apt only warns of it.
	byHand(lab[1].address, `echo "deb [trusted=yes] http://192.168.150.1:9/ ./" | sudo tee /etc/apt/sources.list.d/lanvoy-lab-unreachable.list >/dev/null`)
	if _, err := svc.InstallPackagesParametersFor(ctx, []int64{ids["lab-3"]}, []string{"htop"}); err == nil || !strings.Contains(err.Error(), "192.168.150.1:9") {
		t.Errorf("with a source that does not answer: %v", err)
	}
	byHand(lab[1].address, "sudo rm -f /etc/apt/sources.list.d/lanvoy-lab-unreachable.list")

	// An enterprise repository that refuses lab-pve stops every package
	// change there, with a flag; once it is off, changes go ahead.
	byHand(lab[2].address, "sudo sed -i '/^Enabled: no$/d' /etc/apt/sources.list.d/pve-enterprise.sources")
	if _, err := svc.InstallPackagesParametersFor(ctx, []int64{ids["lab-pve"]}, []string{"htop"}); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("with the enterprise repository on: %v", err)
	}
	if list, _ := flags.New(svc.db).List(ctx); !slices.ContainsFunc(list, func(f flags.Flag) bool { return strings.Contains(f.Message, "lab-pve cannot fetch its package lists") }) {
		t.Errorf("the flags are %+v", list)
	}
	byHand(lab[2].address, `sudo sh -c 'printf "Enabled: no\n" >> /etc/apt/sources.list.d/pve-enterprise.sources'`)
	if _, err := svc.InstallPackagesParametersFor(ctx, []int64{ids["lab-pve"]}, []string{"htop"}); err != nil {
		t.Errorf("with the enterprise repository off: %v", err)
	}
	if list, _ := flags.New(svc.db).List(ctx); slices.ContainsFunc(list, func(f flags.Flag) bool { return strings.Contains(f.Message, "lab-pve") }) {
		t.Errorf("lab-pve's flag stays: %+v", list)
	}
}
