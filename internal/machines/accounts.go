package machines

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/names"
)

// MachineAccount is the account a person should have on the machines their
// scopes cover, as design/features/operating-systems.md describes: active,
// with administrator rights and the SSH keys of their profile, or locked.
type MachineAccount struct {
	Person   int64
	Username string
	// Previous is the user name the account still has on the machine, while
	// renaming it is owed; empty otherwise.
	Previous string
	Active   bool
	Keys     []string // authorized_keys lines.
}

// errUnreachable means a machine did not answer; what it owes waits until
// it does.
var errUnreachable = errors.New("the machine does not answer")

// accountScript keeps a person's account, as root. It reads the user name,
// the user name the account had, when it is renamed, the comment, active or
// locked, then the keys, from its input. It refuses a user it does not keep,
// renames an account it keeps, its group and home folder with it, writes the
// keys, the administrator rights and the principals file for terminal
// certificates whole, and locks an account by expiring it, which stops SSH
// keys too, removing its keys and ending its sessions. It holds no single
// quote, since asRoot wraps it in them.
const accountScript = `set -eu
IFS= read -r user
IFS= read -r previous
IFS= read -r comment
IFS= read -r state
keys=$(cat)
if [ -n "$previous" ] && [ "$previous" != "$user" ] && getent passwd "$previous" >/dev/null; then
  case "$(getent passwd "$previous" | cut -d: -f5)" in
    *"` + LanvoyMark + `") ;;
    *) echo "a user $previous exists on this machine, and Lanvoy does not keep it" >&2; exit 3 ;;
  esac
  if getent passwd "$user" >/dev/null; then
    echo "a user $user exists on this machine already" >&2; exit 3
  fi
  pkill -KILL -u "$previous" || true
  usermod --login "$user" --home "/home/$user" --move-home "$previous"
  if getent group "$previous" >/dev/null; then groupmod --new-name "$user" "$previous"; fi
  rm -f "/etc/sudoers.d/lanvoy-user-$previous" "/etc/ssh/lanvoy-principals/$previous"
fi
if getent passwd "$user" >/dev/null; then
  case "$(getent passwd "$user" | cut -d: -f5)" in
    *"` + LanvoyMark + `") ;;
    *) echo "a user $user exists on this machine, and Lanvoy does not keep it" >&2; exit 3 ;;
  esac
elif [ "$state" = active ]; then
  useradd --create-home --shell /bin/bash --comment "$comment" "$user"
else
  exit 0
fi
home=$(getent passwd "$user" | cut -d: -f6)
rules=/etc/sudoers.d/lanvoy-user-$user
if [ "$state" = active ]; then
  usermod --comment "$comment" --expiredate "" "$user"
  install -d -m 700 -o "$user" -g "$(id -gn "$user")" "$home/.ssh"
  printf "%s\n" "$keys" > "$home/.ssh/authorized_keys.new"
  chown "$user:$(id -gn "$user")" "$home/.ssh/authorized_keys.new"
  chmod 600 "$home/.ssh/authorized_keys.new"
  mv "$home/.ssh/authorized_keys.new" "$home/.ssh/authorized_keys"
  printf "%s ALL=(ALL) NOPASSWD:ALL\n" "$user" > "$rules.new"
  chmod 440 "$rules.new"
  visudo -cqf "$rules.new"
  mv "$rules.new" "$rules"
  install -d -m 755 /etc/ssh/lanvoy-principals
  printf "%s\n" "$user" > "/etc/ssh/lanvoy-principals/$user"
else
  usermod --comment "$comment" --expiredate 1 "$user"
  rm -f "$rules" "/etc/ssh/lanvoy-principals/$user" "$home/.ssh/authorized_keys"
  pkill -KILL -u "$user" || true
fi
sync`

