package machines

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// connected connects lab-1 and returns its machine.
func (f *fixture) connected(t *testing.T) Machine {
	t.Helper()
	if report := f.connect(t, f.debianKey()); report.State != changes.Succeeded {
		t.Fatalf("connect: %s", report.State)
	}
	m, err := f.machines.machineAt(t.Context(), f.lab1.address)
	if err != nil {
		t.Fatalf("find the machine: %v", err)
	}
	return m
}

func (f *fixture) observeOnce(t *testing.T) {
	t.Helper()
	f.clock.Advance(ReadInterval)
	if err := f.machines.ObserveOnce(t.Context()); err != nil {
		t.Fatalf("observe: %v", err)
	}
	f.machines.pendingWork.Wait()
}

func (f *fixture) machine(t *testing.T, id int64) Machine {
	t.Helper()
	m, err := f.machines.Machine(t.Context(), id)
	if err != nil {
		t.Fatalf("machine: %v", err)
	}
	return m
}

// reachability lists the machine's history of losing and regaining it.
func (f *fixture) reachability(t *testing.T, id int64) []string {
	t.Helper()
	rows, err := f.db.Superuser.Query(t.Context(),
		"SELECT event || ': ' || reason FROM history.machine_reachability WHERE machine_id = $1 ORDER BY id", id)
	if err != nil {
		t.Fatalf("read the history: %v", err)
	}
	defer rows.Close()
	var events []string
	for rows.Next() {
		var e string
		_ = rows.Scan(&e)
		events = append(events, e)
	}
	return events
}

func TestObservingRecordsWhatTheMachineShows(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)

	f.lab1.mu.Lock()
	f.lab1.facts.TimeZone = "Europe/Bucharest"
	f.lab1.facts.Kernel = "6.12.57+deb13-cloud-amd64"
	f.lab1.mu.Unlock()
	f.observeOnce(t)

	got := f.machine(t, m.ID)
	if got.TimeZone != "Europe/Bucharest" || got.Kernel != "6.12.57+deb13-cloud-amd64" {
		t.Errorf("the record holds %s and %s, want what the machine shows now", got.TimeZone, got.Kernel)
	}
	if !got.ReadAt.Equal(f.clock.Now()) || !got.Reachable || got.MissedReads != 0 {
		t.Errorf("read at %s, reachable %t, %d missed; want read now and reachable", got.ReadAt, got.Reachable, got.MissedReads)
	}
}

func TestAMachineIsUnreachableAfterThreeMissedReads(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)
	f.observeOnce(t)
	readAt := f.machine(t, m.ID).ReadAt

	f.lab1.mu.Lock()
	f.lab1.answers = false
	f.lab1.mu.Unlock()
	for missed := 1; missed < MissedReadsAllowed; missed++ {
		f.observeOnce(t)
		if got := f.machine(t, m.ID); !got.Reachable || got.MissedReads != missed {
			t.Fatalf("after %d missed reads: reachable %t, %d missed; want it still reachable", missed, got.Reachable, got.MissedReads)
		}
	}
	f.observeOnce(t)

	got := f.machine(t, m.ID)
	if got.Reachable || !strings.Contains(got.ReadError, "timed out") {
		t.Errorf("after %d missed reads: reachable %t, error %q; want it unreachable, saying why", MissedReadsAllowed, got.Reachable, got.ReadError)
	}
	// It keeps its last known facts, marked with when they were read.
	if !got.ReadAt.Equal(readAt) || got.TimeZone != "Etc/UTC" {
		t.Errorf("the unreachable machine shows %s read at %s, want its last facts from %s", got.TimeZone, got.ReadAt, readAt)
	}
	f.observeOnce(t)
	if events := f.reachability(t, m.ID); len(events) != 1 || !strings.HasPrefix(events[0], "lost: ") {
		t.Errorf("the history holds %q, want one loss", events)
	}

	f.lab1.mu.Lock()
	f.lab1.answers = true
	f.lab1.mu.Unlock()
	f.observeOnce(t)
	if got := f.machine(t, m.ID); !got.Reachable || got.MissedReads != 0 || got.ReadError != "" {
		t.Errorf("after it answered again: reachable %t, %d missed, error %q; want it reachable", got.Reachable, got.MissedReads, got.ReadError)
	}
	if events := f.reachability(t, m.ID); len(events) != 2 || events[1] != "regained: " {
		t.Errorf("the history holds %q, want a loss, then the machine regained", events)
	}
}

