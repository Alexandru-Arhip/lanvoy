// Package backups backs Lanvoy up, as design/architecture.md and
// design/concepts/security.md describe: the record and the settings, daily
// and when an admin asks, encrypted with the recovery key's public half, to
// S3-compatible storage the company chooses, each checked against its
// checksum once written. Lanvoy deletes no backup; the company keeps them as
// long as it decides, with the storage's own rules.
package backups

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"filippo.io/age"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/minio/minio-go/v7"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

const (
	// FlagSubject is the subject of the backups' flag.
	FlagSubject = "backups"

	// Stale is how long without a backup that succeeded raises the flag:
	// a day, with room for one that runs long.
	Stale = 26 * time.Hour

	// DailyAt is when, in UTC, the daily backup runs.
	DailyAt = 2 * time.Hour

	// UnusedLifetime is how long Lanvoy keeps a destination given for a
	// change that never used it.
	UnusedLifetime = 24 * time.Hour

	// partSize bounds what a backup holds in memory as it uploads.
	partSize = 16 << 20
)

// ErrNoDestination means no destination is set.
var ErrNoDestination = errors.New("no backup destination is set")

// Options are what a Service needs besides the record.
type Options struct {
	// Dump writes the record's dump.
	Dump Dumper
	// Settings is the settings file, which a backup holds when it exists.
	Settings string
	// Version is Lanvoy's, written into each backup.
	Version string
}

// Service backs Lanvoy up.
type Service struct {
	db    *pgxpool.Pool
	box   *secrets.Box
	flags *flags.Service
	opts  Options
	now   func() time.Time

	running  sync.Mutex // One backup at a time.
	mu       sync.Mutex
	onChange func()
}

// New returns a Service that keeps its record in db, connected as the
// core's role, encrypts destinations' secrets with box, and raises its flag
// through fl.
func New(db *pgxpool.Pool, box *secrets.Box, fl *flags.Service, opts Options) *Service {
	return &Service{db: db, box: box, flags: fl, opts: opts, now: time.Now}
}

// OnChange calls f whenever a backup ends, for live state.
func (s *Service) OnChange(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onChange = f
}

func (s *Service) changed() {
	s.mu.Lock()
	f := s.onChange
	s.mu.Unlock()
	if f != nil {
		f()
	}
}

// Entry is a backup, as the history holds it.
type Entry struct {
	ID        int64
	At        time.Time
	StartedBy string // Who asked for it; empty for the daily backup.
	Endpoint  string
	Bucket    string
	Object    string
	Succeeded bool
	Size      int64
	SHA256    string
	Reason    string
}

