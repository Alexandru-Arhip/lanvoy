package access

import (
	"context"

	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

// KeptSecrets opens the people's authenticator secrets, for checking that no
// export holds one.
func (s *Service) KeptSecrets(ctx context.Context) ([]secrets.Kept, error) {
	rows, err := s.db.Query(ctx, "SELECT account_id, secret FROM accounts.authenticators")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []secrets.Kept
	for rows.Next() {
		var account int64
		var sealed []byte
		if err := rows.Scan(&account, &sealed); err != nil {
			return nil, err
		}
		value, err := s.box.Open(sealed, authenticatorPlace(account))
		if err != nil {
			return nil, err
		}
		out = append(out, secrets.Kept{Kind: "authenticator's secret", Value: value})
	}
	return out, rows.Err()
}
