package main

import (
	"bufio"
	"context"
	"encoding/json"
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

	"filippo.io/age"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/backups"
	"github.com/Alexandru-Arhip/lanvoy/internal/certificate"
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
		listen:   getenv(listenVariable),
		stateDir: getenv(stateDirectoryVariable),
		pause:    2 * time.Second,
		clock:    machineClock,

		restoreDir:  restoreDir,
		setupSocket: setupSocket,
		interfaces:  wiredInterfaces,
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
	listen   string
	stateDir string
	pause    time.Duration // Between a round that failed and the next.
	clock    clock         // The machine's, which codes from the app follow.

	restoreDir  string // Where a backup to restore is downloaded.
	setupSocket string // Where the setup helper listens.
	// interfaces lists the interfaces an address can be set on.
	interfaces func() ([]net.Interface, error)
}

// run goes round until the terminal closes: setup while the machine is not
// set up, then the machine's address and a recovery whenever asked. What
// fails is shown, and the round starts again.
func (c *console) run(ctx context.Context) error {
	for {
		err := c.round(ctx)
		if errors.Is(err, io.EOF) || errors.Is(err, errStopped) {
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
		if err := c.setUpOrRestore(ctx); err != nil {
			return err
		}
	case !errors.Is(err, access.ErrAdminExists):
		return err
	}
	if err := c.markSetUp(); err != nil {
		return err
	}
	if err := c.showAddress(ctx); err != nil {
		return err
	}
	if _, err := c.t.readLine(); err != nil {
		return err
	}
	return c.recover(ctx)
}

// firmwareSettings are the requirements Lanvoy cannot read from the machine,
// as design/architecture.md lists them, shown before it holds anything.
const firmwareSettings = "In this machine's firmware, which Lanvoy cannot read:\n" +
	"- a setup password;\n" +
	"- booting from the internal disk alone, every other medium turned off;\n" +
	"- Secure Boot off, until Lanvoy's releases boot through it.\n" +
	"The first two keep anyone at this console from booting another system to read\n" +
	"Lanvoy's secrets.\n\n"

// setUpOrRestore sets a fresh machine up, or restores it from a backup;
// either may follow setting its address by hand.
func (c *console) setUpOrRestore(ctx context.Context) error {
	for {
		c.t.show("This Lanvoy machine is not set up. %s\n\n"+firmwareSettings+
			"1. Set up a new Lanvoy machine\n"+
			"2. Restore a Lanvoy machine from a backup, with its recovery key\n"+
			"3. Set this machine's address by hand\n\n", addressesLine())
		choice, err := c.t.ask("Choose 1, 2 or 3")
		if err != nil {
			return err
		}
		switch strings.TrimSpace(choice) {
		case "1":
			return c.setUp(ctx)
		case "2":
			return c.restoreFromBackup(ctx)
		case "3":
			if err := c.setAddressByHand(ctx); err != nil {
				return err
			}
		default:
			return errors.New("the choice is 1, 2 or 3")
		}
	}
}

// restoreFromBackup finds a backup in the company's storage, downloads it still
// encrypted, checks that the recovery key opens it, and hands both to the
// setup helper, which restores the record as root and seals the data key
// to this machine's TPM.
func (c *console) restoreFromBackup(ctx context.Context) error {
	c.t.show("\nRestore a Lanvoy machine from a backup.\n\nWhere the backups are:\n\n")
	var d backups.Destination
	var err error
	for _, q := range []struct {
		question string
		answer   *string
	}{
		{"Endpoint, such as https://s3.example.com", &d.Endpoint},
		{"Bucket", &d.Bucket},
		{"Prefix, such as lanvoy/, or Enter for none", &d.Prefix},
		{"Access key", &d.AccessKey},
	} {
		if *q.answer, err = c.t.ask(q.question); err != nil {
			return err
		}
		*q.answer = strings.TrimSpace(*q.answer)
	}
	if d.SecretKey, err = c.t.askHidden("Its secret"); err != nil {
		return err
	}
	if err := d.Validate(); err != nil {
		return err
	}

	found, err := backups.List(ctx, d)
	if backups.UnknownAuthority(err) {
		fp, fpErr := backups.PeerFingerprint(ctx, d.Endpoint)
		if fpErr != nil {
			return fpErr
		}
		c.t.show("\nNo authority this machine knows signed the storage's certificate. Its SHA-256 fingerprint is:\n\n"+
			"    %s\n    %s\n\n", fp[:47], fp[48:])
		answer, askErr := c.t.ask("Type yes to trust this certificate for the restore")
		if askErr != nil {
			return askErr
		}
		if strings.TrimSpace(answer) != "yes" {
			return errors.New("the storage's certificate is not trusted")
		}
		d.Fingerprint = fp
		found, err = backups.List(ctx, d)
	}
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return fmt.Errorf("the bucket %s holds no backups under the prefix %q", d.Bucket, d.Prefix)
	}
	found = found[:min(len(found), 10)]
	c.t.show("\nThe latest backups:\n\n")
	for i, o := range found {
		c.t.show("%d. %s, %d bytes\n", i+1, o.Name, o.Size)
	}
	c.t.show("\n")
	choice, err := c.t.ask("Choose a backup")
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(strings.TrimSpace(choice))
	if err != nil || n < 1 || n > len(found) {
		return fmt.Errorf("the choice is a number from 1 to %d", len(found))
	}
	key, err := c.t.askHidden("Recovery key")
	if err != nil {
		return err
	}
	identity, err := age.ParseX25519Identity(recovery.Normalize(key))
	if err != nil {
		return recovery.ErrMistyped
	}

	c.t.show("\nDownloading %s.\n", found[n-1].Name)
	if err := os.MkdirAll(c.restoreDir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(c.restoreDir, "backup.tar.age")
	f, err := os.Create(path) //nolint:gosec // A fixed name in the console's own folder.
	if err != nil {
		return err
	}
	err = backups.Download(ctx, d, found[n-1].Name, f)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := opens(path, identity); err != nil {
		return err
	}
	if err := c.askHelper(ctx, setupRequest{Action: restoreAction, Backup: path, RecoveryKey: recovery.Normalize(key)}); err != nil {
		return err
	}
	c.t.show("\nThis Lanvoy machine is restored, and Lanvoy starts. Its admins sign in as before.\n")
	return nil
}

// opens checks that the recovery key opens the downloaded backup.
func opens(path string, identity age.Identity) error {
	f, err := os.Open(path) //nolint:gosec // The console's own download.
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = backups.Open(f, identity)
	return err
}

// askHelper hands a request to the setup helper and shows its steps.
func (c *console) askHelper(ctx context.Context, req setupRequest) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", c.setupSocket)
	if err != nil {
		return fmt.Errorf("reach the setup helper: %w", err)
	}
	defer func() { _ = conn.Close() }()
	line, _ := json.Marshal(req)
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("reach the setup helper: %w", err)
	}
	replies := bufio.NewScanner(conn)
	for replies.Scan() {
		var r setupReply
		if err := json.Unmarshal(replies.Bytes(), &r); err != nil {
			return fmt.Errorf("read the setup helper: %w", err)
		}
		switch {
		case r.Error != "":
			return errors.New(r.Error)
		case r.Done:
			return nil
		default:
			c.t.show("%s.\n", r.Step)
		}
	}
	return errors.New("the setup helper stopped before it finished")
}

