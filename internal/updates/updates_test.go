package updates

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/backups"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

func TestAFixKeepsTheMajorAndMinorVersion(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ installed, candidate, kind string }{
		{"0.1.0~dev.20261126.abc1234", "0.1.1", Fix},
		{"0.1.1", "0.1.2", Fix},
		{"1:0.4.2-1", "1:0.4.3-1", Fix},
		{"0.1.1", "0.2.0", Feature},
		{"0.9.4", "1.0.0", Feature},
		{"garbled", "0.1.1", Feature},
	} {
		if got := KindOf(c.installed, c.candidate); got != c.kind {
			t.Errorf("%s → %s is a %s, want a %s", c.installed, c.candidate, got, c.kind)
		}
	}
}

func TestTheWindowOpensOnItsDaysForTwoHours(t *testing.T) {
	t.Parallel()
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	daily := Window{Days: 127, StartHour: 3}
	for when, want := range map[string]bool{
		"2026-11-26T02:59:00Z": false,
		"2026-11-26T03:00:00Z": true,
		"2026-11-26T04:59:00Z": true,
		"2026-11-26T05:00:00Z": false,
	} {
		if got := daily.Contains(at(when)); got != want {
			t.Errorf("daily at 03:00, %s: %t, want %t", when, got, want)
		}
	}
	// Mondays only, from 23:00 into Tuesday.
	monday := Window{Days: 1, StartHour: 23}
	for when, want := range map[string]bool{
		"2026-11-23T23:30:00Z": true,  // A Monday.
		"2026-11-24T00:30:00Z": true,  // Tuesday, still Monday's window.
		"2026-11-24T23:30:00Z": false, // Tuesday's own: closed.
	} {
		if got := monday.Contains(at(when)); got != want {
			t.Errorf("Mondays at 23:00, %s: %t, want %t", when, got, want)
		}
	}
	if err := (Window{Days: 0, StartHour: 3}).Validate(); err == nil {
		t.Error("a window that never opens was accepted")
	}
	if got := daily.String(); got != "every day, from 03:00 to 05:00 UTC" {
		t.Errorf("the window reads %q", got)
	}
}

// helper stands in for the root helper: it answers checks as told, and
// records the updates it is asked for.
type helper struct {
	mu      sync.Mutex
	check   Reply
	updates []Request
}

func (h *helper) serve(t *testing.T, socket string) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadBytes('\n')
			var req Request
			_ = json.Unmarshal(line, &req)
			h.mu.Lock()
			reply := h.check
			if req.Action == "update" || req.Action == "delete-snapshots" {
				h.updates = append(h.updates, req)
				reply = Reply{Done: true}
			}
			h.mu.Unlock()
			out, _ := json.Marshal(reply)
			_, _ = conn.Write(append(out, '\n'))
			_ = conn.Close()
		}
	}()
}

func (h *helper) asked() []Request {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Request(nil), h.updates...)
}

// backerUpper stands in for backups: it fails as told, and, when wait is
// set, holds each backup until wait closes.
type backerUpper struct {
	err  error
	wait chan struct{}
}

func (b *backerUpper) BackUp(context.Context, int64) (backups.Entry, error) {
	if b.wait != nil {
		<-b.wait
	}
	return backups.Entry{}, b.err
}

type fixture struct {
	db     *recordtest.DB
	s      *Service
	flags  *flags.Service
	helper *helper
	backup *backerUpper
	dir    string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := recordtest.New(t)
	dir := t.TempDir()
	f := &fixture{db: db, flags: flags.New(db.Core), helper: &helper{}, backup: &backerUpper{}, dir: dir}
	f.helper.serve(t, filepath.Join(dir, "update.sock"))
	f.s = New(db.Core, f.backup, f.flags, Options{
		Helper: filepath.Join(dir, "update.sock"), Marker: filepath.Join(dir, "updating"), Outcomes: filepath.Join(dir, "outcomes"),
	})
	f.s.UseEngine(changes.New(db.Core, nil, f.s.Kinds()))
	return f
}

// at sets the clock, and the window open or closed around it.
func (f *fixture) at(t *testing.T, open bool) {
	t.Helper()
	now := time.Date(2026, 11, 26, 10, 30, 0, 0, time.UTC)
	f.s.now = func() time.Time { return now }
	start := 10
	if !open {
		start = 14
	}
	if _, err := f.db.Core.Exec(t.Context(), "UPDATE facts.update_window SET days = 127, start_hour = $1", start); err != nil {
		t.Fatalf("set the window: %v", err)
	}
}

