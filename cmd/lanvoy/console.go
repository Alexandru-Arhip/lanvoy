package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/recovery"
)

const (
	// stateDirectoryVariable names the folder systemd gives the console for
	// its state.
	stateDirectoryVariable = "STATE_DIRECTORY"

	// defaultStateDirectory is Lanvoy's state on the Lanvoy machine.
	defaultStateDirectory = "/var/lib/lanvoy"

	// setUpFile, in the state folder, marks the machine as set up; systemd
	// starts Lanvoy's service once it exists.
	setUpFile = "set-up"

	// clearScreen clears the console, so the recovery key does not stay on
	// it.
	clearScreen = "\x1b[H\x1b[2J\x1b[3J"
)

// consoleCommand runs the Lanvoy machine's console, which systemd shows on
// the machine's screen in place of the login prompt.
func consoleCommand(ctx context.Context, getenv func(string) string, t *terminal) error {
	pool, key, box, err := openRecord(ctx, getenv, t)
	if err != nil {
		return err
	}
	defer pool.Close()
	c := &console{
		t:        t,
		pool:     pool,
		access:   access.New(pool, box),
		dataKey:  key,
		certFile: getenv(certVariable),
		keyFile:  getenv(tlsKeyVariable),
		listen:   getenv(listenVariable),
		stateDir: getenv(stateDirectoryVariable),
		pause:    2 * time.Second,
	}
	if c.certFile == "" || c.keyFile == "" {
		return fmt.Errorf("%s and %s must both be set", certVariable, tlsKeyVariable)
	}
	return c.run(ctx)
}

// console sets the Lanvoy machine up, then shows where to open Lanvoy and
// recovers access with the recovery key, as design/concepts/security.md
// describes.
type console struct {
	t        *terminal
	pool     *pgxpool.Pool
	access   *access.Service
	dataKey  []byte
	certFile string
	keyFile  string
	listen   string
	stateDir string
	pause    time.Duration // Between a round that failed and the next.
}

// run goes round until the terminal closes: setup while the machine is not
// set up, then the machine's address and a recovery whenever asked. What
// fails is shown, and the round starts again.
func (c *console) run(ctx context.Context) error {
	for {
		err := c.round(ctx)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			c.t.show("\nThat stopped: %v. Nothing was saved; start again.\n\n", err)
			// As when PostgreSQL has yet to start: no faster than this.
			time.Sleep(c.pause)
		}
	}
}

func (c *console) round(ctx context.Context) error {
	switch err := c.access.FirstAdminAllowed(ctx); {
	case err == nil:
		if err := c.setUp(ctx); err != nil {
			return err
		}
	case !errors.Is(err, access.ErrAdminExists):
		return err
	}
	if err := c.markSetUp(); err != nil {
		return err
	}
	if err := c.showAddress(); err != nil {
		return err
	}
	if _, err := c.t.readLine(); err != nil {
		return err
	}
	return c.recover(ctx)
}

// setUp shows the recovery key once, makes the certificate, and creates the
// first admin, which saves the recovery key too: setup is done only when
// both are saved, so a setup cut short starts again from the beginning.
func (c *console) setUp(ctx context.Context) error {
	key, err := recovery.NewKey(c.dataKey)
	if err != nil {
		return err
	}
	c.t.show("Set up this Lanvoy machine.\n\n" +
		"1. The recovery key\n\n" +
		"Lanvoy shows this key once. Write it down and keep it offline, away from this\n" +
		"machine. It restores access when no admin can sign in, and reads the backups\n" +
		"and the secrets on a new Lanvoy machine. Without it, a lost machine means lost\n" +
		"secrets and history.\n\n")
	for _, line := range strings.Split(recovery.Format(key.Secret()), "\n") {
		c.t.show("    %s\n", line)
	}
	c.t.show("\n")
	for {
		typed, err := c.t.ask("Type the recovery key back, to show it was copied correctly")
		if err != nil {
			return err
		}
		if recovery.Normalize(typed) == key.Secret() {
			break
		}
		c.t.show("That differs from the recovery key; check the copy and type it again.\n")
	}
	c.t.show(clearScreen)

	hosts, err := machineNames()
	if err != nil {
		return err
	}
	if err := makeCertificate(c.certFile, c.keyFile, hosts); err != nil {
		return fmt.Errorf("make the certificate: %w", err)
	}

	c.t.show("2. The first admin\n\n")
	name, username, password, err := askAccount(c.t)
	if err != nil {
		return err
	}
	admin, err := c.access.StartFirstAdmin(ctx, name, username, password)
	if err != nil {
		return err
	}
	if err := confirmAuthenticator(c.t, admin, func(code string) error {
		return c.access.FinishSetup(ctx, admin, code, key)
	}); err != nil {
		return err
	}
	c.t.show("\nThis Lanvoy machine is set up, and %s is its first admin.\n", username)
	return nil
}

