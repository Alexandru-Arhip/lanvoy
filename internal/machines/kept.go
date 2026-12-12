package machines

import (
	"context"
	"fmt"

	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

// KeptSecrets opens every secret the machines keep, for checking that no
// export holds one: Lanvoy's keys on the machines, the management
// interfaces' passwords, credentials given for a change, the keys of wipes
// and USB sticks, the tokens of clusters, Kubernetes clusters and backup
// servers, and the backups' encryption keys.
func (s *Service) KeptSecrets(ctx context.Context) ([]secrets.Kept, error) {
	var out []secrets.Kept
	read := func(kind, query string, place func(id int64, label string) string) error {
		rows, err := s.db.Query(ctx, query)
		if err != nil {
			return fmt.Errorf("read the %s: %w", kind, err)
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var label string
			var sealed []byte
			if err := rows.Scan(&id, &label, &sealed); err != nil {
				return err
			}
			if sealed == nil {
				continue
			}
			value, err := s.box.Open(sealed, place(id, label))
			if err != nil {
				return fmt.Errorf("open a %s: %w", kind, err)
			}
			out = append(out, secrets.Kept{Kind: kind, Value: value})
		}
		return rows.Err()
	}
	for _, r := range []struct {
		kind, query string
		place       func(id int64, label string) string
	}{
		{"key Lanvoy signs in to a machine with", "SELECT machine_id, '', private_key FROM live.machine_access",
			func(id int64, _ string) string { return keyPlace(id) }},
		{"management interface's password", "SELECT machine_id, protocol, password FROM live.machine_interfaces",
			interfacePlace},
		{"credentials given for a change", "SELECT 0, handle, secret FROM engine.given_credentials",
			func(_ int64, handle string) string { return credentialsPlace(handle) }},
		{"wipe's host key", "SELECT machine_id, '', host_key FROM live.wipes",
			func(id int64, _ string) string { return wipePlace(id, "host key") }},
		{"wipe's key for Lanvoy", "SELECT machine_id, '', lanvoy_key FROM live.wipes",
			func(id int64, _ string) string { return wipePlace(id, "key for Lanvoy") }},
		{"USB stick's token", "SELECT id, '', token FROM live.sticks",
			func(id int64, _ string) string { return stickPlace(id, "token") }},
		{"USB stick's host key", "SELECT id, '', host_key FROM live.sticks",
			func(id int64, _ string) string { return stickPlace(id, "host key") }},
		{"USB stick's key for Lanvoy", "SELECT id, '', lanvoy_key FROM live.sticks",
			func(id int64, _ string) string { return stickPlace(id, "key for Lanvoy") }},
		{"cluster's token", "SELECT id, '', token_secret FROM live.clusters",
			func(id int64, _ string) string { return tokenPlace(id) }},
		{"Kubernetes cluster's token", "SELECT id, '', token_secret FROM live.kubernetes_clusters",
			func(id int64, _ string) string { return kubernetesTokenPlace(id) }},
		{"backup server's token", "SELECT machine_id, '', token_secret FROM live.backup_servers",
			func(id int64, _ string) string { return backupTokenPlace(id) }},
		{"backups' encryption key", "SELECT id, '', encryption_key FROM live.backup_attachments",
			func(id int64, _ string) string { return backupKeyPlace(id) }},
	} {
		if err := read(r.kind, r.query, r.place); err != nil {
			return nil, err
		}
	}
	return out, nil
}
