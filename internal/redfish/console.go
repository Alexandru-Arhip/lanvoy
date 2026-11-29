package redfish

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// ErrNoConsole is an interface whose serial console is not reached over
// IPMI's serial-over-LAN, the one way Lanvoy opens a console.
var ErrNoConsole = errors.New("no serial-over-LAN")

// ipmiPort is IPMI's own port, where an interface that names none listens.
const ipmiPort = 623

// Console reads where the system's serial console is reached over IPMI: the
// port IPMI answers on, at the interface's own host. An interface that
// reaches its console otherwise, or whose IPMI over the network is off,
// gives ErrNoConsole, with the reason.
func (c *Client) Console(ctx context.Context, systemPath string) (int, error) {
	var s system
	if err := c.get(ctx, systemPath, &s); err != nil {
		return 0, err
	}
	if len(s.Links.ManagedBy) == 0 {
		return 0, fmt.Errorf("%w: the interface names no manager of the system", ErrNoConsole)
	}
	// Older interfaces list the ways in; newer ones describe each.
	var manager struct {
		NetworkProtocol *link `json:"NetworkProtocol"`
		SerialConsole   struct {
			ServiceEnabled        bool     `json:"ServiceEnabled"`
			ConnectTypesSupported []string `json:"ConnectTypesSupported"`
			IPMI                  *struct {
				ServiceEnabled bool `json:"ServiceEnabled"`
			} `json:"IPMI"`
		} `json:"SerialConsole"`
	}
	if err := c.get(ctx, s.Links.ManagedBy[0].ID, &manager); err != nil {
		return 0, err
	}
	console := manager.SerialConsole
	overIPMI := console.ServiceEnabled && slices.Contains(console.ConnectTypesSupported, "IPMI") ||
		console.IPMI != nil && console.IPMI.ServiceEnabled
	if !overIPMI {
		return 0, fmt.Errorf("%w: the interface's serial console is not reached over IPMI", ErrNoConsole)
	}
	if manager.NetworkProtocol == nil {
		return ipmiPort, nil
	}
	var protocols struct {
		IPMI *struct {
			ProtocolEnabled bool `json:"ProtocolEnabled"`
			Port            int  `json:"Port"`
		} `json:"IPMI"`
	}
	if err := c.get(ctx, manager.NetworkProtocol.ID, &protocols); err != nil {
		if missing(err) {
			return ipmiPort, nil
		}
		return 0, err
	}
	switch {
	case protocols.IPMI == nil:
		return ipmiPort, nil
	case !protocols.IPMI.ProtocolEnabled:
		return 0, fmt.Errorf("%w: IPMI over the network is off on the interface", ErrNoConsole)
	case protocols.IPMI.Port > 0 && protocols.IPMI.Port < 65536:
		return protocols.IPMI.Port, nil
	}
	return ipmiPort, nil
}
