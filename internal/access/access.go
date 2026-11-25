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
	db  *pgxpool.Pool
	box *secrets.Box
	now func() time.Time
}

// New returns a Service that keeps its data in db, connected as the core's
// role, and encrypts secrets with box.
func New(db *pgxpool.Pool, box *secrets.Box) *Service {
	return &Service{db: db, box: box, now: time.Now}
}

// SetClock makes the service read the time from now. It exists for tests in
// other packages, which need codes from an authenticator they control.
func (s *Service) SetClock(now func() time.Time) {
	s.now = now
}

// FirstAdmin is the first admin's account while it is created on the Lanvoy
// machine's command line: the authenticator secret is chosen, and nothing is
// saved until a code from the app proves it holds the secret.
type FirstAdmin struct {
	name         string
	username     string
	passwordHash string
	secret       []byte
}

// AuthenticatorText returns the secret to type into an authenticator app.
func (f *FirstAdmin) AuthenticatorText() string {
	return totp.Text(f.secret)
}

// AuthenticatorURI returns the link that adds the secret to an authenticator
// app.
func (f *FirstAdmin) AuthenticatorURI() string {
	return totp.URI(f.secret, Issuer, f.username)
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
func (s *Service) StartFirstAdmin(ctx context.Context, name, username, password string) (*FirstAdmin, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	if err := checkUsername(username); err != nil {
		return nil, err
	}
	if err := checkPasswordRules(password); err != nil {
		return nil, err
	}
	if err := s.FirstAdminAllowed(ctx); err != nil {
		return nil, err
	}
	hash, err := hashPassword(ctx, password)
	if err != nil {
		return nil, err
	}
	return &FirstAdmin{
		name:         strings.TrimSpace(name),
		username:     username,
		passwordHash: hash,
		secret:       totp.NewSecret(),
	}, nil
}

// FinishFirstAdmin saves the first admin, once code shows that their
// authenticator app holds the secret. The account's creation enters the
// history.
func (s *Service) FinishFirstAdmin(ctx context.Context, f *FirstAdmin, code string) error {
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

		var personID, accountID int64
		if err := tx.QueryRow(ctx,
			"INSERT INTO accounts.people (name) VALUES ($1) RETURNING id", f.name).Scan(&personID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO accounts.accounts (person_id, username, role, password_hash, created_at)
			VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			personID, f.username, Admin, f.passwordHash, now).Scan(&accountID); err != nil {
			return err
		}
		// The code just given counts as used.
		if _, err := tx.Exec(ctx, `
			INSERT INTO accounts.authenticators (account_id, secret, last_used_step, created_at)
			VALUES ($1, $2, $3, $4)`,
			accountID, s.box.Seal(f.secret, authenticatorPlace(accountID)), step, now); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			"INSERT INTO history.account_creations (person_id, role) VALUES ($1, $2)", personID, Admin)
		return err
	})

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