// Recent lists the latest backups, newest first.
func (s *Service) Recent(ctx context.Context, limit int) ([]Entry, error) {
	rows, err := s.db.Query(ctx, `
		SELECT b.id, b.recorded_at, coalesce(p.name, ''), b.endpoint, b.bucket, b.object,
		       b.outcome = 'succeeded', coalesce(b.size, 0), coalesce(b.sha256, ''), b.reason
		FROM history.backups b LEFT JOIN accounts.people p ON p.id = b.started_by
		ORDER BY b.id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Entry, error) {
		var e Entry
		err := row.Scan(&e.ID, &e.At, &e.StartedBy, &e.Endpoint, &e.Bucket, &e.Object, &e.Succeeded, &e.Size, &e.SHA256, &e.Reason)
		return e, err
	})
}

// Oldest returns the oldest backup that succeeded before a time, which
// still holds what the record held then; false when there is none.
func (s *Service) Oldest(ctx context.Context, before time.Time) (Entry, bool, error) {
	var e Entry
	err := s.db.QueryRow(ctx, `
		SELECT b.id, b.recorded_at, b.endpoint, b.bucket, b.object
		FROM history.backups b WHERE b.outcome = 'succeeded' AND b.recorded_at < $1
		ORDER BY b.recorded_at, b.id LIMIT 1`, before).Scan(&e.ID, &e.At, &e.Endpoint, &e.Bucket, &e.Object)
	if errors.Is(err, pgx.ErrNoRows) {
		return Entry{}, false, nil
	}
	e.Succeeded = err == nil
	return e, err == nil, err
}

// recipient is the recovery key's public half, which setup saved.
func (s *Service) recipient(ctx context.Context) (age.Recipient, error) {
	var text string
	err := s.db.QueryRow(ctx, "SELECT recipient FROM facts.recovery_key").Scan(&text)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errors.New("the machine has no recovery key to encrypt backups to; set it up at its console")
	}
	if err != nil {
		return nil, err
	}
	return age.ParseX25519Recipient(text)
}

// BackUp backs Lanvoy up now, at the request of person, or of no one for
// the daily backup; the outcome enters the history, and the flag follows it.
func (s *Service) BackUp(ctx context.Context, person int64) (Entry, error) {
	s.running.Lock()
	defer s.running.Unlock()
	defer s.changed()

	d, err := s.currentDestination(ctx)
	if err != nil {
		_ = s.CheckFlag(ctx)
		return Entry{}, err
	}
	at := s.now().UTC()
	e := Entry{At: at, Endpoint: d.Endpoint, Bucket: d.Bucket, Object: d.Prefix + "lanvoy-" + at.Format("2006-01-02T15-04-05Z") + ".tar.age"}
	e.Size, e.SHA256, err = s.write(ctx, d, e.Object, at)
	e.Succeeded = err == nil
	if err != nil {
		e.Reason = err.Error()
	}
	var startedBy *int64
	if person != 0 {
		startedBy = &person
	}
	var size *int64
	var sum *string
	if e.Succeeded {
		size, sum = &e.Size, &e.SHA256
	}
	outcome := map[bool]string{true: "succeeded", false: "failed"}[e.Succeeded]
	if recordErr := s.db.QueryRow(ctx, `
		INSERT INTO history.backups (started_by, endpoint, bucket, object, outcome, size, sha256, reason)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id, recorded_at`,
		startedBy, e.Endpoint, e.Bucket, e.Object, outcome, size, sum, e.Reason).Scan(&e.ID, &e.At); recordErr != nil {
		return e, errors.Join(err, fmt.Errorf("record the backup: %w", recordErr))
	}
	if flagErr := s.CheckFlag(ctx); flagErr != nil {
		err = errors.Join(err, flagErr)
	}
	return e, err
}

// write streams the encrypted backup to the destination, then reads it back
// and compares its SHA-256, without decrypting it.
func (s *Service) write(ctx context.Context, d Destination, object string, at time.Time) (int64, string, error) {
	recipient, err := s.recipient(ctx)
	if err != nil {
		return 0, "", err
	}
	c, err := d.client()
	if err != nil {
		return 0, "", err
	}
	var settings []byte
	if s.opts.Settings != "" {
		data, err := os.ReadFile(s.opts.Settings)
		switch {
		case err == nil:
			settings = data
		case !errors.Is(err, os.ErrNotExist):
			return 0, "", fmt.Errorf("read the settings: %w", err)
		}
	}

	pr, pw := io.Pipe()
	go func() {
		enc, err := age.Encrypt(pw, recipient)
		if err == nil {
			err = writeArchive(ctx, enc, Meta{Format: 1, Lanvoy: s.opts.Version, CreatedAt: at}, settings, s.opts.Dump)
			if closeErr := enc.Close(); err == nil {
				err = closeErr
			}
		}
		_ = pw.CloseWithError(err)
	}()
	written := sha256.New()
	counted := &countingWriter{w: written}
	_, err = c.PutObject(ctx, d.Bucket, object, io.TeeReader(pr, counted), -1,
		minio.PutObjectOptions{ContentType: "application/octet-stream", PartSize: partSize})
	_ = pr.CloseWithError(err)
	if err != nil {
		return 0, "", fmt.Errorf("write %s: %w", object, err)
	}
	sum := hex.EncodeToString(written.Sum(nil))

	obj, err := c.GetObject(ctx, d.Bucket, object, minio.GetObjectOptions{})
	if err != nil {
		return 0, "", fmt.Errorf("read %s back: %w", object, err)
	}
	defer func() { _ = obj.Close() }()
	read := sha256.New()
	n, err := io.Copy(read, obj)
	if err != nil {
		return 0, "", fmt.Errorf("read %s back: %w", object, err)
	}
	if back := hex.EncodeToString(read.Sum(nil)); back != sum || n != counted.n {
		return 0, "", fmt.Errorf("%s read back holds %d bytes with SHA-256 %s, but %d bytes with SHA-256 %s were written", object, n, back, counted.n, sum)
	}
	return counted.n, sum, nil
}

// CheckFlag raises the backups' flag when no destination is set, when the
// last backup failed, or when none succeeded within Stale; it clears the flag
// otherwise.
func (s *Service) CheckFlag(ctx context.Context) error {
	if _, err := s.Current(ctx); errors.Is(err, ErrNoDestination) {
		return s.flags.Raise(ctx, FlagSubject, flags.ActNow, "Lanvoy is not backed up: no backup destination is set.")
	} else if err != nil {
		return err
	}
	recent, err := s.Recent(ctx, 1)
	if err != nil {
		return err
	}
	var lastSuccess time.Time
	err = s.db.QueryRow(ctx, "SELECT coalesce(max(recorded_at), 'epoch') FROM history.backups WHERE outcome = 'succeeded'").Scan(&lastSuccess)
	if err != nil {
		return err
	}
	switch {
	case len(recent) > 0 && !recent[0].Succeeded:
		return s.flags.Raise(ctx, FlagSubject, flags.ActNow,
			fmt.Sprintf("The last backup, at %s, failed: %s.", recent[0].At.UTC().Format(time.RFC3339), recent[0].Reason))
	case lastSuccess.Unix() <= 0:
		return s.flags.Raise(ctx, FlagSubject, flags.ActNow, "No backup has succeeded yet.")
	case s.now().Sub(lastSuccess) > Stale:
		return s.flags.Raise(ctx, FlagSubject, flags.ActNow,
			fmt.Sprintf("No backup has succeeded since %s.", lastSuccess.UTC().Format(time.RFC3339)))
	}
	return s.flags.Clear(ctx, FlagSubject)
}

// nextDaily returns when the next daily backup after now runs.
func nextDaily(now time.Time) time.Time {
	day := now.UTC().Truncate(24 * time.Hour)
	next := day.Add(DailyAt)
	if !next.After(now) {
		next = next.Add(24 * time.Hour)
	}
	return next
}

// Run backs Lanvoy up daily, and checks the flag every hour, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	_ = s.CheckFlag(ctx)
	hourly := time.NewTicker(time.Hour)
	defer hourly.Stop()
	daily := time.NewTimer(time.Until(nextDaily(s.now())))
	defer daily.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-hourly.C:
			_ = s.CheckFlag(ctx)
			_ = s.Sweep(ctx)
		case <-daily.C:
			_, _ = s.BackUp(ctx, 0)
			daily.Reset(time.Until(nextDaily(s.now())))
		}
	}
}

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }
