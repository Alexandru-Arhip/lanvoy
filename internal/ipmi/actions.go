package ipmi

import (
	"context"
	"errors"
	"fmt"

	"github.com/bougou/go-ipmi/pkg/command/app"
	"github.com/bougou/go-ipmi/pkg/types"
)

// PasswordLength is the length of Lanvoy's own password on an IPMI
// interface: every interface keeps 16 bytes whole, while some cut a 20-byte
// password to 16 without saying so, which then signs in no more.
const PasswordLength = 16

// firstSlot is the first user slot Lanvoy fills: slot 1 is the anonymous
// user, and slot 2 usually the vendor's administrator.
const firstSlot = 3

// ErrNoFreeSlot is an interface whose user slots are all taken.
var ErrNoFreeSlot = errors.New("the IPMI interface has no free user slot; remove an account on it first")

// SetAccount gives the account named username password, as administrator
// on the channel Lanvoy reaches the interface on, with IPMI messaging and
// serial-over-LAN allowed: in its slot where it exists, otherwise in the
// first empty slot.
func (c *Client) SetAccount(ctx context.Context, username, password string) error {
	channel, err := c.channel(ctx)
	if err != nil {
		return err
	}
	slot, empty, err := c.slots(ctx, channel, username)
	if err != nil {
		return err
	}
	if slot == 0 {
		if empty == 0 {
			return ErrNoFreeSlot
		}
		slot = empty
		if _, err := c.c.SetUsername(ctx, slot, username); err != nil {
			return c.failed(fmt.Sprintf("name user slot %d %s", slot, username), err)
		}
	}
	if _, err := c.c.SetUserPassword(ctx, slot, password, len(password) > 16); err != nil {
		return c.failed("set the password of "+username, err)
	}
	if _, err := c.c.SetUserAccess(ctx, &app.SetUserAccessRequest{
		EnableChanging: true, EnableIPMIMessaging: true, EnableLinkAuth: true,
		ChannelNumber: channel, UserID: slot, MaxPrivLevel: uint8(types.PrivilegeLevelAdministrator),
	}); err != nil {
		return c.failed("make "+username+" an administrator", err)
	}
	if err := c.c.EnableUser(ctx, slot); err != nil {
		return c.failed("enable "+username, err)
	}
	err = c.c.Exchange(ctx, &app.SetUserPayloadAccessRequest{
		ChannelNumber: channel, UserID: slot, Operation: app.SetUserPayloadAccessOperationEnable, PayloadTypeSOL: true,
	}, &app.SetUserPayloadAccessResponse{})
	var answer *types.ResponseError
	if errors.As(err, &answer) && answer.CompletionCode() == types.CodeInvalidCommand {
		// An interface without the command keeps no access per account.
		return nil
	}
	if err != nil {
		return c.failed("let "+username+" use serial-over-LAN", err)
	}
	return nil
}

// slots finds the slot of the account named username on channel, and the
// first empty slot from firstSlot; zero for none.
func (c *Client) slots(ctx context.Context, channel uint8, username string) (slot, empty uint8, err error) {
	access, err := c.c.GetUserAccess(ctx, channel, 1)
	if err != nil {
		return 0, 0, c.failed("read the user slots", err)
	}
	for id := uint8(firstSlot); id <= access.MaxUsersIDCount && id != 0; id++ {
		if id <= access.FixedNameUseIDsCount {
			continue
		}
		r, err := c.c.GetUsername(ctx, id)
		var answer *types.ResponseError
		switch {
		case errors.As(err, &answer) && answer.CompletionCode() == types.CodeRequestDataFieldInvalid:
			// What interfaces answer for a slot nobody holds.
			r = &app.GetUsernameResponse{}
		case err != nil:
			// A slot the interface will not describe is no slot to fill.
			continue
		}
		if r.Username == username {
			return id, empty, nil
		}
		if r.Username == "" && empty == 0 {
			empty = id
		}
	}
	return 0, empty, nil
}
