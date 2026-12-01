package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshkey"
)

// The changes to local users, such as service accounts, as
// design/features/operating-systems.md describes: each on the machines the
// engineer chooses. Local users sign in with the SSH keys an engineer gives,
// never with a password, and get no administrator rights.
const (
	// CreateLocalUserKind creates a local user. Undoing it removes the user.
	CreateLocalUserKind = "create-local-user"
	// LocalUserKeysKind replaces a local user's keys. Undoing it puts the
	// previous ones back.
	LocalUserKeysKind = "set-local-user-keys"
	// RemoveLocalUserKind locks a local user, then removes it and its
	// files, which cannot be undone.
	RemoveLocalUserKind = "remove-local-user"

	// MaxLocalUserComment is the longest description a local user takes.
	MaxLocalUserComment = 100
)

// localUserPattern is the user names a local user takes: those people's
// accounts take.
var localUserPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// LocalUserRecord is a local user Lanvoy created, with the machines it is on.
type LocalUserRecord struct {
	Username string
	Comment  string
	Machines []LocalUserMachine
}

// LocalUserMachine is one machine a local user is on.
type LocalUserMachine struct {
	Machine  int64
	HostName string
	Keys     []string // authorized_keys lines.
	// Present is whether the machine's last read found the user, able to
	// sign in.
	Present bool
}

// CreateLocalUserParameters name the user, its description, its keys and
// the machines it is created on.
type CreateLocalUserParameters struct {
	Username string   `json:"username"`
	Comment  string   `json:"comment"`
	Keys     []string `json:"keys"`
	Machines []int64  `json:"machines"`
}

// MachineKeys are the keys a local user has on one machine.
type MachineKeys struct {
	Machine int64    `json:"machine"`
	Keys    []string `json:"keys"`
}

// LocalUserKeysParameters name the user, the keys each machine gets, and
// those each had. Undoing swaps the two.
type LocalUserKeysParameters struct {
	Username string        `json:"username"`
	Keys     []MachineKeys `json:"keys"`
	Before   []MachineKeys `json:"before"`
}

// RemoveLocalUserParameters name the user and the machines it is removed
// from.
type RemoveLocalUserParameters struct {
	Username string  `json:"username"`
	Machines []int64 `json:"machines"`
}

// userScript creates a local user, or replaces its keys, as root. It reads
// the user name and the comment, then the keys, from its input. It refuses a
// user Lanvoy does not keep, and writes the keys whole. It holds no single
// quote, since asRoot wraps it in them.
const userScript = `set -eu
IFS= read -r user
IFS= read -r comment
keys=$(cat)
if getent passwd "$user" >/dev/null; then
  case "$(getent passwd "$user" | cut -d: -f5)" in
    *"` + LanvoyMark + `") ;;
    *) echo "a user $user exists on this machine, and Lanvoy does not keep it" >&2; exit 3 ;;
  esac
else
  useradd --create-home --shell /bin/bash --comment "$comment" "$user"
fi
usermod --comment "$comment" --expiredate "" "$user"
home=$(getent passwd "$user" | cut -d: -f6)
install -d -m 700 -o "$user" -g "$(id -gn "$user")" "$home/.ssh"
printf "%s\n" "$keys" > "$home/.ssh/authorized_keys.new"
chown "$user:$(id -gn "$user")" "$home/.ssh/authorized_keys.new"
chmod 600 "$home/.ssh/authorized_keys.new"
mv "$home/.ssh/authorized_keys.new" "$home/.ssh/authorized_keys"
sync`

