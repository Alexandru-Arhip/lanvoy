package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
)

// ConnectKubernetesKind is the action that connects a Kubernetes cluster:
// an access change, since Lanvoy creates its own account there, as
// design/features/containers.md says.
const ConnectKubernetesKind = "connect-kubernetes"

// ErrNoKubernetesCluster means no Kubernetes cluster has the id.
var ErrNoKubernetesCluster = errors.New("no such Kubernetes cluster")

// KubernetesCluster is a Kubernetes cluster Lanvoy connected, with what it
// read last of it.
type KubernetesCluster struct {
	ID          int64
	Name        string
	PlatformID  string
	Server      string
	Authority   []byte
	ConnectedAt time.Time
	// ReadAt is when Lanvoy last read it; zero until then. Read is what it
	// read; nil until then.
	ReadAt      time.Time
	Read        *kube.Read
	Reachable   bool
	MissedReads int
	ReadError   string
}

// NodeTrace is where a node runs: the machine Lanvoy knows by the node's
// system UUID, and the physical machine under it, through the member that
// hosts a guest now. Zero when the node is not traced.
type NodeTrace struct {
	Machine      int64
	MachineName  string
	Physical     int64
	PhysicalName string
}

// KubernetesNode is a machine's place in a Kubernetes cluster, as a node.
type KubernetesNode struct {
	Cluster     int64
	ClusterName string
	Node        string
}

const kubernetesColumns = `id, name, platform_id, server, authority, connected_at, read_at, read, reachable, missed_reads, read_error`

func scanKubernetes(row pgx.Row) (KubernetesCluster, error) {
	var c KubernetesCluster
	var authority string
	var readAt *time.Time
	err := row.Scan(&c.ID, &c.Name, &c.PlatformID, &c.Server, &authority, &c.ConnectedAt, &readAt, &c.Read, &c.Reachable, &c.MissedReads, &c.ReadError)
	if errors.Is(err, pgx.ErrNoRows) {
		return KubernetesCluster{}, ErrNoKubernetesCluster
	}
	if err != nil {
		return KubernetesCluster{}, fmt.Errorf("read the Kubernetes cluster: %w", err)
	}
	c.Authority = []byte(authority)
	if readAt != nil {
		c.ReadAt = *readAt
	}
	return c, nil
}

