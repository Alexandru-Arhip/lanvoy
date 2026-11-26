package access

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

// Failed sign-ins in a row are slowed, then locked, as
// design/concepts/security.md asks.
const (
	// slowAfter failures, each further attempt must wait, starting at
	// firstWait and doubling up to longestWait.
	slowAfter   = 3
	firstWait   = time.Second
	longestWait = time.Minute

	// lockAfter failures lock the account for LockDuration.
	lockAfter    = 10
	LockDuration = 15 * time.Minute
)

// ErrRefused means the user name, password or code was wrong. It never says
// which.
var ErrRefused = errors.New("the user name, password or code is wrong")

// SlowedError means failed sign-ins in a row make the account wait before
// the next attempt.
type SlowedError struct {
	Wait time.Duration
}

func (e *SlowedError) Error() string {
	return fmt.Sprintf("too many failed sign-ins; try again in %s", e.Wait.Round(time.Second))
}

// LockedError means the account is locked after too many failed sign-ins.
type LockedError struct {
	Until time.Time
}

func (e *LockedError) Error() string {
	return fmt.Sprintf("the account is locked after too many failed sign-ins, until %s", e.Until.Format("15:04 MST"))
}

// SignIn checks the user name, password and code together and, when all
// three are right, starts a session and returns its token. A refusal never
// says which was wrong.
func (s *Service) SignIn(ctx context.Context, username, password, code string) (string, error) {
	var token string
	var refusal error
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		token, refusal, err = s.signIn(ctx, tx, username, password, code)
		return err
	})
	switch {
	case err != nil:
		return "", err
	case refusal != nil:
		return "", refusal
	}
	return token, nil
}

// signIn returns a refusal apart from errors, so that the transaction still
// commits what a failed attempt changes.
func (s *Service) signIn(ctx context.Context, tx pgx.Tx, username, password, code string) (token string, refusal, err error) {
	now := s.now()
	account, err := lockAccount(ctx, tx, "SELECT "+accountColumns+" FROM accounts.accounts WHERE username = $1 FOR UPDATE", username)
	if errors.Is(err, pgx.ErrNoRows) {
		// The same work as for a real account, so names cannot be probed.
		if _, err := checkPassword(ctx, decoyHash(), password); err != nil {
			return "", nil, err
		}
		return "", ErrRefused, nil
	}
	if err != nil {
		return "", nil, err
	}
	if refusal := account.mustWait(now); refusal != nil {
		return "", refusal, nil
	}

	// Both are always checked, so the time taken does not tell which failed.
	// An account not yet set up has no password, and is checked against the
	// decoy, so it takes as long as any.
	hash := account.passwordHash
	if hash == "" {
		hash = decoyHash()
	}
	passwordOK, err := checkPassword(ctx, hash, password)
	if err != nil {
		return "", nil, err
	}
	passwordOK = passwordOK && account.passwordHash != ""
	authenticatorID, step, codeOK, err := s.checkCode(ctx, tx, account.id, code, now)
	if err != nil {
		return "", nil, err
	}
	if !passwordOK || !codeOK || account.disabled {
		if err := recordFailure(ctx, tx, account.id, account.personID, account.failures, now); err != nil {
			return "", nil, err
		}
		return "", ErrRefused, nil
	}

	if err := succeed(ctx, tx, account.id, authenticatorID, step); err != nil {
		return "", nil, err
	}
	token, err = startSession(ctx, tx, account.id, now)
	return token, nil, err
}

// account is an account as signing in and confirming a code need it.
type account struct {
	id, personID int64
	passwordHash string
	disabled     bool
	failures     int
	nextAttempt  *time.Time
	lockedUntil  *time.Time
}

// accountColumns are the columns lockAccount reads, in order.
const accountColumns = `id, person_id, coalesce(password_hash, ''), disabled_at IS NOT NULL,
	failed_sign_ins, next_attempt_at, locked_until`

// lockAccount reads one account and holds its row until the transaction
// ends, so attempts on the same account take turns.
func lockAccount(ctx context.Context, tx pgx.Tx, query string, arg any) (account, error) {
	var a account
	err := tx.QueryRow(ctx, query, arg).Scan(
		&a.id, &a.personID, &a.passwordHash, &a.disabled, &a.failures, &a.nextAttempt, &a.lockedUntil)
	return a, err
}

// mustWait returns the refusal for an account that is locked or slowed.
func (a account) mustWait(now time.Time) error {
	if a.lockedUntil != nil && now.Before(*a.lockedUntil) {
		return &LockedError{Until: *a.lockedUntil}
	}
	if a.nextAttempt != nil && now.Before(*a.nextAttempt) {
		return &SlowedError{Wait: a.nextAttempt.Sub(now)}
	}
	return nil
}

// succeed clears the account's failed attempts and spends the code.
func succeed(ctx context.Context, tx pgx.Tx, accountID, authenticatorID, step int64) error {
	if _, err := tx.Exec(ctx, `
		UPDATE accounts.accounts
		SET failed_sign_ins = 0, next_attempt_at = NULL, locked_until = NULL
		WHERE id = $1`, accountID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "UPDATE accounts.authenticators SET last_used_step = $2 WHERE id = $1", authenticatorID, step)
	return err
}

// checkCode looks for an authenticator of the account that accepts code and
// has not accepted it before.
func (s *Service) checkCode(ctx context.Context, tx pgx.Tx, accountID int64, code string, now time.Time) (id, step int64, ok bool, err error) {
	rows, err := tx.Query(ctx, `
		SELECT id, secret, last_used_step
		FROM accounts.authenticators
		WHERE account_id = $1
		FOR UPDATE`, accountID)
	if err != nil {
		return 0, 0, false, err
	}
	type authenticator struct {
		id       int64
		sealed   []byte
		lastStep int64
	}
	authenticators, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (authenticator, error) {
		var a authenticator
		err := row.Scan(&a.id, &a.sealed, &a.lastStep)
		return a, err
	})
	if err != nil {
		return 0, 0, false, err
	}

	for _, a := range authenticators {
		secret, err := s.box.Open(a.sealed, authenticatorPlace(accountID))
		if err != nil {
			return 0, 0, false, fmt.Errorf("authenticator %d of account %d: %w", a.id, accountID, err)
		}
		if s, matched := totp.Verify(secret, code, now); matched && s > a.lastStep {
			id, step, ok = a.id, s, true
		}
	}
	return id, step, ok, nil
}

// recordFailure counts a failed sign-in, and slows or locks the account.
func recordFailure(ctx context.Context, tx pgx.Tx, accountID, personID int64, failures int, now time.Time) error {
	failures++
	var nextAttempt, lockedUntil *time.Time
	switch {
	case failures >= lockAfter:
		until := now.Add(LockDuration)
		lockedUntil = &until
		failures = 0
		if _, err := tx.Exec(ctx,
			"INSERT INTO history.sign_in_locks (person_id, locked_until) VALUES ($1, $2)", personID, until); err != nil {
			return err
		}
	case failures >= slowAfter:
		at := now.Add(min(firstWait<<(failures-slowAfter), longestWait))
		nextAttempt = &at
	}
	_, err := tx.Exec(ctx, `
		UPDATE accounts.accounts
		SET failed_sign_ins = $2, next_attempt_at = $3, locked_until = $4
		WHERE id = $1`, accountID, failures, nextAttempt, lockedUntil)
	return err
}
