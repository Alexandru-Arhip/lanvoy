package export

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/backups"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

const (
	// SetKind is the access change that sets the daily export: where a
	// description of the network and the machines leaves Lanvoy, so it is
	// approved as access changes are.
	SetKind = "set-documentation-export"

	// SFTP and S3 are the kinds of place an export goes to.
	SFTP = "sftp"
	S3   = "s3"

	// UnusedLifetime is how long Lanvoy keeps settings given for a change
	// that never used them.
	UnusedLifetime = 24 * time.Hour
)

// ErrNoSettings means no admin set the daily export up yet.
var ErrNoSettings = errors.New("the daily export is not set up")

var atTime = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// Settings say where and when the daily export goes.
type Settings struct {
	Enabled bool
	// At is the time of day it goes, such as 02:30, in the Lanvoy
	// machine's time zone.
	At   string
	Kind string
	// A file server over SFTP, its host key pinned in authorized_keys form.
	Host, Username, Folder, HostKey string
	Port                            int
	// S3-compatible storage.
	S3 backups.Destination
}

// Validate checks the settings' form, without reaching the place.
func (s Settings) Validate() error {
	if !atTime.MatchString(s.At) {
		return errors.New("the time is hours and minutes, such as 02:30")
	}
	switch s.Kind {
	case SFTP:
		switch {
		case s.Host == "" || strings.ContainsAny(s.Host, " /@:") && !strings.HasPrefix(s.Host, "["):
			return errors.New("the file server is a host name or an address, such as files.example.com")
		case s.Port < 1 || s.Port > 65535:
			return errors.New("the port is a number from 1 to 65535")
		case s.Username == "" || strings.ContainsAny(s.Username, " :@/"):
			return errors.New("the user is a name on the file server, such as lanvoy")
		case strings.Contains(s.Folder, ".."):
			return errors.New("the folder does not climb with two dots")
		}
		if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(s.HostKey)); err != nil {
			return errors.New("the file server's host key is read from it, then confirmed")
		}
	case S3:
		if err := s.S3.Validate(); err != nil {
			return err
		}
	default:
		return errors.New("the export goes to a file server over SFTP or to S3-compatible storage")
	}
	return nil
}

// Place says where the settings write, for a preview or a page.
func (s Settings) Place() string {
	if s.Kind == S3 {
		return fmt.Sprintf("the bucket %s at %s, under %q", s.S3.Bucket, s.S3.Endpoint, s.S3.Prefix)
	}
	folder := s.Folder
	if folder == "" {
		folder = "its home folder"
	}
	return fmt.Sprintf("sftp://%s@%s:%d, in %s", s.Username, s.Host, s.Port, folder)
}

// Info describes kept settings, without their secrets.
type Info struct {
	ID int64
	Settings
	HostKeyFingerprint string
}

func secretPlace(endpoint, bucket, accessKey string) string {
	return fmt.Sprintf("secret key of %s at %s in %s, for the documentation export", accessKey, endpoint, bucket)
}

const keyPlace = "Lanvoy's key for the documentation export"