// KubernetesClusters lists the Kubernetes clusters Lanvoy connected, by name.
func (s *Service) KubernetesClusters(ctx context.Context) ([]KubernetesCluster, error) {
	rows, err := s.db.Query(ctx, "SELECT "+kubernetesColumns+" FROM live.kubernetes_clusters ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("list the Kubernetes clusters: %w", err)
	}
	defer rows.Close()
	out := []KubernetesCluster{}
	for rows.Next() {
		c, err := scanKubernetes(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// KubernetesCluster returns one Kubernetes cluster.
func (s *Service) KubernetesCluster(ctx context.Context, id int64) (KubernetesCluster, error) {
	return scanKubernetes(s.db.QueryRow(ctx, "SELECT "+kubernetesColumns+" FROM live.kubernetes_clusters WHERE id = $1", id))
}

// TraceNodes finds the machine each node runs on, by the system UUID it
// reports, and the physical machine under it, following the members that
// host guests; a node whose machine Lanvoy does not know stays untraced.
func (s *Service) TraceNodes(ctx context.Context, nodes []kube.Node) ([]NodeTrace, error) {
	traces := make([]NodeTrace, len(nodes))
	for i, n := range nodes {
		systemUUID := strings.ToLower(n.SystemUUID)
		if !uuidPattern.MatchString(systemUUID) {
			continue
		}
		var t NodeTrace
		err := s.db.QueryRow(ctx, `
			SELECT id, host_name FROM live.machines WHERE system_uuid = $1::uuid AND gone_at IS NULL ORDER BY id LIMIT 1`,
			systemUUID).Scan(&t.Machine, &t.MachineName)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("trace the node %s: %w", n.Name, err)
		}
		// Down through the members that host guests, at most a few levels,
		// as a guest of a guest would be.
		t.Physical, t.PhysicalName = t.Machine, t.MachineName
		for range 4 {
			var host *int64
			var hostName *string
			if err := s.db.QueryRow(ctx, `
				SELECT h.id, h.host_name FROM live.machines m LEFT JOIN live.machines h ON h.id = m.host_id WHERE m.id = $1`,
				t.Physical).Scan(&host, &hostName); err != nil {
				return nil, fmt.Errorf("trace the node %s: %w", n.Name, err)
			}
			if host == nil {
				break
			}
			t.Physical, t.PhysicalName = *host, *hostName
		}
		traces[i] = t
	}
	return traces, nil
}

// KubernetesNodeOf returns where a machine is a node of a Kubernetes cluster,
// as the clusters' last reads found it, if it is one.
func (s *Service) KubernetesNodeOf(ctx context.Context, m Machine) (*KubernetesNode, error) {
	if !uuidPattern.MatchString(m.SystemUUID) {
		return nil, nil
	}
	var n KubernetesNode
	err := s.db.QueryRow(ctx, `
		SELECT c.id, c.name, node->>'name' FROM live.kubernetes_clusters c, jsonb_array_elements(c.read->'nodes') node
		WHERE node->>'systemUuid' = $1 ORDER BY c.id LIMIT 1`, strings.ToLower(m.SystemUUID)).Scan(&n.Cluster, &n.ClusterName, &n.Node)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find %s among the Kubernetes nodes: %w", m.HostName, err)
	}
	return &n, nil
}

// kubeSecret is what a kubeconfig's context gives to sign in: a token, or a
// client certificate with its key. It is kept sealed, as other given
// credentials are, until connecting forgets it.
type kubeSecret struct {
	Token      string `json:"token,omitempty"`
	ClientCert []byte `json:"clientCert,omitempty"`
	ClientKey  []byte `json:"clientKey,omitempty"`
}

// KubeconfigGiven is a kubeconfig's context, as connecting takes it: its
// cluster's name, address and certificate authority, which are no secret,
// and the handle of what signs in, which is.
type KubeconfigGiven struct {
	Handle    string
	Cluster   string
	Server    string
	Authority []byte
}

// GiveKubeconfig reads the context of a kubeconfig, the current one when
// context is empty, keeps what signs in sealed for the change that connects
// the cluster, and returns the rest, with the handle the change names.
func (s *Service) GiveKubeconfig(ctx context.Context, kubeconfig []byte, context string) (KubeconfigGiven, error) {
	a, err := kube.AccessFor(kubeconfig, context)
	if err != nil {
		return KubeconfigGiven{}, err
	}
	plain, err := json.Marshal(kubeSecret{Token: a.Token, ClientCert: a.ClientCert, ClientKey: a.ClientKey}) //nolint:gosec // Sealed at once; never kept in plain text.
	if err != nil {
		return KubeconfigGiven{}, err
	}
	handle := newHandle()
	if _, err := s.db.Exec(ctx, "INSERT INTO engine.given_credentials (handle, secret, given_at) VALUES ($1, $2, $3)",
		handle, s.box.Seal(plain, credentialsPlace(handle)), s.now()); err != nil {
		return KubeconfigGiven{}, fmt.Errorf("keep the credentials: %w", err)
	}
	return KubeconfigGiven{Handle: handle, Cluster: a.Cluster, Server: a.Server, Authority: a.Authority}, nil
}

// kubeSecretFor returns what signs in, kept under handle, unless it is gone.
func (s *Service) kubeSecretFor(ctx context.Context, handle string) (kubeSecret, bool, error) {
	var sealed []byte
	var givenAt time.Time
	err := s.db.QueryRow(ctx, "SELECT secret, given_at FROM engine.given_credentials WHERE handle = $1", handle).Scan(&sealed, &givenAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return kubeSecret{}, false, nil
	}
	if err != nil {
		return kubeSecret{}, false, fmt.Errorf("read the given credentials: %w", err)
	}
	if s.now().Sub(givenAt) >= CredentialsLifetime {
		return kubeSecret{}, false, s.forget(ctx, handle)
	}
	plain, err := s.box.Open(sealed, credentialsPlace(handle))
	if err != nil {
		return kubeSecret{}, false, fmt.Errorf("the given credentials: %w", err)
	}
	var k kubeSecret
	if err := json.Unmarshal(plain, &k); err != nil {
		return kubeSecret{}, false, fmt.Errorf("read the given credentials: %w", err)
	}
	return k, true, nil
}

// ConnectKubernetesParameters say which cluster to connect: the name Lanvoy
// gives it, its API's address and certificate authority, from the
// kubeconfig, and the handle of what signs in.
type ConnectKubernetesParameters struct {
	Name        string `json:"name"`
	Server      string `json:"server"`
	Authority   string `json:"authority"`
	Credentials string `json:"credentials"`
	// RequestedBy is the person who asks, who gets the whole scope on the
	// cluster.
	RequestedBy int64 `json:"requestedBy,omitempty"`
}

// ConnectKubernetesParametersFor returns the parameters that connect the
// cluster of a kubeconfig's context under name, the kubeconfig's own name
// for it when name is empty.
func (s *Service) ConnectKubernetesParametersFor(ctx context.Context, kubeconfig []byte, context, name string) (ConnectKubernetesParameters, error) {
	given, err := s.GiveKubeconfig(ctx, kubeconfig, context)
	if err != nil {
		return ConnectKubernetesParameters{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = given.Cluster
	}
	var taken bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM live.kubernetes_clusters WHERE name = $1)", name).Scan(&taken); err != nil {
		return ConnectKubernetesParameters{}, err
	}
	if taken {
		_ = s.forget(ctx, given.Handle)
		return ConnectKubernetesParameters{}, fmt.Errorf("a Kubernetes cluster is called %s already; give this one another name", name)
	}
	return ConnectKubernetesParameters{Name: name, Server: given.Server, Authority: string(given.Authority), Credentials: given.Handle}, nil
}

