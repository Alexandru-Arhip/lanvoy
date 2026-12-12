package mail

import (
	"context"

	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

// KeptSecrets opens the mail servers' passwords Lanvoy keeps, for checking
// that no export holds one.
func (s *Service) KeptSecrets(ctx context.Context) ([]secrets.Kept, error) {
	rows, err := s.db.Query(ctx, "SELECT host, port, username, password FROM facts.mail_settings WHERE password IS NOT NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []secrets.Kept
	for rows.Next() {
		var host, username string
		var port int
		var sealed []byte
		if err := rows.Scan(&host, &port, &username, &sealed); err != nil {
			return nil, err
		}
		value, err := s.box.Open(sealed, passwordPlace(host, port, username))
		if err != nil {
			return nil, err
		}
		out = append(out, secrets.Kept{Kind: "mail server's password", Value: value})
	}
	return out, rows.Err()
}