// signInScript checks, as root, that a user can sign in with exactly the
// keys it reads after the user name, from the address its first argument
// names: what sshd itself would check. It holds no single quote.
const signInScript = `set -euf
IFS= read -r user
keys=$(cat)
addr=${1:-127.0.0.1}
fail() { echo "$user cannot sign in: $*" >&2; exit 3; }
entry=$(getent passwd "$user") || fail "there is no such user"
home=$(printf "%s\n" "$entry" | cut -d: -f6)
shell=$(printf "%s\n" "$entry" | cut -d: -f7)
grep -qxF -- "$shell" /etc/shells || fail "its shell $shell is not a login shell"
expires=$(getent shadow "$user" | cut -d: -f8)
if [ -n "$expires" ] && [ "$expires" -le "$(( $(date +%s) / 86400 ))" ]; then fail "it has expired"; fi
for path in "$home" "$home/.ssh" "$home/.ssh/authorized_keys"; do
  [ -e "$path" ] || fail "$path is missing"
  owner=$(stat -c %U "$path")
  [ "$owner" = "$user" ] || [ "$owner" = root ] || fail "$path belongs to $owner"
  [ $(( 0$(stat -c %a "$path") & 022 )) -eq 0 ] || fail "others than $user may write $path"
done
[ "$(cat "$home/.ssh/authorized_keys")" = "$keys" ] || fail "its keys are not the ones Lanvoy put there"
config=$(/usr/sbin/sshd -T -C "user=$user,host=$addr,addr=$addr") || fail "sshd cannot say whether it lets $user in"
value() {
  printf "%s\n" "$config" | while read -r key rest; do
    if [ "$key" = "$1" ]; then printf "%s\n" "$rest"; fi
  done
}
matches() {
  for pattern in $2; do
    case "$1" in ${pattern%%@*}) return 0 ;; esac
  done
  return 1
}
[ "$(value pubkeyauthentication)" = yes ] || fail "sshd takes no keys for it"
case " $(value authorizedkeysfile) " in
  *" .ssh/authorized_keys "*|*" %h/.ssh/authorized_keys "*) ;;
  *) fail "sshd does not read its ~/.ssh/authorized_keys" ;;
esac
if [ "$(value usepam)" != yes ]; then
  case "$(getent shadow "$user" | cut -d: -f2)" in
    "!"*) fail "sshd without PAM takes its locked password for a locked account" ;;
  esac
fi
denied=$(value denyusers)
allowed=$(value allowusers)
denied_groups=$(value denygroups)
allowed_groups=$(value allowgroups)
groups=$(id -Gn "$user")
if [ -n "$denied" ] && matches "$user" "$denied"; then fail "sshd denies it"; fi
if [ -n "$allowed" ] && ! matches "$user" "$allowed"; then fail "sshd lets only other users in"; fi
for group in $groups; do
  if [ -n "$denied_groups" ] && matches "$group" "$denied_groups"; then fail "sshd denies its group $group"; fi
done
if [ -n "$allowed_groups" ]; then
  in=no
  for group in $groups; do
    if matches "$group" "$allowed_groups"; then in=yes; fi
  done
  [ "$in" = yes ] || fail "sshd lets only other groups in"
fi`

// signInCheck runs signInScript as root, from the address Lanvoy connects
// from.
var signInCheck = `addr=${SSH_CLIENT%% *}; ` + asRoot(AccountName, signInScript) + ` sh "$addr"`

// lockUserScript expires a local user Lanvoy keeps and ends its processes,
// as root. It holds no single quote.
const lockUserScript = `set -eu
IFS= read -r user
getent passwd "$user" >/dev/null || exit 0
case "$(getent passwd "$user" | cut -d: -f5)" in
  *"` + LanvoyMark + `") ;;
  *) echo "a user $user exists on this machine, and Lanvoy does not keep it" >&2; exit 3 ;;
esac
usermod --expiredate 1 "$user"
pkill -KILL -u "$user" || true
sync`

// removeUserScript removes a local user Lanvoy keeps and its files, as
// root. It holds no single quote.
const removeUserScript = `set -eu
IFS= read -r user
getent passwd "$user" >/dev/null || exit 0
case "$(getent passwd "$user" | cut -d: -f5)" in
  *"` + LanvoyMark + `") ;;
  *) echo "a user $user exists on this machine, and Lanvoy does not keep it" >&2; exit 3 ;;
esac
pkill -KILL -u "$user" || true
for i in 1 2 3 4 5 6 7 8 9 10; do
  pgrep -u "$user" >/dev/null || break
  sleep 1
done
userdel --remove "$user"
sync`

