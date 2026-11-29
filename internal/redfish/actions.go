package redfish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// The resets Lanvoy asks for.
const (
	On              = "On"
	ForceOff        = "ForceOff"
	GracefulRestart = "GracefulRestart"
	// GracefulShutdown presses the power button, which the operating system
	// answers by shutting down, if it listens.
	GracefulShutdown = "GracefulShutdown"
)

// Administrator is the role Lanvoy's own account holds: installing and
// wiping need virtual media and boot settings, which lesser roles often may
// not change.
const Administrator = "Administrator"

// Reset asks the interface to switch the system's power as kind says.
func (c *Client) Reset(ctx context.Context, systemPath, kind string) error {
	var s system
	if err := c.get(ctx, systemPath, &s); err != nil {
		return err
	}
	target := s.Actions.Reset.Target
	if target == "" {
		return errors.New("the management interface offers no power actions")
	}
	if len(s.Actions.Reset.Allowed) > 0 && !slices.Contains(s.Actions.Reset.Allowed, kind) {
		return fmt.Errorf("the management interface offers no %s; it offers %s", kind, strings.Join(s.Actions.Reset.Allowed, ", "))
	}
	_, err := c.send(ctx, http.MethodPost, target, map[string]string{"ResetType": kind})
	return err
}

// SignsIn reports whether the interface accepts the client's account.
func (c *Client) SignsIn(ctx context.Context, systemPath string) (bool, error) {
	var s system
	err := c.get(ctx, systemPath, &s)
	if errors.Is(err, ErrUnauthorized) {
		return false, nil
	}
	return err == nil, err
}

type account struct {
	ID       string `json:"@odata.id"`
	UserName string `json:"UserName"`
}

// SetAccount gives the account username the password and the role,
// enabled: it creates it, or sets the password of one that exists. Some
// interfaces keep accounts in fixed slots and refuse creating one; there,
// it fills the first empty slot.
func (c *Client) SetAccount(ctx context.Context, username, password, role string) error {
	var r serviceRoot
	if err := c.get(ctx, root, &r); err != nil {
		return err
	}
	if r.AccountService == nil {
		return errors.New("the management interface has no account service")
	}
	var service struct {
		Accounts *link `json:"Accounts"`
	}
	if err := c.get(ctx, r.AccountService.ID, &service); err != nil {
		return err
	}
	if service.Accounts == nil {
		return errors.New("the management interface lists no accounts")
	}
	accounts, err := members[account](ctx, c, service.Accounts)
	if err != nil {
		return err
	}
	fields := map[string]any{"Password": password, "RoleId": role, "Enabled": true}
	for _, a := range accounts {
		if a.UserName == username {
			_, err := c.send(ctx, http.MethodPatch, a.ID, fields)
			return err
		}
	}
	fields["UserName"] = username
	_, err = c.send(ctx, http.MethodPost, service.Accounts.ID, fields)
	var refused *Error
	if !errors.As(err, &refused) || refused.Status != http.StatusMethodNotAllowed {
		return err
	}
	for _, a := range accounts {
		if a.UserName == "" {
			_, err := c.send(ctx, http.MethodPatch, a.ID, fields)
			return err
		}
	}
	return errors.New("the management interface has no free account slot; remove an account on it first")
}
