package record_test

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

// addHistoryTable adds a guarded history table the way later steps will add
// theirs. Each entry names a person, and may name a thing from facts whose
// deletion cascades to it.
func addHistoryTable(t *testing.T, db *recordtest.DB) {
	t.Helper()
	err := db.AsOwner(t.Context(), `
		CREATE TABLE facts.things (id bigint PRIMARY KEY);
		CREATE TABLE history.test_entries (
		    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		    recorded_at timestamptz NOT NULL,
		    person_id   bigint NOT NULL REFERENCES accounts.people,
		    thing_id    bigint REFERENCES facts.things ON DELETE CASCADE,
		    what        text NOT NULL
		);
		CALL history.guard('history.test_entries');`)
	if err != nil {
		t.Fatalf("add a history table: %v", err)
	}
}

// addPerson adds a person as the core does, and returns their id.
func addPerson(t *testing.T, db *recordtest.DB, name string) int64 {
	t.Helper()
	var id int64
	err := db.Core.QueryRow(t.Context(), "INSERT INTO accounts.people (name) VALUES ($1) RETURNING id", name).Scan(&id)
	if err != nil {
		t.Fatalf("add person %q: %v", name, err)
	}
	return id
}

// addEntry adds a history entry as the core does, and returns its id.
func addEntry(t *testing.T, db *recordtest.DB, personID int64, thingID *int64, what string) int64 {
	t.Helper()
	var id int64
	err := db.Core.QueryRow(t.Context(),
		"INSERT INTO history.test_entries (person_id, thing_id, what) VALUES ($1, $2, $3) RETURNING id",
		personID, thingID, what).Scan(&id)
	if err != nil {
		t.Fatalf("add a history entry: %v", err)
	}
	return id
}

// entryAsText returns the whole entry as one string, to compare it before
// and after.
func entryAsText(t *testing.T, db *recordtest.DB, id int64) string {
	t.Helper()
	var text string
	err := db.Superuser.QueryRow(t.Context(), "SELECT e::text FROM history.test_entries e WHERE id = $1", id).Scan(&text)
	if err != nil {
		t.Fatalf("read history entry %d: %v", id, err)
	}
	return text
}

// wantRefused fails the test unless err is PostgreSQL refusing for lack of
// privilege, so a typo in the statement cannot pass for a refusal.
func wantRefused(t *testing.T, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		t.Error("succeeded, want it refused")
	case !errors.As(err, &pgErr):
		t.Errorf("failed with %v, want PostgreSQL to refuse it", err)
	case pgErr.Code != "42501":
		t.Errorf("failed with %s %q, want 42501, insufficient privilege", pgErr.Code, pgErr.Message)
	}
}

// queryStrings returns the single text column of every row sql returns.
func queryStrings(t *testing.T, conn *pgx.Conn, sql string, args ...any) []string {
	t.Helper()
	rows, err := conn.Query(t.Context(), sql, args...)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	return values
}
