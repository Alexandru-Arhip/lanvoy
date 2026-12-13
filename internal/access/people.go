package access

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/names"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

// The access changes admins make to people's accounts, as
// design/concepts/access.md describes.
const (
	CreateAccountKind  = "create-account"
	SetRoleKind        = "set-role"
	DisableAccountKind = "disable-account"
	EnableAccountKind  = "enable-account"
)

// SetupCodeLifetime is how long a setup code works.
const SetupCodeLifetime = 72 * time.Hour

// setupEnrollmentLifetime is how long the setup page may take between
// choosing a password and confirming the authenticator.
const setupEnrollmentLifetime = 15 * time.Minute

var (
	// ErrNoPerson means no account belongs to the person named.
	ErrNoPerson = errors.New("no such person")
	// ErrLastAdmin protects the last active admin.
	ErrLastAdmin = errors.New("the last admin can be neither disabled nor made an engineer")
	// ErrSetUpAlready means the account has its password and authenticator.
	ErrSetUpAlready = errors.New("the account is set up already; a setup code serves only an account not yet set up")
	// ErrAccountDisabled means the account is disabled.
	ErrAccountDisabled = errors.New("the account is disabled")
	// ErrSetupCode means the setup code is wrong, used or expired. It never
	// says which.
	ErrSetupCode = errors.New("the setup code is wrong, used or expired; ask an admin for a new one")
)

// PersonState says whether a person can sign in.
type PersonState string

const (
	// Pending: the account waits for its person to set it up.
	Pending PersonState = "pending"
	// Active: the person signs in.
	Active PersonState = "active"
	// Disabled: the person cannot sign in.
	Disabled PersonState = "disabled"
)

// Person is someone with an account in Lanvoy.
type Person struct {
	ID        int64
	Name      string
	Username  string
	Role      Role
	State     PersonState
	CreatedAt time.Time
	// Replaced: the name is a label now, and the account stays disabled.
	Replaced bool
	// Scopes are filled by People.
	Scopes []Scope
}

const personColumns = `p.id, p.name, a.username, a.role, a.created_at,
	CASE WHEN a.disabled_at IS NOT NULL THEN 'disabled' WHEN a.password_hash IS NULL THEN 'pending' ELSE 'active' END,
	p.replaced_at IS NOT NULL`

func scanPerson(row pgx.Row) (Person, error) {
	var p Person
	err := row.Scan(&p.ID, &p.Name, &p.Username, &p.Role, &p.CreatedAt, &p.State, &p.Replaced)
	return p, err
}

// People lists everyone with an account, by name, with their scopes.
func (s *Service) People(ctx context.Context) ([]Person, error) {
	rows, err := s.db.Query(ctx, "SELECT "+personColumns+
		" FROM accounts.people p JOIN accounts.accounts a ON a.person_id = p.id ORDER BY p.name, p.id")
	if err != nil {
		return nil, err
	}
	people, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Person, error) { return scanPerson(row) })
	if err != nil {
		return nil, err
	}
	scopes, err := s.allScopes(ctx)
	if err != nil {
		return nil, err
	}
	for i := range people {
		people[i].Scopes = scopes[people[i].ID]
	}
	return people, nil
}

// Person returns one person with an account.
func (s *Service) Person(ctx context.Context, id int64) (Person, error) {
	return s.person(ctx, s.db, id)
}

