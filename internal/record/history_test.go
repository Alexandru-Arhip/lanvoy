package record_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/record"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

// tooMuchPower lists the history tables on which the core's role holds any
// right beyond reading and adding rows. A redaction rewrites the note edits,
// which MAINTAIN allows without changing a row; that table alone is let
// have it.
const tooMuchPower = `
	SELECT c.oid::regclass::text
	FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
	WHERE n.nspname = 'history' AND c.relkind IN ('r', 'p')
	  AND (has_table_privilege($1, c.oid, 'UPDATE')
	    OR has_table_privilege($1, c.oid, 'DELETE')
	    OR has_table_privilege($1, c.oid, 'TRUNCATE')
	    OR has_table_privilege($1, c.oid, 'REFERENCES')
	    OR has_table_privilege($1, c.oid, 'TRIGGER')
	    OR has_table_privilege($1, c.oid, 'MAINTAIN') AND c.oid <> 'history.note_edits'::regclass)
	ORDER BY 1`

func TestTheCoreAddsAndReadsHistory(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	addHistoryTable(t, db)
	person := addPerson(t, db, "Grace Example")
	addEntry(t, db, person, nil, "changed the time zone")

	var what string
	if err := db.Core.QueryRow(t.Context(), "SELECT what FROM history.test_entries").Scan(&what); err != nil {
		t.Fatalf("read the entry: %v", err)
	}
	if what != "changed the time zone" {
		t.Errorf("read %q, want the entry added", what)
	}
}

func TestTheCoreCannotEditHistory(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	addHistoryTable(t, db)
	person := addPerson(t, db, "Grace Example")
	entry := addEntry(t, db, person, nil, "changed the time zone")
	before := entryAsText(t, db, entry)

	// Its rights alone refuse the core, before the guard has to.
	if tables := queryStrings(t, db.Superuser, tooMuchPower, record.CoreRole); len(tables) > 0 {
		t.Errorf("the core may do more than read and add rows in %v", tables)
	}

	for name, sql := range map[string]string{
		"update":   "UPDATE history.test_entries SET what = 'edited'",
		"delete":   "DELETE FROM history.test_entries",
		"truncate": "TRUNCATE history.test_entries",
		"upsert": `INSERT INTO history.test_entries (id, person_id, what) OVERRIDING SYSTEM VALUE
		           VALUES (1, 1, 'edited') ON CONFLICT (id) DO UPDATE SET what = 'edited'`,
		"disable the guard": "ALTER TABLE history.test_entries DISABLE TRIGGER refuse_edit",
		"drop the guard":    "DROP TRIGGER refuse_edit ON history.test_entries",
		"replace the guard": `CREATE OR REPLACE FUNCTION history.refuse_edit() RETURNS trigger
		                      LANGUAGE plpgsql AS $$ BEGIN RETURN OLD; END $$`,
		"rename the table": "ALTER TABLE history.test_entries RENAME TO old_entries",
		"drop the table":   "DROP TABLE history.test_entries",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := db.Core.Exec(t.Context(), sql)
			wantRefused(t, err)
		})
	}

	if after := entryAsText(t, db, entry); after != before {
		t.Errorf("the entry changed from %s to %s", before, after)
	}
}

func TestTheGuardRefusesTheOwnerToo(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	addHistoryTable(t, db)
	person := addPerson(t, db, "Grace Example")
	entry := addEntry(t, db, person, nil, "changed the time zone")
	before := entryAsText(t, db, entry)

	for name, sql := range map[string]string{
		"update":   "UPDATE history.test_entries SET what = 'edited'",
		"delete":   "DELETE FROM history.test_entries",
		"truncate": "TRUNCATE history.test_entries",
	} {
		t.Run(name, func(t *testing.T) {
			err := db.AsOwner(t.Context(), sql)
			wantRefused(t, err)
			if err != nil && !strings.Contains(err.Error(), "history is only added to") {
				t.Errorf("refused with %v, want the guard to refuse it", err)
			}
		})
	}

	if after := entryAsText(t, db, entry); after != before {
		t.Errorf("the entry changed from %s to %s", before, after)
	}
}

