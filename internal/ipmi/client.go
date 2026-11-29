// Package ipmi is Lanvoy's IPMI client for management interfaces, as
// design/features/bare-metal.md describes them: it signs in over IPMI 2.0
// with cipher suite 17 or 3 only, which sign and encrypt every message;
// checks every reply against the session's integrity key, which go-ipmi
// leaves unchecked; reads the power, the sensors and what identifies the
// system; switches the power; and creates Lanvoy's own account.
package ipmi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bougou/go-ipmi/pkg/client"
	"github.com/bougou/go-ipmi/pkg/types"
)

// Port is IPMI's own UDP port, where an address without one points.
const Port = 623

// CipherSuites are the suites Lanvoy signs in with, best first: 17 signs
// with SHA-256, 3 with SHA-1, and both encrypt with AES-128.
var CipherSuites = []uint8{17, 3}

// RequestTimeout bounds one request; a reply that does not come is asked for
// again, twice.
const RequestTimeout = 2 * time.Second

// ErrUnauthorized is a user name or password the interface refuses.
var ErrUnauthorized = errors.New("the IPMI interface refuses the user name or the password")

// Client is a session on one interface, signed in.
type Client struct {
	address string
	suite   uint8
	c       *client.Client
}

// CheckAddress checks that an address is a host, with a port when it is not
// IPMI's own.
func CheckAddress(address string) error {
	_, _, err := split(address)
	return err
}

func split(address string) (string, int, error) {
	if address == "" || strings.ContainsAny(address, "/?#@ ") {
		return "", 0, fmt.Errorf("%q is no IPMI interface address: give a host, with its port when it is not %d", address, Port)
	}
	host, port := address, Port
	if h, p, err := net.SplitHostPort(address); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", 0, fmt.Errorf("%q has no valid port", address)
		}
		host, port = h, n
	} else if strings.Count(address, ":") == 1 {
		return "", 0, fmt.Errorf("%q has no valid port", address)
	}
	if host == "" {
		return "", 0, fmt.Errorf("%q names no host", address)
	}
	return strings.Trim(host, "[]"), port, nil
}

// Dial signs in with username and password, with the first of suites that
// the interface offers, CipherSuites when none are given, and as
// administrator.
func Dial(ctx context.Context, address, username, password string, suites ...uint8) (*Client, error) {
	host, port, err := split(address)
	if err != nil {
		return nil, err
	}
	if len(suites) == 0 {
		suites = CipherSuites
	}
	try := suites
	if offered, err := offeredSuites(ctx, host, port); err == nil {
		try = slices.DeleteFunc(slices.Clone(suites), func(s uint8) bool { return !slices.Contains(offered, s) })
		if len(try) == 0 {
			return nil, fmt.Errorf("the IPMI interface at %s offers cipher suites %s, and Lanvoy signs in only with %s, which sign and encrypt every message",
				address, listed(offered), listed(suites))
		}
	}
	var failures []error
	for _, suite := range try {
		c, err := connect(ctx, host, port, username, password, suite)
		if err == nil {
			return &Client{address: address, suite: suite, c: c}, nil
		}
		if errors.Is(err, ErrUnauthorized) || ctx.Err() != nil {
			return nil, err
		}
		failures = append(failures, fmt.Errorf("cipher suite %d: %w", suite, err))
	}
	return nil, fmt.Errorf("sign in to the IPMI interface at %s: %w", address, errors.Join(failures...))
}

// offeredSuites asks the interface, before signing in, which cipher suites it
// offers on the channel it answers on.
func offeredSuites(ctx context.Context, host string, port int) ([]uint8, error) {
	c, err := client.NewClient(host, port, "", "")
	if err != nil {
		return nil, err
	}
	c.WithTimeout(RequestTimeout).WithRetry(2)
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	records, err := c.GetAllChannelCipherSuites(ctx, types.ChannelNumberSelf)
	if err != nil {
		return nil, err
	}
	var ids []uint8
	for _, r := range records {
		ids = append(ids, uint8(r.CipherSuitID))
	}
	return ids, nil
}

func connect(ctx context.Context, host string, port int, username, password string, suite uint8) (*client.Client, error) {
	c, err := client.NewClient(host, port, username, password)
	if err != nil {
		return nil, err
	}
	c.WithTimeout(RequestTimeout).WithRetry(2).
		WithCipherSuiteID(types.CipherSuiteID(suite)).
		WithMaxPrivilegeLevel(types.PrivilegeLevelAdministrator).
		WithUDPProxy(dialer{g: &guard{password: password}})
	if err := c.Connect(ctx); err != nil {
		_ = c.Close(context.WithoutCancel(ctx))
		if refused(err) {
			return nil, ErrUnauthorized
		}
		return nil, err
	}
	return c, nil
}

// refused reports whether a failed sign-in failed on the user name or the
// password. go-ipmi joins the errors of its tries into text, which keeps no
// error to compare, so the text tells.
func refused(err error) bool {
	msg := err.Error()
	for _, reason := range []string{
		client.ErrRAKPAuthentication.Error(),
		types.NewRmcpStatusError(types.RmcpStatusCodeUnauthorizedName).Error(),
		types.NewRmcpStatusError(types.RmcpStatusCodeUnauthorizedRoleOfPriLevel).Error(),
	} {
		if strings.Contains(msg, reason) {
			return true
		}
	}
	return false
}

func listed(suites []uint8) string {
	text := make([]string, len(suites))
	for i, s := range suites {
		text[i] = strconv.Itoa(int(s))
	}
	return strings.Join(text, ", ")
}

// CipherSuite is the cipher suite the session signs and encrypts with.
func (c *Client) CipherSuite() uint8 { return c.suite }

// Close ends the session.
func (c *Client) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), RequestTimeout)
	defer cancel()
	_ = c.c.Close(ctx)
}

// failed names the interface in an error from a request.
func (c *Client) failed(what string, err error) error {
	return fmt.Errorf("%s through the IPMI interface at %s: %w", what, c.address, err)
}
