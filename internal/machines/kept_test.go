package machines

import (
	"slices"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

// The machines list every secret they keep, opened, for the check every
// export of the documentation goes through: here, the key Lanvoy signs in to
// a machine with, and a Kubernetes cluster's token.
func TestTheMachinesListTheSecretsTheyKeep(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	s := f.machines
	var machine, cluster int64
	if err := f.db.Superuser.QueryRow(ctx, `INSERT INTO live.machines (system_uuid, address, state, connected_at, host_name,
		distribution, version, kernel, time_zone)
		VALUES (gen_random_uuid(), '192.168.150.31', 'adopted', now(), 'kept', 'debian', '13', '6.12', 'Etc/UTC') RETURNING id`).Scan(&machine); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Superuser.Exec(ctx, "INSERT INTO live.machine_access (machine_id, username, private_key, host_key) VALUES ($1, 'lanvoy', $2, 'k')",
		machine, s.box.Seal([]byte("-----BEGIN OPENSSH PRIVATE KEY-----\nkept\n"), keyPlace(machine))); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Superuser.QueryRow(ctx, `INSERT INTO live.kubernetes_clusters (name, platform_id, server, authority, connected_at)
		VALUES ('k3s', 'k3s', 'https://192.168.150.31:6443', 'a', now()) RETURNING id`).Scan(&cluster); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Superuser.Exec(ctx, "UPDATE live.kubernetes_clusters SET token_secret = $2 WHERE id = $1",
		cluster, s.box.Seal([]byte("a Kubernetes token, kept"), kubernetesTokenPlace(cluster))); err != nil {
		t.Fatal(err)
	}
	kept, err := s.KeptSecrets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []secrets.Kept{
		{Kind: "key Lanvoy signs in to a machine with", Value: []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nkept\n")},
		{Kind: "Kubernetes cluster's token", Value: []byte("a Kubernetes token, kept")},
	} {
		if !slices.ContainsFunc(kept, func(k secrets.Kept) bool { return k.Kind == want.Kind && string(k.Value) == string(want.Value) }) {
			t.Errorf("the kept secrets lack the %s: %d listed", want.Kind, len(kept))
		}
	}
}
