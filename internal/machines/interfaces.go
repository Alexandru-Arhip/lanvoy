package machines

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/ipmi"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish"
)

// ConnectInterfaceKind is the action that connects a machine's management
// interface: an access change, as design/features/bare-metal.md says.
const ConnectInterfaceKind = "connect-interface"

// ManagementInterface is a machine's management interface as the record
// holds it: one per machine, over Redfish or IPMI.
type ManagementInterface struct {
	MachineID int64
	Protocol  string
	Address   string
	// Certificate is the one a Redfish interface showed when it was
	// connected; SystemPath, where it manages the system. CipherSuite is
	// the one an IPMI interface signs and encrypts with.
	Certificate string
	SystemPath  string
	CipherSuite uint8
	// UUID and SerialNumber are the system's, as the interface reports
	// them.
	UUID         string
	SerialNumber string
	ConnectedAt  time.Time

	// State is the power and health read each round, at ReadAt; zero until
	// read.
	State       management.State
	ReadAt      time.Time
	Reachable   bool
	MissedReads int
	ReadError   string

	// Hardware is the last full read, at HardwareReadAt; nil until read.
	// HardwareError says why the last try failed, if it did. Over IPMI, the
	// sensors in it are each round's.
	Hardware       *management.Hardware
	HardwareReadAt time.Time
	HardwareError  string

	// Console is what the last full read found of the console; nil until
	// read.
	Console *ConsoleAccess
	// VirtualMedia is whether the last full read found a CD the interface
	// offers as virtual media; nil until read.
	VirtualMedia *bool

	// AnsweredUUID is the system UUID the interface answered with through
	// Lanvoy's own account once it no longer matched; empty without one.
	AnsweredUUID string
}

// ConsoleAccess is where a machine's serial-over-LAN answers, or why its
// console is not offered.
type ConsoleAccess struct {
	Address string
	// Note says why the console is not offered; empty when it is.
	Note string
}

// ConnectInterfaceParameters say which management interface to connect, over
// which protocol, Redfish when none is given, and with which given
// credentials, by their handle.
type ConnectInterfaceParameters struct {
	Protocol    string `json:"protocol,omitempty"`
	Address     string `json:"address"`
	Credentials string `json:"credentials"`
	// RequestedBy is the person who asks, who gets the whole scope on the
	// machine.
	RequestedBy int64 `json:"requestedBy,omitempty"`
}

// machineInterface returns a machine's management interface, or nil.
func (s *Service) machineInterface(ctx context.Context, machineID int64) (*ManagementInterface, error) {
	return s.interfaceWhere(ctx, "machine_id = $1", machineID)
}

// interfaceAt returns the management interface of a protocol at address, or
// nil.
func (s *Service) interfaceAt(ctx context.Context, address, protocol string) (*ManagementInterface, error) {
	return s.interfaceWhere(ctx, "address = $1 AND protocol = $2", address, protocol)
}

func (s *Service) interfaceWhere(ctx context.Context, where string, args ...any) (*ManagementInterface, error) {
	var i ManagementInterface
	var readAt, hardwareReadAt *time.Time
	var suite *uint8
	var power, health, consoleAddress string
	var consoleNote *string
	err := s.db.QueryRow(ctx, `
		SELECT machine_id, protocol, address, certificate, system_path, cipher_suite, uuid, serial_number, connected_at,
		       read_at, power, health, reachable, missed_reads, read_error, hardware, hardware_read_at, hardware_error,
		       console_note, console_address, virtual_media, coalesce(answered_uuid, '')
		FROM live.machine_interfaces WHERE `+where, args...).Scan(
		&i.MachineID, &i.Protocol, &i.Address, &i.Certificate, &i.SystemPath, &suite, &i.UUID, &i.SerialNumber, &i.ConnectedAt,
		&readAt, &power, &health, &i.Reachable, &i.MissedReads, &i.ReadError, &i.Hardware, &hardwareReadAt, &i.HardwareError,
		&consoleNote, &consoleAddress, &i.VirtualMedia, &i.AnsweredUUID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the management interface: %w", err)
	}
	i.State = management.State{Power: power, Health: management.Health(health)}
	if suite != nil {
		i.CipherSuite = *suite
	}
	if consoleNote != nil {
		i.Console = &ConsoleAccess{Address: consoleAddress, Note: *consoleNote}
	}
	if readAt != nil {
		i.ReadAt = *readAt
	}
	if hardwareReadAt != nil {
		i.HardwareReadAt = *hardwareReadAt
	}
	return &i, nil
}