// heldAccount reads the account the record keeps for person on machine.
func (s *Service) heldAccount(ctx context.Context, db querier, machine, person int64) (MachineAccount, bool, bool, error) {
	a := MachineAccount{Person: person}
	var owed bool
	err := db.QueryRow(ctx, `
		SELECT username, coalesce(held_as, ''), active, keys, owed_since IS NOT NULL
		FROM live.machine_accounts WHERE machine_id = $1 AND person_id = $2`, machine, person).Scan(
		&a.Username, &a.Previous, &a.Active, &a.Keys, &owed)
	if errors.Is(err, pgx.ErrNoRows) {
		return MachineAccount{}, false, false, nil
	}
	return a, true, owed, err
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// AccountSteps returns the steps that bring a person's account in line on
// each of machines, at once or, on a machine that does not answer, as soon
// as it does. A machine already in line gets no step, nor does one Lanvoy
// only observes: adopting it puts the accounts in place.
func (s *Service) AccountSteps(ctx context.Context, account MachineAccount, machines []int64) ([]changes.Step, error) {
	var steps []changes.Step
	for _, id := range machines {
		m, err := s.Machine(ctx, id)
		if err != nil {
			return nil, err
		}
		if m.State == Observed {
			continue
		}
		step, err := s.accountStep(ctx, account, m)
		if err != nil {
			return nil, err
		}
		if step != nil {
			steps = append(steps, step)
		}
	}
	return steps, nil
}

// accountStep returns the step that brings account in line on m, or none
// when it is in line.
func (s *Service) accountStep(ctx context.Context, account MachineAccount, m Machine) (changes.Step, error) {
	held, exists, owed, err := s.heldAccount(ctx, s.db, m.ID, account.Person)
	if err != nil {
		return nil, err
	}
	switch {
	case !exists && !account.Active:
		return nil, nil // Nothing to lock.
	case exists && !owed && held.Username == account.Username && held.Active == account.Active &&
		(!account.Active || slices.Equal(held.Keys, account.Keys)):
		return nil, nil // In line already.
	}
	if account.Active {
		for _, u := range m.Users {
			if u.Name == account.Username && !u.Lanvoy {
				return nil, fmt.Errorf("%s has a user %s that Lanvoy does not keep; Lanvoy never takes over an existing user", m.HostName, u.Name)
			}
		}
	}
	return &personAccountStep{s: s, m: m, want: account, had: held, existed: exists, rename: exists && held.Username != account.Username}, nil
}

// RenameSteps return the steps that rename a person's accounts on machines
// to username, locked and without keys, at once or, on a machine that does
// not answer, as soon as it does: one for each machine where the record
// keeps an account, whether or not it is renamed already, so a retry finds
// the same steps.
func (s *Service) RenameSteps(ctx context.Context, person int64, username string, machines []int64) ([]changes.Step, error) {
	var steps []changes.Step
	for _, id := range machines {
		m, err := s.Machine(ctx, id)
		if err != nil {
			return nil, err
		}
		held, exists, _, err := s.heldAccount(ctx, s.db, id, person)
		if err != nil {
			return nil, err
		}
		if !exists || m.State == Observed {
			continue
		}
		steps = append(steps, &personAccountStep{s: s, m: m, want: MachineAccount{Person: person, Username: username}, had: held, existed: true, rename: true})
	}
	return steps, nil
}

// coveringAccounts returns the accounts of the people whose whole or guests
// scopes cover machine, and who are not disabled, as adopting it puts them
// in place.
func (s *Service) coveringAccounts(ctx context.Context, machine int64) ([]MachineAccount, error) {
	rows, err := s.db.Query(ctx, `
		SELECT a.person_id, a.username,
		       coalesce((SELECT array_agg(k.line ORDER BY k.added_at, k.fingerprint) FROM accounts.ssh_keys k WHERE k.person_id = a.person_id), '{}')
		FROM accounts.accounts a
		WHERE EXISTS (SELECT FROM accounts.coverage v WHERE v.person_id = a.person_id AND v.machine_id = $1 AND v.level IN ('whole', 'guests'))
		  AND a.disabled_at IS NULL
		ORDER BY a.username`, machine)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (MachineAccount, error) {
		a := MachineAccount{Active: true}
		err := row.Scan(&a.Person, &a.Username, &a.Keys)
		return a, err
	})
}

// personAccountStep brings one person's account in line on one machine.
type personAccountStep struct {
	s       *Service
	m       Machine
	want    MachineAccount
	had     MachineAccount
	existed bool
	rename  bool // The account takes a new user name.
}

func keysText(n int) string {
	if n == 1 {
		return "1 key"
	}
	return fmt.Sprintf("%d keys", n)
}

func (st *personAccountStep) Name() string {
	when := fmt.Sprintf(", at once or when %s next answers", st.m.HostName)
	w := st.want
	user := names.User(w.Person)
	switch {
	case st.rename:
		return fmt.Sprintf("Rename the account of %s on %s to %s, with its home folder and comment, locked and without keys", names.Person(w.Person),
			st.m.HostName, w.Username) + when
	case !w.Active:
		return fmt.Sprintf("Lock the account %s on %s and end its sessions", user, st.m.HostName) + when
	case !st.existed:
		return fmt.Sprintf("Create the account %s on %s for %s, with administrator rights and %s", user, st.m.HostName, names.Person(w.Person),
			keysText(len(w.Keys))) + when
	case !st.had.Active:
		return fmt.Sprintf("Unlock the account %s on %s, with %s", user, st.m.HostName, keysText(len(w.Keys))) + when
	}
	return fmt.Sprintf("Put the %s of %s on %s", keysText(len(w.Keys)), user, st.m.HostName) + when
}