func (s *Service) person(ctx context.Context, db queryRower, id int64) (Person, error) {
	p, err := scanPerson(db.QueryRow(ctx, "SELECT "+personColumns+
		" FROM accounts.people p JOIN accounts.accounts a ON a.person_id = p.id WHERE p.id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Person{}, ErrNoPerson
	}
	return p, err
}

// lastActiveAdmin reports whether person is the only active admin.
func lastActiveAdmin(ctx context.Context, db queryRower, person int64) (bool, error) {
	var others, self int
	err := db.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE person_id <> $1), count(*) FILTER (WHERE person_id = $1)
		FROM accounts.accounts
		WHERE role = 'admin' AND disabled_at IS NULL AND password_hash IS NOT NULL`, person).Scan(&others, &self)
	return self == 1 && others == 0, err
}

// The service is what the core gives the change engine as its approvers.
var _ changes.Approvers = (*Service)(nil)

// Kinds returns the access changes this package adds to the change engine.
func (s *Service) Kinds() map[string]changes.Kind {
	return map[string]changes.Kind{
		CreateAccountKind:  s.createAccountAction,
		SetRoleKind:        s.setRoleAction,
		DisableAccountKind: s.disableAction,
		EnableAccountKind:  s.enableAction,
		GiveScopeKind:      s.giveScopeAction,
		RemoveScopeKind:    s.removeScopeAction,
		SetEveryChangeKind: s.setEveryChangeAction,
		SetKeysKind:        s.setKeysAction,
		ReplaceNameKind:    s.replaceNameAction,
	}
}

// accountTarget names a person's account for the engine's locks, by the
// person's number, so no name enters the change's record.
func accountTarget(person int64) string {
	return fmt.Sprintf("person:%d", person)
}

// requestTarget names an account asked for, for the engine's locks.
func requestTarget(request int64) string {
	return fmt.Sprintf("account request:%d", request)
}

// RequestAccount keeps an account asked for, by an admin, until the change
// that creates it runs, and returns its number, which the change names. The
// change's record then holds no name.
func (s *Service) RequestAccount(ctx context.Context, name, username string, role Role, createdBy int64) (int64, error) {
	name = strings.TrimSpace(name)
	if err := checkName(name); err != nil {
		return 0, err
	}
	if err := checkUsername(username); err != nil {
		return 0, err
	}
	if role != Engineer && role != Admin {
		return 0, fmt.Errorf("the role is %s or %s", Engineer, Admin)
	}
	var by *int64
	if createdBy != 0 {
		by = &createdBy
	}
	var id int64
	err := s.db.QueryRow(ctx, `
		INSERT INTO accounts.account_requests (name, username, role, created_by, added_at) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		name, username, role, by, s.now()).Scan(&id)
	return id, err
}

// CreateAccountParameters name an account asked for, and the admin who asks
// for it.
type CreateAccountParameters struct {
	Request   int64 `json:"request"`
	CreatedBy int64 `json:"createdBy"`
}

func (s *Service) createAccountAction(raw json.RawMessage) (changes.Action, error) {
	var p CreateAccountParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &createAccount{s: s, p: p}, nil
}

type createAccount struct {
	s *Service
	p CreateAccountParameters
	// What was asked for, read by Steps.
	username string
	role     Role
}

func (a *createAccount) Targets() []string { return []string{requestTarget(a.p.Request)} }

// Access: a change to accounts.
func (a *createAccount) Access() bool { return true }

func (a *createAccount) Steps(ctx context.Context) ([]changes.Step, error) {
	if err := a.s.db.QueryRow(ctx, "SELECT username, role FROM accounts.account_requests WHERE id = $1", a.p.Request).Scan(
		&a.username, &a.role); err != nil {
		return nil, fmt.Errorf("the account asked for: %w", err)
	}
	var taken, local bool
	if err := a.s.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM accounts.accounts WHERE username = $1),
		       EXISTS (SELECT FROM live.local_users WHERE username = $1)`, a.username).Scan(&taken, &local); err != nil {
		return nil, err
	}
	switch {
	case taken:
		return nil, ErrUsernameTaken
	case local:
		return nil, fmt.Errorf("%w by a local user Lanvoy created on machines", ErrUsernameTaken)
	}
	return []changes.Step{&createAccountStep{a: a}}, nil
}

// Undo disables the account, which the history keeps.
func (a *createAccount) Undo() (string, any) {
	var id int64
	_ = a.s.db.QueryRow(context.Background(),
		"SELECT coalesce(person_id, 0) FROM accounts.account_requests WHERE id = $1", a.p.Request).Scan(&id)
	return DisableAccountKind, PersonParameters{Person: id}
}

type createAccountStep struct{ a *createAccount }

func (s *createAccountStep) Name() string {
	return fmt.Sprintf("Create the account %s for %s, as %s; it signs in once %s sets it up from a setup code",
		names.RequestedUser(s.a.p.Request), names.Requested(s.a.p.Request), article(s.a.role), names.Requested(s.a.p.Request))
}

// Effects: undoing it disables the account.
func (s *createAccountStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (s *createAccountStep) Done(ctx context.Context) (bool, error) {
	var exists bool
	err := s.a.s.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM accounts.account_requests r JOIN accounts.accounts a ON a.person_id = r.person_id
		               WHERE r.id = $1 AND a.role = r.role)`, s.a.p.Request).Scan(&exists)
	return exists, err
}