func TestAReadThatWorksClearsEarlierMisses(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)

	f.lab1.answers = false
	f.observeOnce(t)
	f.observeOnce(t)
	f.lab1.mu.Lock()
	f.lab1.answers = true
	f.lab1.mu.Unlock()
	f.observeOnce(t)
	f.lab1.mu.Lock()
	f.lab1.answers = false
	f.lab1.mu.Unlock()
	f.observeOnce(t)

	if got := f.machine(t, m.ID); !got.Reachable || got.MissedReads != 1 {
		t.Errorf("reachable %t with %d missed, want misses counted only in a row", got.Reachable, got.MissedReads)
	}
}

func TestAnotherMachineAnsweringCountsAsAMiss(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)

	f.lab1.setHostKey(t)
	f.observeOnce(t)
	if got := f.machine(t, m.ID); got.MissedReads != 1 || !strings.Contains(got.ReadError, "host key changed") {
		t.Errorf("after the host key changed: %d missed, error %q; want a miss saying the host key changed", got.MissedReads, got.ReadError)
	}

	// The same host key, but another system UUID: another machine answers.
	g := newFixture(t)
	n := g.connected(t)
	g.lab1.mu.Lock()
	g.lab1.facts.SystemUUID = newHandle()
	g.lab1.mu.Unlock()
	g.observeOnce(t)
	if got := g.machine(t, n.ID); got.MissedReads != 1 || !strings.Contains(got.ReadError, "another machine answers") {
		t.Errorf("after the system UUID changed: %d missed, error %q; want a miss naming another machine", got.MissedReads, got.ReadError)
	}
}

func TestASlowMachineDelaysNoOther(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	slow := f.connected(t)
	if report := f.connectAt(t, f.lab2.address, f.debianKey()); report.State != changes.Succeeded {
		t.Fatalf("connect lab-2: %s", report.State)
	}
	fast, err := f.machines.machineAt(t.Context(), f.lab2.address)
	if err != nil {
		t.Fatalf("find lab-2: %v", err)
	}
	f.machines.readTimeout = 200 * time.Millisecond
	f.lab1.mu.Lock()
	f.lab1.slow = true
	f.lab1.mu.Unlock()

	began := time.Now()
	f.observeOnce(t)
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("a round with a slow machine took %s, want it bounded by the read timeout", took)
	}
	if got := f.machine(t, slow.ID); got.MissedReads != 1 {
		t.Errorf("the slow machine has %d missed reads, want 1", got.MissedReads)
	}
	if got := f.machine(t, fast.ID); !got.ReadAt.Equal(f.clock.Now()) {
		t.Errorf("the other machine was read at %s, want it read in the same round", got.ReadAt)
	}
}

func TestStoppingLanvoyIsNoMissedRead(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)
	f.lab1.mu.Lock()
	f.lab1.slow = true
	f.lab1.mu.Unlock()

	ctx, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stop()
	if err := f.machines.ObserveOnce(ctx); err != nil {
		t.Errorf("observing while Lanvoy stops returned %v, want no error", err)
	}
	if got := f.machine(t, m.ID); got.MissedReads != 0 {
		t.Errorf("%d missed reads after Lanvoy stopped mid-read, want none", got.MissedReads)
	}
}

func TestObserveReadsAgainAndAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.connected(t)
	f.machines.readInterval = 20 * time.Millisecond

	ctx, stop := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer stop()
	f.machines.Observe(ctx)

	f.lab1.mu.Lock()
	reads := f.lab1.reads
	f.lab1.mu.Unlock()
	if reads < 3 {
		t.Errorf("Observe read the machine %d times in 300 ms at 20 ms intervals, want it to keep reading", reads)
	}
}

func TestObservingReportsEachMachine(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var mu sync.Mutex
	var seen []int64
	f.machines.OnMachine(func(id int64) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, id)
	})
	m := f.connected(t)
	f.observeOnce(t)

	mu.Lock()
	defer mu.Unlock()
	// Recorded when connected, read once, then its updates worked out.
	if len(seen) != 3 || slices.ContainsFunc(seen, func(id int64) bool { return id != m.ID }) {
		t.Errorf("the service reported %v, want machine %d three times", seen, m.ID)
	}
}
