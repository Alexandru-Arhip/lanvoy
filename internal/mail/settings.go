package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

const (
	// SetKind is the access change that sets how Lanvoy sends email: where
	// news of the infrastructure leaves the machine, so it is approved with
	// a fresh code, and a stolen session cannot quietly send act-now flags
	// elsewhere.
	SetKind = "set-mail"

	// FlagSubject is the subject of the flag an email that cannot be sent
	// raises.
	FlagSubject = "mail"

	// UnusedLifetime is how long Lanvoy keeps settings given for a change
	// that never used them.
	UnusedLifetime = 24 * time.Hour

	// MaxRecipients bounds the addresses emails go to.
	MaxRecipients = 20
)

// ErrNoSettings means no admin set up email yet.
var ErrNoSettings = errors.New("email is not set up")

// Settings say how Lanvoy sends email.
type Settings struct {
	Server
	// Sender is the address emails come from, such as lanvoy@example.com.
	Sender string
	// Recipients are the addresses emails go to, such as the on-call
	// team's shared mailbox.
	Recipients []string
	// Link is Lanvoy's address, as the admin opened it, for the link in
	// each email.
	Link string
}

// Validate checks the settings' form, without reaching the server.
func (s Settings) Validate() error {
	if err := s.Server.Validate(); err != nil {
		return err
	}
	if err := ValidAddress(s.Sender); err != nil {
		return fmt.Errorf("the sender: %w", err)
	}
	switch {
	case len(s.Recipients) == 0:
		return errors.New("emails go to at least one address")
	case len(s.Recipients) > MaxRecipients:
		return fmt.Errorf("emails go to %d addresses at most; a shared mailbox reaches more", MaxRecipients)
	}
	for _, r := range s.Recipients {
		if err := ValidAddress(r); err != nil {
			return err
		}
	}
	if u, err := url.Parse(s.Link); err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("emails link to Lanvoy at an HTTPS address")
	}
	return nil
}

// Info describes kept settings, without the password.
type Info struct {
	ID           int64
	Host         string
	Port         int
	Security     Security
	HasAuthority bool
	Username     string
	Sender       string
	Recipients   []string
	Link         string
}

// Options say how often the Service sends.
type Options struct {
	// Interval is how often Lanvoy looks for act-now flags to send.
	Interval time.Duration
	// Wait is how long after the first unsent act-now flag an email goes
	// out, so the flags of one failure share an email.
	Wait time.Duration
	// Spacing is the least time between two attempts.
	Spacing time.Duration
}

// DefaultOptions are the timings design/features/dashboard.md decides.
var DefaultOptions = Options{Interval: 15 * time.Second, Wait: time.Minute, Spacing: 5 * time.Minute}

// Service keeps the mail settings and sends act-now flags.
type Service struct {
	db    *pgxpool.Pool
	box   *secrets.Box
	flags *flags.Service
	opts  Options
	now   func() time.Time

	mu          sync.Mutex
	lastAttempt time.Time
}

// New returns a Service that keeps its settings in db, connected as the
// core's role, encrypts passwords with box, and reads and raises flags
// through fl.
func New(db *pgxpool.Pool, box *secrets.Box, fl *flags.Service, opts Options) *Service {
	return &Service{db: db, box: box, flags: fl, opts: opts, now: time.Now}
}

// SetClock replaces the clock, for tests.
func (s *Service) SetClock(now func() time.Time) {
	s.now = now
}

// passwordPlace binds a password to its account on its server.
func passwordPlace(host string, port int, username string) string {
	return fmt.Sprintf("password of %s at %s:%d", username, host, port)
}

