package certificate

import (
	"context"

	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

// KeptSecrets opens the private keys of Lanvoy's certificates, for checking
// that no export holds one.
func (s *Service) KeptSecrets(ctx context.Context) ([]secrets.Kept, error) {
	rows, err := s.db.Query(ctx, "SELECT fingerprint, private_key FROM facts.certificates")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []secrets.Kept
	for rows.Next() {
		var fingerprint string
		var sealed []byte
		if err := rows.Scan(&fingerprint, &sealed); err != nil {
			return nil, err
		}
		value, err := s.box.Open(sealed, keyPlace(fingerprint))
		if err != nil {
			return nil, err
		}
		out = append(out, secrets.Kept{Kind: "Lanvoy's certificate key", Value: value})
	}
	return out, rows.Err()
}
