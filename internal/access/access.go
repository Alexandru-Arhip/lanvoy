// Package access holds accounts, signing in and sessions, as
// design/concepts/access.md and design/concepts/security.md describe.
package access

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/recovery"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

// Role is what a person may do in Lanvoy.
type Role string

// The two roles.
const (
	Engineer Role = "engineer"
	Admin    Role = "admin"
)

// Issuer names Lanvoy in authenticator apps.
const Issuer = "Lanvoy"

// MaxNameLength is the longest name a person can have in Lanvoy.
const MaxNameLength = 200

var (
	// ErrAdminExists means the first admin was already created; other
	// accounts are created through Lanvoy itself.
	ErrAdminExists = errors.New("an admin already exists; other accounts are created in Lanvoy itself")

	// ErrUsernameTaken means another account has the user name.
	ErrUsernameTaken = errors.New("the user name is taken")

	// ErrWrongCode means a code did not match the authenticator being set up.
	ErrWrongCode = errors.New("the code is wrong")
)

var usernamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// Service holds accounts, signs people in and keeps their sessions.
type Service struct {
	db     *pgxpool.Pool
	box    *secrets.Box
	now    func() time.Time
	setups setupEnrollments
	// machines keeps people's accounts on machines; nil keeps none.
	machines MachineAccounts
	// copies reach the copies of a replaced name beyond the record's rows;
	// nil reaches none.
	copies Copies
	// accessLost hears when a person loses a machine, or every machine when
	// it is zero, so their open terminals close.
	accessLost func(person, machine int64)
}

// OnAccessLost has the service call f when a person loses access to a
// machine, through a scope, or to every machine, being disabled. Set it
// before the service is used.
func (s *Service) OnAccessLost(f func(person, machine int64)) {
	s.accessLost = f
}

func (s *Service) lost(person, machine int64) {
	if s.accessLost != nil {
		s.accessLost(person, machine)
	}
}

// New returns a Service that keeps its data in db, connected as the core's
// role, and encrypts secrets with box.
func New(db *pgxpool.Pool, box *secrets.Box) *Service {
	return &Service{db: db, box: box, now: time.Now, setups: setupEnrollments{byKey: map[string]setupEnrollment{}}}
}

// SetClock makes the service read the time from now. It exists for tests in
// other packages, which need codes from an authenticator they control.
func (s *Service) SetClock(now func() time.Time) {
	s.now = now
}

// Enrollment is an account while it gets a new authenticator: the first
// admin, or an admin a recovery restores or creates, at the Lanvoy machine's
// console; or an account its person sets up from a setup code. The secret is chosen, and nothing is saved until a code from the
// app proves it holds the secret.
type Enrollment struct {
	kind         enrollmentKind
	accountID    int64 // The account a recovery restores.
	personID     int64
	name         string
	username     string
	passwordHash string
	secret       []byte
}

type enrollmentKind int

const (
	firstAdmin enrollmentKind = iota
	restoredAdmin
	newAdmin
	setUpAccount
)

// AuthenticatorText returns the secret to type into an authenticator app.
func (e *Enrollment) AuthenticatorText() string {
	return totp.Text(e.secret)
}

// AuthenticatorURI returns the link that adds the secret to an authenticator
// app.
func (e *Enrollment) AuthenticatorURI() string {
	return totp.URI(e.secret, Issuer, e.username)
}

// FirstAdminAllowed returns ErrAdminExists once an admin exists, so the
// command line can say so before asking anything.
func (s *Service) FirstAdminAllowed(ctx context.Context) error {
	exists, err := adminExists(ctx, s.db)
	if err != nil {
		return err
	}
	if exists {
		return ErrAdminExists
	}
	return nil
}

// StartFirstAdmin checks the first admin's name, user name and password, and
// chooses their authenticator secret. It returns ErrAdminExists once an
// admin exists.
func (s *Service) StartFirstAdmin(ctx context.Context, name, username, password string) (*Enrollment, error) {
	if err := checkAccount(name, username, password); err != nil {
		return nil, err
	}
	if err := s.FirstAdminAllowed(ctx); err != nil {
		return nil, err
	}
	return enroll(ctx, firstAdmin, name, username, password)
}

// checkAccount checks a new account's name, user name and password.
func checkAccount(name, username, password string) error {
	if err := checkName(name); err != nil {
		return err
	}
	if err := checkUsername(username); err != nil {
		return err
	}
	return checkPasswordRules(password)
}

// enroll hashes the password and chooses the authenticator secret.
func enroll(ctx context.Context, kind enrollmentKind, name, username, password string) (*Enrollment, error) {
	hash, err := hashPassword(ctx, password)
	if err != nil {
		return nil, err
	}
	return &Enrollment{
		kind:         kind,
		name:         strings.TrimSpace(name),
		username:     username,
		passwordHash: hash,
		secret:       totp.NewSecret(),
	}, nil
}