func TestACascadingDeleteCannotRemoveHistory(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	addHistoryTable(t, db)
	ctx := t.Context()
	person := addPerson(t, db, "Grace Example")
	thing := int64(1)
	if _, err := db.Core.Exec(ctx, "INSERT INTO facts.things (id) VALUES ($1)", thing); err != nil {
		t.Fatalf("add a thing: %v", err)
	}
	entry := addEntry(t, db, person, &thing, "changed the thing")

	_, err := db.Core.Exec(ctx, "DELETE FROM facts.things WHERE id = $1", thing)
	wantRefused(t, err)

	var left int
	if err := db.Superuser.QueryRow(ctx, "SELECT count(*) FROM history.test_entries WHERE id = $1", entry).Scan(&left); err != nil {
		t.Fatalf("count the entries: %v", err)
	}
	if left != 1 {
		t.Errorf("the entry is gone after its thing was deleted")
	}
}

func TestTheDatabaseSetsTheRecordedTime(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	addHistoryTable(t, db)
	ctx := t.Context()
	person := addPerson(t, db, "Grace Example")

	var current bool
	err := db.Core.QueryRow(ctx, `
		INSERT INTO history.test_entries (recorded_at, person_id, what)
		VALUES ('2001-01-01 00:00:00+00', $1, 'backdated')
		RETURNING recorded_at = now()`, person).Scan(&current)
	if err != nil {
		t.Fatalf("add a backdated entry: %v", err)
	}
	if !current {
		t.Error("the entry kept the time the core gave it, want the database's time")
	}
}

func TestEveryHistoryTableIsGuarded(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)

	// The note edits have a guard of their own, which lets a redaction
	// through history.redact_note_edit and refuses every other edit.
	const unguarded = `
		SELECT c.oid::regclass::text
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'history' AND c.relkind IN ('r', 'p')
		  AND NOT (
		      EXISTS (SELECT FROM pg_trigger WHERE tgrelid = c.oid AND tgenabled <> 'D'
		              AND tgname = 'stamp' AND tgfoid = 'history.stamp'::regproc)
		  AND EXISTS (SELECT FROM pg_trigger WHERE tgrelid = c.oid AND tgenabled <> 'D'
		              AND tgname = 'refuse_edit' AND tgfoid = CASE WHEN c.oid = 'history.note_edits'::regclass
		                  THEN 'history.refuse_note_edit'::regproc ELSE 'history.refuse_edit'::regproc END)
		  AND EXISTS (SELECT FROM pg_trigger WHERE tgrelid = c.oid AND tgenabled <> 'D'
		              AND tgname = 'refuse_truncate' AND tgfoid = 'history.refuse_edit'::regproc))
		ORDER BY 1`

	if tables := queryStrings(t, db.Superuser, unguarded); len(tables) > 0 {
		t.Errorf("history tables without the guard: %v", tables)
	}
	if tables := queryStrings(t, db.Superuser, tooMuchPower, record.CoreRole); len(tables) > 0 {
		t.Errorf("the core may do more than read and add rows in %v", tables)
	}

	// The check finds a table created without the guard.
	if err := db.AsOwner(t.Context(), "CREATE TABLE history.forgotten (recorded_at timestamptz NOT NULL)"); err != nil {
		t.Fatalf("add an unguarded table: %v", err)
	}
	if tables := queryStrings(t, db.Superuser, unguarded); !slices.Equal(tables, []string{"history.forgotten"}) {
		t.Errorf("the check found %v, want [history.forgotten]", tables)
	}
}

func TestTheGuardNeedsARecordedTime(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)

	err := db.AsOwner(t.Context(), `
		CREATE TABLE history.untimed (id bigint);
		CALL history.guard('history.untimed');`)
	if err == nil || !strings.Contains(err.Error(), "no recorded_at timestamptz column") {
		t.Errorf("guarding a table without recorded_at returned %v, want it refused", err)
	}
}
