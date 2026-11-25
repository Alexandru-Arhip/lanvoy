package record_test

import (
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/record"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

func TestTheCoreRoleHasNoPowers(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	ctx := t.Context()

	var canLogin, powerful, member bool
	var owns int
	err := db.Superuser.QueryRow(ctx, `
		SELECT rolcanlogin,
		       rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls,
		       pg_has_role($1, $2, 'MEMBER'),
		       (SELECT count(*) FROM pg_class WHERE relowner = r.oid)
		     + (SELECT count(*) FROM pg_namespace WHERE nspowner = r.oid)
		     + (SELECT count(*) FROM pg_proc WHERE proowner = r.oid)
		FROM pg_roles r WHERE rolname = $1`,
		record.CoreRole, record.OwnerRole).Scan(&canLogin, &powerful, &member, &owns)
	if err != nil {
		t.Fatalf("read the core role: %v", err)
	}
	if !canLogin || powerful || member || owns > 0 {
		t.Errorf("core role: can sign in %t, powerful %t, member of the owner %t, owns %d objects; want true, false, false, 0",
			canLogin, powerful, member, owns)
	}

	for name, sql := range map[string]string{
		"create a schema":            "CREATE SCHEMA mine",
		"create a table in live":     "CREATE TABLE live.mine (id int)",
		"create a table in facts":    "CREATE TABLE facts.mine (id int)",
		"create a table in history":  "CREATE TABLE history.mine (id int)",
		"create a table in accounts": "CREATE TABLE accounts.mine (id int)",
		"create a table in engine":   "CREATE TABLE engine.mine (id int)",
		// The core reads every table, for backups, but writes none of these.
		"record a migration": "DELETE FROM migrations.applied",
		"call the guard":     "CALL history.guard('accounts.people')",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := db.Core.Exec(t.Context(), sql)
			wantRefused(t, err)
		})
	}
}