// FinishFirstAdmin saves the first admin, once code shows that their
// authenticator app holds the secret. The account's creation enters the
// history. It saves no recovery key, which only development builds may skip;
// the Lanvoy machine's setup calls FinishSetup.
func (s *Service) FinishFirstAdmin(ctx context.Context, f *Enrollment, code string) error {
	return s.finishFirstAdmin(ctx, f, code, nil, nil)
}

// ServedCertificate is the certificate setup makes, which it saves as the one
// Lanvoy serves, within the transaction that creates the first admin.
type ServedCertificate interface {
	SaveServed(ctx context.Context, tx pgx.Tx, box *secrets.Box, now time.Time) error
}

// FinishSetup ends the Lanvoy machine's setup: it saves the first admin, the
// recovery key's public half and the certificate together, once code shows
// that the admin's authenticator app holds the secret.
func (s *Service) FinishSetup(ctx context.Context, f *Enrollment, code string, key *recovery.Key, cert ServedCertificate) error {
	if key == nil || cert == nil {
		return errors.New("setup needs a recovery key and a certificate")
	}
	return s.finishFirstAdmin(ctx, f, code, key, cert)
}

func (s *Service) finishFirstAdmin(ctx context.Context, f *Enrollment, code string, key *recovery.Key, cert ServedCertificate) error {
	if f.kind != firstAdmin {
		return errors.New("this enrollment is not the first admin's")
	}
	now := s.now()
	step, ok := totp.Verify(f.secret, code, now)
	if !ok {
		return ErrWrongCode
	}

	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// One first admin, even when two terminals try at once.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('lanvoy first admin'))"); err != nil {
			return err
		}
		if exists, err := adminExists(ctx, tx); err != nil {
			return err
		} else if exists {
			return ErrAdminExists
		}

		if _, err := s.createAdmin(ctx, tx, f, step, now); err != nil {
			return err
		}
		if key != nil {
			if err := key.Save(ctx, tx, now); err != nil {
				return err
			}
		}
		if cert != nil {
			return cert.SaveServed(ctx, tx, s.box, now)
		}
		return nil
	})
	return usernameTaken(err)
}

// createAdmin saves a new admin's person, account and authenticator, with
// the code at step counting as used, and enters the account's creation in
// the history as the console's doing.
func (s *Service) createAdmin(ctx context.Context, tx pgx.Tx, e *Enrollment, step int64, now time.Time) (int64, error) {
	var personID, accountID int64
	if err := tx.QueryRow(ctx,
		"INSERT INTO accounts.people (name) VALUES ($1) RETURNING id", e.name).Scan(&personID); err != nil {
		return 0, err
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO accounts.accounts (person_id, username, role, password_hash, created_at)
		VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		personID, e.username, Admin, e.passwordHash, now).Scan(&accountID); err != nil {
		return 0, err
	}
	if err := s.addAuthenticator(ctx, tx, accountID, e.secret, step, now); err != nil {
		return 0, err
	}
	_, err := tx.Exec(ctx,
		"INSERT INTO history.account_creations (person_id, role) VALUES ($1, $2)", personID, Admin)
	return personID, err
}

// addAuthenticator saves an authenticator, with the code at step counting as
// used.
func (s *Service) addAuthenticator(ctx context.Context, tx pgx.Tx, accountID int64, secret []byte, step int64, now time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO accounts.authenticators (account_id, secret, last_used_step, created_at)
		VALUES ($1, $2, $3, $4)`,
		accountID, s.box.Seal(secret, authenticatorPlace(accountID)), step, now)
	return err
}

// usernameTaken turns the database's refusal of a taken user name into
// ErrUsernameTaken.
func usernameTaken(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == "accounts_username_key" {
		return ErrUsernameTaken
	}
	return err
}

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// adminExists reports whether any admin account exists, disabled or not, so
// the command line never becomes a way around the recovery key.
func adminExists(ctx context.Context, db queryRower) (bool, error) {
	var exists bool
	err := db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM accounts.accounts WHERE role = $1)", Admin).Scan(&exists)
	return exists, err
}

// authenticatorPlace binds an authenticator's encrypted secret to its account.
func authenticatorPlace(accountID int64) string {
	return fmt.Sprintf("authenticator of account %d", accountID)
}

func checkName(name string) error {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return errors.New("a name is needed")
	case utf8.RuneCountInString(name) > MaxNameLength:
		return fmt.Errorf("a name has at most %d characters", MaxNameLength)
	case strings.ContainsFunc(name, unicode.IsControl):
		return errors.New("a name cannot hold control characters")
	}
	return nil
}

func checkUsername(username string) error {
	if !usernamePattern.MatchString(username) {
		return errors.New("a user name starts with a lowercase letter, then has up to 31 lowercase letters, digits, underscores or hyphens")
	}
	return nil
}
