package access

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ErrNoActiveAccount means a person has no account, or a disabled one.
var ErrNoActiveAccount = errors.New("the person has no active account")

// ConfirmSecondFactor checks a code from the person's authenticator app, as
// design/concepts/security.md asks at the moment of approving a change or
// changing access. It returns ErrWrongCode for a wrong code, which counts as
// a failed sign-in, so a stolen session cannot be used to guess codes.
func (s *Service) ConfirmSecondFactor(ctx context.Context, personID int64, code string) error {
	var refusal error
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		now := s.now()
		a, err := lockAccount(ctx, tx, "SELECT "+accountColumns+" FROM accounts.accounts WHERE person_id = $1 FOR UPDATE", personID)
		if errors.Is(err, pgx.ErrNoRows) {
			refusal = ErrNoActiveAccount
			return nil
		}
		if err != nil {
			return err
		}
		if a.disabled {
			refusal = ErrNoActiveAccount
			return nil
		}
		if refusal = a.mustWait(now); refusal != nil {
			return nil
		}

		authenticatorID, step, ok, err := s.checkCode(ctx, tx, a.id, code, now)
		if err != nil {
			return err
		}
		if !ok {
			refusal = ErrWrongCode
			return recordFailure(ctx, tx, a.id, a.personID, a.failures, now)
		}
		return succeed(ctx, tx, a.id, authenticatorID, step)
	})
	if err != nil {
		return err
	}
	return refusal
}

// IsActiveAdmin reports whether a person has an admin account that is set up
// and not disabled.
func (s *Service) IsActiveAdmin(ctx context.Context, personID int64) (bool, error) {
	var admin bool
	err := s.db.QueryRow(ctx, `
		SELECT EXISTS (
		    SELECT FROM accounts.accounts
		    WHERE person_id = $1 AND role = $2 AND disabled_at IS NULL AND password_hash IS NOT NULL)`, personID, Admin).Scan(&admin)
	return admin, err
}
