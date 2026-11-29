package ipmi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/bougou/go-ipmi/pkg/command/app"
	"github.com/bougou/go-ipmi/pkg/command/transport"
	"github.com/bougou/go-ipmi/pkg/types"
)

// Why a console does not open.
var (
	// ErrConsoleOff is an interface whose serial-over-LAN is off.
	ErrConsoleOff = errors.New("serial-over-LAN is off on the interface")
	// ErrConsoleNotAllowed is an account the interface does not let use
	// serial-over-LAN.
	ErrConsoleNotAllowed = errors.New("the interface does not let Lanvoy's account use serial-over-LAN")
	// ErrConsoleHeld is serial-over-LAN another session holds.
	ErrConsoleHeld = errors.New("another session holds the interface's serial-over-LAN")
)

// KeepAlive is how often an open console asks the interface something while
// nothing else passes: an interface ends a session that stays silent for a
// minute.
var KeepAlive = 20 * time.Second

// ConsoleState reports whether serial-over-LAN is on, on the channel Lanvoy
// reaches the interface on: nil, or ErrConsoleOff.
func (c *Client) ConsoleState(ctx context.Context) error {
	channel, err := c.channel(ctx)
	if err != nil {
		return err
	}
	enable := &types.SOLConfigParam_SOLEnable{}
	if err := c.c.GetSOLConfigParamFor(ctx, channel, enable); err != nil {
		return c.failed("read whether serial-over-LAN is on", err)
	}
	if !enable.EnableSOLPayload {
		return ErrConsoleOff
	}
	return nil
}

// AllowConsole lets the account named username use serial-over-LAN on the
// channel Lanvoy reaches the interface on; it changes nothing else.
func (c *Client) AllowConsole(ctx context.Context, username string) error {
	channel, err := c.channel(ctx)
	if err != nil {
		return err
	}
	slot, _, err := c.slots(ctx, channel, username)
	if err != nil {
		return err
	}
	if slot == 0 {
		return fmt.Errorf("the IPMI interface at %s has no account named %s", c.address, username)
	}
	if err := c.c.Exchange(ctx, &app.SetUserPayloadAccessRequest{
		ChannelNumber: channel, UserID: slot, Operation: app.SetUserPayloadAccessOperationEnable, PayloadTypeSOL: true,
	}, &app.SetUserPayloadAccessResponse{}); err != nil {
		return c.failed("let "+username+" use serial-over-LAN", err)
	}
	return nil
}

// channel is the channel Lanvoy reaches the interface on.
func (c *Client) channel(ctx context.Context) (uint8, error) {
	info, err := c.c.GetChannelInfo(ctx, types.ChannelNumberSelf)
	if err != nil {
		return 0, c.failed("read the channel", err)
	}
	return info.ActualChannelNumber, nil
}

// Console is serial-over-LAN, open: what the system writes to its serial
// port, to read, and what is typed to it, to write. It owns the session it
// came on, which closing it ends.
type Console struct {
	c      *Client
	out    *io.PipeReader
	in     *io.PipeWriter
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// OpenConsole activates serial-over-LAN, signed and encrypted as the session
// is, and streams it until the console is closed, the interface ends it, or
// ctx ends.
func (c *Client) OpenConsole(ctx context.Context) (*Console, error) {
	_, err := c.c.ActivatePayload(ctx, &transport.ActivatePayloadRequest{
		PayloadType: types.PayloadTypeSOL, PayloadInstance: 1, EnableEncryption: true, EnableAuthentication: true,
	})
	var answer *types.ResponseError
	switch {
	case errors.As(err, &answer) && answer.CompletionCode() == types.CodeActivatePayloadAlreadyActive:
		return nil, ErrConsoleHeld
	case errors.As(err, &answer) && answer.CompletionCode() == types.CodeActivatePayloadTypeDisabled:
		return nil, ErrConsoleOff
	case errors.As(err, &answer) && answer.CompletionCode() == types.CodeInsufficientPrivilege:
		return nil, ErrConsoleNotAllowed
	case err != nil:
		return nil, c.failed("open serial-over-LAN", err)
	}
	streamCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	inRead, inWrite := io.Pipe()
	outRead, outWrite := io.Pipe()
	k := &Console{c: c, out: outRead, in: inWrite, cancel: cancel, done: make(chan struct{})}
	go func() {
		err := c.c.SOLStream(streamCtx, inRead, outWrite)
		if err == nil || streamCtx.Err() != nil {
			err = io.EOF
		}
		_ = outWrite.CloseWithError(err)
		_ = inRead.Close()
		_ = k.Close()
	}()
	interval := KeepAlive
	go func() {
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-k.done:
				return
			case <-tick.C:
				if _, err := c.c.GetDeviceID(streamCtx); err != nil && streamCtx.Err() == nil {
					_ = outWrite.CloseWithError(c.failed("keep the console open", err))
					_ = k.Close()
					return
				}
			}
		}
	}()
	return k, nil
}

// Read reads what the system wrote to its serial port.
func (k *Console) Read(p []byte) (int, error) { return k.out.Read(p) }

// Write types p.
func (k *Console) Write(p []byte) (int, error) { return k.in.Write(p) }

// Done closes once the console has closed, whichever end closed it.
func (k *Console) Done() <-chan struct{} { return k.done }

// Close ends the session, which deactivates serial-over-LAN, as IPMI's
// specification has an interface do with the payloads a closing session
// activated.
func (k *Console) Close() error {
	k.once.Do(func() {
		close(k.done)
		k.cancel()
		_ = k.in.Close()
		k.c.Close()
	})
	return nil
}
