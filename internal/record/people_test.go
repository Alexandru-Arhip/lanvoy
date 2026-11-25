package record_test

import (
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

func TestReplacingANameLeavesHistoryUntouched(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	addHistoryTable(t, db)
	ctx := t.Context()
	const name, label = "Grace Example", "former engineer 7"
	person := addPerson(t, db, name)
	entry := addEntry(t, db, person, nil, "changed the time zone")
	before := entryAsText(t, db, entry)

	if _, err := db.Core.Exec(ctx, "UPDATE accounts.people SET name = $1 WHERE id = $2", label, person); err != nil {
		t.Fatalf("replace the name: %v", err)
	}

	if after := entryAsText(t, db, entry); after != before {
		t.Errorf("the entry changed from %s to %s", before, after)
	}
	var shown string
	err := db.Core.QueryRow(ctx, `
		SELECT p.name FROM history.test_entries e JOIN accounts.people p ON p.id = e.person_id
		WHERE e.id = $1`, entry).Scan(&shown)
	if err != nil {
		t.Fatalf("read who made the entry: %v", err)
	}
	if shown != label {
		t.Errorf("the entry names %q, want %q", shown, label)
	}

	tables := queryStrings(t, db.Superuser, `
		SELECT format('%I.%I', n.nspname, c.relname)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p')
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND n.nspname NOT LIKE 'pg_toast%'`)
	for _, table := range tables {
		var found int
		// The table names come from the catalog, quoted by format's %I.
		query := "SELECT count(*) FROM " + table + " t WHERE strpos(t::text, $1) > 0"
		if err := db.Superuser.QueryRow(ctx, query, name).Scan(&found); err != nil {
			t.Fatalf("search %s: %v", table, err)
		}
		if found > 0 {
			t.Errorf("%s still holds the replaced name in %d rows", table, found)
		}
	}
}
