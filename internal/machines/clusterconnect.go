package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// ConnectClusterKind is the action that connects a Proxmox VE cluster: an
// access change, as design/concepts/model.md says.
const ConnectClusterKind = "connect-cluster"

// APIUser is Lanvoy's own account on a Proxmox VE cluster's API: the same
// name as its account on every member, in Proxmox VE's PAM realm, with one
// API token of the same name.
const (
	APIUser  = AccountName + "@pam"
	APIToken = APIUser + "!" + AccountName
)

// ConnectClusterParameters say which cluster to connect, through the address
// of one member, and with which given credentials, by their handle, for the
// members Lanvoy does not reach yet; none when it reaches them all.
type ConnectClusterParameters struct {
	Address     string `json:"address"`
	Credentials string `json:"credentials,omitempty"`
	// RequestedBy is the person who asks, who gets the whole scope on the
	// cluster.
	RequestedBy int64 `json:"requestedBy,omitempty"`
}

// clusterLookScript prints what connecting a cluster needs to know from a
// member, as root: the Proxmox VE version, the cluster ID, the cluster's
// status, and, last, its certificate authority. It holds no single quote,
// so it can run inside sh -c '...'.
const clusterLookScript = `export LC_ALL=C.UTF-8
printf "version=%s\n" "$(dpkg-query -W -f="\${Version}" pve-manager 2>/dev/null || true)"
printf "status=%s\n" "$(pvesh get /cluster/status --output-format json 2>/dev/null | tr -d "\n" || true)"
printf "authority:\n"
cat /etc/pve/pve-root-ca.pem 2>/dev/null || true
`

// tokenScript creates Lanvoy's own account on the cluster's API with the
// Administrator role, or repairs it, and gives it a new API token, whose
// secret it prints, as JSON. Proxmox VE keeps both cluster-wide, so one
// member does it for all. It holds no single quote.
const tokenScript = `set -eu
export LC_ALL=C.UTF-8
if ! pveum user list --output-format json | grep -q "\"` + APIUser + `\""; then
  pveum user add ` + APIUser + ` --comment Lanvoy
fi
pveum user modify ` + APIUser + ` --enable 1
pveum acl modify / --users ` + APIUser + ` --roles Administrator
pveum user token remove ` + APIUser + ` ` + AccountName + ` >/dev/null 2>&1 || true
pveum user token add ` + APIUser + ` ` + AccountName + ` --privsep 0 --comment Lanvoy --output-format json
`

func (s *Service) connectClusterAction(raw json.RawMessage) (changes.Action, error) {
	var p ConnectClusterParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Address == "" {
		return nil, errors.New("connecting a cluster needs the address of one of its members")
	}
	return &connectCluster{s: s, p: p}, nil
}

type connectCluster struct {
	s *Service
	p ConnectClusterParameters
}

func (c *connectCluster) Targets() []string {
	return []string{"address:" + c.p.Address}
}

func (c *connectCluster) Access() bool {
	return true
}

// clusterSight is what connecting a cluster finds through one member: the
// cluster's status, its certificate authority, the Proxmox VE version, and
// the members Lanvoy does not reach yet, as connecting each finds it.
type clusterSight struct {
	status    proxmox.Status
	authority []byte
	version   string
	unknown   []memberSight
}

type memberSight struct {
	connect *connect
	seen    sight
}

func (c *connectCluster) Steps(ctx context.Context) ([]changes.Step, error) {
	seen, err := c.look(ctx)
	if err != nil {
		return nil, err
	}
	var steps []changes.Step
	for _, m := range seen.unknown {
		steps = append(steps, &recordStep{c: m.connect, seen: m.seen}, &accountStep{c: m.connect, seen: m.seen})
	}
	steps = append(steps, &clusterRecordStep{c: c, seen: seen}, &apiAccountStep{c: c, seen: seen})
	if c.p.RequestedBy != 0 {
		var name string
		if err := c.s.db.QueryRow(ctx, "SELECT name FROM accounts.people WHERE id = $1", c.p.RequestedBy).Scan(&name); err != nil {
			return nil, fmt.Errorf("find who asks: %w", err)
		}
		steps = append(steps, &clusterScopeStep{s: c.s, person: c.p.RequestedBy, name: name, cluster: clusterLabel(seen.status), platformID: seen.status.ID})
		// The whole scope puts the person's account on the members Lanvoy
		// adopted or built already; adopting the others puts it there.
		account, ok, err := c.s.personAccount(ctx, c.p.RequestedBy)
		if err != nil {
			return nil, err
		}
		if ok {
			var members []int64
			for _, member := range seen.status.Members {
				m, err := c.s.memberMachine(ctx, member)
				if err != nil {
					return nil, err
				}
				if m != nil {
					members = append(members, m.ID)
				}
			}
			more, err := c.s.AccountSteps(ctx, account, members)
			if err != nil {
				return nil, err
			}
			steps = append(steps, more...)
		}
	}
	if c.p.Credentials != "" {
		steps = append(steps, &forgetStep{s: c.s, handle: c.p.Credentials, what: "the cluster's members"})
	}
	return steps, nil
}

