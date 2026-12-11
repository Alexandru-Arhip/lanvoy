package record_test

import (
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/Alexandru-Arhip/lanvoy/internal/record"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

// An asset's notes, its one free text before notes came, become its note's
// first version, moved by Lanvoy; an asset without notes gets none.
func TestAnAssetsNotesBecomeItsNote(t *testing.T) {
	t.Parallel()
	conn := recordtest.Empty(t)
	ctx := t.Context()
	before := fstest.MapFS{}
	entries, err := fs.ReadDir(record.Embedded, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= "0048" {
			continue
		}
		data, err := fs.ReadFile(record.Embedded, "migrations/"+e.Name())
		if err != nil {
			t.Fatal(err)
		}
		before["migrations/"+e.Name()] = &fstest.MapFile{Data: data}
	}
	if err := record.MigrateFrom(ctx, conn, before); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO facts.assets (name, kind, notes) VALUES
		('core switch', 'switch', E'Uplink on port 48.\nSpare PSU in the cabinet.'), ('laptop', 'laptop', '')`); err != nil {
		t.Fatal(err)
	}
	if err := record.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	var thing, body, summary string
	var version int
	var by *int64
	if err := conn.QueryRow(ctx, "SELECT thing, body, version, edited_by FROM facts.notes").Scan(&thing, &body, &version, &by); err != nil {
		t.Fatal(err)
	}
	if thing != "asset:1" || body != "Uplink on port 48.\nSpare PSU in the cabinet." || version != 1 || by != nil {
		t.Errorf("the note: %s %q version %d by %v", thing, body, version, by)
	}
	if err := conn.QueryRow(ctx, "SELECT summary FROM history.entries WHERE kind = 'note edit' AND asset_id = 1").Scan(&summary); err != nil {
		t.Fatal(err)
	}
	if summary != "Moved the asset's notes to the note on core switch: 2 lines" {
		t.Errorf("the history says %q", summary)
	}
	var notes int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM information_schema.columns WHERE table_schema = 'facts' AND table_name = 'assets' AND column_name = 'notes'").Scan(&notes); err != nil || notes != 0 {
		t.Errorf("facts.assets keeps its notes column: %d %v", notes, err)
	}
}
