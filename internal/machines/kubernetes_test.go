package machines

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube/kubetest"
)

// pretendKubernetes is a pretend k3s cluster of two nodes: lab-1, by its
// system UUID, which Lanvoy knows once lab-1 is connected, and a node of a
// machine Lanvoy does not know; with a workload of each kind.
func pretendKubernetes(t *testing.T, lab1UUID string) *kubetest.Cluster {
	t.Helper()
	return kubetest.New(t, kubetest.State{
		Nodes: []kubetest.Node{
			// Reported in capitals, as some firmware does.
			{Name: "k3s-server", SystemUUID: strings.ToUpper(lab1UUID), Ready: "True", Roles: []string{"control-plane"}, Address: "192.168.150.11"},
			{Name: "k3s-agent", SystemUUID: "4c4c4544-0042-3510-8048-b4c04f4d3132", Ready: "True", Address: "192.168.150.15"},
		},
		Namespaces: []string{"shop"},
		Workloads: []kubetest.Workload{
			{Kind: "Deployment", Namespace: "shop", Name: "web", Desired: 2, Ready: 2, Pods: []kubetest.Pod{
				{Name: "web-7d4b9-a", Node: "k3s-server", Phase: "Running", Ready: true},
				{Name: "web-7d4b9-b", Node: "k3s-agent", Phase: "Running", Ready: true},
			}},
			{Kind: "StatefulSet", Namespace: "shop", Name: "db", Desired: 1, Ready: 1, Pods: []kubetest.Pod{{Name: "db-0", Node: "k3s-server", Phase: "Running", Ready: true}}},
		},
	})
}

// connectKubernetes previews connecting the cluster with a kubeconfig, under
// name, approves it and runs it.
func (f *fixture) connectKubernetes(t *testing.T, kubeconfig []byte, name string) (changes.Preview, changes.Report) {
	t.Helper()
	params, err := f.machines.ConnectKubernetesParametersFor(t.Context(), kubeconfig, "", name)
	if err != nil {
		t.Fatalf("the parameters: %v", err)
	}
	p, err := f.engine.Preview(t.Context(), f.grace, ConnectKubernetesKind, params)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	return p, f.approveAndStart(t, p)
}

func TestConnectingAKubernetesClusterCreatesLanvoysAccountAndForgetsTheCredentials(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	lab1 := f.connected(t)
	k := pretendKubernetes(t, lab1.SystemUUID)
	ctx := t.Context()

	p, report := f.connectKubernetes(t, k.Kubeconfig(false), "lab")
	fp, _ := kube.Fingerprint(k.Authority())
	want := []string{
		"Record the Kubernetes cluster lab at " + k.Server() + ", trusting its certificate authority alone, SHA-256 " + fp,
		"Create Lanvoy's own account on the Kubernetes cluster lab: the service account lanvoy in the namespace lanvoy, " + kube.RulesText +
			"; with a token that does not expire, kept sealed",
		"Forget the credentials given to connect the Kubernetes cluster lab",
	}
	if names := stepNames(p.Steps); !slices.Equal(names, want) || !p.Access || len(p.ApprovalReasons) == 0 {
		t.Errorf("the preview: %q, access %t, approval %q", names, p.Access, p.ApprovalReasons)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("connecting: %+v", report.Steps)
	}
	// The kubeconfig's credentials are gone; Lanvoy keeps its own token,
	// sealed.
	if n := f.count(t, "SELECT count(*) FROM engine.given_credentials"); n != 0 {
		t.Errorf("%d given credentials are kept", n)
	}
	if n := f.count(t, "SELECT count(*) FROM live.kubernetes_clusters WHERE token_secret IS NOT NULL AND position($1::bytea IN token_secret) = 0",
		[]byte("lanvoy-token-1")); n != 1 || k.Tokens() != 1 {
		t.Errorf("%d clusters keep a sealed token; the cluster issued %d", n, k.Tokens())
	}
	if _, ok := k.Applied("/apis/rbac.authorization.k8s.io/v1/clusterrolebindings/lanvoy"); !ok {
		t.Error("the cluster role is not bound")
	}

	// Connecting reads it at once.
	clusters, err := f.machines.KubernetesClusters(ctx)
	if err != nil || len(clusters) != 1 {
		t.Fatalf("the clusters: %+v %v", clusters, err)
	}
	c := clusters[0]
	if c.Name != "lab" || c.Server != k.Server() || !bytes.Equal(c.Authority, k.Authority()) || c.PlatformID == "" || c.Read == nil ||
		c.Read.Version != "v1.34.2+k3s1" || len(c.Read.Nodes) != 2 || len(c.Read.Workloads) != 2 || !c.Reachable {
		t.Fatalf("the cluster: %+v", c)
	}

	// The same cluster again, under another name, is refused.
	_, report = f.connectKubernetes(t, k.Kubeconfig(true), "lab-again")
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "Lanvoy connected this cluster already, as lab") {
		t.Errorf("connecting it again: %s %+v", report.State, report.Steps)
	}
	// A name taken is refused before anything is kept.
	if _, err := f.machines.ConnectKubernetesParametersFor(ctx, k.Kubeconfig(false), "", "lab"); err == nil ||
		err.Error() != "a Kubernetes cluster is called lab already; give this one another name" {
		t.Errorf("a name taken: %v", err)
	}
}

