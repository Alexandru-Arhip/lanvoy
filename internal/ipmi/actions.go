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
// on the channel Lanvoy reaches the interface on, with IPMI messaging
// allowed: in its slot where it exists, otherwise in the first empty slot.
func (c *Client) SetAccount(ctx context.Context, username, password string) error {
	info, err := c.c.GetChannelInfo(ctx, types.ChannelNumberSelf)
	if err != nil {
		return c.failed("read the channel", err)
	}
	channel := info.ActualChannelNumber
	access, err := c.c.GetUserAccess(ctx, channel, 1)
	if err != nil {
		return c.failed("read the user slots", err)
	}
	slot, empty := uint8(0), uint8(0)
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
			slot = id
			break
		}
		if r.Username == "" && empty == 0 {
			empty = id
		}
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
	return nil
}
