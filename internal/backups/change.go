package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// SetDestinationKind is the access change that sets where backups go: where
// Lanvoy's data leaves the machine, so it is approved with a fresh code, and
// a stolen session cannot quietly end the company's backups.
const SetDestinationKind = "set-backup-destination"

// DestinationInfo describes a kept destination, without its secret.
type DestinationInfo struct {
	ID           int64
	Endpoint     string
	Bucket       string
	Prefix       string
	AccessKey    string
	HasAuthority bool
}

// destinationPlace binds a destination's encrypted secret to its access key.
func destinationPlace(endpoint, bucket, accessKey string) string {
	return fmt.Sprintf("secret of access key %s for bucket %s at %s", accessKey, bucket, endpoint)
}

// Add keeps a destination given for a change, its secret encrypted, and
// returns its id.
func (s *Service) Add(ctx context.Context, d Destination) (int64, error) {
	if err := d.Validate(); err != nil {
		return 0, err
	}
	var id int64
	err := s.db.QueryRow(ctx, `
		INSERT INTO facts.backup_destinations (endpoint, bucket, prefix, access_key, secret_key, authority, added_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
		d.Endpoint, d.Bucket, d.Prefix, d.AccessKey,
		s.box.Seal([]byte(d.SecretKey), destinationPlace(d.Endpoint, d.Bucket, d.AccessKey)), d.Authority, s.now()).Scan(&id)
	return id, err
}

const destinationColumns = "d.id, d.endpoint, d.bucket, d.prefix, d.access_key, d.authority <> ''"

func scanDestination(row pgx.Row) (DestinationInfo, error) {
	var i DestinationInfo
	err := row.Scan(&i.ID, &i.Endpoint, &i.Bucket, &i.Prefix, &i.AccessKey, &i.HasAuthority)
	return i, err
}

// Current describes the destination backups go to, or returns
// ErrNoDestination.
func (s *Service) Current(ctx context.Context) (DestinationInfo, error) {
	i, err := scanDestination(s.db.QueryRow(ctx, "SELECT "+destinationColumns+
		" FROM facts.current_backup_destination c JOIN facts.backup_destinations d ON d.id = c.destination_id"))
	if errors.Is(err, pgx.ErrNoRows) {
		return DestinationInfo{}, ErrNoDestination
	}
	return i, err
}

func (s *Service) info(ctx context.Context, id int64) (DestinationInfo, error) {
	i, err := scanDestination(s.db.QueryRow(ctx, "SELECT "+destinationColumns+" FROM facts.backup_destinations d WHERE d.id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		return DestinationInfo{}, fmt.Errorf("no backup destination %d", id)
	}
	return i, err
}

// destination reads a kept destination, with its secret.
func (s *Service) destination(ctx context.Context, id int64) (Destination, error) {
	var d Destination
	var sealed []byte
	err := s.db.QueryRow(ctx, `
		SELECT endpoint, bucket, prefix, access_key, secret_key, authority
		FROM facts.backup_destinations WHERE id = $1`, id).Scan(&d.Endpoint, &d.Bucket, &d.Prefix, &d.AccessKey, &sealed, &d.Authority)
	if err != nil {
		return Destination{}, fmt.Errorf("read backup destination %d: %w", id, err)
	}
	secret, err := s.box.Open(sealed, destinationPlace(d.Endpoint, d.Bucket, d.AccessKey))
	if err != nil {
		return Destination{}, fmt.Errorf("decrypt the destination's secret: %w", err)
	}
	d.SecretKey = string(secret)
	return d, nil
}

func (s *Service) currentDestination(ctx context.Context) (Destination, error) {
	current, err := s.Current(ctx)
	if err != nil {
		return Destination{}, err
	}
	return s.destination(ctx, current.ID)
}

// SetDestinationParameters name the destination to set, and the one set when
// the change was asked for, which undoing it sets again.
type SetDestinationParameters struct {
	Destination int64 `json:"destination"`
	Previous    int64 `json:"previous,omitempty"`
}

// SetDestinationParametersFor names destination id, in place of the current
// one.
func (s *Service) SetDestinationParametersFor(ctx context.Context, id int64) (SetDestinationParameters, error) {
	p := SetDestinationParameters{Destination: id}
	switch current, err := s.Current(ctx); {
	case err == nil:
		p.Previous = current.ID
	case !errors.Is(err, ErrNoDestination):
		return SetDestinationParameters{}, err
	}
	return p, nil
}

// Kinds returns the actions this package adds to the change engine.
func (s *Service) Kinds() map[string]changes.Kind {
	return map[string]changes.Kind{SetDestinationKind: s.setDestinationAction}
}

func (s *Service) setDestinationAction(raw json.RawMessage) (changes.Action, error) {
	var p SetDestinationParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &setDestination{s: s, p: p}, nil
}

type setDestination struct {
	s *Service
	p SetDestinationParameters
}

func (a *setDestination) Targets() []string {
	return []string{"Lanvoy's backups"}
}

// Access: where Lanvoy's data leaves the machine.
func (a *setDestination) Access() bool {
	return true
}

func (a *setDestination) Steps(ctx context.Context) ([]changes.Step, error) {
	next, err := a.s.info(ctx, a.p.Destination)
	if err != nil {
		return nil, err
	}
	step := &setDestinationStep{a: a, next: next}
	if a.p.Previous != 0 {
		previous, err := a.s.info(ctx, a.p.Previous)
		if err != nil {
			return nil, err
		}
		step.previous = &previous
	}
	return []changes.Step{step}, nil
}

// Undo sets the previous destination again.
func (a *setDestination) Undo() (string, any) {
	return SetDestinationKind, SetDestinationParameters{Destination: a.p.Previous, Previous: a.p.Destination}
}

type setDestinationStep struct {
	a        *setDestination
	next     DestinationInfo
	previous *DestinationInfo
}

func describe(i DestinationInfo) string {
	return fmt.Sprintf("the bucket %s at %s, as access key %s", i.Bucket+"/"+i.Prefix, i.Endpoint, i.AccessKey)
}

func (s *setDestinationStep) Name() string {
	name := "Send backups to " + describe(s.next)
	if s.previous != nil {
		name += ", in place of " + describe(*s.previous)
	}
	return name
}

// Effects: nothing stops, and the previous destination is kept to set again.
func (s *setDestinationStep) Effects() changes.Effects {
	return changes.Effects{Undoable: s.previous != nil}
}

func (s *setDestinationStep) Done(ctx context.Context) (bool, error) {
	current, err := s.a.s.Current(ctx)
	if errors.Is(err, ErrNoDestination) {
		return false, nil
	}
	return err == nil && current.ID == s.next.ID, err
}

// Do checks the destination again, since storage can change between the
// preview and the run, then sets it.
func (s *setDestinationStep) Do(ctx context.Context) error {
	d, err := s.a.s.destination(ctx, s.next.ID)
	if err != nil {
		return err
	}
	if err := Check(ctx, d, s.a.s.now()); err != nil {
		return err
	}
	if err := pgx.BeginFunc(ctx, s.a.s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO facts.current_backup_destination (destination_id) VALUES ($1)
			ON CONFLICT (only_one) DO UPDATE SET destination_id = EXCLUDED.destination_id`, s.next.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE facts.backup_destinations SET used_at = $2 WHERE id = $1 AND used_at IS NULL", s.next.ID, s.a.s.now())
		return err
	}); err != nil {
		return err
	}
	return s.a.s.CheckFlag(ctx)
}

func (s *setDestinationStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("backups go to another destination than the one given")
	}
	return err
}

// Sweep forgets the destinations given for a change that never used them,
// UnusedLifetime after they were given.
func (s *Service) Sweep(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `
		DELETE FROM facts.backup_destinations d
		WHERE d.used_at IS NULL AND d.added_at < $1
		  AND NOT EXISTS (SELECT FROM facts.current_backup_destination c WHERE c.destination_id = d.id)`,
		s.now().Add(-UnusedLifetime))
	return err
}
