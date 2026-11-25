package record_test

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Alexandru-Arhip/lanvoy/internal/record"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

func TestMigrateAppliesToAnEmptyDatabase(t *testing.T) {
	t.Parallel()
	conn := recordtest.Empty(t)
	ctx := t.Context()

	if err := record.Migrate(ctx, conn); err != nil {
		t.Fatalf("first run: %v", err)
	}
	const appliedNames = "SELECT name FROM migrations.applied ORDER BY version"
	first := queryStrings(t, conn, appliedNames)
	if len(first) == 0 {
		t.Fatal("no migration is recorded as applied")
	}

	if err := record.Migrate(ctx, conn); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if second := queryStrings(t, conn, appliedNames); !slices.Equal(first, second) {
		t.Errorf("the second run changed the applied migrations from %v to %v", first, second)
	}

	schemas := queryStrings(t, conn, `
		SELECT nspname FROM pg_namespace
		WHERE nspname IN ('live', 'facts', 'history', 'accounts')
		ORDER BY nspname`)
	if want := []string{"accounts", "facts", "history", "live"}; !slices.Equal(schemas, want) {
		t.Errorf("schemas are %v, want %v", schemas, want)
	}
}

func TestMigrateRefusesAChangedMigration(t *testing.T) {
	t.Parallel()
	conn := recordtest.Empty(t)
	ctx := t.Context()

	original := fstest.MapFS{"migrations/0001_first.sql": {Data: []byte("CREATE SCHEMA first;")}}
	if err := record.MigrateFrom(ctx, conn, original); err != nil {
		t.Fatalf("apply the original: %v", err)
	}
	changed := fstest.MapFS{"migrations/0001_first.sql": {Data: []byte("CREATE SCHEMA first; CREATE SCHEMA second;")}}
	err := record.MigrateFrom(ctx, conn, changed)
	if err == nil || !strings.Contains(err.Error(), "has changed since it was applied") {
		t.Errorf("applying a changed migration returned %v, want it refused", err)
	}
}

func TestMigrateRefusesAnUnknownMigration(t *testing.T) {
	t.Parallel()
	conn := recordtest.Empty(t)
	ctx := t.Context()

	newer := fstest.MapFS{
		"migrations/0001_first.sql":  {Data: []byte("CREATE SCHEMA first;")},
		"migrations/0002_second.sql": {Data: []byte("CREATE SCHEMA second;")},
	}
	if err := record.MigrateFrom(ctx, conn, newer); err != nil {
		t.Fatalf("apply the newer build: %v", err)
	}
	older := fstest.MapFS{"migrations/0001_first.sql": {Data: []byte("CREATE SCHEMA first;")}}
	err := record.MigrateFrom(ctx, conn, older)
	if err == nil || !strings.Contains(err.Error(), "which this build does not know") {
		t.Errorf("an older build returned %v, want it refused", err)
	}
}

func TestMigrateRefusesBadlyNumberedMigrations(t *testing.T) {
	t.Parallel()
	conn := recordtest.Empty(t)

	for name, fsys := range map[string]fstest.MapFS{
		"none":       {},
		"unnumbered": {"migrations/first.sql": {Data: []byte("SELECT 1;")}},
		"gap": {
			"migrations/0001_first.sql": {Data: []byte("SELECT 1;")},
			"migrations/0003_third.sql": {Data: []byte("SELECT 1;")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := record.MigrateFrom(t.Context(), conn, fsys); err == nil {
				t.Error("succeeded, want it refused")
			}
		})
	}
}

func TestMigrationsLeaveEverythingToTheOwner(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)

	notOwned := queryStrings(t, db.Superuser, `
		SELECT nspname FROM pg_namespace
		WHERE nspname IN ('live', 'facts', 'history', 'accounts', 'engine', 'migrations')
		  AND pg_get_userbyid(nspowner) <> $1
		UNION ALL
		SELECT c.oid::regclass::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname IN ('live', 'facts', 'history', 'accounts', 'engine', 'migrations')
		  AND pg_get_userbyid(c.relowner) <> $1
		UNION ALL
		SELECT p.oid::regprocedure::text FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname IN ('live', 'facts', 'history', 'accounts', 'engine', 'migrations')
		  AND pg_get_userbyid(p.proowner) <> $1
		UNION ALL
		SELECT datname FROM pg_database
		WHERE datname = current_database() AND pg_get_userbyid(datdba) <> $1`,
		record.OwnerRole)
	if len(notOwned) > 0 {
		t.Errorf("not owned by %s: %v", record.OwnerRole, notOwned)
	}
}
