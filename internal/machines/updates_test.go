package machines

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// withUpdates gives lab-1 three updates waiting: two security ones, a new
// kernel among them, and one that is not.
func (f *fixture) withUpdates(t *testing.T) Machine {
	t.Helper()
	f.machines.UseFlags(flags.New(f.db.Core))
	f.machines.restartPoll = 10 * time.Millisecond
	f.lab1.setTo(func(p *pretendMachine) {
		p.versions["libssl3t64"], p.versions["nginx"] = "3.5.1-1", "1.26.3-3"
		p.pending = []pretendUpdate{
			{name: "libssl3t64", to: "3.5.1-1+deb13u1", security: true},
			{name: "linux-image-6.12.120", to: "6.12.120-1", security: true},
			{name: "nginx", to: "1.26.3-3+deb13u1"},
		}
	})
	m, _ := f.adopted(t)
	f.observeOnce(t)
	return f.machine(t, m.ID)
}

func TestPendingUpdatesAreReadMarkedAndFlagged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.withUpdates(t)
	if m.Updates == nil || len(m.Updates.Pending) != 3 || m.Updates.SecurityCount() != 2 || !m.Updates.UpdatesItself {
		t.Fatalf("lab-1 records the updates %+v", m.Updates)
	}
	if list := f.flagged(t); len(list) != 1 || list[0].Message != "lab-1 has 2 security updates waiting." {
		t.Errorf("the flags are %+v", list)
	}
	// Nothing moved, so the next read works nothing out again.
	runs := f.lab1.pendingRuns
	f.observeOnce(t)
	if f.lab1.pendingRuns != runs {
		t.Errorf("a read with nothing changed worked out the updates again")
	}
}

func TestSecurityUpdatesAreAppliedThenTheMachineRestarts(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.withUpdates(t)
	boot := f.lab1.facts.BootID
	params, err := f.machines.UpdatesParametersFor(t.Context(), []int64{m.ID}, true, true)
	if err != nil || len(params.Machines[0].Install) != 2 || !params.Machines[0].Kernel {
		t.Fatalf("the parameters: %+v, %v", params, err)
	}
	p, err := f.engine.Preview(t.Context(), f.grace, UpdatesKind, params)
	if err != nil || len(p.ApprovalReasons) == 0 || len(p.Steps) != 2 ||
		p.Steps[0].Name != "Apply 2 security updates on lab-1: libssl3t64, linux-image-6.12.120" ||
		p.Steps[1].Name != "Restart lab-1 and wait until it answers" {
		t.Fatalf("the preview: %+v, %q, %v", p.Steps, p.ApprovalReasons, err)
	}
	if err := f.engine.Approve(t.Context(), p.ChangeID, f.grace, "123456", "the lab"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if report, err := f.engine.Start(t.Context(), p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("apply: %s, %v %+v", report.State, err, report.Steps)
	}
	if f.lab1.versions["libssl3t64"] != "3.5.1-1+deb13u1" || f.lab1.versions["nginx"] != "1.26.3-3" || f.lab1.facts.BootID == boot {
		t.Errorf("lab-1 has %v, booted %t", f.lab1.versions, f.lab1.facts.BootID != boot)
	}
	after := f.machine(t, m.ID)
	if len(after.Updates.Pending) != 1 || after.Updates.SecurityCount() != 0 || after.Updates.RestartNeeded {
		t.Errorf("after the updates lab-1 records %+v", after.Updates)
	}
	if list := f.flagged(t); len(list) != 0 {
		t.Errorf("the flag stays: %+v", list)
	}
	f.observeOnce(t)
	if got := f.outsideChanges(t, m.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own updates and restart show as outside changes: %q", got)
	}
}

func TestAKernelLeftForLaterLeavesARestartNeeded(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.withUpdates(t)
	params, _ := f.machines.UpdatesParametersFor(t.Context(), []int64{m.ID}, false, false)
	if p, err := f.engine.Preview(t.Context(), f.grace, UpdatesKind, params); err != nil || !slices.Contains(p.ApprovalReasons, "step 1 cannot be undone") {
		t.Errorf("the preview needs approval for %q, %v; want it because updates cannot be undone", p.ApprovalReasons, err)
	}
	report := f.run(t, UpdatesKind, params)
	if report.State != changes.Succeeded || len(report.Steps) != 1 ||
		!strings.HasSuffix(report.Steps[0].Name, "; a new kernel needs a restart, left for later") || !strings.HasPrefix(report.Steps[0].Name, "Apply 3 updates on lab-1") {
		t.Fatalf("apply: %s %+v", report.State, report.Steps)
	}
	if after := f.machine(t, m.ID); !after.Updates.RestartNeeded || len(after.Updates.Pending) != 0 {
		t.Errorf("after the updates lab-1 records %+v", after.Updates)
	}
}

func TestAMachineUpdatingItselfIsAnOutsideChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.withUpdates(t)
	f.lab1.setTo(func(p *pretendMachine) {
		p.dpkgLog = append(p.dpkgLog, "2026-11-27 06:30:00|libssl3t64:amd64|3.5.1-1|3.5.1-1+deb13u1")
		p.versions["libssl3t64"] = "3.5.1-1+deb13u1"
		p.pending = p.pending[1:]
		p.dpkgAt++
	})
	f.observeOnce(t)
	if got := f.outsideChanges(t, m.ID); !slices.Contains(got, "updates: libssl3t64 3.5.1-1 → libssl3t64 3.5.1-1+deb13u1") {
		t.Errorf("the outside changes are %q", got)
	}
	if after := f.machine(t, m.ID); len(after.Updates.Pending) != 2 {
		t.Errorf("after the machine updated itself lab-1 records %+v", after.Updates)
	}
}

func TestARestartGoesOneMachineAtATimeAndFailsWhenOneStaysSilent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.machines.restartPoll, f.machines.restartTimeout = 10*time.Millisecond, 200*time.Millisecond
	lab1, lab2 := f.bothAdopted(t)
	boots := []string{f.lab1.facts.BootID, f.lab2.facts.BootID}
	p, err := f.engine.Preview(t.Context(), f.grace, RestartKind, RestartParameters{Machines: []int64{lab1.ID, lab2.ID}})
	if err != nil || len(p.ApprovalReasons) == 0 || len(p.Steps) != 2 || !slices.Contains(p.Steps[1].Effects.Stops, "everything running on lab-2, briefly") {
		t.Fatalf("the preview: %+v, %q, %v", p.Steps, p.ApprovalReasons, err)
	}
	f.run(t, RestartKind, RestartParameters{Machines: []int64{lab1.ID, lab2.ID}})
	if f.lab1.facts.BootID == boots[0] || f.lab2.facts.BootID == boots[1] {
		t.Error("a machine did not restart")
	}

	// lab-1 stays silent after its restart: the change stops before lab-2.
	f.lab1.setTo(func(p *pretendMachine) { p.silentAfter = true })
	boot2 := f.lab2.facts.BootID
	report := f.run(t, RestartKind, RestartParameters{Machines: []int64{lab1.ID, lab2.ID}})
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "did not answer within") || f.lab2.facts.BootID != boot2 {
		t.Errorf("the restart: %s %+v, lab-2 restarted %t", report.State, report.Steps, f.lab2.facts.BootID != boot2)
	}
}
