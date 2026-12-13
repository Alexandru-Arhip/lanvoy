// Package record keeps Lanvoy's record in PostgreSQL: live state, entered
// facts, history and accounts, as design/concepts/record.md describes.
package record

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// The record's two roles. Roles belong to the whole PostgreSQL cluster, so a
// cluster holds one Lanvoy database.
const (
	// OwnerRole owns the database and every object in it. It cannot sign
	// in; only migrations act as it.
	OwnerRole = "lanvoy_owner"

	// CoreRole is the core's own account. It owns nothing, so it may do only
	// what the migrations grant it.
	CoreRole = "lanvoy"
)

//go:embed migrations/*.sql
var embedded embed.FS

// Migrate brings the database that conn is connected to up to date. It
// creates the record's roles if they are missing and gives the database to
// OwnerRole. Then it applies every migration not yet applied, in order, each
// in its own transaction, acting as OwnerRole.
//
// conn must belong to a superuser, since roles belong to the whole cluster.
// Migrate refuses to run when an applied migration has changed since, or when
// the database holds a migration this build does not know.
func Migrate(ctx context.Context, conn *pgx.Conn) error {
	return migrate(ctx, conn, embedded)
}

type migration struct {
	version  int
	name     string // The file name, such as 0001_foundation.sql.
	sql      string
	checksum string
}

var migrationName = regexp.MustCompile(`^(\d{4})_[a-z0-9_]+\.sql$`)

// asOwner starts every migration: it acts as OwnerRole, and leaves only the
// system catalog on the search path, so each name must say its schema.
const asOwner = "SET LOCAL ROLE " + OwnerRole + "; SET LOCAL search_path TO pg_catalog"

// migrationLock keeps two runs on the same database from overlapping.
const migrationLock = "hashtext('lanvoy migrations')"

func migrate(ctx context.Context, conn *pgx.Conn, fsys fs.FS) (err error) {
	migrations, err := loadMigrations(fsys)
	if err != nil {
		return err
	}
	if err := ensureRoles(ctx, conn); err != nil {
		return err
	}

	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock("+migrationLock+")"); err != nil {
		return fmt.Errorf("wait for other migration runs: %w", err)
	}
	defer func() {
		_, unlockErr := conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock("+migrationLock+")")
		if unlockErr != nil {
			err = errors.Join(err, fmt.Errorf("release the migration lock: %w", unlockErr))
		}
	}()

	if err := ensureDatabaseOwner(ctx, conn); err != nil {
		return err
	}
	applied, err := appliedMigrations(ctx, conn)
	if err != nil {
		return err
	}
	if err := compare(migrations, applied); err != nil {
		return err
	}

	for _, m := range migrations[len(applied):] {
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, asOwner); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, m.sql); err != nil {
				return err
			}
			_, err := tx.Exec(ctx,
				"INSERT INTO migrations.applied (version, name, checksum) VALUES ($1, $2, $3)",
				m.version, m.name, m.checksum)
			return err
		})
		if err != nil {
			return fmt.Errorf("apply migration %s: %w", m.name, err)
		}
	}
	return nil
}

// loadMigrations reads the migrations in fsys, which must be numbered from
// 0001 with no gaps.
func loadMigrations(fsys fs.FS) ([]migration, error) {
	paths, err := fs.Glob(fsys, "migrations/*.sql")
	if err != nil {
		return nil, fmt.Errorf("list migrations: %w", err)
	}
	if len(paths) == 0 {
		return nil, errors.New("no migrations found")
	}

	migrations := make([]migration, 0, len(paths))
	for i, p := range paths {
		name := path.Base(p)
		match := migrationName.FindStringSubmatch(name)
		if match == nil {
			return nil, fmt.Errorf("migration %s is not named NNNN_name.sql", name)
		}
		version, err := strconv.Atoi(match[1])
		if err != nil {
			return nil, fmt.Errorf("migration %s: %w", name, err)
		}
		if version != i+1 {
			return nil, fmt.Errorf("migration %s is out of sequence: expected number %04d", name, i+1)
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", name, err)
		}
		sum := sha256.Sum256(data)
		migrations = append(migrations, migration{
			version:  version,
			name:     name,
			sql:      string(data),
			checksum: hex.EncodeToString(sum[:]),
		})
	}
	return migrations, nil
}

