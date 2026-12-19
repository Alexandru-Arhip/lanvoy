package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/names"
)

// RemoveKind removes a machine from Lanvoy, which stops managing it while
// it still exists, as design/concepts/model.md describes: an access change,
// since the scopes on it go.
const RemoveKind = "remove-machine"

// RemoveParameters name the machine, and the person who asks, whom its
// departure names.
type RemoveParameters struct {
	Machine     int64 `json:"machine"`
	RequestedBy int64 `json:"requestedBy,omitempty"`
}

func (s *Service) removeAction(raw json.RawMessage) (changes.Action, error) {
	var p RemoveParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Machine == 0 {
		return nil, errors.New("removing a machine needs the machine")
	}
	return &remove{s: s, p: p}, nil
}

type remove struct {
	s *Service
	p RemoveParameters
}

func (a *remove) Targets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *remove) Access() bool { return true }

// The removal is one step, which names everything that goes with the
// machine, so a scope given or an asset linked since the preview asks for a
// new one.
func (a *remove) Steps(ctx context.Context) ([]changes.Step, error) {
	s := a.s
	m, err := s.Machine(ctx, a.p.Machine)
	if err != nil {
		return nil, err
	}
	if err := s.removable(ctx, m); err != nil {
		return nil, err
	}
	st := &removeStep{s: s, m: m, person: a.p.RequestedBy}
	rows, err := s.db.Query(ctx, "SELECT person_id, level FROM accounts.scopes WHERE machine_id = $1 ORDER BY person_id", m.ID)
	if err != nil {
		return nil, err
	}
	var person int64
	var level string
	if _, err := pgx.ForEachRow(rows, []any{&person, &level}, func() error {
		st.scopes = append(st.scopes, fmt.Sprintf("the %s scope of %s (%s)", level, names.Person(person), names.User(person)))
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the scopes on %s: %w", m.HostName, err)
	}
	rows, err = s.db.Query(ctx, "SELECT host(address) FROM facts.assignments WHERE machine_id = $1 ORDER BY address", m.ID)
	if err != nil {
		return nil, err
	}
	if st.addresses, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, fmt.Errorf("read the addresses of %s: %w", m.HostName, err)
	}
	err = s.db.QueryRow(ctx, "SELECT name FROM facts.assets WHERE machine_id = $1", m.ID).Scan(&st.asset)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read the asset of %s: %w", m.HostName, err)
	}
	return []changes.Step{st}, nil
}

// removable says why Lanvoy does not remove m, if it does not: it removes
// only a machine it knows without an operating system, read from a USB
// stick or known through its management interface, outside clusters.
func (s *Service) removable(ctx context.Context, m Machine) error {
	switch {
	case !m.GoneAt.IsZero():
		return fmt.Errorf("%s left the model already", m.HostName)
	case m.OSReached:
		return fmt.Errorf("%s has an operating system that Lanvoy reaches, and Lanvoy removes only machines it knows without one", m.HostName)
	case m.Cluster != nil && m.Cluster.Guest != nil:
		return fmt.Errorf("%s is a guest of the cluster %s", m.HostName, m.Cluster.Name)
	case m.Cluster != nil:
		return fmt.Errorf("%s is a member of the cluster %s", m.HostName, m.Cluster.Name)
	}
	running, err := s.runningWipe(ctx, m.ID)
	if err != nil {
		return err
	}
	if running != nil {
		return fmt.Errorf("a wipe may still run on %s; retry the wipe until it ends", m.HostName)
	}
	return nil
}

// removeStep has Lanvoy stop managing a machine: it leaves the model, as a
// wiped machine does once its asset is spare or retired.
type removeStep struct {
	s      *Service
	m      Machine
	person int64
	// scopes are those on the machine, as the step names them; addresses,
	// those the plan gives it; asset, the name of its asset, empty for none.
	scopes    []string
	addresses []string
	asset     string
}

func (st *removeStep) Name() string {
	var parts []string
	if mi := st.m.Management; mi != nil {
		parts = append(parts, fmt.Sprintf(
			"stop reading its management interface at %s and forget Lanvoy's credentials there, leaving Lanvoy's own account on it", mi.Address))
	}
	for _, scope := range st.scopes {
		parts = append(parts, "remove "+scope)
	}
	if len(st.addresses) > 0 {
		parts = append(parts, fmt.Sprintf("give %s back to the plan", strings.Join(st.addresses, ", ")))
	}
	if st.asset != "" {
		parts = append(parts, fmt.Sprintf("unlink its asset %s, which stays in the inventory", st.asset))
	}
	name := fmt.Sprintf("Remove %s from Lanvoy, keeping its history", st.m.HostName)
	if len(parts) > 0 {
		name += ": " + strings.Join(parts, "; ")
	}
	return name
}

// Effects: the scopes that go are not given back, even once the machine
// comes back.
func (st *removeStep) Effects() changes.Effects { return changes.Effects{} }

func (st *removeStep) Done(ctx context.Context) (bool, error) {
	m, err := st.s.Machine(ctx, st.m.ID)
	if err != nil {
		return false, err
	}
	return !m.GoneAt.IsZero(), nil
}

func (st *removeStep) Do(ctx context.Context) error {
	s := st.s
	reason := "removed from Lanvoy"
	if change, ok := changes.ChangeID(ctx); ok {
		reason = fmt.Sprintf("removed from Lanvoy by change %d", change)
	}
	// The plan takes the addresses back first, each in a transaction of its
	// own, so a removal that fails afterwards leaves the machine in the
	// model, to remove again.
	if s.addresses != nil {
		if err := s.addresses.TakeBackAll(ctx, st.person, st.m.ID); err != nil {
			return err
		}
	}
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var gone, system bool
		err := tx.QueryRow(ctx, `
			SELECT gone_at IS NOT NULL, EXISTS (SELECT FROM live.machine_access a WHERE a.machine_id = m.id)
			FROM live.machines m WHERE id = $1 FOR UPDATE`, st.m.ID).Scan(&gone, &system)
		switch {
		case err != nil || gone:
			return err
		case system:
			return fmt.Errorf("Lanvoy reaches %s's operating system now", st.m.HostName) //nolint:staticcheck // Lanvoy is a name.
		}
		return s.leave(ctx, tx, st.m.ID, st.person, reason)
	})
	if err != nil {
		return fmt.Errorf("remove %s: %w", st.m.HostName, err)
	}
	s.left(ctx, st.m.ID)
	return nil
}

func (st *removeStep) Check(ctx context.Context) error {
	m, err := st.s.Machine(ctx, st.m.ID)
	if err != nil {
		return err
	}
	var scopes int
	if err := st.s.db.QueryRow(ctx, "SELECT count(*) FROM accounts.scopes WHERE machine_id = $1", m.ID).Scan(&scopes); err != nil {
		return err
	}
	if m.GoneAt.IsZero() || m.Management != nil || scopes != 0 {
		return fmt.Errorf("%s is still in the model", m.HostName)
	}
	return nil
}