// keyStoredPrompt asks the person setting the machine up to go on once the
// recovery key is copied and stored; setup does not ask for it back.
const keyStoredPrompt = "Press Enter once the recovery key is copied and stored"

// setUp shows the recovery key once, makes the certificate, and creates the
// first admin, which saves the recovery key and the certificate too: setup
// is done only when all three are saved, so a setup cut short starts again
// from the beginning.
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
	c.t.show("\n" +
		"Copy this key now, exactly as shown, onto paper or into a password manager,\n" +
		"and store it away from this machine. It is the only way back to Lanvoy's\n" +
		"secrets and history: Lanvoy never shows it again, and keeps no copy it can\n" +
		"read.\n\n")
	if _, err := c.t.ask(keyStoredPrompt); err != nil {
		return err
	}
	c.t.show(clearScreen)

	hosts, err := machineNames()
	if err != nil {
		return err
	}
	cert, err := certificate.Generate(hosts, time.Now())
	if err != nil {
		return err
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
	if err := confirmAuthenticator(c.t, admin, c.clock, func(code string) error {
		return c.access.FinishSetup(ctx, admin, code, key, cert)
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
func (c *console) showAddress(ctx context.Context) error {
	served, err := certificate.Served(ctx, c.pool)
	if err != nil {
		return err
	}
	fp := served.Fingerprint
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
	if err := confirmAuthenticator(c.t, e, c.clock, func(code string) error {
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
	if err := confirmAuthenticator(c.t, e, c.clock, func(code string) error {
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