// interfaceAccount returns Lanvoy's own account on an interface.
func (s *Service) interfaceAccount(ctx context.Context, i *ManagementInterface) (string, string, error) {
	var username string
	var sealed []byte
	if err := s.db.QueryRow(ctx, "SELECT username, password FROM live.machine_interfaces WHERE machine_id = $1",
		i.MachineID).Scan(&username, &sealed); err != nil {
		return "", "", fmt.Errorf("read Lanvoy's account on the management interface at %s: %w", i.Address, err)
	}
	password, err := s.box.Open(sealed, interfacePlace(i.MachineID, i.Protocol))
	if err != nil {
		return "", "", fmt.Errorf("the password Lanvoy keeps for the management interface at %s: %w", i.Address, err)
	}
	return username, string(password), nil
}

// dialInterface returns a client signed in to the interface with Lanvoy's
// own account: over Redfish, one that refuses an interface whose
// certificate changed since it was connected; over IPMI, one with the
// cipher suite chosen then.
func (s *Service) dialInterface(ctx context.Context, i *ManagementInterface) (managementClient, error) {
	username, password, err := s.interfaceAccount(ctx, i)
	if err != nil {
		return nil, err
	}
	if i.Protocol == IPMI {
		c, err := ipmi.Dial(ctx, i.Address, username, password, i.CipherSuite)
		if err != nil {
			return nil, err
		}
		return ipmiClient{c: c, s: s, machine: i.MachineID, address: i.Address}, nil
	}
	return redfishClient{c: redfish.New(i.Address, username, password, i.Certificate), address: i.Address, path: i.SystemPath}, nil
}

func interfacePlace(machineID int64, protocol string) string {
	return fmt.Sprintf("Lanvoy's password on the %s interface of machine %d", protocol, machineID)
}

// identityMatch is how a management interface and a machine Lanvoy knows are
// found to be one machine.
type identityMatch string

const (
	byUUID   identityMatch = "system UUID"
	bySerial identityMatch = "serial number"
	byMAC    identityMatch = "MAC address"
)

// matchMachine finds the machine with a hardware identity: by its system
// UUID, in any of the byte orders vendors write it in; failing that, by a
// serial number that is no placeholder and that only one machine has.
// withoutOS limits it to machines whose operating system Lanvoy does not
// reach yet.
func (s *Service) matchMachine(ctx context.Context, uuid, serial string, withoutOS bool) (Machine, identityMatch, bool, error) {
	only := ""
	if withoutOS {
		only = " AND NOT EXISTS (SELECT FROM live.machine_access a WHERE a.machine_id = m.id)"
	}
	var ids []int64
	rows, err := s.db.Query(ctx, "SELECT id FROM live.machines m WHERE system_uuid::text = ANY($1)"+only+" ORDER BY id",
		uuidSpellings(uuid))
	if err == nil {
		ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
	}
	if err != nil {
		return Machine{}, "", false, fmt.Errorf("match the machine's system UUID: %w", err)
	}
	match := byUUID
	if len(ids) == 0 && usableSerial(serial) {
		rows, err := s.db.Query(ctx, "SELECT id FROM live.machines m WHERE lower(serial_number) = lower($1)"+only+" ORDER BY id", serial)
		if err == nil {
			ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		}
		if err != nil {
			return Machine{}, "", false, fmt.Errorf("match the machine's serial number: %w", err)
		}
		match = bySerial
	}
	if len(ids) != 1 {
		return Machine{}, "", false, nil
	}
	m, err := s.Machine(ctx, ids[0])
	if err != nil {
		return Machine{}, "", false, err
	}
	return m, match, true, nil
}

// uuidSpellings lists the ways one system UUID is written: as written; with
// the bytes of its first three fields in the other order, as SMBIOS stores
// them; with all 16 in the other order, as IPMI's specification sends them;
// and both. Each protocol, and each vendor, picks its own.
func uuidSpellings(uuid string) []string {
	swapped, reversed := swapUUID(uuid), reverseUUID(uuid)
	all := []string{uuid, swapped, reversed, swapUUID(reversed), reverseUUID(swapped)}
	slices.Sort(all)
	return slices.Compact(all)
}

func uuidBytes(uuid string) ([]byte, bool) {
	b, err := hex.DecodeString(strings.ReplaceAll(uuid, "-", ""))
	return b, err == nil && len(b) == 16
}

