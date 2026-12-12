package backups

import (
	"context"

	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

// KeptSecrets opens the backup destinations' secret keys Lanvoy keeps, for
// checking that no export holds one.
func (s *Service) KeptSecrets(ctx context.Context) ([]secrets.Kept, error) {
	rows, err := s.db.Query(ctx, "SELECT endpoint, bucket, access_key, secret_key FROM facts.backup_destinations")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []secrets.Kept
	for rows.Next() {
		var endpoint, bucket, accessKey string
		var sealed []byte
		if err := rows.Scan(&endpoint, &bucket, &accessKey, &sealed); err != nil {
			return nil, err
		}
		value, err := s.box.Open(sealed, destinationPlace(endpoint, bucket, accessKey))
		if err != nil {
			return nil, err
		}
		out = append(out, secrets.Kept{Kind: "backup destination's secret key", Value: value})
	}
	return out, rows.Err()
}
