package access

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

// ReplaceNameKind is the change that replaces a disabled person's name with
// a neutral label, as design/concepts/security.md describes under "Personal
// data". It cannot be undone, and the account is never enabled again.
const ReplaceNameKind = "replace-name"

var (
	// ErrReplaced means the person's name was replaced; the account stays
	// disabled for good.
	ErrReplaced = errors.New("the name was replaced with a label, and the account is never enabled again")
	// ErrNotDisabled means a name is replaced only on a disabled account.
	ErrNotDisabled = errors.New("only a disabled account's name is replaced; disable the account first")
)

// Copies reach the copies of a replaced name beyond the record's rows: the
// database's files and log, the update snapshots, the backups and the
// export. The core provides them.
type Copies interface {
	// CopySteps returns the steps that reach them, after person's name is
	// replaced at the request of by.
	CopySteps(ctx context.Context, person, by int64) ([]changes.Step, error)
}

// UseCopies has the replacement reach the copies of a name. Set it before
// the service is used.
func (s *Service) UseCopies(c Copies) {
	s.copies = c
}

// ReplaceNameParameters name the person, the label that replaces their
// name, and the admin who asks.
type ReplaceNameParameters struct {
	Person int64  `json:"person"`
	Label  string `json:"label"`
	By     int64  `json:"by"`
}

// FormerUsername is the user name a replaced person's account takes.
func FormerUsername(person int64) string {
	return fmt.Sprintf("former%d", person)
}

// SuggestedLabel is the label the replacement offers for a person: their
// role and number.
func SuggestedLabel(p Person) string {
	return fmt.Sprintf("former %s %d", p.Role, p.ID)
}