// createRoles creates each role when it is missing. A concurrent run that
// creates the same role first is not an error.
const createRoles = `
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '` + OwnerRole + `') THEN
        CREATE ROLE ` + OwnerRole + ` NOLOGIN;
    END IF;
EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
END $$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '` + CoreRole + `') THEN
        CREATE ROLE ` + CoreRole + ` LOGIN;
    END IF;
EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
END $$;

-- The core reads every table, so pg_dump can back the record up; it writes
-- no more than its own grants allow.
GRANT pg_read_all_data TO ` + CoreRole + `;

-- Replacing a person's name forces a checkpoint and a switch of the
-- write-ahead log, so the old name leaves the log once it is recycled, as
-- design/concepts/security.md describes; neither changes any data.
GRANT pg_checkpoint TO ` + CoreRole + `;
GRANT EXECUTE ON FUNCTION pg_catalog.pg_switch_wal() TO ` + CoreRole + `;
`

// ensureRoles creates the record's roles if they are missing, and refuses to
// go on when either has more power than the record's guarantees allow.
func ensureRoles(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Exec(ctx, createRoles); err != nil {
		return fmt.Errorf("create the record's roles: %w", err)
	}

	rows, err := conn.Query(ctx, `
		SELECT rolname, rolcanlogin,
		       rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls
		FROM pg_roles
		WHERE rolname IN ($1, $2)`, OwnerRole, CoreRole)
	if err != nil {
		return fmt.Errorf("read the record's roles: %w", err)
	}
	type role struct {
		name     string
		canLogin bool
		powerful bool
	}
	roles, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (role, error) {
		var r role
		err := row.Scan(&r.name, &r.canLogin, &r.powerful)
		return r, err
	})
	if err != nil {
		return fmt.Errorf("read the record's roles: %w", err)
	}
	for _, r := range roles {
		switch {
		case r.powerful:
			return fmt.Errorf("role %s must not be a superuser, nor create databases or roles, nor replicate, nor bypass row security", r.name)
		case r.name == OwnerRole && r.canLogin:
			return fmt.Errorf("role %s must not be able to sign in", r.name)
		case r.name == CoreRole && !r.canLogin:
			return fmt.Errorf("role %s must be able to sign in", r.name)
		}
	}

	var member bool
	if err := conn.QueryRow(ctx, "SELECT pg_has_role($1, $2, 'MEMBER')", CoreRole, OwnerRole).Scan(&member); err != nil {
		return fmt.Errorf("read the record's roles: %w", err)
	}
	if member {
		return fmt.Errorf("role %s must not be a member of %s", CoreRole, OwnerRole)
	}
	return nil
}

// ensureDatabaseOwner gives the database to OwnerRole, which needs it to
// create schemas.
func ensureDatabaseOwner(ctx context.Context, conn *pgx.Conn) error {
	var database, owner string
	err := conn.QueryRow(ctx, `
		SELECT datname, pg_get_userbyid(datdba)
		FROM pg_database
		WHERE datname = current_database()`).Scan(&database, &owner)
	if err != nil {
		return fmt.Errorf("read the database's owner: %w", err)
	}
	if owner == OwnerRole {
		return nil
	}
	if _, err := conn.Exec(ctx, "ALTER DATABASE "+pgx.Identifier{database}.Sanitize()+" OWNER TO "+OwnerRole); err != nil {
		return fmt.Errorf("give the database to %s: %w", OwnerRole, err)
	}
	return nil
}

// appliedMigrations lists the migrations already applied, in order, creating
// the table that keeps them on the first run.
func appliedMigrations(ctx context.Context, conn *pgx.Conn) ([]migration, error) {
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, asOwner); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			CREATE SCHEMA IF NOT EXISTS migrations;
			CREATE TABLE IF NOT EXISTS migrations.applied (
			    version    integer PRIMARY KEY,
			    name       text NOT NULL,
			    checksum   text NOT NULL,
			    applied_at timestamptz NOT NULL DEFAULT now()
			)`)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("create the table of applied migrations: %w", err)
	}

	rows, err := conn.Query(ctx, "SELECT version, name, checksum FROM migrations.applied ORDER BY version")
	if err != nil {
		return nil, fmt.Errorf("read the applied migrations: %w", err)
	}
	applied, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (migration, error) {
		var m migration
		err := row.Scan(&m.version, &m.name, &m.checksum)
		return m, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the applied migrations: %w", err)
	}
	return applied, nil
}

// compare checks that every applied migration is, unchanged, the one this
// build has at the same place.
func compare(migrations, applied []migration) error {
	for i, a := range applied {
		if i >= len(migrations) {
			return fmt.Errorf("the database holds migration %s, which this build does not know", a.name)
		}
		m := migrations[i]
		if a.version != m.version || a.name != m.name {
			return fmt.Errorf("the database holds migration %s where this build has %s", a.name, m.name)
		}
		if a.checksum != m.checksum {
			return fmt.Errorf("migration %s has changed since it was applied", m.name)
		}
	}
	return nil
}