func (f *fixture) flag(t *testing.T) string {
	t.Helper()
	list, _ := f.flags.List(t.Context())
	for _, fl := range list {
		if fl.Subject == FlagSubject {
			return fl.Message
		}
	}
	return ""
}

func (f *fixture) history(t *testing.T) []string {
	t.Helper()
	entries, err := f.s.Recent(t.Context(), 10)
	if err != nil {
		t.Fatalf("recent: %v", err)
	}
	var list []string
	for _, e := range entries {
		list = append(list, e.Kind+" "+e.From+" → "+e.To+": "+e.Outcome)
	}
	return list
}

// waitForUpdate waits for the helper to be asked for one update.
func (f *fixture) waitForUpdate(t *testing.T) Request {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if asked := f.helper.asked(); len(asked) > 0 {
			return asked[0]
		}
	}
	t.Fatal("the helper was not asked to update")
	return Request{}
}

func TestAFixInstallsItselfOnlyWithinTheWindow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.helper.check = Reply{Installed: "0.1.0", Candidate: "0.1.1"}

	f.at(t, false)
	st, err := f.s.Check(t.Context(), t.Context())
	if err != nil || st.Kind != Fix || st.Newest != "0.1.1" {
		t.Fatalf("the state is %+v, %v; want a fix to 0.1.1", st, err)
	}
	time.Sleep(50 * time.Millisecond)
	if asked := f.helper.asked(); len(asked) != 0 || f.flag(t) != "" {
		t.Errorf("outside the window: asked %+v, flag %q; want neither", asked, f.flag(t))
	}

	f.at(t, true)
	if _, err := f.s.Check(t.Context(), t.Context()); err != nil {
		t.Fatalf("check: %v", err)
	}
	if req := f.waitForUpdate(t); req.From != "0.1.0" || req.To != "0.1.1" || req.Kind != Fix || req.StartedBy != 0 {
		t.Errorf("the helper was asked %+v", req)
	}
}

func TestNoUpdateStartsWithoutABackupOrWhileAChangeRuns(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.helper.check = Reply{Installed: "0.1.0", Candidate: "0.1.1"}
	f.at(t, true)
	f.backup.err = errors.New("no backup destination is set")
	if _, err := f.s.Check(t.Context(), t.Context()); err != nil {
		t.Fatalf("check: %v", err)
	}
	for deadline := time.Now().Add(5 * time.Second); f.flag(t) == "" && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
	}
	if got := f.flag(t); !strings.Contains(got, "the backup before it failed") {
		t.Errorf("the flag is %q, want the backup's failure", got)
	}
	if asked := f.helper.asked(); len(asked) != 0 {
		t.Errorf("the helper was asked %+v without a backup", asked)
	}

	// A change that runs holds the engine's locks: the update waits.
	f.backup.err = nil
	if _, err := f.db.Superuser.Exec(t.Context(), `
		INSERT INTO accounts.people (id, name) OVERRIDING SYSTEM VALUE VALUES (1, 'Grace Example');
		INSERT INTO history.changes (id, requested_by, action, parameters, targets, access) OVERRIDING SYSTEM VALUE
			VALUES (1, 1, 'fake', '{}', '{lab-1}', false);
		INSERT INTO history.change_runs (change_id, attempt, started_by) VALUES (1, 1, 1);
		INSERT INTO engine.locks (target, change_id, attempt) VALUES ('lab-1', 1, 1)`); err != nil {
		t.Fatalf("hold a lock: %v", err)
	}
	if _, err := f.s.Check(t.Context(), t.Context()); err != nil {
		t.Fatalf("check: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if asked := f.helper.asked(); len(asked) != 0 {
		t.Errorf("the helper was asked %+v while a change ran", asked)
	}
}

func TestARefusedRepositoryAndAFeatureUpdateAreFlagged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.at(t, true)
	f.helper.check = Reply{Installed: "0.1.1", Refused: "the signature is not trusted"}
	for range 2 {
		if _, err := f.s.Check(t.Context(), t.Context()); err != nil {
			t.Fatalf("check: %v", err)
		}
	}
	if got := f.flag(t); !strings.Contains(got, "was refused") {
		t.Errorf("the flag is %q, want the refusal", got)
	}
	if got := f.history(t); len(got) != 1 || !strings.HasSuffix(got[0], ": refused") {
		t.Errorf("the history lists %v, want one refusal for the window", got)
	}

	f.helper.check = Reply{Installed: "0.1.1", Candidate: "0.2.0"}
	if _, err := f.s.Check(t.Context(), t.Context()); err != nil {
		t.Fatalf("check: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := f.flag(t); !strings.Contains(got, "A feature update to 0.2.0 waits for an admin") {
		t.Errorf("the flag is %q, want the feature update waiting", got)
	}
	if asked := f.helper.asked(); len(asked) != 0 {
		t.Errorf("a feature update was installed: %+v", asked)
	}

	f.helper.check = Reply{Installed: "0.2.0", Candidate: "0.2.0"}
	_, _ = f.s.Check(t.Context(), t.Context())
	if got := f.flag(t); got != "" {
		t.Errorf("the flag once up to date is %q, want none", got)
	}
}

