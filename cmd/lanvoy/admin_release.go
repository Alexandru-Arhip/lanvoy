//go:build !dev

package main

import (
	"context"
	"errors"
)

// createAdminCommand refuses in a release build: the first admin is created
// at the Lanvoy machine's console, together with the recovery key.
func createAdminCommand(context.Context, func(string) string, *terminal) error {
	return errors.New("the first admin is created when the Lanvoy machine is set up at its console")
}