// Add keeps settings given for a change, the password encrypted, and returns
// their id.
func (s *Service) Add(ctx context.Context, set Settings) (int64, error) {
	if err := set.Validate(); err != nil {
		return 0, err
	}
	var password []byte
	if set.Username != "" {
		password = s.box.Seal([]byte(set.Password), passwordPlace(set.Host, set.Port, set.Username))
	}
	var id int64
	err := s.db.QueryRow(ctx, `
		INSERT INTO facts.mail_settings (host, port, security, authority, username, password, sender, recipients, link, added_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
		set.Host, set.Port, set.Security, set.Authority, set.Username, password, set.Sender, set.Recipients, set.Link, s.now()).Scan(&id)
	return id, err
}

const infoColumns = "m.id, m.host, m.port, m.security, m.authority <> '', m.username, m.sender, m.recipients, m.link"

func scanInfo(row pgx.Row) (Info, error) {
	var i Info
	err := row.Scan(&i.ID, &i.Host, &i.Port, &i.Security, &i.HasAuthority, &i.Username, &i.Sender, &i.Recipients, &i.Link)
	return i, err
}

// Current describes the settings Lanvoy sends with, or returns
// ErrNoSettings.
func (s *Service) Current(ctx context.Context) (Info, error) {
	i, err := scanInfo(s.db.QueryRow(ctx, "SELECT "+infoColumns+
		" FROM facts.current_mail_settings c JOIN facts.mail_settings m ON m.id = c.settings_id"))
	if errors.Is(err, pgx.ErrNoRows) {
		return Info{}, ErrNoSettings
	}
	return i, err
}

func (s *Service) info(ctx context.Context, id int64) (Info, error) {
	i, err := scanInfo(s.db.QueryRow(ctx, "SELECT "+infoColumns+" FROM facts.mail_settings m WHERE m.id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Info{}, fmt.Errorf("no mail settings %d", id)
	}
	return i, err
}

// settings reads kept settings, with the password.
func (s *Service) settings(ctx context.Context, id int64) (Settings, error) {
	var set Settings
	var sealed []byte
	err := s.db.QueryRow(ctx, `
		SELECT host, port, security, authority, username, password, sender, recipients, link
		FROM facts.mail_settings WHERE id = $1`, id).Scan(
		&set.Host, &set.Port, &set.Security, &set.Authority, &set.Username, &sealed, &set.Sender, &set.Recipients, &set.Link)
	if err != nil {
		return Settings{}, fmt.Errorf("read mail settings %d: %w", id, err)
	}
	if sealed != nil {
		password, err := s.box.Open(sealed, passwordPlace(set.Host, set.Port, set.Username))
		if err != nil {
			return Settings{}, fmt.Errorf("decrypt the mail server's password: %w", err)
		}
		set.Password = string(password)
	}
	return set, nil
}

func (s *Service) currentSettings(ctx context.Context) (Settings, error) {
	current, err := s.Current(ctx)
	if err != nil {
		return Settings{}, err
	}
	return s.settings(ctx, current.ID)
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
	return []string{"Lanvoy's email"}
}

// Access: where news of the infrastructure leaves the machine.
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

// Describe says how settings send, for a preview or a page.
func Describe(i Info) string {
	how := map[Security]string{
		StartTLS: "with STARTTLS",
		TLS:      "over TLS",
		None:     "unencrypted, so emails cross the network readable",
	}[i.Security]
	text := fmt.Sprintf("through %s:%d %s", i.Host, i.Port, how)
	if i.Username != "" {
		text += ", signed in as " + i.Username
	}
	return text + fmt.Sprintf(", from %s to %s", i.Sender, strings.Join(i.Recipients, ", "))
}

func (s *setStep) Name() string {
	name := "Send Lanvoy's emails " + Describe(s.next)
	if s.previous != nil {
		name += ", in place of " + Describe(*s.previous)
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

// Do checks the server again, since it can change between the preview and
// the run, then sets the settings.
func (s *setStep) Do(ctx context.Context) error {
	set, err := s.a.s.settings(ctx, s.next.ID)
	if err != nil {
		return err
	}
	if err := Check(ctx, set.Server); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.a.s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO facts.current_mail_settings (settings_id) VALUES ($1)
			ON CONFLICT (only_one) DO UPDATE SET settings_id = EXCLUDED.settings_id`, s.next.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE facts.mail_settings SET used_at = $2 WHERE id = $1 AND used_at IS NULL", s.next.ID, s.a.s.now())
		return err
	})
}

func (s *setStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("email goes out with other settings than the ones given")
	}
	return err
}

// Sweep forgets the settings given for a change that never used them,
// UnusedLifetime after they were given.
func (s *Service) Sweep(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `
		DELETE FROM facts.mail_settings m
		WHERE m.used_at IS NULL AND m.added_at < $1
		  AND NOT EXISTS (SELECT FROM facts.current_mail_settings c WHERE c.settings_id = m.id)`,
		s.now().Add(-UnusedLifetime))
	return err
}