func (s *Service) connectKubernetesAction(raw json.RawMessage) (changes.Action, error) {
	var p ConnectKubernetesParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	switch {
	case strings.TrimSpace(p.Name) == "" || len(p.Name) > 100:
		return nil, errors.New("a Kubernetes cluster needs a name of at most 100 characters")
	case !strings.HasPrefix(p.Server, "https://"):
		return nil, fmt.Errorf("%q is not the https address of a Kubernetes API", p.Server)
	case p.Credentials == "":
		return nil, errors.New("connecting a Kubernetes cluster needs the credentials a kubeconfig gives")
	}
	if _, err := kube.Fingerprint([]byte(p.Authority)); err != nil {
		return nil, err
	}
	return &connectKubernetes{s: s, p: p}, nil
}

type connectKubernetes struct {
	s *Service
	p ConnectKubernetesParameters
}

func (c *connectKubernetes) Targets() []string { return []string{"kubernetes:" + c.p.Server} }

func (c *connectKubernetes) Access() bool { return true }

func (c *connectKubernetes) Steps(ctx context.Context) ([]changes.Step, error) {
	steps := []changes.Step{&kubeRecordStep{c: c}, &kubeAccountStep{c: c}}
	if c.p.RequestedBy != 0 {
		var name string
		if err := c.s.db.QueryRow(ctx, "SELECT name FROM accounts.people WHERE id = $1", c.p.RequestedBy).Scan(&name); err != nil {
			return nil, fmt.Errorf("find who asks: %w", err)
		}
		steps = append(steps, &kubeScopeStep{c: c, name: name})
	}
	return append(steps, &forgetStep{s: c.s, handle: c.p.Credentials, what: "the Kubernetes cluster " + c.p.Name}), nil
}

// admin returns a client signing in with what the kubeconfig gave.
func (c *connectKubernetes) admin(ctx context.Context) (*kube.Client, error) {
	secret, ok, err := c.s.kubeSecretFor(ctx, c.p.Credentials)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrCredentialsGone
	}
	return kube.New(kube.Access{Server: c.p.Server, Authority: []byte(c.p.Authority), Token: secret.Token, ClientCert: secret.ClientCert, ClientKey: secret.ClientKey})
}

