package copies

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/backups"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

// fakeSnapshots stands in for the update helper.
type fakeSnapshots struct{ before []time.Time }

func (f *fakeSnapshots) Snapshots() bool { return true }
func (f *fakeSnapshots) DeleteSnapshots(_ context.Context, before time.Time) error {
	f.before = append(f.before, before)
	return nil
}

// fakeBackups writes no backup: it enters one in the history, as a backup
// that succeeded does, and finds the oldest as Lanvoy does.
type fakeBackups struct {
	*backups.Service
	db  *recordtest.DB
	set bool
}

func (f *fakeBackups) Current(context.Context) (backups.DestinationInfo, error) {
	if !f.set {
		return backups.DestinationInfo{}, backups.ErrNoDestination
	}
	return backups.DestinationInfo{Endpoint: "s3.example.com", Bucket: "lanvoy"}, nil
}

func (f *fakeBackups) BackUp(ctx context.Context, person int64) (backups.Entry, error) {
	_, err := f.db.Superuser.Exec(ctx, `
		INSERT INTO history.backups (recorded_at, started_by, endpoint, bucket, object, outcome) VALUES (now(), NULLIF($1::bigint, 0), 's3.example.com', 'lanvoy', 'fresh', 'succeeded')`, person)
	return backups.Entry{Succeeded: err == nil}, err
}

// fakeExport stands in for the daily export.
type fakeExport struct {
	enabled bool
	fresh   int
}

func (f *fakeExport) Enabled(context.Context) (string, bool, error) {
	return "files.example.com:/srv/docs", f.enabled, nil
}

func (f *fakeExport) ExportFresh(context.Context) error {
	f.fresh++
	return nil
}

func stepNames(steps []changes.Step) []string {
	var list []string
	for _, s := range steps {
		list = append(list, s.Name())
	}
	return list
}