// markSetUp leaves the file that starts Lanvoy's service.
func (c *console) markSetUp() error {
	dir, _, _ := strings.Cut(c.stateDir, ":")
	if dir == "" {
		dir = defaultStateDirectory
	}
	f, err := os.OpenFile(filepath.Join(dir, setUpFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // systemd's folder, a constant name.
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("mark the machine as set up: %w", err)
	}
	return f.Close()
}

// showAddress shows where to open Lanvoy, and the certificate's fingerprint
// to check the browser against.
func (c *console) showAddress() error {
	fp, err := fingerprint(c.certFile)
	if err != nil {
		return err
	}
	addresses, err := machineAddresses()
	if err != nil {
		return err
	}
	c.t.show("\nOpen Lanvoy in a browser at:\n\n")
	for _, a := range addresses {
		c.t.show("    https://%s\n", hostPort(a, c.listen))
	}
	// 32 pairs do not fit an 80-column screen: 16 to a line.
	c.t.show("\nThe certificate's SHA-256 fingerprint, to compare with the one the browser shows:\n\n"+
		"    %s\n    %s\n\n", fp[:47], fp[48:])
	c.t.show("To recover access with the recovery key, press Enter.\n")
	return nil
}

// recover checks the recovery key, then restores an admin's access or creates
// a new admin.
func (c *console) recover(ctx context.Context) error {
	secret, err := c.t.askHidden("Recovery key")
	if err != nil {
		return err
	}
	proof, err := recovery.Check(ctx, c.pool, c.dataKey, secret)
	if err != nil {
		return err
	}
	c.t.show("\n1. Restore an admin's access, for an admin who lost their password or second factor\n" +
		"2. Create a new admin, for when no admin is left\n\n")
	choice, err := c.t.ask("Choose 1 or 2")
	if err != nil {
		return err
	}
	switch strings.TrimSpace(choice) {
	case "1":
		return c.restore(ctx, proof)
	case "2":
		return c.newAdmin(ctx, proof)
	}
	return errors.New("the choice is 1 or 2")
}

func (c *console) restore(ctx context.Context, proof recovery.Proof) error {
	admins, err := c.access.Admins(ctx)
	if err != nil {
		return err
	}
	c.t.show("\n")
	for i, a := range admins {
		c.t.show("%d. %s (%s)\n", i+1, a.Name, a.Username)
	}
	c.t.show("\n")
	choice, err := c.t.ask("Choose an admin")
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(strings.TrimSpace(choice))
	if err != nil || n < 1 || n > len(admins) {
		return fmt.Errorf("the choice is a number from 1 to %d", len(admins))
	}
	chosen := admins[n-1]
	password, err := askPassword(c.t, "New password")
	if err != nil {
		return err
	}
	e, err := c.access.StartRestore(ctx, chosen.PersonID, password)
	if err != nil {
		return err
	}
	if err := confirmAuthenticator(c.t, e, func(code string) error {
		return c.access.FinishRecovery(ctx, proof, e, code)
	}); err != nil {
		return err
	}
	c.t.show("\n%s's access is restored: sign in with the new password and a code from the app.\n"+
		"Everyone is told of the recovery at their next sign-in.\n", chosen.Name)
	return nil
}

func (c *console) newAdmin(ctx context.Context, proof recovery.Proof) error {
	c.t.show("\n")
	name, username, password, err := askAccount(c.t)
	if err != nil {
		return err
	}
	e, err := c.access.StartNewAdmin(ctx, name, username, password)
	if err != nil {
		return err
	}
	if err := confirmAuthenticator(c.t, e, func(code string) error {
		return c.access.FinishRecovery(ctx, proof, e, code)
	}); err != nil {
		return err
	}
	c.t.show("\nAdmin %s is created: sign in with the password and a code from the app.\n"+
		"Everyone is told of the recovery at their next sign-in.\n", username)
	return nil
}

// machineAddresses lists the machine's addresses that others can reach:
// neither loopback nor link-local.
func machineAddresses() ([]net.IP, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("read the machine's addresses: %w", err)
	}
	var ips []net.IP
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if ok && n.IP.IsGlobalUnicast() {
			ips = append(ips, n.IP)
		}
	}
	return ips, nil
}

// machineNames lists what the certificate names: the machine's host name and
// its addresses.
func machineNames() ([]string, error) {
	host, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("read the host name: %w", err)
	}
	ips, err := machineAddresses()
	if err != nil {
		return nil, err
	}
	names := []string{host}
	for _, ip := range ips {
		names = append(names, ip.String())
	}
	return names, nil
}

// hostPort writes an address with the port Lanvoy listens on, which HTTPS
// leaves out when it is 443.
func hostPort(ip net.IP, listen string) string {
	if listen == "" {
		listen = defaultListen
	}
	_, port, err := net.SplitHostPort(listen)
	if err != nil || port == "443" {
		if ip.To4() == nil {
			return "[" + ip.String() + "]"
		}
		return ip.String()
	}
	return net.JoinHostPort(ip.String(), port)
}