// userStateScript prints what a machine has under a user name: absent,
// expired or active, then the user's comment.
const userStateScript = `IFS= read -r user
entry=$(getent passwd "$user") || { echo absent; exit 0; }
expires=$(sudo -n getent shadow "$user" | cut -d: -f8)
if [ -n "$expires" ] && [ "$expires" -le "$(( $(date +%s) / 86400 ))" ]; then echo expired; else echo active; fi
printf "%s\n" "$entry" | cut -d: -f5`

// LocalUsers lists the local users Lanvoy created, by name, each with the
// machines it is on.
func (s *Service) LocalUsers(ctx context.Context) ([]LocalUserRecord, error) {
	rows, err := s.db.Query(ctx, `
		SELECT u.username, u.comment, u.machine_id, m.host_name, u.keys, coalesce(m.local_users, '[]'::jsonb)
		FROM live.local_users u JOIN live.machines m ON m.id = u.machine_id
		ORDER BY u.username, m.host_name, m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []LocalUserRecord
	for rows.Next() {
		var username, comment string
		var on LocalUserMachine
		var read []LocalUser
		if err := rows.Scan(&username, &comment, &on.Machine, &on.HostName, &on.Keys, &read); err != nil {
			return nil, err
		}
		on.Present = slices.ContainsFunc(read, func(u LocalUser) bool { return u.Name == username && !u.Expired })
		if n := len(list); n > 0 && list[n-1].Username == username {
			list[n-1].Machines = append(list[n-1].Machines, on)
			continue
		}
		list = append(list, LocalUserRecord{Username: username, Comment: comment, Machines: []LocalUserMachine{on}})
	}
	return list, rows.Err()
}

// NewLocalUser checks what an engineer asks of a new local user and returns
// the parameters that create it.
func NewLocalUser(username, comment string, keys []string, machines []int64) (CreateLocalUserParameters, error) {
	p := CreateLocalUserParameters{Username: username, Comment: strings.TrimSpace(comment), Machines: machines}
	var err error
	if p.Keys, err = parseKeys(keys); err != nil {
		return CreateLocalUserParameters{}, err
	}
	return p, p.check()
}

// LocalUserKeysParametersFor returns the parameters that give a local user
// keys on machines, from the keys it has there now.
func (s *Service) LocalUserKeysParametersFor(ctx context.Context, username string, keys []string, machines []int64) (LocalUserKeysParameters, error) {
	lines, err := parseKeys(keys)
	if err != nil {
		return LocalUserKeysParameters{}, err
	}
	if err := checkMachines(machines); err != nil {
		return LocalUserKeysParameters{}, err
	}
	p := LocalUserKeysParameters{Username: username}
	for _, id := range machines {
		held, ok, err := s.heldLocalUser(ctx, id, username)
		if err != nil {
			return LocalUserKeysParameters{}, err
		}
		if !ok {
			return LocalUserKeysParameters{}, s.notCreatedHere(ctx, id, username)
		}
		p.Keys = append(p.Keys, MachineKeys{Machine: id, Keys: lines})
		p.Before = append(p.Before, MachineKeys{Machine: id, Keys: held.Keys})
	}
	return p, p.check()
}

func parseKeys(keys []string) ([]string, error) {
	var lines []string
	for _, k := range keys {
		if strings.TrimSpace(k) == "" {
			continue
		}
		line, _, err := sshkey.Parse(k)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(lines, line) {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return nil, errors.New("a local user needs at least one SSH key: it has no password")
	}
	return lines, nil
}

func checkUsername(username string) error {
	switch {
	case !localUserPattern.MatchString(username):
		return errors.New("a user name starts with a lowercase letter, then has up to 31 lowercase letters, digits, underscores or hyphens")
	case username == AccountName || username == EmergencyAccount:
		return fmt.Errorf("%s is Lanvoy's own account", username)
	}
	return nil
}

func checkMachines(machines []int64) error {
	if len(machines) == 0 {
		return errors.New("choose at least one machine")
	}
	seen := map[int64]bool{}
	for _, id := range machines {
		if seen[id] {
			return fmt.Errorf("machine %d is chosen twice", id)
		}
		seen[id] = true
	}
	return nil
}

func checkKeys(keys []string) error {
	if len(keys) == 0 {
		return errors.New("a local user needs at least one SSH key: it has no password")
	}
	for _, k := range keys {
		if line, _, err := sshkey.Parse(k); err != nil || line != k {
			return fmt.Errorf("%q is not an SSH key Lanvoy takes", k)
		}
	}
	return nil
}

func (p CreateLocalUserParameters) check() error {
	if err := checkUsername(p.Username); err != nil {
		return err
	}
	switch {
	case utf8.RuneCountInString(p.Comment) > MaxLocalUserComment:
		return fmt.Errorf("a description has at most %d characters", MaxLocalUserComment)
	case strings.ContainsFunc(p.Comment, func(r rune) bool { return unicode.IsControl(r) || r == ':' || r == ',' }):
		return errors.New("a description cannot hold colons, commas or control characters")
	}
	if err := checkKeys(p.Keys); err != nil {
		return err
	}
	return checkMachines(p.Machines)
}

func (p LocalUserKeysParameters) check() error {
	if err := checkUsername(p.Username); err != nil {
		return err
	}
	var machines []int64
	for _, k := range p.Keys {
		machines = append(machines, k.Machine)
		if err := checkKeys(k.Keys); err != nil {
			return err
		}
	}
	if len(p.Before) != len(p.Keys) {
		return errors.New("the keys each machine had are missing")
	}
	for i, b := range p.Before {
		if b.Machine != p.Keys[i].Machine {
			return errors.New("the keys each machine had are for other machines")
		}
	}
	return checkMachines(machines)
}

func (p RemoveLocalUserParameters) check() error {
	if err := checkUsername(p.Username); err != nil {
		return err
	}
	return checkMachines(p.Machines)
}

// heldLocalUser reads the local user the record keeps on machine.
func (s *Service) heldLocalUser(ctx context.Context, machine int64, username string) (CreateLocalUserParameters, bool, error) {
	var held CreateLocalUserParameters
	err := s.db.QueryRow(ctx, "SELECT comment, keys FROM live.local_users WHERE machine_id = $1 AND username = $2",
		machine, username).Scan(&held.Comment, &held.Keys)
	if errors.Is(err, pgx.ErrNoRows) {
		return CreateLocalUserParameters{}, false, nil
	}
	held.Username = username
	return held, err == nil, err
}

func (s *Service) notCreatedHere(ctx context.Context, machine int64, username string) error {
	m, err := s.Machine(ctx, machine)
	if err != nil {
		return err
	}
	return fmt.Errorf("%s has no local user %s that Lanvoy created", m.HostName, username)
}

// localUserMachine returns machine, which must be adopted or built, and
// refuses a name that is a person's.
func (s *Service) localUserMachine(ctx context.Context, machine int64, username string) (Machine, error) {
	m, err := s.Machine(ctx, machine)
	if err != nil {
		return Machine{}, err
	}
	if err := majorityRefusal(m); err != nil {
		return Machine{}, err
	}
	if m.State == Observed {
		return Machine{}, fmt.Errorf("%s is only observed; adopt it before changing its users", m.HostName)
	}
	var person bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM accounts.accounts WHERE username = $1)", username).Scan(&person); err != nil {
		return Machine{}, err
	}
	if person {
		return Machine{}, fmt.Errorf("%s is the user name of a person in Lanvoy", username)
	}
	return m, nil
}

// userState reads what m has under a user name: absent, expired or active,
// and the user's comment. A machine that does not answer gives an error.
func (s *Service) userState(ctx context.Context, m Machine, username string) (string, string, error) {
	out, err := s.runAsLanvoy(ctx, m, userStateScript, []byte(username+"\n"))
	if err != nil {
		return "", "", err
	}
	state, comment, _ := strings.Cut(strings.TrimRight(string(out), "\n"), "\n")
	return state, comment, nil
}

// refuseOthers refuses a user on m that Lanvoy did not create, when m
// answers; on one that does not, the step's script refuses it. A user with
// Lanvoy's mark the record lacks is Lanvoy's own, left by a step that failed
// halfway: people's names are refused before.
func (s *Service) refuseOthers(ctx context.Context, m Machine, username string, created bool) error {
	if created {
		return nil
	}
	state, comment, err := s.userState(ctx, m, username)
	if err == nil && state != "absent" && !strings.HasSuffix(comment, LanvoyMark) {
		return fmt.Errorf("%s has a user %s that Lanvoy did not create; Lanvoy never takes over an existing user", m.HostName, username)
	}
	return nil
}

func (s *Service) createLocalUserAction(raw json.RawMessage) (changes.Action, error) {
	var p CreateLocalUserParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if err := p.check(); err != nil {
		return nil, err
	}
	return &createLocalUser{s: s, p: p}, nil
}

type createLocalUser struct {
	s *Service
	p CreateLocalUserParameters
}

func machineTargets(ids []int64) []string {
	targets := make([]string, len(ids))
	for i, id := range ids {
		targets[i] = machineTarget(id)
	}
	return targets
}

func (a *createLocalUser) Targets() []string { return machineTargets(a.p.Machines) }

func (a *createLocalUser) Access() bool { return false }

func (a *createLocalUser) Undo() (string, any) {
	return RemoveLocalUserKind, RemoveLocalUserParameters{Username: a.p.Username, Machines: a.p.Machines}
}

// Steps create the user on each machine. A machine that has it from
// Lanvoy already, with the same description and keys, as when a change is
// retried, finds its step done; one with other keys is a key change.
func (a *createLocalUser) Steps(ctx context.Context) ([]changes.Step, error) {
	steps := make([]changes.Step, 0, len(a.p.Machines))
	for _, id := range a.p.Machines {
		m, err := a.s.localUserMachine(ctx, id, a.p.Username)
		if err != nil {
			return nil, err
		}
		held, created, err := a.s.heldLocalUser(ctx, id, a.p.Username)
		if err != nil {
			return nil, err
		}
		if created && (held.Comment != a.p.Comment || !slices.Equal(held.Keys, a.p.Keys)) {
			return nil, fmt.Errorf("the local user %s is on %s already; change its keys instead", a.p.Username, m.HostName)
		}
		if err := a.s.refuseOthers(ctx, m, a.p.Username, created); err != nil {
			return nil, err
		}
		steps = append(steps, &userStep{s: a.s, m: m, username: a.p.Username, comment: a.p.Comment, keys: a.p.Keys, creating: true})
	}
	return steps, nil
}

func (s *Service) localUserKeysAction(raw json.RawMessage) (changes.Action, error) {
	var p LocalUserKeysParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if err := p.check(); err != nil {
		return nil, err
	}
	return &setLocalUserKeys{s: s, p: p}, nil
}

type setLocalUserKeys struct {
	s *Service
	p LocalUserKeysParameters
}

func (a *setLocalUserKeys) Targets() []string {
	ids := make([]int64, len(a.p.Keys))
	for i, k := range a.p.Keys {
		ids[i] = k.Machine
	}
	return machineTargets(ids)
}

func (a *setLocalUserKeys) Access() bool { return false }

func (a *setLocalUserKeys) Undo() (string, any) {
	return LocalUserKeysKind, LocalUserKeysParameters{Username: a.p.Username, Keys: a.p.Before, Before: a.p.Keys}
}

func (a *setLocalUserKeys) Steps(ctx context.Context) ([]changes.Step, error) {
	steps := make([]changes.Step, 0, len(a.p.Keys))
	for i, want := range a.p.Keys {
		m, err := a.s.localUserMachine(ctx, want.Machine, a.p.Username)
		if err != nil {
			return nil, err
		}
		held, created, err := a.s.heldLocalUser(ctx, want.Machine, a.p.Username)
		if err != nil {
			return nil, err
		}
		if !created {
			return nil, a.s.notCreatedHere(ctx, want.Machine, a.p.Username)
		}
		if !slices.Equal(held.Keys, a.p.Before[i].Keys) && !slices.Equal(held.Keys, want.Keys) {
			return nil, fmt.Errorf("the keys of %s on %s changed since the preview; preview the change again", a.p.Username, m.HostName)
		}
		steps = append(steps, &userStep{s: a.s, m: m, username: a.p.Username, comment: held.Comment, keys: want.Keys})
	}
	return steps, nil
}

func (s *Service) removeLocalUserAction(raw json.RawMessage) (changes.Action, error) {
	var p RemoveLocalUserParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if err := p.check(); err != nil {
		return nil, err
	}
	return &removeLocalUser{s: s, p: p}, nil
}

type removeLocalUser struct {
	s *Service
	p RemoveLocalUserParameters
}

func (a *removeLocalUser) Targets() []string { return machineTargets(a.p.Machines) }

func (a *removeLocalUser) Access() bool { return false }

// Steps lock the user on each machine, then remove it with its files. A
// machine where Lanvoy did not create it is refused, unless it has no such
// user, as when undoing a creation that failed there.
func (a *removeLocalUser) Steps(ctx context.Context) ([]changes.Step, error) {
	steps := make([]changes.Step, 0, 2*len(a.p.Machines))
	for _, id := range a.p.Machines {
		m, err := a.s.localUserMachine(ctx, id, a.p.Username)
		if err != nil {
			return nil, err
		}
		_, created, err := a.s.heldLocalUser(ctx, id, a.p.Username)
		if err != nil {
			return nil, err
		}
		if err := a.s.refuseOthers(ctx, m, a.p.Username, created); err != nil {
			return nil, err
		}
		steps = append(steps,
			&lockUserStep{s: a.s, m: m, username: a.p.Username},
			&removeUserStep{s: a.s, m: m, username: a.p.Username})
	}
	return steps, nil
}

// settleUsers reads m's users again and records them, so the observer sees
// no outside change in Lanvoy's own work.
func (s *Service) settleUsers(ctx context.Context, m Machine) error {
	facts, err := s.readNow(ctx, m)
	if err != nil || facts.Users == nil {
		return err
	}
	if _, err := s.db.Exec(ctx, "UPDATE live.machines SET local_users = $2 WHERE id = $1", m.ID, facts.Users); err != nil {
		return err
	}
	s.notify(m.ID)
	return nil
}

// userStep creates a local user on one machine, or replaces its keys, then
// checks it can sign in with them.
type userStep struct {
	s        *Service
	m        Machine
	username string
	comment  string
	keys     []string
	creating bool
}

func (st *userStep) Name() string {
	if st.creating {
		return fmt.Sprintf("Create the local user %s on %s, with %s and no administrator rights", st.username, st.m.HostName, keysText(len(st.keys)))
	}
	return fmt.Sprintf("Put %s in the local user %s on %s", keysText(len(st.keys)), st.username, st.m.HostName)
}

// Effects: creating is undone by removing the user; keys by putting the
// previous ones back.
func (st *userStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *userStep) signsIn(ctx context.Context) error {
	if _, err := st.s.runAsLanvoy(ctx, st.m, signInCheck, []byte(st.username+"\n"+strings.Join(st.keys, "\n"))); err != nil {
		return fmt.Errorf("check %s can sign in on %s: %w", st.username, st.m.HostName, err)
	}
	return nil
}

func (st *userStep) Done(ctx context.Context) (bool, error) {
	held, created, err := st.s.heldLocalUser(ctx, st.m.ID, st.username)
	if err != nil || !created || held.Comment != st.comment || !slices.Equal(held.Keys, st.keys) {
		return false, err
	}
	return st.signsIn(ctx) == nil, nil
}

func (st *userStep) Do(ctx context.Context) error {
	marked := strings.TrimSpace(st.comment + " " + LanvoyMark)
	input := st.username + "\n" + marked + "\n" + strings.Join(st.keys, "\n")
	if _, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, userScript), []byte(input)); err != nil {
		return fmt.Errorf("keep the local user %s on %s: %w", st.username, st.m.HostName, err)
	}
	_, err := st.s.db.Exec(ctx, `
		INSERT INTO live.local_users (machine_id, username, comment, keys, created_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (machine_id, username) DO UPDATE SET comment = EXCLUDED.comment, keys = EXCLUDED.keys`,
		st.m.ID, st.username, st.comment, st.keys, st.s.now())
	return err
}

// Check signs in as sshd would let the user, then records the machine's
// users.
func (st *userStep) Check(ctx context.Context) error {
	if err := st.signsIn(ctx); err != nil {
		return err
	}
	return st.s.settleUsers(ctx, st.m)
}

// lockUserStep expires a local user and ends its processes.
type lockUserStep struct {
	s        *Service
	m        Machine
	username string
}

func (st *lockUserStep) Name() string {
	return fmt.Sprintf("Lock the local user %s on %s and end its processes", st.username, st.m.HostName)
}

func (st *lockUserStep) Effects() changes.Effects {
	return changes.Effects{Stops: []string{fmt.Sprintf("the processes of %s on %s", st.username, st.m.HostName)}}
}

func (st *lockUserStep) Done(ctx context.Context) (bool, error) {
	state, _, err := st.s.userState(ctx, st.m, st.username)
	return err == nil && state != "active", nil
}

func (st *lockUserStep) Do(ctx context.Context) error {
	if _, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, lockUserScript), []byte(st.username+"\n")); err != nil {
		return fmt.Errorf("lock the local user %s on %s: %w", st.username, st.m.HostName, err)
	}
	return nil
}

func (st *lockUserStep) Check(ctx context.Context) error {
	state, _, err := st.s.userState(ctx, st.m, st.username)
	if err == nil && state == "active" {
		err = fmt.Errorf("%s can still sign in on %s", st.username, st.m.HostName)
	}
	return err
}

// removeUserStep removes a local user and its files, and forgets it.
type removeUserStep struct {
	s        *Service
	m        Machine
	username string
}

func (st *removeUserStep) Name() string {
	return fmt.Sprintf("Remove the local user %s and its files from %s", st.username, st.m.HostName)
}

func (st *removeUserStep) Effects() changes.Effects {
	return changes.Effects{Destroys: []string{fmt.Sprintf("the files of %s on %s", st.username, st.m.HostName)}}
}

func (st *removeUserStep) Done(ctx context.Context) (bool, error) {
	_, created, err := st.s.heldLocalUser(ctx, st.m.ID, st.username)
	if err != nil || created {
		return false, err
	}
	state, _, err := st.s.userState(ctx, st.m, st.username)
	return err == nil && state == "absent", nil
}

func (st *removeUserStep) Do(ctx context.Context) error {
	if _, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, removeUserScript), []byte(st.username+"\n")); err != nil {
		return fmt.Errorf("remove the local user %s from %s: %w", st.username, st.m.HostName, err)
	}
	_, err := st.s.db.Exec(ctx, "DELETE FROM live.local_users WHERE machine_id = $1 AND username = $2", st.m.ID, st.username)
	return err
}

func (st *removeUserStep) Check(ctx context.Context) error {
	state, _, err := st.s.userState(ctx, st.m, st.username)
	if err != nil {
		return err
	}
	if state != "absent" {
		return fmt.Errorf("%s still has the user %s", st.m.HostName, st.username)
	}
	return st.s.settleUsers(ctx, st.m)
}