func TestTheCopiesAreReachedAndTheOldestBackupIsNamed(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	ctx := t.Context()
	var ada, grace int64
	if err := db.Superuser.QueryRow(ctx, "INSERT INTO accounts.people (name) VALUES ('Ada Example') RETURNING id").Scan(&ada); err != nil {
		t.Fatal(err)
	}
	if err := db.Superuser.QueryRow(ctx, "INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id").Scan(&grace); err != nil {
		t.Fatal(err)
	}
	// The history sets when each entry is recorded; the backups of earlier
	// days are entered as a restore would bring them, without its triggers.
	if _, err := db.Superuser.Exec(ctx, "SET session_replication_role = replica"); err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct {
		daysAgo int
		object  string
		outcome string
	}{{4, "failed-first", "failed"}, {3, "lanvoy-old", "succeeded"}, {1, "lanvoy-new", "succeeded"}} {
		if _, err := db.Superuser.Exec(ctx, `
			INSERT INTO history.backups (recorded_at, endpoint, bucket, object, outcome) VALUES (now() - make_interval(days => $1), 's3.example.com', 'lanvoy', $2, $3)`,
			b.daysAgo, b.object, b.outcome); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Superuser.Exec(ctx, "RESET session_replication_role"); err != nil {
		t.Fatal(err)
	}
	snapshots := &fakeSnapshots{}
	b := &fakeBackups{Service: backups.New(db.Core, nil, nil, backups.Options{}), db: db, set: true}
	export := &fakeExport{enabled: true}
	s := New(db.Core, snapshots, b, export)

	steps, err := s.CopySteps(ctx, ada, grace)
	if err != nil {
		t.Fatal(err)
	}
	oldest := time.Now().AddDate(0, 0, -3).UTC().Format("2 January 2006")
	want := []string{
		"Rewrite the tables that held the name, so it leaves the database's files, then switch the write-ahead log and force a checkpoint, " +
			"so it leaves the log once its files are recycled. The backups written before keep the name until the company's retention removes them; " +
			"the oldest is lanvoy-old in lanvoy at s3.example.com, from " + oldest,
		"Delete the update snapshots of the Lanvoy machine taken before the replacement, except the one it runs from",
		"Take a fresh backup to lanvoy at s3.example.com",
		"Write a fresh export of the documentation to files.example.com:/srv/docs, and remove the earlier exports Lanvoy wrote there",
	}
	if got := stepNames(steps); !slices.Equal(got, want) {
		t.Fatalf("the steps are\n%q\nwant\n%q", got, want)
	}

	// The name is replaced; the copies follow, and a retry finds the same
	// steps, the fresh backup among them.
	var replacedAt time.Time
	if err := db.Superuser.QueryRow(ctx, "UPDATE accounts.people SET name = 'former engineer 1', replaced_at = now() WHERE id = $1 RETURNING replaced_at", ada).Scan(&replacedAt); err != nil {
		t.Fatal(err)
	}
	var before uint32
	if err := db.Core.QueryRow(ctx, "SELECT pg_relation_filenode('accounts.people')").Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, step := range steps {
		if err := step.Do(ctx); err != nil {
			t.Fatalf("%s: %v", step.Name(), err)
		}
		if err := step.Check(ctx); err != nil {
			t.Fatalf("%s: %v", step.Name(), err)
		}
	}
	var after uint32
	if err := db.Core.QueryRow(ctx, "SELECT pg_relation_filenode('accounts.people')").Scan(&after); err != nil || after == before {
		t.Errorf("the people's table stays in its file %d (%d, %v): it was not rewritten", before, after, err)
	}
	if len(snapshots.before) != 1 || !snapshots.before[0].Equal(replacedAt) {
		t.Errorf("the snapshots deleted are those before %v, want before %v", snapshots.before, replacedAt)
	}
	if export.fresh != 1 {
		t.Errorf("%d fresh exports, want one", export.fresh)
	}
	again, err := s.CopySteps(ctx, ada, grace)
	if err != nil || !slices.Equal(stepNames(again), want) {
		t.Errorf("a retry finds %q, %v", stepNames(again), err)
	}
	if done, err := again[2].Done(ctx); !done || err != nil {
		t.Errorf("the fresh backup is done %v, %v; want done", done, err)
	}
}

func TestWithoutBackupsSnapshotsOrExportOnlyTheTablesAreRewritten(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	ctx := t.Context()
	var ada int64
	if err := db.Superuser.QueryRow(ctx, "INSERT INTO accounts.people (name) VALUES ('Ada Example') RETURNING id").Scan(&ada); err != nil {
		t.Fatal(err)
	}
	b := &fakeBackups{Service: backups.New(db.Core, nil, nil, backups.Options{}), db: db}
	steps, err := New(db.Core, nil, b, &fakeExport{}).CopySteps(ctx, ada, 0)
	if err != nil || len(steps) != 1 || strings.Contains(steps[0].Name(), "backups written before") {
		t.Fatalf("the steps are %q, %v; want the rewrite alone, naming no backup", stepNames(steps), err)
	}
	if err := steps[0].Do(ctx); err != nil {
		t.Errorf("the rewrite as the core's role: %v", err)
	}
}

func TestTheFreshBackupLeavesTheStepsAsTheyWereWithoutAnEarlierOne(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	ctx := t.Context()
	var ada int64
	if err := db.Superuser.QueryRow(ctx, "INSERT INTO accounts.people (name) VALUES ('Ada Example') RETURNING id").Scan(&ada); err != nil {
		t.Fatal(err)
	}
	b := &fakeBackups{Service: backups.New(db.Core, nil, nil, backups.Options{}), db: db, set: true}
	s := New(db.Core, nil, b, nil)
	before, err := s.CopySteps(ctx, ada, 0)
	if err != nil || len(before) != 2 || strings.Contains(before[0].Name(), "backups written before") {
		t.Fatalf("the steps are %q, %v; want the rewrite, naming no backup, and the fresh backup", stepNames(before), err)
	}
	// The replacement, then its fresh backup: a retry finds the same steps.
	if _, err := db.Superuser.Exec(ctx, "UPDATE accounts.people SET name = 'former engineer 1', replaced_at = now() WHERE id = $1", ada); err != nil {
		t.Fatal(err)
	}
	if err := before[1].Do(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := s.CopySteps(ctx, ada, 0)
	if err != nil || !slices.Equal(stepNames(after), stepNames(before)) {
		t.Errorf("a retry finds %q, %v; want %q", stepNames(after), err, stepNames(before))
	}
}

func TestARedactionRewritesTheNotesTables(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	ctx := t.Context()
	var grace, edit, change int64
	if err := db.Superuser.QueryRow(ctx, "INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id").Scan(&grace); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"first", "second"} {
		if err := db.Superuser.QueryRow(ctx, `
			INSERT INTO history.note_edits (recorded_at, thing, thing_name, version, body)
			VALUES (now(), 'company', 'the company', (SELECT count(*) + 1 FROM history.note_edits), $1) RETURNING id`, body).Scan(&edit); err != nil {
			t.Fatal(err)
		}
	}
	edit-- // The first version, which the note no longer stands at.
	if _, err := db.Superuser.Exec(ctx, "INSERT INTO facts.notes (thing, body, version, edited_at) VALUES ('company', 'second', 2, now())"); err != nil {
		t.Fatal(err)
	}
	snapshots := &fakeSnapshots{}
	steps, err := New(db.Core, snapshots, nil, nil).NoteCopySteps(ctx, edit, 0)
	if err != nil || len(steps) != 2 || !strings.HasPrefix(steps[0].Name(), "Rewrite the tables that held the text,") ||
		steps[1].Name() != "Delete the update snapshots of the Lanvoy machine taken before the redaction, except the one it runs from" {
		t.Fatalf("the steps are %q, %v", stepNames(steps), err)
	}
	// Before the redaction, no snapshot goes.
	if err := steps[1].Do(ctx); err == nil || len(snapshots.before) != 0 {
		t.Errorf("deleting snapshots before the redaction: %v, %v", err, snapshots.before)
	}
	if err := db.Superuser.QueryRow(ctx, `
		INSERT INTO history.changes (recorded_at, requested_by, action, parameters, targets, access)
		VALUES (now(), $1, 'redact-note-version', '{}', '{note version:1}', true) RETURNING id`, grace).Scan(&change); err != nil {
		t.Fatal(err)
	}
	var redacted time.Time
	if err := db.Core.QueryRow(ctx, "SELECT history.redact_note_edit($1, $2)", edit, change).Scan(&redacted); err != nil {
		t.Fatal(err)
	}
	filenodes := func() []uint32 {
		var versions, notes uint32
		if err := db.Core.QueryRow(ctx, "SELECT pg_relation_filenode('history.note_edits'), pg_relation_filenode('facts.notes')").Scan(&versions, &notes); err != nil {
			t.Fatal(err)
		}
		return []uint32{versions, notes}
	}
	before := filenodes()
	for _, step := range steps {
		if err := step.Do(ctx); err != nil {
			t.Fatalf("%s: %v", step.Name(), err)
		}
	}
	if after := filenodes(); after[0] == before[0] || after[1] == before[1] {
		t.Errorf("the versions and the notes stay in their files %v, now %v: they were not both rewritten", before, after)
	}
	if len(snapshots.before) != 1 || !snapshots.before[0].Equal(redacted) {
		t.Errorf("the snapshots deleted are those before %v, want before %v", snapshots.before, redacted)
	}
}