// recorded returns the id of the cluster connecting records, if it is.
func (c *connectKubernetes) recorded(ctx context.Context) (int64, bool, error) {
	var id int64
	err := c.s.db.QueryRow(ctx, "SELECT id FROM live.kubernetes_clusters WHERE name = $1 AND server = $2 AND authority = $3",
		c.p.Name, c.p.Server, c.p.Authority).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

// kubeRecordStep records the cluster, trusting its certificate authority.
type kubeRecordStep struct{ c *connectKubernetes }

func (st *kubeRecordStep) Name() string {
	fp, _ := kube.Fingerprint([]byte(st.c.p.Authority))
	return fmt.Sprintf("Record the Kubernetes cluster %s at %s, trusting its certificate authority alone, SHA-256 %s", st.c.p.Name, st.c.p.Server, fp)
}

func (st *kubeRecordStep) Effects() changes.Effects { return changes.Effects{} }

func (st *kubeRecordStep) Done(ctx context.Context) (bool, error) {
	_, ok, err := st.c.recorded(ctx)
	return ok, err
}

func (st *kubeRecordStep) Do(ctx context.Context) error {
	admin, err := st.c.admin(ctx)
	if err != nil {
		return err
	}
	defer admin.Close()
	id, err := admin.ID(ctx)
	if err != nil {
		return fmt.Errorf("read the cluster at %s: %w", st.c.p.Server, err)
	}
	var known string
	err = st.c.s.db.QueryRow(ctx, "SELECT name FROM live.kubernetes_clusters WHERE platform_id = $1", id).Scan(&known)
	switch {
	case err == nil:
		return fmt.Errorf("Lanvoy connected this cluster already, as %s", known) //nolint:staticcheck // Lanvoy is a name.
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	var change *int64
	if cid, ok := changes.ChangeID(ctx); ok {
		change = &cid
	}
	if _, err := st.c.s.db.Exec(ctx, `
		INSERT INTO live.kubernetes_clusters (name, platform_id, server, authority, connected_at, connected_by)
		VALUES ($1, $2, $3, $4, $5, $6)`, st.c.p.Name, id, st.c.p.Server, st.c.p.Authority, st.c.s.now(), change); err != nil {
		return fmt.Errorf("record the Kubernetes cluster: %w", err)
	}
	return nil
}

func (st *kubeRecordStep) Check(ctx context.Context) error {
	if done, err := st.Done(ctx); err != nil || !done {
		return errors.Join(err, errors.New("the cluster is not recorded"))
	}
	return nil
}

// kubeAccountStep creates Lanvoy's own account on the cluster and keeps its
// token, sealed.
type kubeAccountStep struct{ c *connectKubernetes }

func (st *kubeAccountStep) Name() string {
	return fmt.Sprintf("Create Lanvoy's own account on the Kubernetes cluster %s: the service account %s in the namespace %s, %s; "+
		"with a token that does not expire, kept sealed", st.c.p.Name, kube.ServiceAccount, kube.Namespace, kube.RulesText)
}

func (st *kubeAccountStep) Effects() changes.Effects { return changes.Effects{} }

// Done: Lanvoy keeps a token that works, and reads no secrets with it.
func (st *kubeAccountStep) Done(ctx context.Context) (bool, error) {
	id, ok, err := st.c.recorded(ctx)
	if err != nil || !ok {
		return false, err
	}
	client, err := st.c.s.kubernetesClient(ctx, id)
	if errors.Is(err, errNoToken) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer client.Close()
	return st.works(ctx, client) == nil, nil
}

// works checks that Lanvoy's token reads the cluster, and not its secrets.
func (st *kubeAccountStep) works(ctx context.Context, client *kube.Client) error {
	if _, err := client.Version(ctx); err != nil {
		return fmt.Errorf("Lanvoy's token does not read the cluster: %w", err) //nolint:staticcheck // Lanvoy is a name.
	}
	may, err := client.MayReadSecrets(ctx)
	if err != nil {
		return err
	}
	if may {
		return errors.New("Lanvoy's token may read the cluster's secrets, which its account must not") //nolint:staticcheck // Lanvoy is a name.
	}
	return nil
}

func (st *kubeAccountStep) Do(ctx context.Context) error {
	id, ok, err := st.c.recorded(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("the cluster is not recorded")
	}
	admin, err := st.c.admin(ctx)
	if err != nil {
		return err
	}
	defer admin.Close()
	token, err := admin.CreateAccount(ctx)
	if err != nil {
		return err
	}
	if _, err := st.c.s.db.Exec(ctx, "UPDATE live.kubernetes_clusters SET token_secret = $2 WHERE id = $1",
		id, st.c.s.box.Seal([]byte(token), kubernetesTokenPlace(id))); err != nil {
		return fmt.Errorf("keep Lanvoy's token: %w", err)
	}
	return nil
}

func (st *kubeAccountStep) Check(ctx context.Context) error {
	id, _, err := st.c.recorded(ctx)
	if err != nil {
		return err
	}
	client, err := st.c.s.kubernetesClient(ctx, id)
	if err != nil {
		return err
	}
	defer client.Close()
	if err := st.works(ctx, client); err != nil {
		return err
	}
	_ = st.c.s.observeKubernetes(ctx, id)
	return nil
}

// kubernetesTokenPlace names where a Kubernetes cluster's token is kept.
func kubernetesTokenPlace(cluster int64) string {
	return fmt.Sprintf("Lanvoy's token for Kubernetes cluster %d", cluster)
}

// kubernetesClient returns a client for a cluster, with Lanvoy's own token.
func (s *Service) kubernetesClient(ctx context.Context, id int64) (*kube.Client, error) {
	var server, authority string
	var sealed []byte
	if err := s.db.QueryRow(ctx, "SELECT server, authority, token_secret FROM live.kubernetes_clusters WHERE id = $1", id).Scan(&server, &authority, &sealed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNoKubernetesCluster
		}
		return nil, err
	}
	if sealed == nil {
		return nil, errNoToken
	}
	token, err := s.box.Open(sealed, kubernetesTokenPlace(id))
	if err != nil {
		return nil, fmt.Errorf("Lanvoy's token for the Kubernetes cluster: %w", err) //nolint:staticcheck // Lanvoy is a name.
	}
	return kube.New(kube.Access{Server: server, Authority: []byte(authority), Token: string(token)})
}

// OnKubernetes has the service call f whenever it records something about a
// Kubernetes cluster.
func (s *Service) OnKubernetes(f func(clusterID int64)) { s.kubernetesNotified = f }

func (s *Service) notifyKubernetes(id int64) {
	if s.kubernetesNotified != nil {
		s.kubernetesNotified(id)
	}
}

// observeKubernetes reads one Kubernetes cluster and records what it read,
// or one more missed read.
func (s *Service) observeKubernetes(ctx context.Context, id int64) error {
	client, err := s.kubernetesClient(ctx, id)
	if errors.Is(err, errNoToken) {
		return nil
	}
	if err != nil {
		return err
	}
	defer client.Close()
	read, readErr := client.Read(ctx)
	if ctx.Err() != nil {
		// Lanvoy is stopping: that is no missed read.
		return nil
	}
	if readErr == nil {
		if _, err := s.db.Exec(ctx, `
			UPDATE live.kubernetes_clusters SET read = $2, read_at = $3, reachable = true, missed_reads = 0, read_error = '' WHERE id = $1`,
			id, read, s.now()); err != nil {
			return err
		}
	} else if _, err := s.db.Exec(ctx, `
		UPDATE live.kubernetes_clusters
		SET missed_reads = missed_reads + 1, reachable = reachable AND missed_reads + 1 < $2, read_error = $3 WHERE id = $1`,
		id, MissedReadsAllowed, readErr.Error()); err != nil {
		return err
	}
	s.flagKubernetes(ctx, id, errors.Is(readErr, kube.ErrUnauthorized))
	s.notifyKubernetes(id)
	return nil
}

// kubernetesFlag is the subject of a Kubernetes cluster's flag.
func kubernetesFlag(id int64) string { return fmt.Sprintf("kubernetes:%d", id) }

// flagKubernetes flags a cluster that refuses Lanvoy's token, at once, or
// that has not answered for the reads allowed; the flag clears once a read
// succeeds.
func (s *Service) flagKubernetes(ctx context.Context, id int64, refused bool) {
	if s.flags == nil {
		return
	}
	c, err := s.KubernetesCluster(ctx, id)
	if err != nil {
		return
	}
	since := "it was connected"
	if !c.ReadAt.IsZero() {
		since = c.ReadAt.UTC().Format(time.RFC3339)
	}
	switch {
	case refused:
		_ = s.flags.Raise(ctx, kubernetesFlag(id), flags.ActNow, fmt.Sprintf(
			"The Kubernetes cluster %s refuses Lanvoy's token, so Lanvoy has not read it since %s. Connect it again, which makes a new token.", c.Name, since))
	case !c.Reachable:
		_ = s.flags.Raise(ctx, kubernetesFlag(id), flags.ActNow, fmt.Sprintf(
			"The Kubernetes cluster %s has not answered since %s: %s", c.Name, since, c.ReadError))
	case c.MissedReads == 0:
		_ = s.flags.Clear(ctx, kubernetesFlag(id))
	}
}