// Effects: locking ends the person's sessions on the machine; the account
// as it was is given back by undoing the change that caused it, but for a
// rename, which a replaced name never undoes.
func (st *personAccountStep) Effects() changes.Effects {
	e := changes.Effects{Undoable: !st.rename}
	if !st.want.Active {
		e.Stops = []string{fmt.Sprintf("the sessions of %s on %s", names.User(st.want.Person), st.m.HostName)}
	}
	return e
}

func (st *personAccountStep) Done(ctx context.Context) (bool, error) {
	held, exists, owed, err := st.s.heldAccount(ctx, st.s.db, st.m.ID, st.want.Person)
	if err != nil || !exists {
		return false, err
	}
	return !owed && held.Username == st.want.Username && held.Active == st.want.Active && slices.Equal(held.Keys, st.want.Keys), nil
}

// Do records the account as owed, then brings the machine in line. A machine
// that does not answer keeps owing it, with a flag, and the step succeeds:
// the observer finishes the work when the machine answers.
func (st *personAccountStep) Do(ctx context.Context) error {
	keys := st.want.Keys
	if keys == nil {
		keys = []string{}
	}
	// A new user name renames the account under the one it still has on
	// the machine, which the record keeps until the machine answers.
	previous := ""
	if held, exists, _, err := st.s.heldAccount(ctx, st.s.db, st.m.ID, st.want.Person); err != nil {
		return err
	} else if exists && held.Previous != "" {
		previous = held.Previous
	} else if exists && held.Username != st.want.Username {
		previous = held.Username
	}
	if _, err := st.s.db.Exec(ctx, `
		INSERT INTO live.machine_accounts (machine_id, person_id, username, held_as, active, keys, owed_since)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6, $7)
		ON CONFLICT (machine_id, person_id) DO UPDATE
		SET username = EXCLUDED.username, held_as = coalesce(live.machine_accounts.held_as, EXCLUDED.held_as),
		    active = EXCLUDED.active, keys = EXCLUDED.keys, owed_since = EXCLUDED.owed_since`,
		st.m.ID, st.want.Person, st.want.Username, previous, st.want.Active, keys, st.s.now()); err != nil {
		return err
	}
	want := st.want
	want.Previous = previous
	if want.Previous != "" {
		if err := st.s.renameReadUser(ctx, st.m.ID, want.Previous, want.Username); err != nil {
			return err
		}
	}
	err := st.s.applyAccount(ctx, st.m, want)
	if errors.Is(err, errUnreachable) {
		return st.s.flagOwed(ctx, st.m)
	}
	if err != nil {
		return err
	}
	return st.s.settled(ctx, st.m, st.want.Person)
}

// Check passes once the account is in line, or owed by a machine that did
// not answer.
func (st *personAccountStep) Check(ctx context.Context) error {
	held, exists, _, err := st.s.heldAccount(ctx, st.s.db, st.m.ID, st.want.Person)
	if err == nil && (!exists || held.Username != st.want.Username || held.Active != st.want.Active || !slices.Equal(held.Keys, nonNilKeys(st.want.Keys))) {
		err = fmt.Errorf("the record does not hold the account %s on %s as asked", names.User(st.want.Person), st.m.HostName)
	}
	return err
}

func nonNilKeys(keys []string) []string {
	if keys == nil {
		return []string{}
	}
	return keys
}

// applyAccount brings the machine in line with account, as root through
// Lanvoy's own account.
func (s *Service) applyAccount(ctx context.Context, m Machine, a MachineAccount) error {
	ctx, cancel := context.WithTimeout(ctx, s.readTimeout)
	defer cancel()
	session, err := s.dialAsLanvoy(ctx, m)
	if err != nil {
		return fmt.Errorf("%w: %w", errUnreachable, err)
	}
	defer func() { _ = session.Close() }()
	state := "locked"
	if a.Active {
		state = "active"
	}
	// The comment names the account by its user name alone, so no person's
	// name reaches the machine.
	comment := a.Username + " " + LanvoyMark
	input := a.Username + "\n" + a.Previous + "\n" + comment + "\n" + state + "\n" + strings.Join(a.Keys, "\n")
	if _, err := session.Run(ctx, asRoot(AccountName, accountScript), []byte(input)); err != nil {
		return fmt.Errorf("keep the account %s on %s: %w", a.Username, m.HostName, err)
	}
	return nil
}