func TestAnUpdateUndoneIsRecordedAndNotTriedAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.at(t, true)
	_ = os.MkdirAll(filepath.Join(f.dir, "outcomes"), 0o700)
	outcome, _ := json.Marshal(Outcome{At: time.Now(), From: "0.1.1", To: "0.1.2", Kind: Fix, Reason: "lanvoy migrate failed"})
	_ = os.WriteFile(filepath.Join(f.dir, "outcomes", "1.json"), outcome, 0o600)

	f.helper.check = Reply{Installed: "0.1.1", Candidate: "0.1.2"}
	if _, err := f.s.Check(t.Context(), t.Context()); err != nil {
		t.Fatalf("check: %v", err)
	}
	if got := f.history(t); len(got) != 1 || got[0] != "fix 0.1.1 → 0.1.2: failed" {
		t.Errorf("the history lists %v, want the update undone", got)
	}
	if got := f.flag(t); !strings.Contains(got, "The update to 0.1.2 failed and was undone: lanvoy migrate failed") {
		t.Errorf("the flag is %q, want the failure", got)
	}
	time.Sleep(50 * time.Millisecond)
	if asked := f.helper.asked(); len(asked) != 0 {
		t.Errorf("the update that failed was tried again: %+v", asked)
	}
	if left, _ := filepath.Glob(filepath.Join(f.dir, "outcomes", "*")); len(left) != 0 {
		t.Errorf("the outcomes recorded are still there: %v", left)
	}
}

func TestNoChangeStartsWhileTheMarkerExists(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if err := f.s.Gate(t.Context()); err != nil {
		t.Errorf("without the marker: %v", err)
	}
	_ = os.WriteFile(filepath.Join(f.dir, "updating"), []byte("0.1.1"), 0o600)
	if err := f.s.Gate(t.Context()); !errors.Is(err, changes.ErrHeld) {
		t.Errorf("with the marker: %v, want ErrHeld", err)
	}
	if !f.s.State().Updating {
		t.Error("the state does not say an update runs")
	}

	// A check meanwhile leaves the helper's apt alone, and starts nothing.
	f.at(t, true)
	f.helper.check = Reply{Installed: "0.1.0", Candidate: "0.1.1"}
	if st, err := f.s.Check(t.Context(), t.Context()); err != nil || !st.Updating || st.Newest != "" {
		t.Errorf("a check while updating: %+v, %v; want the state as it was, updating", st, err)
	}
	time.Sleep(50 * time.Millisecond)
	if asked := f.helper.asked(); len(asked) != 0 {
		t.Errorf("an update started while another ran: %+v", asked)
	}
}

func TestAnUnreachableRepositoryOnlyNeedsAttention(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.at(t, true)
	f.helper.check = Reply{Installed: "0.1.1", Unreachable: "Could not connect to 192.168.150.1:8080"}
	if _, err := f.s.Check(t.Context(), t.Context()); err != nil {
		t.Fatalf("check: %v", err)
	}
	list, _ := f.flags.List(t.Context())
	if len(list) != 1 || list[0].Level != flags.Attention || !strings.Contains(list[0].Message, "cannot reach its repository") {
		t.Errorf("the flags are %+v, want one for attention", list)
	}
	if got := f.history(t); len(got) != 0 {
		t.Errorf("the history lists %v, want nothing for a repository not reached", got)
	}

	// Reached again, with a fix that waits for the window: nothing to act on.
	f.at(t, false)
	f.helper.check = Reply{Installed: "0.1.1", Candidate: "0.1.2"}
	if _, err := f.s.Check(t.Context(), t.Context()); err != nil {
		t.Fatalf("check: %v", err)
	}
	if got := f.flag(t); got != "" {
		t.Errorf("the flag once the repository is reached is %q, want none", got)
	}
}

func TestAnAdminAppliesAFeatureUpdateAtOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.at(t, false) // Outside the window.
	var notices atomic.Int32
	f.s.OnChange(func() { notices.Add(1) })
	f.helper.check = Reply{Installed: "0.1.1", Candidate: "0.2.0"}
	f.backup.wait = make(chan struct{})

	if err := f.s.Apply(t.Context(), t.Context(), 5, "0.2.0"); err != nil {
		t.Fatalf("apply: %v", err)
	}
	// While Lanvoy backs up, the update runs: a second one is refused.
	for deadline := time.Now().Add(5 * time.Second); !f.s.State().Updating; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the state does not say an update runs")
		}
	}
	var refusal Refusal
	if err := f.s.Apply(t.Context(), t.Context(), 5, "0.2.0"); !errors.As(err, &refusal) || !strings.Contains(err.Error(), "runs already") {
		t.Errorf("a second apply: %v, want a refusal", err)
	}
	close(f.backup.wait)
	if req := f.waitForUpdate(t); req.To != "0.2.0" || req.Kind != Feature || req.StartedBy != 5 {
		t.Errorf("the helper was asked %+v, want a feature update to 0.2.0 started by person 5", req)
	}
	if notices.Load() == 0 {
		t.Error("no change was told for live state")
	}
}

func TestAnUpdateIsAppliedOnlyWhenItCanBe(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.at(t, true)
	apply := func(version string) string {
		t.Helper()
		err := f.s.Apply(t.Context(), t.Context(), 5, version)
		var refusal Refusal
		if !errors.As(err, &refusal) {
			t.Fatalf("apply %s: %v, want a refusal", version, err)
		}
		return err.Error()
	}

	f.helper.check = Reply{Installed: "0.2.0", Candidate: "0.2.0"}
	if got := apply("0.2.0"); !strings.Contains(got, "nothing to apply") {
		t.Errorf("up to date: %q", got)
	}
	f.helper.check = Reply{Installed: "0.2.0", Candidate: "0.2.2"}
	if got := apply("0.2.1"); !strings.Contains(got, "the newest version is now 0.2.2, not 0.2.1") {
		t.Errorf("another version: %q", got)
	}
	f.helper.check = Reply{Installed: "0.2.0", Refused: "Missing key"}
	if got := apply("0.2.2"); !strings.Contains(got, "was refused") {
		t.Errorf("a refused repository: %q", got)
	}
	f.helper.check = Reply{Installed: "0.2.0", Candidate: "0.2.2"}
	if err := f.s.record(t.Context(), Outcome{From: "0.2.0", To: "0.2.2", Kind: Fix, Reason: "lanvoy migrate failed"}, "failed"); err != nil {
		t.Fatal(err)
	}
	if got := apply("0.2.2"); !strings.Contains(got, "failed and was undone") {
		t.Errorf("a version undone: %q", got)
	}
	f.helper.check = Reply{Installed: "0.2.0", Candidate: "0.3.0"}
	if _, err := f.db.Superuser.Exec(t.Context(), `
		INSERT INTO accounts.people (id, name) OVERRIDING SYSTEM VALUE VALUES (1, 'Grace Example');
		INSERT INTO history.changes (id, requested_by, action, parameters, targets, access) OVERRIDING SYSTEM VALUE
			VALUES (1, 1, 'fake', '{}', '{lab-1}', false);
		INSERT INTO history.change_runs (change_id, attempt, started_by) VALUES (1, 1, 1);
		INSERT INTO engine.locks (target, change_id, attempt) VALUES ('lab-1', 1, 1)`); err != nil {
		t.Fatalf("hold a lock: %v", err)
	}
	if got := apply("0.3.0"); !strings.Contains(got, "a change or an update runs") {
		t.Errorf("while a change runs: %q", got)
	}
	time.Sleep(50 * time.Millisecond)
	if asked := f.helper.asked(); len(asked) != 0 {
		t.Errorf("the helper was asked %+v", asked)
	}
}

func TestReplacingANameHasTheHelperDeleteTheSnapshotsTakenBefore(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if !f.s.Snapshots() {
		t.Fatal("the helper is there, yet the service sees no snapshots")
	}
	before := time.Date(2026, 12, 13, 9, 30, 0, 0, time.FixedZone("EET", 2*3600))
	if err := f.s.DeleteSnapshots(t.Context(), before); err != nil {
		t.Fatal(err)
	}
	asked := f.helper.asked()
	if len(asked) != 1 || asked[0].Action != "delete-snapshots" || !asked[0].Before.Equal(before) || asked[0].Before.Location() != time.UTC {
		t.Errorf("the helper was asked %+v, want the snapshots before %v, in UTC", asked, before)
	}
	// A development machine has no helper, so no snapshots.
	none := New(f.db.Core, f.backup, f.flags, Options{Helper: filepath.Join(f.dir, "none.sock")})
	if none.Snapshots() {
		t.Error("without its socket the helper counts as there")
	}
}
