package access

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/recovery"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

// What a recovery did, as design/concepts/security.md describes.
const (
	Restored = "restored" // An admin's access restored.
	Created  = "created"  // A new admin created.
)

var (
	// ErrNotAnAdmin means a recovery was asked to restore an account that is
	// not an enabled admin's.
	ErrNotAnAdmin = errors.New("only an enabled admin's access can be restored")

	// ErrNoRecoveryKey means a recovery without the recovery key.
	ErrNoRecoveryKey = errors.New("a recovery needs the recovery key")

	// ErrNoNotice means a notice the account does not have.
	ErrNoNotice = errors.New("no such notice")
)

// AdminAccount is an admin, as the console lists them for a recovery.
type AdminAccount struct {
	PersonID int64
	Name     string
	Username string
}

// Admins lists the enabled admins, by name.
func (s *Service) Admins(ctx context.Context) ([]AdminAccount, error) {
	rows, err := s.db.Query(ctx, `
		SELECT p.id, p.name, a.username
		FROM accounts.accounts a JOIN accounts.people p ON p.id = a.person_id
		WHERE a.role = $1 AND a.disabled_at IS NULL
		ORDER BY p.name, a.username`, Admin)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AdminAccount, error) {
		var a AdminAccount
		err := row.Scan(&a.PersonID, &a.Name, &a.Username)
		return a, err
	})
}

// StartRestore checks a new password for an admin who lost access, and
// chooses their new authenticator secret.
func (s *Service) StartRestore(ctx context.Context, personID int64, password string) (*Enrollment, error) {
	if err := checkPasswordRules(password); err != nil {
		return nil, err
	}
	var accountID int64
	var name, username string
	err := s.db.QueryRow(ctx, `
		SELECT a.id, p.name, a.username
		FROM accounts.accounts a JOIN accounts.people p ON p.id = a.person_id
		WHERE a.person_id = $1 AND a.role = $2 AND a.disabled_at IS NULL`, personID, Admin).Scan(&accountID, &name, &username)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotAnAdmin
	}
	if err != nil {
		return nil, err
	}
	e, err := enroll(ctx, restoredAdmin, name, username, password)
	if err != nil {
		return nil, err
	}
	e.accountID, e.personID = accountID, personID
	return e, nil
}

// StartNewAdmin checks a new admin's name, user name and password, for a
// recovery when no admin is left, and chooses their authenticator secret.
func (s *Service) StartNewAdmin(ctx context.Context, name, username, password string) (*Enrollment, error) {
	if err := checkAccount(name, username, password); err != nil {
		return nil, err
	}
	return enroll(ctx, newAdmin, name, username, password)
}

// FinishRecovery saves what a recovery started with StartRestore or
// StartNewAdmin, once code shows that the authenticator app holds the secret.
// A restored admin's old authenticators and sessions end, and their sign-in
// locks clear. The recovery enters the history, and every account is shown it
// at its next sign-in.
func (s *Service) FinishRecovery(ctx context.Context, proof recovery.Proof, e *Enrollment, code string) error {
	if !proof.Valid() {
		return ErrNoRecoveryKey
	}
	if e.kind != restoredAdmin && e.kind != newAdmin {
		return errors.New("this enrollment is not a recovery's")
	}
	now := s.now()
	step, ok := totp.Verify(e.secret, code, now)
	if !ok {
		return ErrWrongCode
	}

	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		personID, kind := e.personID, Restored
		if e.kind == newAdmin {
			var err error
			if personID, err = s.createAdmin(ctx, tx, e, step, now); err != nil {
				return err
			}
			kind = Created
		} else if err := s.restore(ctx, tx, e, step, now); err != nil {
			return err
		}

		var recoveryID int64
		if err := tx.QueryRow(ctx,
			"INSERT INTO history.recoveries (person_id, kind) VALUES ($1, $2) RETURNING id",
			personID, kind).Scan(&recoveryID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO accounts.recovery_notices (account_id, recovery_id)
			SELECT id, $1 FROM accounts.accounts WHERE disabled_at IS NULL`, recoveryID)
		return err
	})
	return usernameTaken(err)
}

// restore gives an admin's account its new password and authenticator, and
// ends what the old ones opened.
func (s *Service) restore(ctx context.Context, tx pgx.Tx, e *Enrollment, step int64, now time.Time) error {
	tag, err := tx.Exec(ctx, `
		UPDATE accounts.accounts
		SET password_hash = $2, failed_sign_ins = 0, next_attempt_at = NULL, locked_until = NULL
		WHERE id = $1 AND role = $3 AND disabled_at IS NULL`, e.accountID, e.passwordHash, Admin)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotAnAdmin
	}
	for _, sql := range []string{
		"DELETE FROM accounts.authenticators WHERE account_id = $1",
		"DELETE FROM accounts.sessions WHERE account_id = $1",
	} {
		if _, err := tx.Exec(ctx, sql, e.accountID); err != nil {
			return err
		}
	}
	return s.addAuthenticator(ctx, tx, e.accountID, e.secret, step, now)
}

// Notice tells an account about a recovery at the Lanvoy machine's console.
type Notice struct {
	RecoveryID int64
	At         time.Time
	Kind       string // Restored or Created.
	PersonID   int64  // Whose access was restored, or who was created.
	PersonName string
}

// Notices lists the recoveries an account is yet to be shown, oldest first.
func (s *Service) Notices(ctx context.Context, accountID int64) ([]Notice, error) {
	rows, err := s.db.Query(ctx, `
		SELECT r.id, r.recorded_at, r.kind, r.person_id, p.name
		FROM accounts.recovery_notices n
		JOIN history.recoveries r ON r.id = n.recovery_id
		JOIN accounts.people p ON p.id = r.person_id
		WHERE n.account_id = $1
		ORDER BY r.id`, accountID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Notice, error) {
		var n Notice
		err := row.Scan(&n.RecoveryID, &n.At, &n.Kind, &n.PersonID, &n.PersonName)
		return n, err
	})
}

// DismissNotice stops showing a recovery to an account.
func (s *Service) DismissNotice(ctx context.Context, accountID, recoveryID int64) error {
	tag, err := s.db.Exec(ctx,
		"DELETE FROM accounts.recovery_notices WHERE account_id = $1 AND recovery_id = $2", accountID, recoveryID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNoNotice
	}
	return nil
}
