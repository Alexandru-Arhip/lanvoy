package backups

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"filippo.io/age"
)

// Dumper writes the record's dump to w, as pg_dump does in its archive
// format.
type Dumper func(ctx context.Context, w io.Writer) error

// The files in a backup's tar archive, in this order.
const (
	metaFile     = "backup.json"
	settingsFile = "lanvoy.env"
	recordFile   = "record.dump"
)

// Meta describes a backup, as its first file.
type Meta struct {
	Format    int       `json:"format"`
	Lanvoy    string    `json:"lanvoy"`
	CreatedAt time.Time `json:"createdAt"`
}

// countingWriter counts what passes through it.
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// writeArchive writes a backup's tar archive to w: meta, the settings when
// there are any, and the record's dump. A tar entry states its size before
// its content, so the dump waits in a temporary file, encrypted with a key
// held only in memory: the record never reaches the disk in the clear.
func writeArchive(ctx context.Context, w io.Writer, meta Meta, settings []byte, dump Dumper) error {
	spool, err := os.CreateTemp("", "lanvoy-backup-")
	if err != nil {
		return fmt.Errorf("make the spool: %w", err)
	}
	defer func() {
		_ = spool.Close()
		_ = os.Remove(spool.Name())
	}()
	key, err := age.GenerateX25519Identity()
	if err != nil {
		return err
	}
	sealed, err := age.Encrypt(spool, key.Recipient())
	if err != nil {
		return err
	}
	counted := &countingWriter{w: sealed}
	if err := dump(ctx, counted); err != nil {
		return fmt.Errorf("dump the record: %w", err)
	}
	if err := sealed.Close(); err != nil {
		return err
	}
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return err
	}
	record, err := age.Decrypt(spool, key)
	if err != nil {
		return err
	}

	tw := tar.NewWriter(w)
	metaJSON, _ := json.MarshalIndent(meta, "", "  ")
	file := func(name string, size int64, content io.Reader) error {
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Size: size, Mode: 0o600, ModTime: meta.CreatedAt, Typeflag: tar.TypeReg, Format: tar.FormatPAX,
		}); err != nil {
			return err
		}
		n, err := io.Copy(tw, content)
		if err == nil && n != size {
			err = fmt.Errorf("%s holds %d bytes, want %d", name, n, size)
		}
		return err
	}
	if err := file(metaFile, int64(len(metaJSON)), bytesReader(metaJSON)); err != nil {
		return err
	}
	if settings != nil {
		if err := file(settingsFile, int64(len(settings)), bytesReader(settings)); err != nil {
			return err
		}
	}
	if err := file(recordFile, counted.n, record); err != nil {
		return err
	}
	return tw.Close()
}
