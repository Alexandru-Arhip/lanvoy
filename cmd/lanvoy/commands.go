package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/record"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

// codeAttempts is how many codes create-admin accepts before giving up.
const codeAttempts = 3

func migrateCommand(ctx context.Context, getenv func(string) string, t *terminal) error {
	url := getenv(migrationURLVariable)
	if url == "" {
		return fmt.Errorf("%s is not set", migrationURLVariable)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return fmt.Errorf("connect to the database: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if err := record.Migrate(ctx, conn); err != nil {
		return err
	}
	t.show("The database is up to date.\n")
	return nil
}

func createAdminCommand(ctx context.Context, getenv func(string) string, t *terminal) error {
	url := getenv(databaseURLVariable)
	if url == "" {
		return fmt.Errorf("%s is not set", databaseURLVariable)
	}
	key, err := dataKey(getenv, t.warn)
	if err != nil {
		return err
	}
	box, err := secrets.New(key)
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return fmt.Errorf("connect to the database: %w", err)
	}
	defer pool.Close()
	return createAdmin(ctx, access.New(pool, box), t)
}

// createAdmin asks for the first admin's details, sets up their
// authenticator app, and saves the account once a code from the app proves
// it holds the secret.
func createAdmin(ctx context.Context, svc *access.Service, t *terminal) error {
	if err := svc.FirstAdminAllowed(ctx); err != nil {
		return err
	}
	t.show("Create Lanvoy's first admin.\n")
	name, err := t.ask("Full name")
	if err != nil {
		return err
	}
	username, err := t.ask("User name")
	if err != nil {
		return err
	}
	password, err := t.askHidden("Password")
	if err != nil {
		return err
	}
	again, err := t.askHidden("Password again")
	if err != nil {
		return err
	}
	if password != again {
		return errors.New("the two passwords differ")
	}

	admin, err := svc.StartFirstAdmin(ctx, name, username, password)
	if err != nil {
		return err
	}
	t.show("\nAdd the account to an authenticator app by typing in this secret:\n\n    %s\n\n"+
		"or by opening this link on the device that runs the app:\n\n    %s\n\n",
		admin.AuthenticatorText(), admin.AuthenticatorURI())

	for range codeAttempts {
		code, err := t.ask("Code from the app")
		if err != nil {
			return err
		}
		err = svc.FinishFirstAdmin(ctx, admin, code)
		if errors.Is(err, access.ErrWrongCode) {
			t.show("That code is wrong; check the app's clock and try again.\n")
			continue
		}
		if err != nil {
			return err
		}
		t.show("Admin %s is created. Sign in with the password and a code from the app.\n", username)
		return nil
	}
	return errors.New("no code matched; nothing was saved")
}