// clusterLabel is what Lanvoy calls a cluster: its name, or its lone
// member's.
func clusterLabel(status proxmox.Status) string {
	if status.Name != "" {
		return status.Name
	}
	return status.Members[0].Name
}

// look reads the cluster through the member at the given address, with
// Lanvoy's own account where it reaches that member, or else with the given
// credentials, and finds which members Lanvoy does not reach yet.
func (c *connectCluster) look(ctx context.Context) (clusterSight, error) {
	session, username, err := c.signIn(ctx, c.p.Address)
	if err != nil {
		return clusterSight{}, err
	}
	out, err := session.Run(ctx, asRoot(username, clusterLookScript), nil)
	_ = session.Close()
	if err != nil {
		return clusterSight{}, fmt.Errorf("read the cluster at %s: %w", c.p.Address, err)
	}
	seen, err := parseClusterLook(c.p.Address, out)
	if err != nil {
		return clusterSight{}, err
	}
	for _, member := range seen.status.Members {
		known, err := c.s.memberMachine(ctx, member)
		if err != nil {
			return clusterSight{}, err
		}
		if known != nil {
			continue
		}
		if c.p.Credentials == "" {
			return clusterSight{}, fmt.Errorf("Lanvoy does not reach %s, a member at %s, yet; give credentials that work on it, or connect it first", //nolint:staticcheck // Lanvoy is a name.
				member.Name, member.Address)
		}
		mc := &connect{s: c.s, p: ConnectParameters{Address: member.Address, Credentials: c.p.Credentials}}
		ms, err := mc.look(ctx)
		if err != nil {
			return clusterSight{}, fmt.Errorf("read %s, a member at %s: %w", member.Name, member.Address, err)
		}
		seen.unknown = append(seen.unknown, memberSight{connect: mc, seen: ms})
	}
	return seen, nil
}

// signIn signs in to the machine at address: with Lanvoy's own account when
// it reaches it, or else with the given credentials.
func (c *connectCluster) signIn(ctx context.Context, address string) (sshconn.Machine, string, error) {
	known, err := c.s.machineAt(ctx, address)
	switch {
	case err == nil && known.OSReached:
		session, err := c.s.dialAsLanvoy(ctx, known)
		return session, AccountName, err
	case err != nil && !errors.Is(err, ErrNoMachine):
		return nil, "", err
	case c.p.Credentials == "":
		return nil, "", fmt.Errorf("Lanvoy does not reach %s yet; give credentials that work on it", address) //nolint:staticcheck // Lanvoy is a name.
	}
	creds, ok, err := c.s.credentials(ctx, c.p.Credentials)
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return nil, "", ErrCredentialsGone
	}
	session, err := c.s.dialer.Dial(ctx, address, creds.Username, creds.auth(), nil)
	return session, creds.Username, err
}

// parseClusterLook reads what clusterLookScript printed on the member at
// address.
func parseClusterLook(address string, out []byte) (clusterSight, error) {
	text := string(out)
	head, authority, found := strings.Cut(text, "authority:\n")
	if !found {
		return clusterSight{}, fmt.Errorf("read the cluster at %s: its member printed no certificate authority", address)
	}
	values := map[string]string{}
	for line := range strings.Lines(head) {
		if k, v, ok := strings.Cut(strings.TrimRight(line, "\n"), "="); ok {
			values[k] = v
		}
	}
	if values["version"] == "" || values["status"] == "" {
		return clusterSight{}, fmt.Errorf("%s runs no Proxmox VE", address)
	}
	if major, _, _ := strings.Cut(values["version"], "."); major != "9" {
		return clusterSight{}, fmt.Errorf("%s runs Proxmox VE %s; Lanvoy supports Proxmox VE 9", address, values["version"])
	}
	status, err := proxmox.ParseStatus([]byte(values["status"]))
	if err != nil {
		return clusterSight{}, fmt.Errorf("the cluster at %s: %w", address, err)
	}
	if _, err := proxmox.Fingerprint([]byte(authority)); err != nil {
		return clusterSight{}, fmt.Errorf("the cluster at %s shows no usable certificate authority: %w", address, err)
	}
	return clusterSight{status: status, authority: []byte(strings.TrimSpace(authority) + "\n"), version: values["version"]}, nil
}

