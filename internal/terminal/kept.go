package terminal

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

// KeptSecrets opens the terminal's certificate authority's key, for checking
// that no export holds it.
func (s *Service) KeptSecrets(ctx context.Context) ([]secrets.Kept, error) {
	var sealed []byte
	err := s.db.QueryRow(ctx, "SELECT private_key FROM facts.terminal_authority").Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	value, err := s.box.Open(sealed, authorityPlace)
	if err != nil {
		return nil, err
	}
	return []secrets.Kept{{Kind: "terminal's certificate authority key", Value: value}}, nil
}
