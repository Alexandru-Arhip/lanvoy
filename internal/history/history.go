// Package history lists what design/concepts/record.md calls the history:
// every change, approval and run, every outside change, machines lost and
// regained, accounts created, sign-in locks and flags acknowledged, in one
// shape, filtered by thing, person, time and kind.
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
	NoteEdit                = "note edit"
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
	// NoteVersion is the version of a note a note edit saved, by its
	// number, or zero.
	NoteVersion int64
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

// The kinds of things the history filters by.
const (
	MachineThing    = "machine"
	ClusterThing    = "cluster"
	KubernetesThing = "kubernetes"
	AssetThing      = "asset"
)

// Thing names what entries are about: a machine, a Proxmox VE cluster with
// its members and guests, a Kubernetes cluster, or an asset with its machine.
type Thing struct {
	Kind string
	ID   int64
}

// Filter narrows a listing; its zero value lists everything, a page at a time.
type Filter struct {
	// Thing keeps the entries about one thing; its zero value keeps all.
	Thing Thing

	// Kinds keeps the entries of these kinds; none keeps all.
	Kinds []string

	// Text keeps the entries whose summary holds it, whatever its case.
	Text string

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
		       coalesce(e.change_id, 0), coalesce(e.summary, ''),
		       coalesce(substring(e.key FROM '^note edit:([0-9]+)$')::bigint, 0)
		FROM history.entries e
		LEFT JOIN accounts.people p ON p.id = e.person_id
		LEFT JOIN accounts.people a ON a.id = e.about_person_id
		LEFT JOIN live.machines m ON m.id = e.machine_id
		WHERE CASE $1
		          WHEN 'machine' THEN e.machine_id = $7
		          WHEN 'cluster' THEN e.cluster_id = $7
		              OR e.machine_id IN (SELECT id FROM live.machines WHERE cluster_id = $7)
		          WHEN 'kubernetes' THEN e.kubernetes_cluster_id = $7
		          WHEN 'asset' THEN e.asset_id = $7
		              OR e.machine_id = (SELECT machine_id FROM facts.assets WHERE id = $7)
		          ELSE true
		      END
		  AND ($2 = 0 OR e.person_id = $2 OR e.about_person_id = $2)
		  AND ($3::timestamptz IS NULL OR e.at >= $3)
		  AND ($4::timestamptz IS NULL OR e.at < $4)
		  AND (cardinality($8::text[]) = 0 OR e.kind = ANY($8))
		  AND ($9 = '' OR strpos(lower(coalesce(e.summary, '')), lower($9)) > 0)
		ORDER BY e.at DESC, e.key DESC
		LIMIT $5 OFFSET $6`,
		f.Thing.Kind, f.Person, optional(f.From), optional(f.To), limit, max(f.Offset, 0), f.Thing.ID, nonNil(f.Kinds), f.Text)
	if err != nil {
		return nil, fmt.Errorf("list the history: %w", err)
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Entry, error) {
		var e Entry
		err := row.Scan(&e.At, &e.Kind, &e.PersonID, &e.PersonName, &e.AboutPersonID, &e.AboutPersonName,
			&e.MachineID, &e.MachineName, &e.ChangeID, &e.Summary, &e.NoteVersion)
		return e, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the history: %w", err)
	}
	return entries, nil
}

// nonNil gives the database an empty list for none.
func nonNil(kinds []string) []string {
	if kinds == nil {
		return []string{}
	}
	return kinds
}

// optional turns a zero time into no bound.
func optional(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
