package machines

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// Machines' assets, as design/features/inventory.md and
// design/concepts/model.md describe: every physical machine has its asset,
// which the inventory keeps; a machine whose hardware identity changes keeps
// its history and asset once an engineer confirms it is the same machine;
// and a wiped machine leaves the model once its asset is spare or retired.

// Assets keeps the asset of every physical machine, as the inventory does.
type Assets interface {
	// KeepMachine gives a physical machine its asset, unless it has one,
	// and flags where the two disagree.
	KeepMachine(ctx context.Context, machine int64) error
	// AssetState returns the state of a machine's asset, in tx, or "" for
	// none.
	AssetState(ctx context.Context, tx pgx.Tx, machine int64) (string, error)
	// ReleaseMachine unlinks the asset of a machine leaving the model, in
	// tx.
	ReleaseMachine(ctx context.Context, tx pgx.Tx, machine, person int64) error
}

// UseAssets has the service give every physical machine its asset through
// a. Set it before the service is used.
func (s *Service) UseAssets(a Assets) {
	s.assets = a
}

// keepAsset gives a physical machine in the model its asset.
func (s *Service) keepAsset(ctx context.Context, m Machine) {
	if s.assets == nil || !m.Physical() || !m.GoneAt.IsZero() {
		return
	}
	if err := s.assets.KeepMachine(ctx, m.ID); err != nil && ctx.Err() == nil {
		slog.Error("keeping a machine's asset", "machine", m.ID, "error", err)
	}
}

// keepAssetOf gives the machine with id its asset, if it is physical.
func (s *Service) keepAssetOf(ctx context.Context, id int64) {
	if s.assets == nil {
		return
	}
	m, err := s.Machine(ctx, id)
	if err == nil {
		s.keepAsset(ctx, m)
	}
}

// identityError says a machine answered through Lanvoy's own account, so
// with its system's host key or at its interface, but with another system
// UUID than its own: what answered is "machine" or "system".
type identityError struct {
	what, address, uuid, serial string
}

func (e *identityError) Error() string {
	return fmt.Sprintf("another %s answers at %s: system UUID %s", e.what, e.address, e.uuid)
}

func identityFlag(machine int64) string { return fmt.Sprintf("identity:%d", machine) }

// flagIdentity raises a machine's identity question, to act on now, or
// clears it once the machine answers with its own identity again.
func (s *Service) flagIdentity(ctx context.Context, id int64) {
	if s.flags == nil {
		return
	}
	m, err := s.Machine(ctx, id)
	if err != nil {
		return
	}
	if m.Answered == nil {
		_ = s.flags.Clear(ctx, identityFlag(id))
		return
	}
	_ = s.flags.Raise(ctx, identityFlag(id), flags.ActNow, fmt.Sprintf(
		"%s answers through Lanvoy's own account at %s, with system UUID %s, not %s. If it is the same machine, such as after a new motherboard, confirm it on its page; until then, nothing reaches it.",
		m.HostName, m.Answered.Through, m.Answered.UUID, m.SystemUUID))
}

// ConfirmIdentity has an engineer, person, confirm that a machine answering
// with another identity, uuid, is the same machine: it takes that system
// UUID, and the serial number its system reads, keeping its history, asset,
// scopes and addresses. A system UUID another machine has is refused.
func (s *Service) ConfirmIdentity(ctx context.Context, person, id int64, uuid string) error {
	m, err := s.Machine(ctx, id)
	if err != nil {
		return err
	}
	switch {
	case !m.GoneAt.IsZero():
		return fmt.Errorf("%s left the model", m.HostName)
	case m.Answered == nil:
		return fmt.Errorf("%s answers with its own identity", m.HostName)
	case !strings.EqualFold(m.Answered.UUID, uuid):
		return fmt.Errorf("%s answers with system UUID %s now; look again", m.HostName, m.Answered.UUID)
	}
	var other string
	err = s.db.QueryRow(ctx, "SELECT host_name FROM live.machines WHERE lower(system_uuid::text) = ANY($1) AND id <> $2 LIMIT 1",
		uuidSpellings(strings.ToLower(uuid)), id).Scan(&other)
	if err == nil {
		return fmt.Errorf("system UUID %s is %s's, another machine Lanvoy knows", uuid, other)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var system, beforeSerial string
		var answeredSystem, answeredInterface *string
		var answeredSerial string
		if err := tx.QueryRow(ctx, `
			SELECT coalesce(system_uuid::text, ''), serial_number, answered_uuid::text, answered_serial,
			       (SELECT answered_uuid FROM live.machine_interfaces i WHERE i.machine_id = m.id)
			FROM live.machines m WHERE id = $1 FOR UPDATE`, id).Scan(
			&system, &beforeSerial, &answeredSystem, &answeredSerial, &answeredInterface); err != nil {
			return err
		}
		after, afterSerial := system, beforeSerial
		if answeredInterface != nil {
			if _, err := tx.Exec(ctx, "UPDATE live.machine_interfaces SET uuid = answered_uuid, answered_uuid = NULL WHERE machine_id = $1", id); err != nil {
				return err
			}
			if !m.OSReached {
				after = strings.ToLower(*answeredInterface)
			}
		}
		if answeredSystem != nil {
			after, afterSerial = *answeredSystem, ""
			if usableSerial(answeredSerial) {
				afterSerial = answeredSerial
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE live.machines SET system_uuid = $2, serial_number = $3, answered_uuid = NULL, answered_serial = ''
			WHERE id = $1`, id, after, afterSerial); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO history.identity_changes (machine_id, person_id, before_uuid, after_uuid, before_serial, after_serial)
			VALUES ($1, $2, $3, $4, $5, $6)`, id, person, system, after, beforeSerial, afterSerial)
		return err
	})
	if err != nil {
		return fmt.Errorf("confirm %s's identity: %w", m.HostName, err)
	}
	s.flagIdentity(ctx, id)
	s.notify(id)
	return nil
}

// LeaveIfDone has a wiped machine leave the model once its asset is spare
// or retired, person having done the last of the two: Lanvoy stops reading
// its interface and forgets the interface's credentials; its scopes and
// flags go; its asset stays, unlinked. Its history keeps it. A machine with
// a system stays, whatever its asset's state.
func (s *Service) LeaveIfDone(ctx context.Context, id, person int64) error {
	if s.assets == nil {
		return nil
	}
	departed := false
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var name string
		var wipedAt, goneAt *time.Time
		var system bool
		err := tx.QueryRow(ctx, `
			SELECT host_name, wiped_at, gone_at, EXISTS (SELECT FROM live.machine_access a WHERE a.machine_id = m.id)
			FROM live.machines m WHERE id = $1 FOR UPDATE`, id).Scan(&name, &wipedAt, &goneAt, &system)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoMachine
		}
		if err != nil || wipedAt == nil || goneAt != nil || system {
			return err
		}
		state, err := s.assets.AssetState(ctx, tx, id)
		if err != nil || state != "spare" && state != "retired" {
			return err
		}
		var asset string
		if err := tx.QueryRow(ctx, "SELECT name FROM facts.assets WHERE machine_id = $1", id).Scan(&asset); err != nil {
			return err
		}
		departed = true
		return s.leave(ctx, tx, id, person, fmt.Sprintf("wiped on %s, with its asset %s %s", wipedAt.UTC().Format(time.DateOnly), asset, state))
	})
	if err != nil || !departed {
		return err
	}
	s.left(ctx, id)
	return nil
}

// leave has a machine leave the model, in tx, by person's doing, for
// reason: Lanvoy stops reading its interface and forgets the interface's
// credentials; its scopes go; its asset stays, unlinked. Its history keeps
// it, with why it left.
func (s *Service) leave(ctx context.Context, tx pgx.Tx, id, person int64, reason string) error {
	if _, err := tx.Exec(ctx, "UPDATE live.machines SET gone_at = $2 WHERE id = $1", id, s.now()); err != nil {
		return err
	}
	for _, table := range []string{"live.machine_interfaces", "accounts.scopes"} {
		if _, err := tx.Exec(ctx, "DELETE FROM "+table+" WHERE machine_id = $1", id); err != nil {
			return err
		}
	}
	if s.assets != nil {
		if err := s.assets.ReleaseMachine(ctx, tx, id, person); err != nil {
			return err
		}
	}
	var by *int64
	if person != 0 {
		by = &person
	}
	_, err := tx.Exec(ctx, "INSERT INTO history.machine_departures (machine_id, person_id, reason) VALUES ($1, $2, $3)", id, by, reason)
	return err
}

// left forgets what Lanvoy kept of a machine once it left the model: its
// sensors, and the flags its interface raised.
func (s *Service) left(ctx context.Context, id int64) {
	s.sensorDefinitions.Delete(id)
	if s.flags != nil {
		for _, subject := range []string{hardwareFlag(id), certificateFlag(id), identityFlag(id)} {
			_ = s.flags.Clear(ctx, subject)
		}
	}
	s.notify(id)
}
