package proxmox

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// BackupServerType is how the storage configuration names a Proxmox Backup
// Server's datastore.
const BackupServerType = "pbs"

// BackupServerPort is where a backup server answers unless told otherwise.
const BackupServerPort = 8007

// BackupStorage is a backup server's datastore as a storage of the cluster:
// the server, by host name or address, and port, the datastore, the API
// token every member signs in with and its secret, the fingerprint of the
// certificate the server shows, and the key that encrypts backups before
// they leave the cluster, as Proxmox Backup Server's key file holds it.
type BackupStorage struct {
	Name          string
	Server        string
	Port          int
	Datastore     string
	Username      string
	Password      string
	Fingerprint   string
	EncryptionKey []byte
}

// ScanBackupServer has a member list the datastores a backup server lets
// the token username back up to, which proves the member reaches the
// server, trusts its certificate by fingerprint, and the server takes the
// token.
func (c *Client) ScanBackupServer(ctx context.Context, node, server string, port int, username, password, fingerprint string) ([]string, error) {
	q := url.Values{"server": {server}, "username": {username}, "password": {password}, "fingerprint": {fingerprint}}
	if port != 0 && port != BackupServerPort {
		q.Set("port", strconv.Itoa(port))
	}
	var entries []struct {
		Store string `json:"store"`
	}
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/scan/pbs?"+q.Encode(), &entries); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Store)
	}
	return out, nil
}

// AddBackupStorage adds a backup server's datastore to the cluster as a
// storage for backups, on every member, encrypted with its key.
func (c *Client) AddBackupStorage(ctx context.Context, b BackupStorage) error {
	form := url.Values{
		"storage": {b.Name}, "type": {BackupServerType}, "server": {b.Server}, "datastore": {b.Datastore},
		"username": {b.Username}, "password": {b.Password}, "fingerprint": {b.Fingerprint},
		"encryption-key": {string(b.EncryptionKey)}, "content": {"backup"},
	}
	if b.Port != 0 && b.Port != BackupServerPort {
		form.Set("port", strconv.Itoa(b.Port))
	}
	return c.send(ctx, http.MethodPost, "/storage", form, nil)
}