// ReplaceNameParametersFor checks that person's name can be replaced with
// label: the account is disabled, its name not replaced yet, and the user
// name it takes is free. A retry of the change checks none of this again.
func (s *Service) ReplaceNameParametersFor(ctx context.Context, person int64, label string, by int64) (ReplaceNameParameters, error) {
	label = strings.TrimSpace(label)
	if err := checkLabel(label); err != nil {
		return ReplaceNameParameters{}, err
	}
	p, err := s.Person(ctx, person)
	if err != nil {
		return ReplaceNameParameters{}, err
	}
	switch {
	case p.Replaced:
		return ReplaceNameParameters{}, ErrReplaced
	case p.State != Disabled:
		return ReplaceNameParameters{}, ErrNotDisabled
	}
	var taken bool
	if err := s.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM accounts.accounts WHERE username = $1)
		    OR EXISTS (SELECT FROM live.local_users WHERE username = $1)`, FormerUsername(person)).Scan(&taken); err != nil {
		return ReplaceNameParameters{}, err
	}
	if taken {
		return ReplaceNameParameters{}, fmt.Errorf("%w: %s", ErrUsernameTaken, FormerUsername(person))
	}
	return ReplaceNameParameters{Person: person, Label: label, By: by}, nil
}

// checkLabel checks a label as a name, which it becomes; it cannot hold
// the marks that name people by number.
func checkLabel(label string) error {
	if strings.ContainsAny(label, "⟦⟧") {
		return errors.New("a label cannot hold the characters ⟦ and ⟧")
	}
	return checkName(label)
}

func (s *Service) replaceNameAction(raw json.RawMessage) (changes.Action, error) {
	var p ReplaceNameParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	// The machines where the record keeps an account for the person, which
	// the replacement renames.
	machineIDs, err := s.machineIDs(context.Background(), "SELECT machine_id FROM live.machine_accounts WHERE person_id = $1 ORDER BY machine_id", p.Person)
	if err != nil {
		return nil, err
	}
	return &replaceName{s: s, p: p, machines: machineIDs}, nil
}

// replaceName replaces a person's name and user name, then reaches every
// copy Lanvoy can.
type replaceName struct {
	s        *Service
	p        ReplaceNameParameters
	machines []int64
}

// Targets: the account, and the machines where it is renamed.
func (a *replaceName) Targets() []string {
	return append([]string{accountTarget(a.p.Person)}, machineTargets(a.machines)...)
}

// ScopeTargets: account management, judged by role.
func (a *replaceName) ScopeTargets() []string { return []string{accountTarget(a.p.Person)} }

// Access: a change to accounts.
func (a *replaceName) Access() bool { return true }

// Steps are the same however far a run got, so a retry finds them again:
// the replacement, a rename on each machine, then the copies.
func (a *replaceName) Steps(ctx context.Context) ([]changes.Step, error) {
	if err := checkLabel(a.p.Label); err != nil {
		return nil, err
	}
	p, err := a.s.Person(ctx, a.p.Person)
	if err != nil {
		return nil, err
	}
	if p.State != Disabled {
		return nil, ErrNotDisabled
	}
	steps := []changes.Step{&replaceNameStep{a: a}}
	if a.s.machines != nil && len(a.machines) > 0 {
		more, err := a.s.machines.RenameSteps(ctx, a.p.Person, FormerUsername(a.p.Person), a.machines)
		if err != nil {
			return nil, err
		}
		steps = append(steps, more...)
	}
	if a.s.copies != nil {
		more, err := a.s.copies.CopySteps(ctx, a.p.Person, a.p.By)
		if err != nil {
			return nil, err
		}
		steps = append(steps, more...)
	}
	return steps, nil
}

type replaceNameStep struct{ a *replaceName }

func (s *replaceNameStep) Name() string {
	id := s.a.p.Person
	return fmt.Sprintf("Replace the name of %s with the label \"%s\", and the user name %s with %s, removing their SSH keys",
		names.Person(id), s.a.p.Label, names.User(id), FormerUsername(id))
}

// Effects: the name goes for good, with no link kept from the label back to
// it.
func (s *replaceNameStep) Effects() changes.Effects {
	return changes.Effects{Destroys: []string{"the person's name, user name and SSH keys, with no link kept from the label back to them"}}
}

func (s *replaceNameStep) Done(ctx context.Context) (bool, error) {
	var done bool
	err := s.a.s.db.QueryRow(ctx, `
		SELECT p.replaced_at IS NOT NULL AND p.name = $2 AND a.username = $3
		FROM accounts.people p JOIN accounts.accounts a ON a.person_id = p.id WHERE p.id = $1`,
		s.a.p.Person, s.a.p.Label, FormerUsername(s.a.p.Person)).Scan(&done)
	return done, err
}

// Do replaces the name and user name wherever the record's rows hold them:
// the person, the account, and the account asked for; the SSH keys go too.
func (s *replaceNameStep) Do(ctx context.Context) error {
	id := s.a.p.Person
	return pgx.BeginFunc(ctx, s.a.s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE accounts.people SET name = $2, replaced_at = $3 WHERE id = $1 AND replaced_at IS NULL", id, s.a.p.Label, s.a.s.now())
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrReplaced
		}
		var previous string
		err = tx.QueryRow(ctx, `
			UPDATE accounts.accounts a SET username = $2 FROM accounts.accounts old
			WHERE a.person_id = $1 AND a.disabled_at IS NOT NULL AND old.id = a.id
			RETURNING old.username`, id, FormerUsername(id)).Scan(&previous)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotDisabled
		}
		if err != nil {
			return err
		}
		// The request that created the account, and any other asked for its
		// user name, which can never run now, take the label too.
		if _, err := tx.Exec(ctx, `
			UPDATE accounts.account_requests SET name = $2, username = $3
			WHERE person_id = $1 OR person_id IS NULL AND username = $4`, id, s.a.p.Label, FormerUsername(id), previous); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM accounts.ssh_keys WHERE person_id = $1", id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "DELETE FROM accounts.key_lines WHERE person_id = $1", id)
		return err
	})
}

func (s *replaceNameStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the record does not hold the label of %s", names.Person(s.a.p.Person))
	}
	return err
}
