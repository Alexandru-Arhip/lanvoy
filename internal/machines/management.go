package machines

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"

	"github.com/Alexandru-Arhip/lanvoy/internal/ipmi"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish"
)

// The protocols of the management interfaces Lanvoy connects.
const (
	Redfish = "redfish"
	IPMI    = "ipmi"
)

// passwordLength is the length of Lanvoy's own password on an interface:
// 20 characters over Redfish, which IPMI 2.0 also allows; 16 over IPMI,
// which every IPMI interface keeps whole.
func passwordLength(protocol string) int {
	if protocol == IPMI {
		return ipmi.PasswordLength
	}
	return 20
}

// powerCommand is what Lanvoy asks of an interface's power.
type powerCommand int

const (
	powerUp powerCommand = iota
	forceOff
	// powerButton presses the power button, which the operating system
	// answers by shutting down, if it listens.
	powerButton
	// cleanRestart restarts the system cleanly; IPMI has no such command.
	cleanRestart
)

// errNoCleanRestart is an interface that cannot restart a system cleanly in
// one command.
var errNoCleanRestart = errors.New("the interface has no clean restart")

// managementClient is a session on a management interface, signed in with
// Lanvoy's own account, over either protocol.
type managementClient interface {
	// State reads the power and the health, as each round does.
	State(ctx context.Context) (management.State, error)
	// Hardware is the full read.
	Hardware(ctx context.Context) (management.Hardware, management.State, error)
	Switch(ctx context.Context, command powerCommand) error
	// SignsIn reports whether the account signs in.
	SignsIn(ctx context.Context) (bool, error)
	// Console reads where the system's serial-over-LAN answers, or why it
	// is not offered.
	Console(ctx context.Context) (string, error)
	// VirtualMedia reports whether the interface offers a CD as virtual
	// media; InsertCD, InsertedCD and EjectCD work it, and BootOnceFromCD
	// has the system start from it once.
	VirtualMedia(ctx context.Context) (bool, error)
	InsertCD(ctx context.Context, address string) error
	InsertedCD(ctx context.Context) (string, error)
	EjectCD(ctx context.Context) error
	BootOnceFromCD(ctx context.Context) error
	Close()
}

// errIPMIMedia: IPMI has no virtual media; it installs nothing.
var errIPMIMedia = errors.New("IPMI offers no virtual media; connect the machine's interface over Redfish")

type redfishClient struct {
	c       *redfish.Client
	address string
	path    string
}

func (r redfishClient) State(ctx context.Context) (management.State, error) {
	return r.c.State(ctx, r.path)
}

func (r redfishClient) Hardware(ctx context.Context) (management.Hardware, management.State, error) {
	return r.c.Hardware(ctx, r.path)
}

func (r redfishClient) Switch(ctx context.Context, command powerCommand) error {
	kind := map[powerCommand]string{powerUp: redfish.On, forceOff: redfish.ForceOff,
		powerButton: redfish.GracefulShutdown, cleanRestart: redfish.GracefulRestart}[command]
	return r.c.Reset(ctx, r.path, kind)
}

func (r redfishClient) SignsIn(ctx context.Context) (bool, error) { return r.c.SignsIn(ctx, r.path) }

// Console: serial-over-LAN answers at the interface's own host, on the
// port IPMI listens on there.
func (r redfishClient) Console(ctx context.Context) (string, error) {
	port, err := r.c.Console(ctx, r.path)
	if err != nil {
		return "", err
	}
	host := r.address
	if h, _, err := net.SplitHostPort(r.address); err == nil {
		host = h
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

func (r redfishClient) VirtualMedia(ctx context.Context) (bool, error) {
	return r.c.VirtualMedia(ctx, r.path)
}

func (r redfishClient) InsertCD(ctx context.Context, address string) error {
	return r.c.InsertCD(ctx, r.path, address)
}

func (r redfishClient) InsertedCD(ctx context.Context) (string, error) {
	return r.c.InsertedCD(ctx, r.path)
}

func (r redfishClient) EjectCD(ctx context.Context) error { return r.c.EjectCD(ctx, r.path) }

func (r redfishClient) BootOnceFromCD(ctx context.Context) error {
	return r.c.BootOnceFromCD(ctx, r.path)
}

func (r redfishClient) Close() { r.c.Close() }

// ipmiClient reads each round's sensors by the definitions the last full
// read took, which the service keeps per machine: reading them takes
// dozens of requests.
type ipmiClient struct {
	c       *ipmi.Client
	s       *Service
	machine int64
	address string
}

func (i ipmiClient) State(ctx context.Context) (management.State, error) {
	defs, ok := i.s.sensorDefinitions.Load(i.machine)
	if !ok {
		read, err := i.c.Definitions(ctx)
		if err != nil {
			return management.State{}, err
		}
		i.s.sensorDefinitions.Store(i.machine, read)
		defs = read
	}
	return i.c.State(ctx, defs.([]ipmi.Definition))
}

func (i ipmiClient) Hardware(ctx context.Context) (management.Hardware, management.State, error) {
	hw, defs, state, err := i.c.Hardware(ctx)
	if err == nil {
		i.s.sensorDefinitions.Store(i.machine, defs)
	}
	return hw, state, err
}

func (i ipmiClient) Switch(ctx context.Context, command powerCommand) error {
	switch command {
	case powerUp:
		return i.c.Control(ctx, ipmi.PowerUp)
	case forceOff:
		return i.c.Control(ctx, ipmi.PowerDown)
	case powerButton:
		return i.c.Control(ctx, ipmi.SoftShutdown)
	case cleanRestart:
		return errNoCleanRestart
	}
	return fmt.Errorf("no such power command: %d", command)
}

// SignsIn: the session is signed in already.
func (i ipmiClient) SignsIn(context.Context) (bool, error) { return true, nil }

// Console: serial-over-LAN answers on the interface itself.
func (i ipmiClient) Console(ctx context.Context) (string, error) {
	return i.address, i.c.ConsoleState(ctx)
}

func (i ipmiClient) VirtualMedia(context.Context) (bool, error) { return false, nil }

func (i ipmiClient) InsertCD(context.Context, string) error { return errIPMIMedia }

func (i ipmiClient) InsertedCD(context.Context) (string, error) { return "", nil }

func (i ipmiClient) EjectCD(context.Context) error { return nil }

func (i ipmiClient) BootOnceFromCD(context.Context) error { return errIPMIMedia }

func (i ipmiClient) Close() { i.c.Close() }
