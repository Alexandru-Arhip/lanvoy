package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/record"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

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

// openRecord connects to the record as the core's role and opens its
// secrets, for a command that needs both.
func openRecord(ctx context.Context, getenv func(string) string, t *terminal) (*pgxpool.Pool, []byte, *secrets.Box, error) {
	url := getenv(databaseURLVariable)
	if url == "" {
		return nil, nil, nil, fmt.Errorf("%s is not set", databaseURLVariable)
	}
	key, err := dataKey(getenv, t.warn)
	if err != nil {
		return nil, nil, nil, err
	}
	box, err := secrets.New(key)
	if err != nil {
		return nil, nil, nil, err
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("connect to the database: %w", err)
	}
	return pool, key, box, nil
}

// askAccount asks for a new account's name, user name and password, typed
// twice.
func askAccount(t *terminal) (name, username, password string, err error) {
	if name, err = t.ask("Full name"); err != nil {
		return "", "", "", err
	}
	if username, err = t.ask("User name"); err != nil {
		return "", "", "", err
	}
	password, err = askPassword(t, "Password")
	return name, username, password, err
}

// askPassword asks for a password twice, so a mistyped one is caught.
func askPassword(t *terminal, question string) (string, error) {
	password, err := t.askHidden(question)
	if err != nil {
		return "", err
	}
	again, err := t.askHidden(question + " again")
	if err != nil {
		return "", err
	}
	if password != again {
		return "", errors.New("the two passwords differ")
	}
	return password, nil
}

// clock reads the machine's time, and whether it was set over the network.
type clock func() (now time.Time, overNetwork bool)

// machineClock is the machine's own clock.
func machineClock() (time.Time, bool) { return time.Now(), timeFromNetwork() }

// clockText writes what a clock reads, in UTC, and how it was set.
func clockText(now time.Time, overNetwork bool) string {
	how := "set over the network"
	if !overNetwork {
		how = "not set over the network"
	}
	return now.UTC().Format("2006-01-02 15:04:05 UTC") + ", " + how
}

// confirmAuthenticator shows the secret an enrollment chose, and gives finish
// codes from the app until one is right, without the spaces apps show in
// them, as in "123 456". A wrong code asks for another: the secret, and in
// setup the recovery key, stay as they are, since the code only shows that
// the app holds the secret. Since a code follows the time, the machine's
// clock shows before the first code and with each wrong one.
func confirmAuthenticator(t *terminal, e *access.Enrollment, clk clock, finish func(code string) error) error {
	t.show("\nAdd the account to an authenticator app by typing in this secret:\n\n    %s\n\n"+
		"or by opening this link on the device that runs the app:\n\n    %s\n\n",
		e.AuthenticatorText(), e.AuthenticatorURI())
	t.show("Codes follow the time. This machine's clock reads %s.\n\n", clockText(clk()))
	for {
		code, err := t.ask("Code from the app")
		if err != nil {
			return err
		}
		err = finish(strings.Join(strings.Fields(code), ""))
		if !errors.Is(err, access.ErrWrongCode) {
			return err
		}
		t.show("That code is wrong. The app's device and this machine must agree on the time; this machine's clock reads %s. "+
			"Check both clocks, then try again.\n", clockText(clk()))
	}
}
