package machines

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"rsc.io/qr"
)

// The reasons a key's printable copy does not open.
var (
	ErrNoAttachment = errors.New("the backup server is not attached to the cluster")
	ErrKeyNotReady  = errors.New("attaching the backup server has not finished; its key's copy opens once it has")
	ErrKeyNotYours  = errors.New("only the person who attached the backup server opens the printable copy of its key")
	ErrKeyShown     = errors.New("the printable copy of this key was opened already; no one sees the key again")
)

// BackupKey is the printable copy of the key that encrypts a cluster's
// backups: the key file's text, its fingerprint, what it is for, and a QR
// code of the text, row by row, each module "1" for dark and "0" for light,
// without the quiet zone around it.
type BackupKey struct {
	Server      string
	Cluster     string
	Datastore   string
	Storage     string
	Fingerprint string
	CreatedAt   time.Time
	Text        string
	QR          []string
}

// OpenBackupKey opens the printable copy of the key that encrypts a
// cluster's backups on a backup server, for the person who attached it,
// once: it records that they did, and from then on it opens for no one.
func (s *Service) OpenBackupKey(ctx context.Context, server, cluster, person int64) (BackupKey, error) {
	var k BackupKey
	var id int64
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var keyFor *int64
		var shown, attached *time.Time
		err := tx.QueryRow(ctx, `
			SELECT a.id, m.host_name, c.name, a.datastore, a.storage, a.key_fingerprint, a.key_created_at, a.key_for, a.key_shown_at, a.attached_at
			FROM live.backup_attachments a JOIN live.machines m ON m.id = a.server_id JOIN live.clusters c ON c.id = a.cluster_id
			WHERE a.server_id = $1 AND a.cluster_id = $2 FOR UPDATE OF a`, server, cluster).Scan(
			&id, &k.Server, &k.Cluster, &k.Datastore, &k.Storage, &k.Fingerprint, &k.CreatedAt, &keyFor, &shown, &attached)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNoAttachment
		case err != nil:
			return err
		case attached == nil:
			return ErrKeyNotReady
		case shown != nil:
			return ErrKeyShown
		case keyFor == nil || *keyFor != person:
			return ErrKeyNotYours
		}
		if _, err := tx.Exec(ctx, "UPDATE live.backup_attachments SET key_shown_at = $2 WHERE id = $1", id, s.now()); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO history.backup_key_views (recorded_at, attachment_id, person_id) VALUES ($1, $2, $3)", s.now(), id, person)
		return err
	})
	if err != nil {
		return BackupKey{}, err
	}
	// The copy is the person's from here on; a failure to read it back is
	// told, and the key stays recoverable through Lanvoy's own backups.
	key, err := s.attachmentKey(ctx, id)
	if err != nil {
		return BackupKey{}, fmt.Errorf("open the key: %w", err)
	}
	k.Text = strings.TrimSpace(string(key.JSON))
	if k.QR, err = qrRows(k.Text); err != nil {
		return BackupKey{}, err
	}
	if s.flags != nil {
		_ = s.flags.Clear(ctx, backupKeyFlag(id))
	}
	s.notify(server)
	return k, nil
}

// qrRows draws text as a QR code that tolerates a damaged quarter of the
// paper, row by row.
func qrRows(text string) ([]string, error) {
	code, err := qr.Encode(text, qr.Q)
	if err != nil {
		return nil, fmt.Errorf("draw the key as a QR code: %w", err)
	}
	rows := make([]string, code.Size)
	for y := range code.Size {
		var b strings.Builder
		for x := range code.Size {
			if code.Black(x, y) {
				b.WriteByte('1')
			} else {
				b.WriteByte('0')
			}
		}
		rows[y] = b.String()
	}
	return rows, nil
}