func TestAClientCertificateConnectsAClusterToo(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	k := pretendKubernetes(t, "8d81009b-2d94-4d01-bfd9-f92ebd3808c6")
	// The kubeconfig's own name for the cluster, when none is given.
	_, report := f.connectKubernetes(t, k.Kubeconfig(true), "")
	if report.State != changes.Succeeded {
		t.Fatalf("connecting with a client certificate: %+v", report.Steps)
	}
	if clusters, _ := f.machines.KubernetesClusters(t.Context()); len(clusters) != 1 || clusters[0].Name != "default" {
		t.Errorf("the clusters: %+v", clusters)
	}
}

func TestNodesAreTracedToTheirMachinesByTheirSystemUUID(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lab1 := f.connected(t)
	ctx := t.Context()
	// lab-pve, a physical member, hosts a guest Lanvoy knows by its system
	// UUID, as its cluster gives it, whose node is called otherwise.
	var member, guest int64
	if err := f.db.Superuser.QueryRow(ctx, `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name, distribution, version, kernel, started_at, time_zone)
		VALUES (gen_random_uuid(), '192.168.150.14', 'adopted', now(), now(), 'lab-pve', 'debian', '13', '7.0', now(), 'Etc/UTC') RETURNING id`).Scan(&member); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Superuser.QueryRow(ctx, `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, host_name, distribution, version, kernel, time_zone, host_id)
		VALUES ('0f2e5b6a-9c41-4d1e-8a3b-7c6d5e4f3a21', '', 'observed', now(), 'kube-worker-vm', '', '', '', '', $1) RETURNING id`, member).Scan(&guest); err != nil {
		t.Fatal(err)
	}
	nodes := []kube.Node{
		{Name: "k3s-server", SystemUUID: strings.ToUpper(lab1.SystemUUID)},
		{Name: "worker-a", SystemUUID: "0F2E5B6A-9C41-4D1E-8A3B-7C6D5E4F3A21"},
		{Name: "elsewhere", SystemUUID: "4c4c4544-0042-3510-8048-b4c04f4d3132"},
		{Name: "no-uuid", SystemUUID: ""},
	}
	traces, err := f.machines.TraceNodes(ctx, nodes)
	if err != nil {
		t.Fatal(err)
	}
	want := []NodeTrace{
		{Machine: lab1.ID, MachineName: "lab-1", Physical: lab1.ID, PhysicalName: "lab-1"},
		{Machine: guest, MachineName: "kube-worker-vm", Physical: member, PhysicalName: "lab-pve"},
		{}, {},
	}
	if !slices.Equal(traces, want) {
		t.Errorf("the traces: %+v, want %+v", traces, want)
	}
}

func TestAMachineThatIsANodeSaysSo(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lab1 := f.connected(t)
	k := pretendKubernetes(t, lab1.SystemUUID)
	if n, err := f.machines.KubernetesNodeOf(t.Context(), lab1); n != nil || err != nil {
		t.Errorf("before connecting the cluster: %+v %v", n, err)
	}
	if _, report := f.connectKubernetes(t, k.Kubeconfig(false), "lab"); report.State != changes.Succeeded {
		t.Fatalf("connecting: %+v", report.Steps)
	}
	n, err := f.machines.KubernetesNodeOf(t.Context(), lab1)
	if err != nil || n == nil || n.ClusterName != "lab" || n.Node != "k3s-server" {
		t.Errorf("lab-1 as a node: %+v %v", n, err)
	}
}

func TestAClusterThatStopsAnsweringKeepsItsLastReadAndIsFlagged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	k := pretendKubernetes(t, "8d81009b-2d94-4d01-bfd9-f92ebd3808c6")
	if _, report := f.connectKubernetes(t, k.Kubeconfig(false), "lab"); report.State != changes.Succeeded {
		t.Fatalf("connecting: %+v", report.Steps)
	}
	ctx := t.Context()
	clusters, _ := f.machines.KubernetesClusters(ctx)
	id := clusters[0].ID
	readAt := clusters[0].ReadAt

	// A token refused is flagged at once, and the last read stays.
	k.RevokeTokens()
	if err := f.machines.observeKubernetes(ctx, id); err != nil {
		t.Fatal(err)
	}
	if level, message := f.flag(t, kubernetesFlag(id)); level != flags.ActNow ||
		!strings.HasPrefix(message, "The Kubernetes cluster lab refuses Lanvoy's token, so Lanvoy has not read it since ") {
		t.Errorf("the refused token's flag: %s %q", level, message)
	}

	// Down, it stays reachable until it misses the reads allowed, then is
	// flagged, with its last read and when it was read. The refused read
	// counted as one.
	k.Stop()
	for range MissedReadsAllowed - 2 {
		if err := f.machines.observeKubernetes(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if c, _ := f.machines.KubernetesCluster(ctx, id); !c.Reachable || c.MissedReads != MissedReadsAllowed-1 {
		t.Errorf("after %d missed reads, reachable %t", c.MissedReads, c.Reachable)
	}
	if err := f.machines.observeKubernetes(ctx, id); err != nil {
		t.Fatal(err)
	}
	c, _ := f.machines.KubernetesCluster(ctx, id)
	if c.Reachable || c.Read == nil || len(c.Read.Nodes) != 2 || !c.ReadAt.Equal(readAt) || c.ReadError == "" {
		t.Errorf("the cluster down: %+v", c)
	}
	if level, message := f.flag(t, kubernetesFlag(id)); level != flags.ActNow || !strings.Contains(message, "has not answered since") {
		t.Errorf("the cluster down's flag: %s %q", level, message)
	}
}