func formatUUID(b []byte) string {
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// swapUUID returns a UUID with the bytes of its first three fields in the
// other order.
func swapUUID(uuid string) string {
	b, ok := uuidBytes(uuid)
	if !ok {
		return uuid
	}
	for _, f := range [][2]int{{0, 4}, {4, 6}, {6, 8}} {
		slices.Reverse(b[f[0]:f[1]])
	}
	return formatUUID(b)
}

// reverseUUID returns a UUID with all its bytes in the other order.
func reverseUUID(uuid string) string {
	b, ok := uuidBytes(uuid)
	if !ok {
		return uuid
	}
	slices.Reverse(b)
	return formatUUID(b)
}

// usableUUID reports whether a system UUID identifies a machine: firmware
// that knows none gives zeros or ones.
func usableUUID(uuid string) bool {
	if !uuidPattern.MatchString(uuid) {
		return false
	}
	digits := strings.ReplaceAll(uuid, "-", "")
	return strings.Trim(digits, "0") != "" && strings.Trim(digits, "f") != ""
}

// placeholderSerials are what firmware gives for a serial number nobody
// set; two machines with one are not one machine.
var placeholderSerials = map[string]bool{
	"0": true, "none": true, "n/a": true, "na": true, "not specified": true, "not available": true,
	"not applicable": true, "to be filled by o.e.m.": true, "default string": true, "system serial number": true,
	"chassis serial number": true, "serial number": true, "0123456789": true, "123456789": true, "1234567890": true,
}

// usableSerial reports whether a serial number identifies a machine.
func usableSerial(serial string) bool {
	s := strings.ToLower(strings.TrimSpace(serial))
	if s == "" || placeholderSerials[s] {
		return false
	}
	return strings.Trim(s, s[:1]) != ""
}

// label is what Lanvoy calls a machine it knows through its interface
// alone: the host name the interface reports, or else its serial number.
func label(id management.Identity) string {
	if id.HostName != "" {
		return id.HostName
	}
	if id.SerialNumber != "" {
		return id.SerialNumber
	}
	return id.UUID
}

func (s *Service) connectInterfaceAction(raw json.RawMessage) (changes.Action, error) {
	var p ConnectInterfaceParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Credentials == "" {
		return nil, errors.New("connecting a management interface needs the handle of the given credentials")
	}
	switch p.Protocol {
	case "", Redfish:
		p.Protocol = Redfish
		if err := redfish.CheckAddress(p.Address); err != nil {
			return nil, err
		}
	case IPMI:
		if err := ipmi.CheckAddress(p.Address); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("a management interface is connected over Redfish or IPMI, not %q", p.Protocol)
	}
	return &connectInterface{s: s, p: p}, nil
}

type connectInterface struct {
	s *Service
	p ConnectInterfaceParameters
}

func (c *connectInterface) Targets() []string {
	return []string{"interface:" + c.p.Address}
}

func (c *connectInterface) Access() bool {
	return true
}

// interfaceSight is what connecting finds at the address, and what Lanvoy
// already knows of it.
type interfaceSight struct {
	id management.Identity
	// path and certificate are a Redfish interface's; cipherSuite, an IPMI
	// interface's.
	path        string
	certificate string
	cipherSuite uint8
	// joins is the machine the interface belongs to, if Lanvoy knows it,
	// found by match.
	joins *Machine
	match identityMatch
	// replaces is the machine's IPMI interface, which a Redfish one takes
	// the place of.
	replaces *ManagementInterface
	// again: the interface is recorded already, for that machine.
	again bool
}

func (c *connectInterface) Steps(ctx context.Context) ([]changes.Step, error) {
	seen, err := c.look(ctx)
	if err != nil {
		return nil, err
	}
	steps := []changes.Step{
		&interfaceRecordStep{c: c, seen: seen},
		&interfaceAccountStep{c: c, seen: seen},
	}
	if c.p.RequestedBy != 0 {
		var name string
		if err := c.s.db.QueryRow(ctx, "SELECT name FROM accounts.people WHERE id = $1", c.p.RequestedBy).Scan(&name); err != nil {
			return nil, fmt.Errorf("find who asks: %w", err)
		}
		steps = append(steps, &scopeStep{s: c.s, person: c.p.RequestedBy, name: name, machine: seen.machineName(),
			find: func(ctx context.Context) (int64, error) {
				i, err := c.s.interfaceAt(ctx, c.p.Address, c.p.Protocol)
				if err != nil || i == nil {
					return 0, err
				}
				return i.MachineID, nil
			}})
	}
	return append(steps, &forgetStep{s: c.s, handle: c.p.Credentials, what: "the management interface"}), nil
}

func (seen interfaceSight) machineName() string {
	if seen.joins != nil {
		return seen.joins.HostName
	}
	return label(seen.id)
}

// look signs in with the given credentials and finds the system the
// interface manages. Once they are forgotten, Lanvoy's own account works,
// so a retry signs in with it.
func (c *connectInterface) look(ctx context.Context) (interfaceSight, error) {
	creds, ok, err := c.s.credentials(ctx, c.p.Credentials)
	if err != nil {
		return interfaceSight{}, err
	}
	known, err := c.s.interfaceAt(ctx, c.p.Address, c.p.Protocol)
	if err != nil {
		return interfaceSight{}, err
	}
	var seen interfaceSight
	switch {
	case ok && creds.Password == "":
		return interfaceSight{}, errors.New("a management interface signs in with a password")
	case ok:
		seen, err = c.visit(ctx, creds.Username, creds.Password, "", 0)
	case known != nil:
		username, password, err := c.s.interfaceAccount(ctx, known)
		if err != nil {
			return interfaceSight{}, err
		}
		seen, err = c.visit(ctx, username, password, known.Certificate, known.CipherSuite)
		if err != nil {
			return interfaceSight{}, err
		}
	default:
		return interfaceSight{}, ErrCredentialsGone
	}
	if err != nil {
		return interfaceSight{}, err
	}
	if !usableUUID(seen.id.UUID) {
		return interfaceSight{}, fmt.Errorf("the management interface at %s reports no usable system UUID: %q", c.p.Address, seen.id.UUID)
	}
	m, match, found, err := c.s.matchMachine(ctx, seen.id.UUID, seen.id.SerialNumber, false)
	if err != nil {
		return interfaceSight{}, err
	}
	if found {
		seen.joins, seen.match = &m, match
		switch had := m.Management; {
		case had == nil:
		case had.Protocol == Redfish && c.p.Protocol == IPMI:
			return interfaceSight{}, fmt.Errorf("%s is connected over Redfish at %s, which serves all IPMI does", m.HostName, had.Address)
		case had.Protocol == IPMI && c.p.Protocol == Redfish:
			seen.replaces = had
		case had.Address != c.p.Address:
			return interfaceSight{}, fmt.Errorf("%s has a management interface at %s already", m.HostName, had.Address)
		}
	}
	seen.again = known != nil && found && known.MachineID == m.ID
	return seen, nil
}

// visit signs in to the interface with an account, and reads the system it
// manages. pin is the certificate a Redfish interface must show, and suite
// the cipher suite an IPMI interface must sign in with; empty for any.
func (c *connectInterface) visit(ctx context.Context, username, password, pin string, suite uint8) (interfaceSight, error) {
	if c.p.Protocol == IPMI {
		var suites []uint8
		if suite != 0 {
			suites = []uint8{suite}
		}
		client, err := ipmi.Dial(ctx, c.p.Address, username, password, suites...)
		if err != nil {
			return interfaceSight{}, err
		}
		defer client.Close()
		id, err := client.Identity(ctx)
		if err != nil {
			return interfaceSight{}, err
		}
		return interfaceSight{id: id, cipherSuite: client.CipherSuite()}, nil
	}
	client := redfish.New(c.p.Address, username, password, pin)
	defer client.Close()
	path, id, err := client.System(ctx)
	if err != nil {
		return interfaceSight{}, fmt.Errorf("reach the management interface at %s: %w", c.p.Address, err)
	}
	return interfaceSight{path: path, id: id, certificate: client.Certificate()}, nil
}

// interfaceRecordStep records the interface, with the certificate it showed
// or the cipher suite it signs in with, and a password of Lanvoy's own for
// it, beside the machine it belongs to, or with a new machine.
type interfaceRecordStep struct {
	c    *connectInterface
	seen interfaceSight
}

func (s *interfaceRecordStep) Name() string {
	where := fmt.Sprintf("the Redfish interface at %s, trusting its certificate, SHA-256 %s", s.c.p.Address, s.seen.certificate)
	if s.c.p.Protocol == IPMI {
		where = fmt.Sprintf("the IPMI interface at %s, which signs and encrypts with cipher suite %d", s.c.p.Address, s.seen.cipherSuite)
	}
	replacing := ""
	if r := s.seen.replaces; r != nil {
		replacing = fmt.Sprintf(", in place of its IPMI interface at %s", r.Address)
	}
	switch {
	case s.seen.again:
		return fmt.Sprintf("Record %s, again, as %s's", where, s.seen.joins.HostName)
	case s.seen.joins != nil:
		value := s.seen.id.UUID
		if s.seen.match == bySerial {
			value = s.seen.id.SerialNumber
		}
		return fmt.Sprintf("Record %s, as the interface of %s, which Lanvoy knows already: its %s, %s, matches%s",
			where, s.seen.joins.HostName, s.seen.match, value, replacing)
	default:
		return fmt.Sprintf("Record the machine %s, system UUID %s, serial number %s, known through %s", label(s.seen.id), s.seen.id.UUID, orNone(s.seen.id.SerialNumber), where)
	}
}

func orNone(v string) string {
	if v == "" {
		return "none"
	}
	return v
}

func (s *interfaceRecordStep) Effects() changes.Effects {
	return changes.Effects{}
}

func (s *interfaceRecordStep) Done(ctx context.Context) (bool, error) {
	i, err := s.c.s.interfaceAt(ctx, s.c.p.Address, s.c.p.Protocol)
	if err != nil || i == nil {
		return false, err
	}
	if s.seen.joins != nil && i.MachineID != s.seen.joins.ID {
		return false, nil
	}
	return i.Certificate == s.seen.certificate && i.SystemPath == s.seen.path && i.CipherSuite == s.seen.cipherSuite, nil
}

func (s *interfaceRecordStep) Do(ctx context.Context) error {
	id, now, protocol := s.seen.id, s.c.s.now(), s.c.p.Protocol
	var connectedBy *int64
	if changeID, ok := changes.ChangeID(ctx); ok {
		connectedBy = &changeID
	}
	var suite *int16
	if protocol == IPMI {
		v := int16(s.seen.cipherSuite)
		suite = &v
	}
	serial := ""
	if usableSerial(id.SerialNumber) {
		serial = id.SerialNumber
	}
	var machineID int64
	err := pgx.BeginFunc(ctx, s.c.s.db, func(tx pgx.Tx) error {
		if s.seen.joins != nil {
			machineID = s.seen.joins.ID
			// The interface tells the maker and model; a machine gone comes
			// back.
			if _, err := tx.Exec(ctx, `
				UPDATE live.machines
				SET serial_number = CASE WHEN serial_number = '' THEN $2 ELSE serial_number END,
				    maker = CASE WHEN $3 <> '' THEN $3 ELSE maker END, model = CASE WHEN $4 <> '' THEN $4 ELSE model END, gone_at = NULL
				WHERE id = $1`,
				machineID, serial, strings.TrimSpace(id.Manufacturer), strings.TrimSpace(id.Model)); err != nil {
				return err
			}
			// A Redfish interface takes the place of the machine's IPMI one.
			if _, err := tx.Exec(ctx, "DELETE FROM live.machine_interfaces WHERE machine_id = $1 AND protocol <> $2", machineID, protocol); err != nil {
				return err
			}
		} else if err := tx.QueryRow(ctx, `
			INSERT INTO live.machines (system_uuid, serial_number, address, state, connected_at, connected_by,
			                           host_name, distribution, version, kernel, time_zone, maker, model)
			VALUES ($1, $2, '', $3, $4, $5, $6, '', '', '', '', $7, $8) RETURNING id`,
			id.UUID, serial, Observed, now, connectedBy, label(id), strings.TrimSpace(id.Manufacturer), strings.TrimSpace(id.Model)).Scan(&machineID); err != nil {
			return err
		}
		sealed := s.c.s.box.Seal([]byte(management.NewPassword(passwordLength(protocol))), interfacePlace(machineID, protocol))
		tag, err := tx.Exec(ctx, `
			UPDATE live.machine_interfaces
			SET certificate = $4, password = $5, system_path = $6, cipher_suite = $7, uuid = $8, serial_number = $9,
			    reachable = true, missed_reads = 0, read_error = ''
			WHERE address = $1 AND machine_id = $2 AND protocol = $3`,
			s.c.p.Address, machineID, protocol, s.seen.certificate, sealed, s.seen.path, suite, id.UUID, id.SerialNumber)
		if err != nil || tag.RowsAffected() == 1 {
			return err
		}
		// The address belonged to another machine's interface, which now
		// manages this one.
		if _, err := tx.Exec(ctx, "DELETE FROM live.machine_interfaces WHERE address = $1", s.c.p.Address); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO live.machine_interfaces (machine_id, protocol, address, certificate, username, password,
			                                     system_path, cipher_suite, uuid, serial_number, connected_at, connected_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			machineID, protocol, s.c.p.Address, s.seen.certificate, AccountName, sealed,
			s.seen.path, suite, id.UUID, id.SerialNumber, now, connectedBy)
		return err
	})
	if err != nil {
		return err
	}
	s.c.s.sensorDefinitions.Delete(machineID)
	if s.c.s.flags != nil {
		_ = s.c.s.flags.Clear(ctx, certificateFlag(machineID))
	}
	s.c.s.keepAssetOf(ctx, machineID)
	s.c.s.notify(machineID)
	return nil
}

func (s *interfaceRecordStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the management interface at %s is not recorded", s.c.p.Address)
	}
	return err
}

