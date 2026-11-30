package machines

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/ipmi"
)

// TextConsole is a machine's text console, open: what its serial port
// shows, to read, and what is typed to it, to write.
type TextConsole interface {
	io.ReadWriteCloser
	// Done closes once the console has closed, whichever end closed it.
	Done() <-chan struct{}
}

// ConsoleOffered returns a machine whose console Lanvoy offers now, or why
// it does not: a management interface that answers, whose last full read
// found serial-over-LAN, as design/features/bare-metal.md says. Any machine
// with one qualifies, an observed one too.
func (s *Service) ConsoleOffered(ctx context.Context, id int64) (Machine, error) {
	m, err := s.Machine(ctx, id)
	if err != nil {
		return Machine{}, err
	}
	i := m.Management
	switch {
	case i == nil:
		return Machine{}, fmt.Errorf("%s has no management interface; connect one first", m.HostName)
	case !i.Reachable:
		return Machine{}, fmt.Errorf("%s's management interface has been unreachable since %s (%s)",
			m.HostName, i.ReadAt.Format(time.RFC3339), i.ReadError)
	case i.Console == nil:
		return Machine{}, fmt.Errorf("%s's management interface has not been read yet; try again in a minute", m.HostName)
	case i.Console.Note != "":
		return Machine{}, fmt.Errorf("%s has no console: %s", m.HostName, i.Console.Note)
	}
	return m, nil
}

// OpenConsole opens a machine's text console: serial-over-LAN, over IPMI,
// signed in with Lanvoy's own account, on its IPMI interface, or for a
// machine connected over Redfish at the IPMI port its interface names, since
// most interfaces share their accounts between the two. Where the interface
// does not let Lanvoy's account use serial-over-LAN, Lanvoy lets it, and
// changes nothing else.
func (s *Service) OpenConsole(ctx context.Context, id int64) (TextConsole, error) {
	if what, held := s.consoleHolders.Load(id); held {
		return nil, fmt.Errorf("%s holds this console; it opens once that is done", what)
	}
	return s.openConsole(ctx, id)
}

// openConsole opens a machine's text console, for Lanvoy's own use too.
func (s *Service) openConsole(ctx context.Context, id int64) (TextConsole, error) {
	m, err := s.ConsoleOffered(ctx, id)
	if err != nil {
		return nil, err
	}
	i := m.Management
	username, password, err := s.interfaceAccount(ctx, i)
	if err != nil {
		return nil, err
	}
	var suites []uint8
	if i.Protocol == IPMI {
		suites = []uint8{i.CipherSuite}
	}
	dial := func() (*ipmi.Client, error) {
		return ipmi.Dial(ctx, i.Console.Address, username, password, suites...)
	}
	open := func() (*ipmi.Console, error) {
		c, err := dial()
		if err != nil {
			return nil, err
		}
		k, err := c.OpenConsole(ctx)
		if err != nil {
			c.Close()
		}
		return k, err
	}
	k, err := open()
	if errors.Is(err, ipmi.ErrConsoleNotAllowed) {
		// The access applies from the next session on.
		var c *ipmi.Client
		if c, err = dial(); err == nil {
			err = c.AllowConsole(ctx, username)
			c.Close()
		}
		if err == nil {
			k, err = open()
		}
	}
	switch {
	case errors.Is(err, ipmi.ErrConsoleHeld):
		return nil, fmt.Errorf("someone outside Lanvoy holds %s's console: %w", m.HostName, err)
	case errors.Is(err, ipmi.ErrUnauthorized) && i.Protocol == Redfish:
		return nil, fmt.Errorf("open %s's console at %s: the interface does not take Lanvoy's Redfish account over IPMI: %w",
			m.HostName, i.Console.Address, err)
	case err != nil:
		return nil, fmt.Errorf("open %s's console: %w", m.HostName, err)
	}
	return k, nil
}
