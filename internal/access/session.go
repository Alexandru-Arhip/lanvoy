package access

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// How long a session lasts, as design/architecture.md sets it.
const (
	IdleTimeout  = 30 * time.Minute
	SessionLimit = 12 * time.Hour
)

// ErrNoSession means a token belongs to no session, or to one that ended.
var ErrNoSession = errors.New("the session has ended")

// Session is a signed-in person's session.
type Session struct {
	AccountID int64
	PersonID  int64
	Name      string
	Role      Role
	StartedAt time.Time
}

// Session returns the session that token belongs to, and counts the call as
// activity. A session ends after IdleTimeout without activity, after
// SessionLimit in any case, and when its account is disabled.
func (s *Service) Session(ctx context.Context, token string) (Session, error) {
	now := s.now()
	hash := hashToken(token)
	var session Session
	var lastActive time.Time
	var disabled bool
	err := s.db.QueryRow(ctx, `
		SELECT s.account_id, a.person_id, p.name, a.role, s.started_at, s.last_active_at, a.disabled_at IS NOT NULL
		FROM accounts.sessions s
		JOIN accounts.accounts a ON a.id = s.account_id
		JOIN accounts.people p ON p.id = a.person_id
		WHERE s.token_hash = $1`, hash).Scan(
		&session.AccountID, &session.PersonID, &session.Name, &session.Role, &session.StartedAt, &lastActive, &disabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrNoSession
	}
	if err != nil {
		return Session{}, err
	}

	if disabled || now.Sub(lastActive) >= IdleTimeout || now.Sub(session.StartedAt) >= SessionLimit {
		if _, err := s.db.Exec(ctx, "DELETE FROM accounts.sessions WHERE token_hash = $1", hash); err != nil {
			return Session{}, err
		}
		return Session{}, ErrNoSession
	}
	if _, err := s.db.Exec(ctx,
		"UPDATE accounts.sessions SET last_active_at = $2 WHERE token_hash = $1", hash, now); err != nil {
		return Session{}, err
	}
	return session, nil
}

// SessionLasts reports whether the session that token belongs to has not
// ended, without counting the check as activity: an open page waiting for
// live state is no activity.
func (s *Service) SessionLasts(ctx context.Context, token string) (bool, error) {
	var lasts bool
	err := s.db.QueryRow(ctx, `
		SELECT EXISTS (
		    SELECT FROM accounts.sessions s JOIN accounts.accounts a ON a.id = s.account_id
		    WHERE s.token_hash = $1 AND a.disabled_at IS NULL
		      AND s.last_active_at > $2 AND s.started_at > $3)`,
		hashToken(token), s.now().Add(-IdleTimeout), s.now().Add(-SessionLimit)).Scan(&lasts)
	return lasts, err
}

// SignOut ends the session that token belongs to.
func (s *Service) SignOut(ctx context.Context, token string) error {
	_, err := s.db.Exec(ctx, "DELETE FROM accounts.sessions WHERE token_hash = $1", hashToken(token))
	return err
}

// startSession starts a session for the account and returns its token. It
// also removes sessions that have ended, of every account.
func startSession(ctx context.Context, tx pgx.Tx, accountID int64, now time.Time) (string, error) {
	if _, err := tx.Exec(ctx,
		"DELETE FROM accounts.sessions WHERE last_active_at <= $1 OR started_at <= $2",
		now.Add(-IdleTimeout), now.Add(-SessionLimit)); err != nil {
		return "", err
	}
	random := make([]byte, 32)
	_, _ = rand.Read(random) // crypto/rand.Read never fails.
	token := base64.RawURLEncoding.EncodeToString(random)
	_, err := tx.Exec(ctx, `
		INSERT INTO accounts.sessions (token_hash, account_id, started_at, last_active_at)
		VALUES ($1, $2, $3, $3)`, hashToken(token), accountID, now)
	if err != nil {
		return "", err
	}
	return token, nil
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