// memberMachine returns the machine Lanvoy reaches as a cluster's member:
// the one at the address the cluster gives it, or else the one Proxmox VE
// runs on under its name, as a member's name is its host name. Nil when
// there is none.
func (s *Service) memberMachine(ctx context.Context, member proxmox.Member) (*Machine, error) {
	rows, err := s.db.Query(ctx, `
		SELECT m.id FROM live.machines m
		WHERE m.gone_at IS NULL AND EXISTS (SELECT FROM live.machine_access a WHERE a.machine_id = m.id)
		  AND (m.address = $1 OR m.host_name = $2 AND m.products @> '[{"name": "Proxmox VE"}]')
		ORDER BY m.address = $1 DESC, m.id`, member.Address, member.Name)
	if err != nil {
		return nil, fmt.Errorf("find the member %s: %w", member.Name, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	m, err := s.Machine(ctx, ids[0])
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// clusterRecordStep records the cluster, its certificate authority and its
// members, as the machines Lanvoy reaches.
type clusterRecordStep struct {
	c    *connectCluster
	seen clusterSight
}

func (s *clusterRecordStep) Name() string {
	fp, _ := proxmox.Fingerprint(s.seen.authority)
	st := s.seen.status
	if st.Standalone {
		return fmt.Sprintf("Record %s as a Proxmox VE cluster of one, ID %s, trusting its certificate authority, SHA-256 %s",
			st.Members[0].Name, st.ID, fp)
	}
	names := make([]string, len(st.Members))
	for i, m := range st.Members {
		names[i] = m.Name
	}
	return fmt.Sprintf("Record the Proxmox VE cluster %s, ID %s, with its members %s, trusting its certificate authority, SHA-256 %s",
		st.Name, st.ID, joinNames(names), fp)
}

// joinNames writes names as a sentence lists them.
func joinNames(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

func (s *clusterRecordStep) Effects() changes.Effects {
	return changes.Effects{}
}

func (s *clusterRecordStep) Done(ctx context.Context) (bool, error) {
	var id int64
	var authority string
	err := s.c.s.db.QueryRow(ctx, "SELECT id, authority FROM live.clusters WHERE platform_id = $1", s.seen.status.ID).Scan(&id, &authority)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || authority != string(s.seen.authority) {
		return false, err
	}
	members, err := s.c.s.memberMachines(ctx, s.c.s.db, id)
	if err != nil {
		return false, err
	}
	for _, m := range s.seen.status.Members {
		if members[m.Name] == 0 {
			return false, nil
		}
	}
	return true, nil
}

func (s *clusterRecordStep) Do(ctx context.Context) error {
	st := s.seen.status
	machines := make([]int64, len(st.Members))
	for i, member := range st.Members {
		m, err := s.c.s.memberMachine(ctx, member)
		if err != nil {
			return err
		}
		if m == nil {
			return fmt.Errorf("Lanvoy does not reach %s, a member at %s", member.Name, member.Address) //nolint:staticcheck // Lanvoy is a name.
		}
		machines[i] = m.ID
	}
	var connectedBy *int64
	if id, ok := changes.ChangeID(ctx); ok {
		connectedBy = &id
	}
	var id int64
	err := pgx.BeginFunc(ctx, s.c.s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO live.clusters (platform_id, name, authority, connected_at, connected_by)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (platform_id) DO UPDATE SET name = EXCLUDED.name, authority = EXCLUDED.authority
			RETURNING id`, st.ID, clusterLabel(st), string(s.seen.authority), s.c.s.now(), connectedBy).Scan(&id); err != nil {
			return err
		}
		// A member no longer in the cluster leaves it; each named belongs.
		if _, err := tx.Exec(ctx, `
			UPDATE live.machines SET cluster_id = NULL, member_name = NULL
			WHERE cluster_id = $1 AND member_name IS NOT NULL AND NOT (id = ANY($2))`, id, machines); err != nil {
			return err
		}
		for i, member := range st.Members {
			if _, err := tx.Exec(ctx, "UPDATE live.machines SET cluster_id = $1, member_name = $2 WHERE id = $3",
				id, member.Name, machines[i]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("record the cluster: %w", err)
	}
	for _, m := range machines {
		s.c.s.notify(m)
	}
	return nil
}

func (s *clusterRecordStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("the cluster or one of its members is not recorded")
	}
	return err
}

// apiAccountStep creates Lanvoy's own account on the cluster's API, with an
// API token, through a member Lanvoy reaches, and keeps the token's secret,
// sealed.
type apiAccountStep struct {
	c    *connectCluster
	seen clusterSight
}

func (s *apiAccountStep) Name() string {
	return fmt.Sprintf("Create Lanvoy's own account on the Proxmox VE API of %s, %s, with the Administrator role and an API token",
		clusterLabel(s.seen.status), APIUser)
}

func (s *apiAccountStep) Effects() changes.Effects {
	return changes.Effects{}
}

// Done reports whether the token Lanvoy keeps works.
func (s *apiAccountStep) Done(ctx context.Context) (bool, error) {
	id, err := s.c.s.clusterByPlatformID(ctx, s.seen.status.ID)
	if errors.Is(err, ErrNoCluster) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	client, err := s.c.s.clusterClient(ctx, id)
	if errors.Is(err, errNoToken) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer client.Close()
	_, err = client.Version(ctx)
	if errors.Is(err, proxmox.ErrUnauthorized) {
		return false, nil
	}
	return err == nil, err
}

func (s *apiAccountStep) Do(ctx context.Context) error {
	id, err := s.c.s.clusterByPlatformID(ctx, s.seen.status.ID)
	if err != nil {
		return err
	}
	// Through the member at the address given, or else the first Lanvoy
	// reaches.
	var out []byte
	var errs []error
	for _, member := range s.seen.status.Members {
		m, err := s.c.s.memberMachine(ctx, member)
		if err != nil || m == nil {
			errs = append(errs, err)
			continue
		}
		if out, err = s.c.s.runAsLanvoy(ctx, *m, asRoot(AccountName, tokenScript), nil); err == nil {
			break
		}
		errs = append(errs, fmt.Errorf("%s: %w", member.Name, err))
	}
	if out == nil {
		return fmt.Errorf("create Lanvoy's API account: %w", errors.Join(errs...))
	}
	var token struct {
		ID    string `json:"full-tokenid"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(out, &token); err != nil || token.Value == "" {
		return fmt.Errorf("read the API token pveum made: %q", out)
	}
	if _, err := s.c.s.db.Exec(ctx, "UPDATE live.clusters SET token_id = $2, token_secret = $3 WHERE id = $1",
		id, token.ID, s.c.s.box.Seal([]byte(token.Value), tokenPlace(id))); err != nil {
		return fmt.Errorf("keep the API token: %w", err)
	}
	// The cluster's guests show at once, rather than at the next round.
	_ = s.c.s.observeCluster(ctx, id)
	return nil
}

func (s *apiAccountStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("the cluster refuses the API token Lanvoy keeps")
	}
	return err
}

// clusterScopeStep gives the person who asked the whole scope on the
// cluster.
type clusterScopeStep struct {
	s          *Service
	person     int64
	name       string
	cluster    string
	platformID string
}

func (s *clusterScopeStep) Name() string {
	return fmt.Sprintf("Give %s, who asked, the whole scope on the cluster %s", s.name, s.cluster)
}

func (s *clusterScopeStep) Effects() changes.Effects {
	return changes.Effects{}
}

func (s *clusterScopeStep) Done(ctx context.Context) (bool, error) {
	var given bool
	err := s.s.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM accounts.scopes s JOIN live.clusters c ON c.id = s.cluster_id
		               WHERE c.platform_id = $1 AND s.person_id = $2 AND s.level = 'whole')`,
		s.platformID, s.person).Scan(&given)
	return given, err
}

func (s *clusterScopeStep) Do(ctx context.Context) error {
	id, err := s.s.clusterByPlatformID(ctx, s.platformID)
	if err != nil {
		return err
	}
	_, err = s.s.db.Exec(ctx, `
		INSERT INTO accounts.scopes (person_id, cluster_id, level, given_at) VALUES ($1, $2, 'whole', $3)
		ON CONFLICT (person_id, cluster_id) DO UPDATE SET level = 'whole', given_at = EXCLUDED.given_at`,
		s.person, id, s.s.now())
	return err
}

func (s *clusterScopeStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s holds no whole scope on the cluster %s", s.name, s.cluster)
	}
	return err
}

// personAccount returns the account a person should have on the machines
// their scopes cover; false for one disabled or without an account.
func (s *Service) personAccount(ctx context.Context, person int64) (MachineAccount, bool, error) {
	a := MachineAccount{Person: person, Active: true}
	err := s.db.QueryRow(ctx, `
		SELECT a.username, p.name,
		       coalesce((SELECT array_agg(k.line ORDER BY k.added_at, k.fingerprint) FROM accounts.ssh_keys k WHERE k.person_id = a.person_id), '{}')
		FROM accounts.accounts a JOIN accounts.people p ON p.id = a.person_id
		WHERE a.person_id = $1 AND a.disabled_at IS NULL`, person).Scan(&a.Username, &a.Name, &a.Keys)
	if errors.Is(err, pgx.ErrNoRows) {
		return MachineAccount{}, false, nil
	}
	return a, err == nil, err
}

func tokenPlace(cluster int64) string {
	return fmt.Sprintf("Lanvoy's API token for cluster %d", cluster)
}