func (s *createAccountStep) Do(ctx context.Context) error {
	now := s.a.s.now()
	err := pgx.BeginFunc(ctx, s.a.s.db, func(tx pgx.Tx) error {
		var personID int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO accounts.people (name) SELECT name FROM accounts.account_requests WHERE id = $1 RETURNING id`,
			s.a.p.Request).Scan(&personID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO accounts.accounts (person_id, username, role, created_at)
			SELECT $2, username, role, $3 FROM accounts.account_requests WHERE id = $1`,
			s.a.p.Request, personID, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE accounts.account_requests SET person_id = $2 WHERE id = $1", s.a.p.Request, personID); err != nil {
			return err
		}
		var createdBy *int64
		if s.a.p.CreatedBy != 0 {
			createdBy = &s.a.p.CreatedBy
		}
		_, err := tx.Exec(ctx, "INSERT INTO history.account_creations (person_id, role, created_by) VALUES ($1, $2, $3)",
			personID, s.a.role, createdBy)
		return err
	})
	return usernameTaken(err)
}

func (s *createAccountStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("no account %s for %s", names.RequestedUser(s.a.p.Request), names.Requested(s.a.p.Request))
	}
	return err
}

func article(r Role) string {
	if r == Admin {
		return "an admin"
	}
	return "an engineer"
}

// SetRoleParameters name a person, the role they get, and the one they had,
// which undoing the change gives back.
type SetRoleParameters struct {
	Person   int64 `json:"person"`
	Role     Role  `json:"role"`
	Previous Role  `json:"previous"`
}

// SetRoleParametersFor gives person role, in place of the one they have.
func (s *Service) SetRoleParametersFor(ctx context.Context, person int64, role Role) (SetRoleParameters, error) {
	p, err := s.Person(ctx, person)
	if err != nil {
		return SetRoleParameters{}, err
	}
	return SetRoleParameters{Person: person, Role: role, Previous: p.Role}, nil
}

func (s *Service) setRoleAction(raw json.RawMessage) (changes.Action, error) {
	var p SetRoleParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Role != Engineer && p.Role != Admin {
		return nil, fmt.Errorf("the role is %s or %s", Engineer, Admin)
	}
	person, err := s.Person(context.Background(), p.Person)
	if err != nil {
		return nil, err
	}
	return &setRole{s: s, p: p, person: person}, nil
}

type setRole struct {
	s      *Service
	p      SetRoleParameters
	person Person
}

func (a *setRole) Targets() []string { return []string{accountTarget(a.person.ID)} }

// Access: a change to accounts.
func (a *setRole) Access() bool { return true }

func (a *setRole) Steps(ctx context.Context) ([]changes.Step, error) {
	if a.p.Role == a.p.Previous {
		return nil, fmt.Errorf("%s is %s already", a.person.Name, article(a.p.Role))
	}
	if a.p.Role == Engineer {
		if last, err := lastActiveAdmin(ctx, a.s.db, a.p.Person); err != nil {
			return nil, err
		} else if last {
			return nil, ErrLastAdmin
		}
	}
	return []changes.Step{&setRoleStep{a: a}}, nil
}

// Undo gives back the previous role.
func (a *setRole) Undo() (string, any) {
	return SetRoleKind, SetRoleParameters{Person: a.p.Person, Role: a.p.Previous, Previous: a.p.Role}
}

type setRoleStep struct{ a *setRole }

