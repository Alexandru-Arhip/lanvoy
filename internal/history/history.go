// Package history lists what design/concepts/record.md calls the history:
// every change, approval and run, every outside change, machines lost and
// regained, accounts created, sign-in locks and flags acknowledged, in one
// shape, filtered by machine, person and time.
package history

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The kinds of entries.
const (
	Change                  = "change"
	AccessChange            = "access change"
	Approval                = "approval"
	SelfApproval            = "self-approval"
	Run                     = "run"
	OutsideChange           = "outside change"
	MachineLost             = "machine lost"
	MachineRegained         = "machine regained"
	AccountCreated          = "account created"
	SignInLock              = "sign-in lock"
	Recovery                = "recovery"
	Backup                  = "backup"
	Update                  = "update"
	SetupCode               = "setup code"
	AccountSetUp            = "account set up"
	AccountCaughtUp         = "account caught up"
	TerminalSession         = "terminal session"
	ConsoleSession          = "console session"
	LogReading              = "log reading"
	PlanEdit                = "plan edit"
	USBStick                = "USB stick"
	InventoryEdit           = "inventory edit"
	IdentityChange          = "identity change"
	MachineGone             = "machine gone"
	KeyShown                = "encryption key shown"
	FlagAcknowledged        = "flag acknowledged"
	AcknowledgmentWithdrawn = "acknowledgment withdrawn"
)

// Entry is one event in the history.
type Entry struct {
	At   time.Time
	Kind string

	// PersonID is who acted, or zero: Lanvoy itself, the Lanvoy machine's
	// console, or someone outside Lanvoy. Names are looked up when
	// listing, so a replaced name shows its label.
	PersonID   int64
	PersonName string

	// AboutPersonID is whom the entry concerns, such as the person whose
	// account was created, or zero.
	AboutPersonID   int64
	AboutPersonName string

	MachineID   int64
	MachineName string
	ChangeID    int64
	Summary     string
}

// Who names who acted.
func (e Entry) Who() string {
	switch {
	case e.PersonName != "":
		return e.PersonName
	case e.Kind == OutsideChange:
		return "outside Lanvoy"
	case e.Kind == AccountCreated, e.Kind == Recovery:
		return "the Lanvoy machine's console"
	}
	return "Lanvoy"
}

// Filter narrows a listing; its zero value lists everything, a page at a time.
type Filter struct {
	// Machine keeps the entries about one machine.
	Machine int64

	// Person keeps the entries in which a person acted or that concern
	// them.
	Person int64

	// From and To keep the entries in a time range; To is excluded.
	From, To time.Time

	// Limit is the size of a page, DefaultLimit when zero, at most MaxLimit;
	// Offset skips the newer pages.
	Limit  int
	Offset int
}

// Page sizes.
const (
	DefaultLimit = 100
	MaxLimit     = 1000
)

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// List returns the entries that match the filter, newest first.
func List(ctx context.Context, db querier, f Filter) ([]Entry, error) {
	limit := f.Limit
	switch {
	case limit <= 0:
		limit = DefaultLimit
	case limit > MaxLimit:
		limit = MaxLimit
	}
	rows, err := db.Query(ctx, `
		SELECT e.at, e.kind,
		       coalesce(e.person_id, 0), coalesce(p.name, ''),
		       coalesce(e.about_person_id, 0), coalesce(a.name, ''),
		       coalesce(e.machine_id, 0), coalesce(m.host_name, ''),
		       coalesce(e.change_id, 0), coalesce(e.summary, '')
		FROM history.entries e
		LEFT JOIN accounts.people p ON p.id = e.person_id
		LEFT JOIN accounts.people a ON a.id = e.about_person_id
		LEFT JOIN live.machines m ON m.id = e.machine_id
		WHERE ($1 = 0 OR e.machine_id = $1)
		  AND ($2 = 0 OR e.person_id = $2 OR e.about_person_id = $2)
		  AND ($3::timestamptz IS NULL OR e.at >= $3)
		  AND ($4::timestamptz IS NULL OR e.at < $4)
		ORDER BY e.at DESC, e.key DESC
		LIMIT $5 OFFSET $6`,
		f.Machine, f.Person, optional(f.From), optional(f.To), limit, max(f.Offset, 0))
	if err != nil {
		return nil, fmt.Errorf("list the history: %w", err)
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Entry, error) {
		var e Entry
		err := row.Scan(&e.At, &e.Kind, &e.PersonID, &e.PersonName, &e.AboutPersonID, &e.AboutPersonName,
			&e.MachineID, &e.MachineName, &e.ChangeID, &e.Summary)
		return e, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the history: %w", err)
	}
	return entries, nil
}

// optional turns a zero time into no bound.
func optional(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
