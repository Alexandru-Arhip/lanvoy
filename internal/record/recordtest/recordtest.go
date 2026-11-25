// Package recordtest gives each test a database of its own, on the
// PostgreSQL server that `make db-up` starts.
package recordtest

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/record"
)

// URLVariable names the environment variable that points the tests at
// another server. Its URL must belong to a superuser, and the server must let
// record.CoreRole sign in without a password, as the one in compose.yaml does.
const URLVariable = "LANVOY_TEST_DATABASE_URL"

// defaultURL reaches the server that compose.yaml runs.
const defaultURL = "postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable"

// DB is a test database with every migration applied.
type DB struct {
	// Superuser is connected as the server's superuser.
	Superuser *pgx.Conn

	// Core is connected as record.CoreRole, as the core will be.
	Core *pgxpool.Pool

	// CoreURL reaches the database as record.CoreRole, for a core that
	// connects by itself.
	CoreURL string
}

// New creates a database, applies every migration to it, and drops it when
// the test ends.
func New(t testing.TB) *DB {
	t.Helper()
	ctx := t.Context()
	conn := Empty(t)
	if err := record.Migrate(ctx, conn); err != nil {
		t.Fatalf("migrate the test database: %v", err)
	}

	config, err := pgxpool.ParseConfig(serverURL())
	if err != nil {
		t.Fatalf("parse %s: %v", URLVariable, err)
	}
	config.ConnConfig.Database = conn.Config().Database
	config.ConnConfig.User = record.CoreRole
	config.ConnConfig.Password = ""
	// Enough for a test that runs changes side by side, few enough for many
	// tests at once.
	config.MaxConns = 4
	core, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect as %s: %v", record.CoreRole, err)
	}
	t.Cleanup(core.Close)
	if err := core.Ping(ctx); err != nil {
		t.Fatalf("connect as %s: %v", record.CoreRole, err)
	}
	coreURL, err := url.Parse(serverURL())
	if err != nil {
		t.Fatalf("parse %s: %v", URLVariable, err)
	}
	coreURL.User = url.User(record.CoreRole)
	coreURL.Path = "/" + conn.Config().Database
	return &DB{Superuser: conn, Core: core, CoreURL: coreURL.String()}
}

// AsOwner runs sql in one transaction as record.OwnerRole, the way a
// migration runs.
func (db *DB) AsOwner(ctx context.Context, sql string) error {
	return pgx.BeginFunc(ctx, db.Superuser, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+record.OwnerRole+"; SET LOCAL search_path TO pg_catalog"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sql)
		return err
	})
}

// Empty creates a database with nothing in it, drops it when the test ends,
// and returns a superuser connection to it.
func Empty(t testing.TB) *pgx.Conn {
	t.Helper()
	ctx := t.Context()
	config, err := pgx.ParseConfig(serverURL())
	if err != nil {
		t.Fatalf("parse %s: %v", URLVariable, err)
	}
	server, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("cannot reach the test database server at %s:%d; start it with `make db-up`, or set %s: %v",
			config.Host, config.Port, URLVariable, err)
	}

	name := "lanvoy_test_" + strings.ToLower(rand.Text())
	quoted := pgx.Identifier{name}.Sanitize()
	_, err = server.Exec(ctx, "CREATE DATABASE "+quoted)
	// The connection to the server is released while the test runs, since
	// parallel tests would otherwise use up the server's connections.
	_ = server.Close(ctx)
	if err != nil {
		t.Fatalf("create the test database: %v", err)
	}
	t.Cleanup(func() {
		// The test's own context has ended by now.
		ctx := context.Background()
		server, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			t.Errorf("reach the server to drop the test database %s: %v", name, err)
			return
		}
		defer func() { _ = server.Close(ctx) }()
		if _, err := server.Exec(ctx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop the test database %s: %v", name, err)
		}
	})

	database := config.Copy()
	database.Database = name
	conn, err := pgx.ConnectConfig(ctx, database)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func serverURL() string {
	if u := os.Getenv(URLVariable); u != "" {
		return u
	}
	return defaultURL
}