// interfaceAccountStep creates Lanvoy's own account on the interface, with
// the given credentials, or gives an account by that name Lanvoy's
// password.
type interfaceAccountStep struct {
	c    *connectInterface
	seen interfaceSight
}

func (s *interfaceAccountStep) Name() string {
	if s.c.p.Protocol == IPMI {
		return fmt.Sprintf("Create Lanvoy's own account, %s, as administrator, on the IPMI interface at %s", AccountName, s.c.p.Address)
	}
	return fmt.Sprintf("Create Lanvoy's own account, %s, with the %s role, on the Redfish interface at %s",
		AccountName, redfish.Administrator, s.c.p.Address)
}

func (s *interfaceAccountStep) Effects() changes.Effects {
	return changes.Effects{}
}

// Done reports whether Lanvoy signs in with its own account.
func (s *interfaceAccountStep) Done(ctx context.Context) (bool, error) {
	i, err := s.c.s.interfaceAt(ctx, s.c.p.Address, s.c.p.Protocol)
	if err != nil || i == nil {
		return false, err
	}
	client, err := s.c.s.dialInterface(ctx, i)
	if errors.Is(err, ipmi.ErrUnauthorized) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer client.Close()
	return client.SignsIn(ctx)
}

func (s *interfaceAccountStep) Do(ctx context.Context) error {
	creds, ok, err := s.c.s.credentials(ctx, s.c.p.Credentials)
	if err != nil {
		return err
	}
	if !ok {
		return ErrCredentialsGone
	}
	i, err := s.c.s.interfaceAt(ctx, s.c.p.Address, s.c.p.Protocol)
	if err != nil {
		return err
	}
	if i == nil {
		return fmt.Errorf("the management interface at %s is not recorded", s.c.p.Address)
	}
	_, password, err := s.c.s.interfaceAccount(ctx, i)
	if err != nil {
		return err
	}
	if i.Protocol == IPMI {
		client, err := ipmi.Dial(ctx, i.Address, creds.Username, creds.Password, i.CipherSuite)
		if err != nil {
			return err
		}
		defer client.Close()
		if err := client.SetAccount(ctx, AccountName, password); err != nil {
			return fmt.Errorf("create the account: %w", err)
		}
		return nil
	}
	client := redfish.New(i.Address, creds.Username, creds.Password, i.Certificate)
	defer client.Close()
	if err := client.SetAccount(ctx, AccountName, password, redfish.Administrator); err != nil {
		return fmt.Errorf("create the account: %w", err)
	}
	return nil
}

func (s *interfaceAccountStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("signing in with Lanvoy's own account does not work yet")
	}
	return err
}

// certificateFlag is the subject of the flag a changed certificate raises.
func certificateFlag(machineID int64) string {
	return fmt.Sprintf("interface certificate:%d", machineID)
}

// flagCertificate raises the flag of an interface whose certificate is not
// the one Lanvoy trusts.
func (s *Service) flagCertificate(ctx context.Context, m Machine) error {
	if s.flags == nil {
		return nil
	}
	return s.flags.Raise(ctx, certificateFlag(m.ID), flags.ActNow, fmt.Sprintf(
		"%s's management interface, at %s, shows another certificate than the one Lanvoy trusts, so Lanvoy refuses it "+
			"until an engineer connects the interface again. If nobody replaced the certificate, someone may stand between Lanvoy and the interface.",
		m.HostName, m.Management.Address))
}