func (s *setRoleStep) Name() string {
	return fmt.Sprintf("Make %s (%s) %s, in place of %s", names.Person(s.a.person.ID), names.User(s.a.person.ID), article(s.a.p.Role), article(s.a.p.Previous))
}

// Effects: the previous role is kept to give back.
func (s *setRoleStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (s *setRoleStep) Done(ctx context.Context) (bool, error) {
	var role Role
	err := s.a.s.db.QueryRow(ctx, "SELECT role FROM accounts.accounts WHERE person_id = $1", s.a.p.Person).Scan(&role)
	return role == s.a.p.Role, err
}

// Do checks the last admin again, within the update, since another change
// may have run since the preview.
func (s *setRoleStep) Do(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.a.s.db, func(tx pgx.Tx) error {
		if err := lockAdmins(ctx, tx); err != nil {
			return err
		}
		if s.a.p.Role == Engineer {
			if last, err := lastActiveAdmin(ctx, tx, s.a.p.Person); err != nil {
				return err
			} else if last {
				return ErrLastAdmin
			}
		}
		_, err := tx.Exec(ctx, "UPDATE accounts.accounts SET role = $2 WHERE person_id = $1", s.a.p.Person, s.a.p.Role)
		return err
	})
}

func (s *setRoleStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s is not %s", names.Person(s.a.person.ID), article(s.a.p.Role))
	}
	return err
}

// lockAdmins makes changes to admins take turns, so two cannot each leave
// the other as the last admin.
func lockAdmins(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('lanvoy admins'))")
	return err
}

// PersonParameters name the person a change acts on.
type PersonParameters struct {
	Person int64 `json:"person"`
}

func (s *Service) disableAction(raw json.RawMessage) (changes.Action, error) {
	return s.enabledAction(raw, false)
}

func (s *Service) enableAction(raw json.RawMessage) (changes.Action, error) {
	return s.enabledAction(raw, true)
}

func (s *Service) enabledAction(raw json.RawMessage, enable bool) (changes.Action, error) {
	var p PersonParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	person, err := s.Person(context.Background(), p.Person)
	if err != nil {
		return nil, err
	}
	// Disabling locks the accounts the person has; enabling unlocks the
	// ones their scopes cover.
	var machineIDs []int64
	if enable {
		machineIDs, err = s.coveredMachines(context.Background(), p.Person)
	} else {
		machineIDs, err = s.accountMachines(context.Background(), p.Person)
	}
	if err != nil {
		return nil, err
	}
	return &setEnabled{s: s, person: person, enable: enable, machines: machineIDs}, nil
}

// setEnabled disables a person's account, or enables it again, with their
// accounts on machines.
type setEnabled struct {
	s        *Service
	person   Person
	enable   bool
	machines []int64
}

// Targets: the account, and the machines where it is locked or unlocked.
func (a *setEnabled) Targets() []string {
	return append([]string{accountTarget(a.person.ID)}, machineTargets(a.machines)...)
}

// ScopeTargets: disabling and enabling are account management, judged by
// role, whichever machines the person reaches.
func (a *setEnabled) ScopeTargets() []string { return []string{accountTarget(a.person.ID)} }

// Access: a change to accounts.
func (a *setEnabled) Access() bool { return true }

func (a *setEnabled) Steps(ctx context.Context) ([]changes.Step, error) {
	switch {
	case a.enable && a.person.Replaced:
		return nil, ErrReplaced
	case a.enable && a.person.State != Disabled:
		return nil, fmt.Errorf("%s's account is not disabled", a.person.Name)
	case !a.enable && a.person.State == Disabled:
		return nil, fmt.Errorf("%s's account is disabled already", a.person.Name)
	}
	if !a.enable {
		if last, err := lastActiveAdmin(ctx, a.s.db, a.person.ID); err != nil {
			return nil, err
		} else if last {
			return nil, ErrLastAdmin
		}
	}
	// The person as they are after the change, for their accounts.
	after := a.person
	after.State = Active
	more, err := a.s.accountSteps(ctx, after, a.enable, nil, a.machines)
	return append([]changes.Step{&setEnabledStep{a: a}}, more...), err
}