// Key returns the public half of the key Lanvoy signs in to a file server
// with, in authorized_keys form, making the key the first time.
func (s *Service) Key(ctx context.Context) (string, error) {
	var public string
	err := s.db.QueryRow(ctx, "SELECT public_key FROM facts.export_key").Scan(&public)
	if err == nil {
		return public, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	block, err := ssh.MarshalPrivateKey(private, "Lanvoy's documentation export")
	if err != nil {
		return "", err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " lanvoy-documentation-export"
	if _, err := s.db.Exec(ctx, `INSERT INTO facts.export_key (public_key, private_key, created_at) VALUES ($1, $2, $3)
		ON CONFLICT (only_one) DO NOTHING`, line, s.box.Seal(pem.EncodeToMemory(block), keyPlace), s.now()); err != nil {
		return "", err
	}
	return s.Key(ctx)
}

// signer is the key Lanvoy signs in to a file server with.
func (s *Service) signer(ctx context.Context) (ssh.Signer, error) {
	if _, err := s.Key(ctx); err != nil {
		return nil, err
	}
	var sealed []byte
	if err := s.db.QueryRow(ctx, "SELECT private_key FROM facts.export_key").Scan(&sealed); err != nil {
		return nil, err
	}
	key, err := s.box.Open(sealed, keyPlace)
	if err != nil {
		return nil, fmt.Errorf("open Lanvoy's key for the export: %w", err)
	}
	return ssh.ParsePrivateKey(key)
}

// KeptSecrets opens the export's own secrets: its key and the storage's
// secret keys, for the check every export goes through.
func (s *Service) KeptSecrets(ctx context.Context) ([]secrets.Kept, error) {
	var out []secrets.Kept
	var sealed []byte
	switch err := s.db.QueryRow(ctx, "SELECT private_key FROM facts.export_key").Scan(&sealed); {
	case err == nil:
		key, err := s.box.Open(sealed, keyPlace)
		if err != nil {
			return nil, err
		}
		out = append(out, secrets.Kept{Kind: "key for the documentation export", Value: key})
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	}
	rows, err := s.db.Query(ctx, "SELECT endpoint, bucket, access_key, secret_key FROM facts.export_settings WHERE secret_key IS NOT NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var endpoint, bucket, accessKey string
		if err := rows.Scan(&endpoint, &bucket, &accessKey, &sealed); err != nil {
			return nil, err
		}
		secret, err := s.box.Open(sealed, secretPlace(endpoint, bucket, accessKey))
		if err != nil {
			return nil, err
		}
		out = append(out, secrets.Kept{Kind: "secret key of the documentation export's storage", Value: secret})
	}
	return out, rows.Err()
}

// Add keeps settings given for a change, the storage's secret key sealed,
// and returns their id.
func (s *Service) Add(ctx context.Context, set Settings) (int64, error) {
	if err := set.Validate(); err != nil {
		return 0, err
	}
	var secret []byte
	if set.Kind == S3 {
		secret = s.box.Seal([]byte(set.S3.SecretKey), secretPlace(set.S3.Endpoint, set.S3.Bucket, set.S3.AccessKey))
	} else {
		set.S3 = backups.Destination{}
	}
	if set.Kind == SFTP {
		set.HostKey = strings.TrimSpace(set.HostKey)
	} else {
		set.Host, set.Username, set.Folder, set.HostKey, set.Port = "", "", "", "", 22
	}
	var id int64
	err := s.db.QueryRow(ctx, `
		INSERT INTO facts.export_settings (enabled, at_time, kind, host, port, username, folder, host_key,
		                                   endpoint, bucket, prefix, access_key, secret_key, authority, added_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15) RETURNING id`,
		set.Enabled, set.At, set.Kind, set.Host, set.Port, set.Username, set.Folder, set.HostKey,
		set.S3.Endpoint, set.S3.Bucket, set.S3.Prefix, set.S3.AccessKey, secret, set.S3.Authority, s.now()).Scan(&id)
	return id, err
}

const infoColumns = `e.id, e.enabled, e.at_time, e.kind, e.host, e.port, e.username, e.folder, e.host_key,
	e.endpoint, e.bucket, e.prefix, e.access_key, e.authority`

func scanInfo(row pgx.Row) (Info, error) {
	var i Info
	err := row.Scan(&i.ID, &i.Enabled, &i.At, &i.Kind, &i.Host, &i.Port, &i.Username, &i.Folder, &i.HostKey,
		&i.S3.Endpoint, &i.S3.Bucket, &i.S3.Prefix, &i.S3.AccessKey, &i.S3.Authority)
	if err == nil && i.HostKey != "" {
		if key, _, _, _, perr := ssh.ParseAuthorizedKey([]byte(i.HostKey)); perr == nil {
			i.HostKeyFingerprint = ssh.FingerprintSHA256(key)
		}
	}
	return i, err
}

// Current describes the daily export's settings, or returns ErrNoSettings.
func (s *Service) Current(ctx context.Context) (Info, error) {
	i, err := scanInfo(s.db.QueryRow(ctx, "SELECT "+infoColumns+
		" FROM facts.current_export_settings c JOIN facts.export_settings e ON e.id = c.settings_id"))
	if errors.Is(err, pgx.ErrNoRows) {
		return Info{}, ErrNoSettings
	}
	return i, err
}

func (s *Service) info(ctx context.Context, id int64) (Info, error) {
	i, err := scanInfo(s.db.QueryRow(ctx, "SELECT "+infoColumns+" FROM facts.export_settings e WHERE e.id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Info{}, fmt.Errorf("no export settings %d", id)
	}
	return i, err
}

// settings reads kept settings, with the storage's secret key.
func (s *Service) settings(ctx context.Context, id int64) (Settings, error) {
	i, err := s.info(ctx, id)
	if err != nil {
		return Settings{}, err
	}
	set := i.Settings
	if set.Kind == S3 {
		var sealed []byte
		if err := s.db.QueryRow(ctx, "SELECT secret_key FROM facts.export_settings WHERE id = $1", id).Scan(&sealed); err != nil {
			return Settings{}, err
		}
		secret, err := s.box.Open(sealed, secretPlace(set.S3.Endpoint, set.S3.Bucket, set.S3.AccessKey))
		if err != nil {
			return Settings{}, fmt.Errorf("open the storage's secret key: %w", err)
		}
		set.S3.SecretKey = string(secret)
	}
	return set, nil
}

// SetParameters name the settings to set, and the ones set when the change
// was asked for, which undoing it sets again.
type SetParameters struct {
	Settings int64 `json:"settings"`
	Previous int64 `json:"previous,omitempty"`
}

// SetParametersFor names settings id, in place of the current ones.
func (s *Service) SetParametersFor(ctx context.Context, id int64) (SetParameters, error) {
	p := SetParameters{Settings: id}
	switch current, err := s.Current(ctx); {
	case err == nil:
		p.Previous = current.ID
	case !errors.Is(err, ErrNoSettings):
		return SetParameters{}, err
	}
	return p, nil
}

// Kinds returns the actions this package adds to the change engine.
func (s *Service) Kinds() map[string]changes.Kind {
	return map[string]changes.Kind{SetKind: s.setAction}
}

func (s *Service) setAction(raw json.RawMessage) (changes.Action, error) {
	var p SetParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &set{s: s, p: p}, nil
}

type set struct {
	s *Service
	p SetParameters
}

func (a *set) Targets() []string {
	return []string{"Lanvoy's documentation export"}
}

// Access: where a description of the network and the machines leaves
// Lanvoy.
func (a *set) Access() bool {
	return true
}

func (a *set) Steps(ctx context.Context) ([]changes.Step, error) {
	next, err := a.s.info(ctx, a.p.Settings)
	if err != nil {
		return nil, err
	}
	step := &setStep{a: a, next: next}
	if a.p.Previous != 0 {
		previous, err := a.s.info(ctx, a.p.Previous)
		if err != nil {
			return nil, err
		}
		step.previous = &previous
	}
	return []changes.Step{step}, nil
}

// Undo sets the previous settings again.
func (a *set) Undo() (string, any) {
	return SetKind, SetParameters{Settings: a.p.Previous, Previous: a.p.Settings}
}

type setStep struct {
	a        *set
	next     Info
	previous *Info
}

// Describe says what settings do, for a preview or a page.
func Describe(i Info) string {
	if !i.Enabled {
		return "export the documentation on request only"
	}
	text := "export the documentation every day at " + i.At + " to " + i.Place()
	if i.Kind == SFTP {
		text += ", trusting the host key " + i.HostKeyFingerprint + " alone"
	}
	return text
}

func (s *setStep) Name() string {
	name := strings.ToUpper(Describe(s.next)[:1]) + Describe(s.next)[1:]
	if s.next.Enabled {
		name += "; the export describes the network and the machines, so where it is kept is the company's choice"
	}
	if s.previous != nil {
		name += ", in place of: " + Describe(*s.previous)
	}
	return name
}

// Effects: nothing stops, and the previous settings are kept to set again.
func (s *setStep) Effects() changes.Effects {
	return changes.Effects{Undoable: s.previous != nil}
}

func (s *setStep) Done(ctx context.Context) (bool, error) {
	current, err := s.a.s.Current(ctx)
	if errors.Is(err, ErrNoSettings) {
		return false, nil
	}
	return err == nil && current.ID == s.next.ID, err
}

// Do checks that Lanvoy can write to the place, which can change between
// the preview and the run, then sets the settings.
func (s *setStep) Do(ctx context.Context) error {
	set, err := s.a.s.settings(ctx, s.next.ID)
	if err != nil {
		return err
	}
	if set.Enabled {
		if err := s.a.s.Check(ctx, set); err != nil {
			return err
		}
	}
	err = pgx.BeginFunc(ctx, s.a.s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO facts.current_export_settings (settings_id) VALUES ($1)
			ON CONFLICT (only_one) DO UPDATE SET settings_id = EXCLUDED.settings_id`, s.next.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE facts.export_settings SET used_at = $2 WHERE id = $1 AND used_at IS NULL", s.next.ID, s.a.s.now())
		return err
	})
	if err == nil && !set.Enabled {
		err = s.a.s.flags.Clear(ctx, FlagSubject)
	}
	s.a.s.changed()
	return err
}

func (s *setStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("the documentation is exported with other settings than the ones given")
	}
	return err
}

// Sweep forgets the settings given for a change that never used them,
// UnusedLifetime after they were given.
func (s *Service) Sweep(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `
		DELETE FROM facts.export_settings e
		WHERE e.used_at IS NULL AND e.added_at < $1
		  AND NOT EXISTS (SELECT FROM facts.current_export_settings c WHERE c.settings_id = e.id)`,
		s.now().Add(-UnusedLifetime))
	return err
}

// Off returns the current settings turned off, at the time given, keeping
// their place, so the daily export stops without its place entered again.
func (s *Service) Off(ctx context.Context, at string) (Settings, error) {
	info, err := s.Current(ctx)
	if err != nil {
		return Settings{}, err
	}
	set, err := s.settings(ctx, info.ID)
	if err != nil {
		return Settings{}, err
	}
	set.Enabled, set.At = false, at
	return set, nil
}
