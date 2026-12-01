package inventory

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// Machines' assets, as design/features/inventory.md says: every physical
// machine has its asset, linked by its serial number to one entered by
// hand, or created from what Lanvoy reads of it. Its maker, model and
// serial number are entered facts from then on, flagged where they differ
// from the machine's.

// OnOutOfUse has the service call f once a machine's asset becomes spare or
// retired, with who marked it, as a wiped machine then leaves. Set it
// before the service is used.
func (s *Service) OnOutOfUse(f func(ctx context.Context, machine, person int64)) {
	s.outOfUse = f
}

// outOfUse reports whether an asset in state is out of use: spare or
// retired.
func outOfUse(state string) bool {
	return state == "spare" || state == "retired"
}

// querier runs queries, in a transaction or not.
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// machineAsset returns the id of the asset recording a machine, or zero.
func machineAsset(ctx context.Context, q querier, machine int64) (int64, error) {
	var id int64
	err := q.QueryRow(ctx, "SELECT id FROM facts.assets WHERE machine_id = $1", machine).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// AssetOf returns the id of the asset recording a machine, or zero.
func (s *Service) AssetOf(ctx context.Context, machine int64) (int64, error) {
	return machineAsset(ctx, s.db, machine)
}

// AssetState returns the state of the asset recording a machine, in tx, or
// "" for none.
func (s *Service) AssetState(ctx context.Context, tx pgx.Tx, machine int64) (string, error) {
	var state string
	err := tx.QueryRow(ctx, "SELECT state FROM facts.assets WHERE machine_id = $1 FOR UPDATE", machine).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return state, err
}

// machineRead is what Lanvoy reads of a machine for its asset: its name,
// maker, model and serial number, the last only where it identifies the
// machine.
type machineRead struct {
	name, maker, model, serial string
	gone                       bool
}

func readMachine(ctx context.Context, q querier, machine int64) (machineRead, error) {
	var m machineRead
	err := q.QueryRow(ctx, `
		SELECT host_name, maker, model, serial_number, gone_at IS NOT NULL FROM live.machines WHERE id = $1`, machine).Scan(
		&m.name, &m.maker, &m.model, &m.serial, &m.gone)
	return m, err
}

// KeepMachine gives a physical machine its asset, unless it has one: the
// asset entered with its serial number, if no machine has it yet, or else a
// new one, a server in use named after the machine, with what Lanvoy reads
// of it. Either way, the asset is flagged where it disagrees with the
// machine.
func (s *Service) KeepMachine(ctx context.Context, machine int64) error {
	id, err := machineAsset(ctx, s.db, machine)
	if err != nil {
		return err
	}
	if id == 0 {
		err = s.edit(ctx, func(tx pgx.Tx) error {
			// One asset per machine, and one serial number per asset,
			// whichever round gets here first.
			if _, err := tx.Exec(ctx, "LOCK TABLE facts.assets IN SHARE ROW EXCLUSIVE MODE"); err != nil {
				return err
			}
			if id, err = machineAsset(ctx, tx, machine); err != nil || id != 0 {
				return err
			}
			m, err := readMachine(ctx, tx, machine)
			if err != nil || m.gone {
				return err
			}
			id, err = linkOrCreate(ctx, tx, machine, m)
			return err
		})
		if err != nil || id == 0 {
			return err
		}
	}
	return s.flagDisagreement(ctx, id)
}

// linkOrCreate links a machine to the asset entered with its serial number,
// or creates its asset, in tx, and returns the asset's id.
func linkOrCreate(ctx context.Context, tx pgx.Tx, machine int64, m machineRead) (int64, error) {
	serial := m.serial
	if serial != "" {
		var id, holder int64
		var in AssetInput
		err := tx.QueryRow(ctx, `
			SELECT id, coalesce(machine_id, 0), name, coalesce(tag, '') FROM facts.assets WHERE lower(serial_number) = lower($1)`,
			serial).Scan(&id, &holder, &in.Name, &in.Tag)
		switch {
		case err == nil && holder == 0:
			if _, err := tx.Exec(ctx, "UPDATE facts.assets SET machine_id = $2 WHERE id = $1", id, machine); err != nil {
				return 0, err
			}
			return id, recordAsset(ctx, tx, 0, id, machine, "asset "+label(in)+": machine", "none", m.name)
		case err == nil:
			// Another machine's asset has the serial number: the new one goes
			// without, flagged as a disagreement.
			serial = ""
		case !errors.Is(err, pgx.ErrNoRows):
			return 0, err
		}
	}
	in := AssetInput{Name: m.name, Kind: "server", Maker: m.maker, Model: m.model, SerialNumber: serial, State: "in use"}
	if in.Name == "" {
		in.Name = fmt.Sprintf("machine %d", machine)
	}
	var id int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO facts.assets (name, kind, maker, model, serial_number, state, machine_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
		in.Name, in.Kind, in.Maker, in.Model, nullText(in.SerialNumber), in.State, machine).Scan(&id); err != nil {
		return 0, err
	}
	if err := recordAsset(ctx, tx, 0, id, machine, "asset "+label(in), "none", fmt.Sprintf("%s, %s", in.Kind, in.State)); err != nil {
		return 0, err
	}
	return id, recordAsset(ctx, tx, 0, id, machine, "asset "+label(in)+": machine", "none", m.name)
}

func disagreementSubject(id int64) string { return fmt.Sprintf("asset disagreement:%d", id) }

// disagreements lists where an asset's entered maker, model and serial
// number differ from what Lanvoy reads of its machine, ignoring case and
// surrounding spaces. What the machine does not tell is no disagreement.
func disagreements(a AssetInput, m machineRead) []string {
	var found []string
	for _, f := range []struct{ what, entered, read string }{
		{"maker", a.Maker, m.maker}, {"model", a.Model, m.model}, {"serial number", a.SerialNumber, m.serial},
	} {
		read := strings.TrimSpace(f.read)
		if read != "" && !strings.EqualFold(strings.TrimSpace(f.entered), read) {
			found = append(found, fmt.Sprintf("%s %s, not %s", f.what, read, orNone(f.entered)))
		}
	}
	return found
}

// flagDisagreement raises an asset's disagreement flag, for attention, where
// it differs from its machine, or clears it.
func (s *Service) flagDisagreement(ctx context.Context, id int64) error {
	if s.flags == nil {
		return nil
	}
	a, err := scanAsset(s.db.QueryRow(ctx, "SELECT "+assetColumns+" FROM facts.assets a WHERE a.id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) || err == nil && a.Machine == 0 {
		return s.flags.Clear(ctx, disagreementSubject(id))
	}
	if err != nil {
		return err
	}
	m, err := readMachine(ctx, s.db, a.Machine)
	if err != nil {
		return err
	}
	if found := disagreements(a.AssetInput, m); len(found) > 0 {
		message := fmt.Sprintf("The asset %s disagrees with %s, which reads %s", label(a.AssetInput), m.name, strings.Join(found, ", and "))
		if !strings.HasSuffix(message, ".") {
			message += "."
		}
		return s.flags.Raise(ctx, disagreementSubject(id), flags.Attention, message)
	}
	return s.flags.Clear(ctx, disagreementSubject(id))
}

// ReleaseMachine unlinks the asset of a machine that leaves the model, in
// tx: the asset stays, without a machine, and its flag clears.
func (s *Service) ReleaseMachine(ctx context.Context, tx pgx.Tx, machine, person int64) error {
	var id int64
	var in AssetInput
	var name string
	err := tx.QueryRow(ctx, `
		UPDATE facts.assets a SET machine_id = NULL WHERE machine_id = $1
		RETURNING id, name, coalesce(tag, ''), (SELECT host_name FROM live.machines m WHERE m.id = $1)`, machine).Scan(
		&id, &in.Name, &in.Tag, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := recordAsset(ctx, tx, person, id, machine, "asset "+label(in)+": machine", name, "none"); err != nil {
		return err
	}
	if s.flags != nil {
		return s.flags.Clear(ctx, disagreementSubject(id))
	}
	return nil
}
