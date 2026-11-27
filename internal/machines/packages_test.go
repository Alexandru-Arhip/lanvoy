package machines

import (
	"slices"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// packagesOf returns a copy of what a pretend machine has installed, by
// choice or not, and the services running.
func (p *pretendMachine) packagesOf() (map[string]bool, map[string]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	installed, running := map[string]bool{}, map[string]bool{}
	for k, v := range p.installed {
		installed[k] = v
	}
	for k, v := range p.running {
		running[k] = v
	}
	return installed, running
}

func TestAPackageIsInstalledOnTheChosenMachinesAndUndone(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lab1, lab2 := f.bothAdopted(t)
	params, err := f.machines.InstallPackagesParametersFor(t.Context(), []int64{lab1.ID, lab2.ID}, []string{" NGINX ", ""})
	if err != nil {
		t.Fatalf("the parameters: %v", err)
	}
	p, err := f.engine.Preview(t.Context(), f.grace, PackagesKind, params)
	if err != nil || len(p.ApprovalReasons) != 0 || p.Steps[1].Name != "Install nginx on lab-2, with nginx-common" {
		t.Fatalf("the preview: %+v, %q, %v", p.Steps, p.ApprovalReasons, err)
	}
	if report, err := f.engine.Start(t.Context(), p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("install: %s, %v %+v", report.State, err, report.Steps)
	}
	for _, lab := range []*pretendMachine{f.lab1, f.lab2} {
		installed, running := lab.packagesOf()
		if manual, ok := installed["nginx"]; !ok || !manual || installed["nginx-common"] || !running["nginx.service"] {
			t.Errorf("%s has %v, running %v", lab.facts.HostName, installed, running)
		}
	}
	if got := f.machine(t, lab1.ID).Packages; got == nil || !slices.Contains(got.Chosen, Package{Name: "nginx", Origin: "official"}) {
		t.Errorf("lab-1 records the packages %+v", got)
	}
	f.observeOnce(t)
	if got := f.outsideChanges(t, lab1.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own work shows as outside changes: %q", got)
	}

	// Undoing removes what it added, which stops its service: approval.
	undo, err := f.engine.Undo(t.Context(), p.ChangeID, f.grace)
	if err != nil {
		t.Fatalf("preview the undo: %v", err)
	}
	if len(undo.ApprovalReasons) == 0 || undo.Steps[0].Name != "Remove nginx from lab-1, also removing nginx-common" ||
		!slices.Contains(undo.Steps[0].Effects.Stops, "nginx.service on lab-1") ||
		!slices.Contains(undo.Steps[0].Effects.Stops, "the package nginx-common on lab-1") {
		t.Errorf("the undo: %+v, %q", undo.Steps, undo.ApprovalReasons)
	}
}

func TestAPackageThatReplacesAnotherIsUndoneByInstallingItAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lab1, _ := f.adopted(t)
	params, err := f.machines.InstallPackagesParametersFor(t.Context(), []int64{lab1.ID}, []string{"chrony"})
	if err != nil {
		t.Fatalf("the parameters: %v", err)
	}
	if inverse := params.Machines[0].Inverse; !slices.Equal(inverse.Remove, []string{"chrony"}) || !slices.Equal(inverse.Install, []string{"systemd-timesyncd"}) {
		t.Errorf("the inverse is %+v", inverse)
	}
	report := f.run(t, PackagesKind, params)
	if report.State != changes.Succeeded || report.Steps[0].Name != "Install chrony on lab-1, also removing systemd-timesyncd" {
		t.Fatalf("install: %s %+v", report.State, report.Steps)
	}
	f.undo(t, report.ChangeID)
	if installed, running := f.lab1.packagesOf(); !installed["systemd-timesyncd"] || !running["systemd-timesyncd.service"] {
		t.Errorf("after the undo lab-1 has %v, running %v", installed, running)
	}
	if installed, _ := f.lab1.packagesOf(); func() bool { _, ok := installed["chrony"]; return ok }() {
		t.Error("chrony stays after the undo")
	}
}

func TestPackagesLanvoyMustNotChangeAreRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	lab1, _ := f.adopted(t)
	if _, err := f.machines.InstallPackagesParametersFor(t.Context(), []int64{lab1.ID}, []string{"docker-ce"}); err == nil || !strings.Contains(err.Error(), "not official") {
		t.Errorf("a package of another repository: %v", err)
	}
	f.lab1.setTo(func(p *pretendMachine) { p.installed["docker-ce"] = true })
	for _, c := range []struct {
		name    string
		install bool
		pkg     string
		want    string
	}{
		{"an unknown package", true, "nosuch", "no repository of lab-1 has the package nosuch"},
		{"removing a package of another repository", false, "docker-ce", "came to lab-1 from another repository"},
		{"removing what Lanvoy reaches the machine through", false, "openssh-server", "which Lanvoy reaches the machine through"},
		{"removing sudo", false, "sudo", "which Lanvoy reaches the machine through"},
	} {
		var err error
		if c.install {
			_, err = f.machines.InstallPackagesParametersFor(t.Context(), []int64{lab1.ID}, []string{c.pkg})
		} else {
			_, err = f.machines.RemovePackagesParametersFor(t.Context(), []int64{lab1.ID}, []string{c.pkg})
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	if _, err := CheckPackageNames([]string{"a b"}); err == nil {
		t.Error("a name with a space is taken")
	}

	// A failing source stops every package change, with a flag.
	f.lab1.setTo(func(p *pretendMachine) {
		p.sourcesFail = "Failed to fetch https://enterprise.proxmox.com/debian/pve/dists/trixie/InRelease  401  Unauthorized"
	})
	if _, err := f.machines.InstallPackagesParametersFor(t.Context(), []int64{lab1.ID}, []string{"htop"}); err == nil || !strings.Contains(err.Error(), "401  Unauthorized") {
		t.Errorf("with a failing source: %v", err)
	}
	if list := f.flagged(t); len(list) != 1 || !strings.Contains(list[0].Message, "no-subscription repository") {
		t.Errorf("the flags are %+v", list)
	}
	f.lab1.setTo(func(p *pretendMachine) { p.sourcesFail = "" })
	if _, err := f.machines.InstallPackagesParametersFor(t.Context(), []int64{lab1.ID}, []string{"htop"}); err != nil {
		t.Errorf("once the source answers: %v", err)
	}
	if list := f.flagged(t); len(list) != 0 {
		t.Errorf("the flag stays: %+v", list)
	}
}

func TestAPackageInstalledByHandIsAnOutsideChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)
	f.lab1.setTo(func(p *pretendMachine) { p.installed["htop"] = true })
	f.observeOnce(t)
	if got := f.outsideChanges(t, m.ID); !slices.Contains(got, "package htop: none → installed") {
		t.Errorf("the outside changes are %q", got)
	}
}