// Undo enables a disabled account, or disables an enabled one.
func (a *setEnabled) Undo() (string, any) {
	if a.enable {
		return DisableAccountKind, PersonParameters{Person: a.person.ID}
	}
	return EnableAccountKind, PersonParameters{Person: a.person.ID}
}

type setEnabledStep struct{ a *setEnabled }

func (s *setEnabledStep) Name() string {
	if s.a.enable {
		return fmt.Sprintf("Enable the account %s of %s again", names.User(s.a.person.ID), names.Person(s.a.person.ID))
	}
	return fmt.Sprintf("Disable the account %s of %s, and end their sessions", names.User(s.a.person.ID), names.Person(s.a.person.ID))
}

// Effects: disabling stops the person's sessions; either way can be undone.
func (s *setEnabledStep) Effects() changes.Effects {
	e := changes.Effects{Undoable: true}
	if !s.a.enable {
		e.Stops = []string{names.Person(s.a.person.ID) + "'s sessions"}
	}
	return e
}

func (s *setEnabledStep) Done(ctx context.Context) (bool, error) {
	var disabled bool
	err := s.a.s.db.QueryRow(ctx, "SELECT disabled_at IS NOT NULL FROM accounts.accounts WHERE person_id = $1", s.a.person.ID).Scan(&disabled)
	return disabled != s.a.enable, err
}

// Do checks the last admin again, within the update. Disabling also ends
// the person's sessions and terminals, and spends any setup code.
func (s *setEnabledStep) Do(ctx context.Context) error {
	if !s.a.enable {
		defer s.a.s.lost(s.a.person.ID, 0)
	}
	return pgx.BeginFunc(ctx, s.a.s.db, func(tx pgx.Tx) error {
		if s.a.enable {
			_, err := tx.Exec(ctx, "UPDATE accounts.accounts SET disabled_at = NULL WHERE person_id = $1", s.a.person.ID)
			return err
		}
		if err := lockAdmins(ctx, tx); err != nil {
			return err
		}
		if last, err := lastActiveAdmin(ctx, tx, s.a.person.ID); err != nil {
			return err
		} else if last {
			return ErrLastAdmin
		}
		var accountID int64
		if err := tx.QueryRow(ctx, `
			UPDATE accounts.accounts SET disabled_at = $2, setup_code_hash = NULL, setup_code_expires_at = NULL
			WHERE person_id = $1 RETURNING id`, s.a.person.ID, s.a.s.now()).Scan(&accountID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM accounts.sessions WHERE account_id = $1", accountID)
		return err
	})
}

func (s *setEnabledStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the account of %s did not change", names.Person(s.a.person.ID))
	}
	return err
}

// codeEncoding writes setup codes in lower case, without padding.
var codeEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// IssueSetupCode makes a new setup code for person's account, issued by
// issuer, and returns it with when it expires. Only an account not yet set
// up, and not disabled, gets one; a new code replaces the one before. The
// history records the issue, never the code.
func (s *Service) IssueSetupCode(ctx context.Context, issuer, person int64) (string, time.Time, error) {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	code := strings.ToLower(codeEncoding.EncodeToString(raw))
	expires := s.now().Add(SetupCodeLifetime)
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		p, err := s.person(ctx, tx, person)
		if err != nil {
			return err
		}
		switch p.State {
		case Pending:
			// The one state a code serves.
		case Active:
			return ErrSetUpAlready
		case Disabled:
			return ErrAccountDisabled
		}
		if _, err := tx.Exec(ctx, `
			UPDATE accounts.accounts SET setup_code_hash = $2, setup_code_expires_at = $3
			WHERE person_id = $1 AND password_hash IS NULL AND disabled_at IS NULL`,
			person, hashToken(code), expires); err != nil {
			return err
		}
		s.forgetSetup(p.Username)
		_, err = tx.Exec(ctx, "INSERT INTO history.setup_codes (person_id, issued_by, expires_at) VALUES ($1, $2, $3)",
			person, issuer, expires)
		return err
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return code, expires, nil
}

