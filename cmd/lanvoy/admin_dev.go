//go:build dev

package main

import (
	"context"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
)

// createAdminCommand creates the first admin without a recovery key, which
// only development builds may do; the Lanvoy machine's console sets it up
// with one.
func createAdminCommand(ctx context.Context, getenv func(string) string, t *terminal) error {
	pool, _, box, err := openRecord(ctx, getenv, t)
	if err != nil {
		return err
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
	name, username, password, err := askAccount(t)
	if err != nil {
		return err
	}
	admin, err := svc.StartFirstAdmin(ctx, name, username, password)
	if err != nil {
		return err
	}
	if err := confirmAuthenticator(t, admin, machineClock, func(code string) error {
		return svc.FinishFirstAdmin(ctx, admin, code)
	}); err != nil {
		return err
	}
	t.show("Admin %s is created. Sign in with the password and a code from the app.\n", username)
	return nil
}