// renameReadUser renames a user in the record's reading of machine, with
// the comment Lanvoy gives it, so no copy of the user name it had stays
// while the machine does not answer; the next reading replaces it.
func (s *Service) renameReadUser(ctx context.Context, machine int64, from, to string) error {
	var users []LocalUser
	if err := s.db.QueryRow(ctx, "SELECT local_users FROM live.machines WHERE id = $1", machine).Scan(&users); err != nil || users == nil {
		return err
	}
	for i := range users {
		if users[i].Name == from {
			users[i].Name, users[i].Comment = to, to+" "+LanvoyMark
		}
	}
	_, err := s.db.Exec(ctx, "UPDATE live.machines SET local_users = $2 WHERE id = $1", machine, users)
	return err
}

// settled marks person's account on m as in line, reads the machine's users
// again, so the observer sees no outside change, and updates the flag.
func (s *Service) settled(ctx context.Context, m Machine, person int64) error {
	if _, err := s.db.Exec(ctx, "UPDATE live.machine_accounts SET owed_since = NULL, held_as = NULL WHERE machine_id = $1 AND person_id = $2",
		m.ID, person); err != nil {
		return err
	}
	if facts, err := s.readNow(ctx, m); err == nil && facts.Users != nil {
		if _, err := s.db.Exec(ctx, "UPDATE live.machines SET local_users = $2 WHERE id = $1", m.ID, facts.Users); err != nil {
			return err
		}
	}
	return s.flagOwed(ctx, m)
}

// owedFlag names the flag a machine raises while it owes accounts work.
func owedFlag(machine int64) string {
	return fmt.Sprintf("machine accounts:%d", machine)
}

// flagOwed raises or clears the machine's flag for the accounts work it
// owes: to act on now while it owes a lock, since a person meant to be
// locked out can still sign in there.
func (s *Service) flagOwed(ctx context.Context, m Machine) error {
	if s.flags == nil {
		return nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT person_id, active FROM live.machine_accounts
		WHERE machine_id = $1 AND owed_since IS NOT NULL ORDER BY person_id`, m.ID)
	if err != nil {
		return err
	}
	var locks, others []string
	for rows.Next() {
		var person int64
		var active bool
		if err := rows.Scan(&person, &active); err != nil {
			rows.Close()
			return err
		}
		if active {
			others = append(others, names.User(person))
		} else {
			locks = append(locks, names.User(person))
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	switch {
	case len(locks) > 0:
		return s.flags.Raise(ctx, owedFlag(m.ID), flags.ActNow, fmt.Sprintf(
			"%s does not answer, and still lets %s sign in; the accounts are locked when it answers.", m.HostName, strings.Join(locks, ", ")))
	case len(others) > 0:
		return s.flags.Raise(ctx, owedFlag(m.ID), flags.Attention, fmt.Sprintf(
			"%s does not answer; the accounts of %s are put in place when it answers.", m.HostName, strings.Join(others, ", ")))
	}
	return s.flags.Clear(ctx, owedFlag(m.ID))
}

// catchUp does the accounts work m owes, now that it answers, and records
// each in the history. It reports whether it changed anything.
func (s *Service) catchUp(ctx context.Context, m Machine) (bool, error) {
	rows, err := s.db.Query(ctx, `
		SELECT person_id, username, coalesce(held_as, ''), active, keys FROM live.machine_accounts
		WHERE machine_id = $1 AND owed_since IS NOT NULL ORDER BY owed_since`, m.ID)
	if err != nil {
		return false, err
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (MachineAccount, error) {
		var a MachineAccount
		err := row.Scan(&a.Person, &a.Username, &a.Previous, &a.Active, &a.Keys)
		return a, err
	})
	if err != nil || len(owed) == 0 {
		return false, err
	}
	changed := false
	for _, a := range owed {
		if err := s.applyAccount(ctx, m, a); err != nil {
			return changed, err
		}
		changed = true
		if _, err := s.db.Exec(ctx, `
			INSERT INTO history.account_catch_ups (machine_id, person_id, username, active, keys) VALUES ($1, $2, $3, $4, $5)`,
			m.ID, a.Person, names.User(a.Person), a.Active, len(a.Keys)); err != nil {
			return changed, err
		}
		if _, err := s.db.Exec(ctx, "UPDATE live.machine_accounts SET owed_since = NULL, held_as = NULL WHERE machine_id = $1 AND person_id = $2",
			m.ID, a.Person); err != nil {
			return changed, err
		}
	}
	return changed, s.flagOwed(ctx, m)
}