// setupEnrollments holds the setup page's enrollments between choosing a
// password and confirming the authenticator, by the code's hash. A restart
// forgets them; the code still works, so the page starts again.
type setupEnrollments struct {
	mu    sync.Mutex
	byKey map[string]setupEnrollment
}

type setupEnrollment struct {
	e       *Enrollment
	expires time.Time
}

// forgetSetup drops what the setup page holds for username's account.
func (s *Service) forgetSetup(username string) {
	s.setups.mu.Lock()
	defer s.setups.mu.Unlock()
	for key, held := range s.setups.byKey {
		if held.e.username == username {
			delete(s.setups.byKey, key)
		}
	}
}

// accountBySetupCode finds the account a setup code serves, while it works.
func (s *Service) accountBySetupCode(ctx context.Context, db queryRower, code string) (accountID, personID int64, name, username string, err error) {
	err = db.QueryRow(ctx, `
		SELECT a.id, a.person_id, p.name, a.username
		FROM accounts.accounts a JOIN accounts.people p ON p.id = a.person_id
		WHERE a.setup_code_hash = $1 AND a.setup_code_expires_at > $2
		  AND a.password_hash IS NULL AND a.disabled_at IS NULL`,
		hashToken(normalizeCode(code)), s.now()).Scan(&accountID, &personID, &name, &username)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrSetupCode
	}
	return accountID, personID, name, username, err
}

// normalizeCode forgives a code copied with spaces or in capitals.
func normalizeCode(code string) string {
	return strings.ToLower(strings.Join(strings.Fields(code), ""))
}

// StartAccountSetup checks a setup code and the password its person
// chooses, and chooses their authenticator secret. Nothing is saved until
// FinishAccountSetup.
func (s *Service) StartAccountSetup(ctx context.Context, code, password string) (*Enrollment, error) {
	accountID, personID, name, username, err := s.accountBySetupCode(ctx, s.db, code)
	if err != nil {
		return nil, err
	}
	if err := checkPasswordRules(password); err != nil {
		return nil, err
	}
	e, err := enroll(ctx, setUpAccount, name, username, password)
	if err != nil {
		return nil, err
	}
	e.accountID, e.personID = accountID, personID
	s.setups.mu.Lock()
	defer s.setups.mu.Unlock()
	now := s.now()
	for key, held := range s.setups.byKey {
		if now.After(held.expires) {
			delete(s.setups.byKey, key)
		}
	}
	s.setups.byKey[string(hashToken(normalizeCode(code)))] = setupEnrollment{e: e, expires: now.Add(setupEnrollmentLifetime)}
	return e, nil
}

// FinishAccountSetup saves the password and the authenticator its person
// chose with code, once totpCode shows the app holds the secret, and spends
// the setup code. The setup enters the history.
func (s *Service) FinishAccountSetup(ctx context.Context, code, totpCode string) error {
	key := string(hashToken(normalizeCode(code)))
	s.setups.mu.Lock()
	held, ok := s.setups.byKey[key]
	s.setups.mu.Unlock()
	if !ok || s.now().After(held.expires) {
		return ErrSetupCode
	}
	now := s.now()
	step, verified := totp.Verify(held.e.secret, totpCode, now)
	if !verified {
		return ErrWrongCode
	}
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		accountID, personID, _, _, err := s.accountBySetupCode(ctx, tx, code)
		if err != nil {
			return err
		}
		if accountID != held.e.accountID {
			return ErrSetupCode
		}
		if _, err := tx.Exec(ctx, `
			UPDATE accounts.accounts SET password_hash = $2, setup_code_hash = NULL, setup_code_expires_at = NULL
			WHERE id = $1`, accountID, held.e.passwordHash); err != nil {
			return err
		}
		if err := s.addAuthenticator(ctx, tx, accountID, held.e.secret, step, now); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO history.account_setups (person_id) VALUES ($1)", personID)
		return err
	})
	if err != nil {
		return err
	}
	s.setups.mu.Lock()
	delete(s.setups.byKey, key)
	s.setups.mu.Unlock()
	return nil
}

// Username is the account's user name, for the setup page.
func (e *Enrollment) Username() string { return e.username }
