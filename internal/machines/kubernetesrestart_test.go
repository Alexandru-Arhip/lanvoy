package machines

import (
	"bufio"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube/kubetest"
)

func TestThePaceOfARestartFollowsTheWorkloadsStrategy(t *testing.T) {
	t.Parallel()
	cases := []struct {
		w     kube.Workload
		pace  string
		stops bool
	}{
		// Kubernetes' defaults for a deployment: 25% more, 25% fewer.
		{kube.Workload{Kind: kube.Deployment, Desired: 2, Strategy: "RollingUpdate"},
			"starting up to 1 pod before stopping old ones, so none stops before its replacement is ready", false},
		{kube.Workload{Kind: kube.Deployment, Desired: 1, Strategy: "RollingUpdate"},
			"starting up to 1 pod before stopping old ones, so none stops before its replacement is ready", false},
		{kube.Workload{Kind: kube.Deployment, Desired: 8, Strategy: "RollingUpdate"},
			"starting up to 2 pods at a time, with up to 2 pods of the old ones stopped meanwhile", false},
		// No surge: an old pod stops first, so a single one stops the
		// workload.
		{kube.Workload{Kind: kube.Deployment, Desired: 1, Strategy: "RollingUpdate", MaxSurge: "0"},
			"stopping up to 1 pod at a time before their replacements start", true},
		{kube.Workload{Kind: kube.Deployment, Desired: 3, Strategy: "Recreate"}, "stopping all of them, then starting the new ones", true},
		{kube.Workload{Kind: kube.StatefulSet, Desired: 1, Strategy: "RollingUpdate"},
			"one at a time, from the highest number down, each stopped before its replacement starts", true},
		{kube.Workload{Kind: kube.StatefulSet, Desired: 3, Strategy: "RollingUpdate"},
			"one at a time, from the highest number down, each stopped before its replacement starts", false},
		{kube.Workload{Kind: kube.DaemonSet, Desired: 2, Strategy: "RollingUpdate"},
			"up to 1 pod at a time, one node each, each stopped before its replacement starts", false},
		{kube.Workload{Kind: kube.DaemonSet, Desired: 2, Strategy: "RollingUpdate", MaxSurge: "1"},
			"starting each node's new pod before stopping its old one", false},
	}
	for _, c := range cases {
		if pace, stops := Pace(c.w); pace != c.pace || stops != c.stops {
			t.Errorf("%+v: %q, stops %t; want %q, %t", c.w, pace, stops, c.pace, c.stops)
		}
	}
	for w, refusal := range map[*kube.Workload]string{
		{Kind: kube.Job, Namespace: "shop", Name: "migrate", Desired: 1}:                               "the job shop/migrate runs once; Lanvoy does not restart a job",
		{Kind: kube.StatefulSet, Namespace: "shop", Name: "db", Desired: 1, Strategy: "OnDelete"}:      "the stateful set shop/db replaces a pod only once someone deletes it, as its update strategy, OnDelete, says",
		{Kind: kube.Deployment, Namespace: "shop", Name: "web", Desired: 0, Strategy: "RollingUpdate"}: "the deployment shop/web has no pods to restart",
	} {
		if err := Restartable(*w); err == nil || err.Error() != refusal {
			t.Errorf("%+v: %v", *w, err)
		}
	}
}

// kubernetesFixture is a connected pretend cluster with a deployment of two
// pods, a stateful set of one and a daemon set of two, read.
func kubernetesFixture(t *testing.T) (*fixture, *kubetest.Cluster, int64) {
	t.Helper()
	f := newFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	f.machines.rolloutPoll = time.Millisecond
	f.machines.serviceSettle = 10 * time.Millisecond
	k := kubetest.New(t, kubetest.State{
		Nodes: []kubetest.Node{
			{Name: "lab-1", SystemUUID: "8d81009b-2d94-4d01-bfd9-f92ebd3808c6", Ready: "True"},
			{Name: "lab-3", SystemUUID: "4c4c4544-0042-3510-8048-b4c04f4d3132", Ready: "True"},
		},
		Namespaces: []string{"shop"},
		Workloads: []kubetest.Workload{
			{Kind: "Deployment", Namespace: "shop", Name: "web", Desired: 2, Ready: 2, Pods: []kubetest.Pod{
				{Name: "web-a", Node: "lab-1", Phase: "Running", Ready: true, Log: []string{"2026-11-25T09:00:00Z GET /cart 200"}},
				{Name: "web-b", Node: "lab-3", Phase: "Running", Ready: true},
			}},
			{Kind: "StatefulSet", Namespace: "shop", Name: "db", Desired: 1, Ready: 1, Pods: []kubetest.Pod{
				{Name: "db-0", Node: "lab-1", Phase: "Running", Ready: true, Containers: []string{"postgres", "exporter"}, Restarts: 1,
					Log: []string{"2026-11-25T09:00:00Z ready"}, Previous: []string{"2026-11-25T08:59:00Z out of memory"}},
			}},
			{Kind: "DaemonSet", Namespace: "shop", Name: "agent", Desired: 2, Ready: 2, Pods: []kubetest.Pod{
				{Name: "agent-x", Node: "lab-1", Phase: "Running", Ready: true},
				{Name: "agent-y", Node: "lab-3", Phase: "Running", Ready: true},
			}},
			{Kind: "Job", Namespace: "shop", Name: "migrate", Desired: 1, Ready: 1},
		},
	})
	if _, report := f.connectKubernetes(t, k.Kubeconfig(false), "lab"); report.State != changes.Succeeded {
		t.Fatalf("connecting: %+v", report.Steps)
	}
	clusters, _ := f.machines.KubernetesClusters(t.Context())
	return f, k, clusters[0].ID
}

// restartWorkload previews restarting a workload and runs it.
func (f *fixture) restartWorkload(t *testing.T, cluster int64, kind, name string) (changes.Preview, changes.Report) {
	t.Helper()
	params, err := f.machines.RestartWorkloadParametersFor(t.Context(), cluster, kind, "shop", name)
	if err != nil {
		t.Fatalf("restarting %s: %v", name, err)
	}
	return f.previewAndRun(t, RestartWorkloadKind, params)
}

func TestRestartingADeploymentReplacesItsPodsAndWaitsUntilTheyAreReady(t *testing.T) {
	t.Parallel()
	f, k, cluster := kubernetesFixture(t)
	p, report := f.restartWorkload(t, cluster, kube.Deployment, "web")
	want := "Restart the deployment shop/web on the Kubernetes cluster lab: Kubernetes replaces its 2 pods starting up to 1 pod before stopping old ones, " +
		"so none stops before its replacement is ready; the step waits until every pod is new and ready, and still so 5 seconds later, " +
		"and fails if the rollout makes no progress for 10 minutes"
	if names := stepNames(p.Steps); len(names) != 1 || names[0] != want || len(p.ApprovalReasons) != 0 {
		t.Errorf("the preview: %q, approval %q", names, p.ApprovalReasons)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the restart: %+v", report.Steps)
	}
	web, _ := k.Workload("Deployment", "shop", "web")
	for _, pod := range web.Pods {
		if !strings.HasPrefix(pod.Name, "web-g2-") || !pod.Ready {
			t.Errorf("after the restart, the pod %+v", pod)
		}
	}
	if !slices.ContainsFunc(k.Requests(), func(r string) bool { return r == "PATCH /apis/apps/v1/namespaces/shop/deployments/web" }) {
		t.Error("the deployment's template was not stamped")
	}
	// The cluster is read again at once.
	c, _ := f.machines.KubernetesCluster(t.Context(), cluster)
	for _, w := range c.Read.Workloads {
		if w.Name == "web" && !strings.HasPrefix(w.Pods[0].Name, "web-g2-") {
			t.Errorf("the read after the restart: %+v", w.Pods)
		}
	}

	// A daemon set, one node at a time.
	if _, report := f.restartWorkload(t, cluster, kube.DaemonSet, "agent"); report.State != changes.Succeeded {
		t.Errorf("the daemon set's restart: %+v", report.Steps)
	}
}

func TestRestartingASinglePodThatStopsFirstIsRisky(t *testing.T) {
	t.Parallel()
	f, _, cluster := kubernetesFixture(t)
	p, report := f.restartWorkload(t, cluster, kube.StatefulSet, "db")
	if len(p.Steps) != 1 || !slices.Equal(p.Steps[0].Effects.Stops, []string{"the stateful set shop/db, until its new pods are ready"}) || len(p.ApprovalReasons) == 0 {
		t.Errorf("the preview: stops %q, approval %q", p.Steps[0].Effects.Stops, p.ApprovalReasons)
	}
	if report.State != changes.Succeeded {
		t.Errorf("the restart: %+v", report.Steps)
	}
	for name, refusal := range map[string]string{
		"migrate": "the job shop/migrate runs once; Lanvoy does not restart a job",
		"nginx":   "the Kubernetes cluster lab has no job shop/nginx among those Lanvoy read last",
	} {
		if _, err := f.machines.RestartWorkloadParametersFor(t.Context(), cluster, kube.Job, "shop", name); err == nil || err.Error() != refusal {
			t.Errorf("restarting %s: %v", name, err)
		}
	}
}

func TestARolloutWhoseNewPodsNeverBecomeReadyFailsWithTheirLogs(t *testing.T) {
	t.Parallel()
	f, k, cluster := kubernetesFixture(t)
	k.Update(func(s *kubetest.State) { s.Workloads[0].FailNewPods = true })
	_, report := f.restartWorkload(t, cluster, kube.Deployment, "web")
	reason := report.Steps[0].Reason
	if report.State != changes.Failed ||
		!strings.Contains(reason, "the deployment shop/web: the rollout passed its progress deadline, Kubernetes says: 1 of its 2 pods are of the new template, "+
			"and 2 of all its pods are ready; Kubernetes keeps its 2 pods running of the old template") ||
		!strings.Contains(reason, ": CrashLoopBackOff, 4 restarts; its latest log lines:\n2026-11-25T09:59:00Z FATAL: could not open the data folder") {
		t.Errorf("the failed restart: %s %q", report.State, reason)
	}
	// Kubernetes kept the old pods, which still run.
	web, _ := k.Workload("Deployment", "shop", "web")
	ready := 0
	for _, pod := range web.Pods {
		if pod.Ready {
			ready++
		}
	}
	if ready != 2 {
		t.Errorf("after the failed restart, %d old pods run: %+v", ready, web.Pods)
	}
	// Mended, a retry restarts it.
	k.Update(func(s *kubetest.State) { s.Workloads[0].FailNewPods = false })
	if retried, err := f.engine.Retry(t.Context(), report.ChangeID, f.grace); err != nil || retried.State != changes.Succeeded {
		t.Fatalf("the retry: %v %+v", err, retried.Steps)
	}

	// Pods that are ready a moment, then crash, fail the restart once it
	// waited the few seconds after the rollout's end.
	k.Update(func(s *kubetest.State) { s.Workloads[2].CrashAfterReady = true })
	_, report = f.restartWorkload(t, cluster, kube.DaemonSet, "agent")
	if reason := report.Steps[0].Reason; report.State != changes.Failed ||
		!strings.Contains(reason, "the daemon set shop/agent: its new pods stopped being ready within 5 seconds of the rollout's end: 2 of its 2 pods are of the new template, and 0 of all its pods are ready") ||
		!strings.Contains(reason, "panic: no configuration") {
		t.Errorf("pods that crash right after they start: %s %q", report.State, reason)
	}

	// A stateful set has no deadline of its own: Lanvoy's ends the wait.
	f.machines.rolloutStall = 50 * time.Millisecond
	k.Update(func(s *kubetest.State) { s.Workloads[1].FailNewPods = true })
	_, report = f.restartWorkload(t, cluster, kube.StatefulSet, "db")
	if reason := report.Steps[0].Reason; report.State != changes.Failed ||
		!strings.Contains(reason, "1 of its 1 pods are of the new template, and 0 of all its pods are ready") || !strings.Contains(reason, "CrashLoopBackOff") {
		t.Errorf("the stateful set's failed restart: %s %q", report.State, reason)
	}
}

func TestAPodsLogsAreFollowed(t *testing.T) {
	t.Parallel()
	f, k, cluster := kubernetesFixture(t)
	stream, err := f.machines.PodLogs(t.Context(), cluster, "shop", "web-a", "main", false)
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stream)
	if !lines.Scan() || lines.Text() != "2026-11-25T09:00:00Z GET /cart 200" {
		t.Fatalf("the latest line: %q", lines.Text())
	}
	for k.Followers("shop", "web-a") == 0 {
		time.Sleep(time.Millisecond)
	}
	k.Log("shop", "web-a", "2026-11-25T09:00:05Z GET /checkout 200")
	if !lines.Scan() || lines.Text() != "2026-11-25T09:00:05Z GET /checkout 200" {
		t.Errorf("the new line: %q", lines.Text())
	}
	_ = stream.Close()
	for deadline := time.Now().Add(5 * time.Second); k.Followers("shop", "web-a") != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the reading stays open on the cluster after closing")
		}
	}

	// The run before a crash.
	previous, err := f.machines.PodLogs(t.Context(), cluster, "shop", "db-0", "postgres", true)
	if err != nil {
		t.Fatal(err)
	}
	lines = bufio.NewScanner(previous)
	if !lines.Scan() || lines.Text() != "2026-11-25T08:59:00Z out of memory" {
		t.Errorf("the previous run's line: %q", lines.Text())
	}
	_ = previous.Close()

	for _, c := range []struct{ pod, container string }{{"web-z", "main"}, {"db-0", "nginx"}} {
		if _, err := f.machines.PodLogs(t.Context(), cluster, "shop", c.pod, c.container, false); !errors.Is(err, ErrNoPod) {
			t.Errorf("the logs of %s's %s: %v", c.pod, c.container, err)
		}
	}
}

func TestWhoConnectsAKubernetesClusterGetsItsWholeScope(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	k := pretendKubernetes(t, "8d81009b-2d94-4d01-bfd9-f92ebd3808c6")
	params, err := f.machines.ConnectKubernetesParametersFor(t.Context(), k.Kubeconfig(false), "", "lab")
	if err != nil {
		t.Fatal(err)
	}
	params.RequestedBy = f.grace
	p, report := f.previewAndRun(t, ConnectKubernetesKind, params)
	if names := stepNames(p.Steps); len(names) != 4 || names[2] != "Give Grace Example, who asked, the whole scope on the Kubernetes cluster lab" ||
		report.State != changes.Succeeded {
		t.Fatalf("connecting: %q %s %+v", names, report.State, report.Steps)
	}
	if n := f.count(t, "SELECT count(*) FROM accounts.scopes WHERE person_id = $1 AND kubernetes_cluster_id IS NOT NULL AND level = 'whole'", f.grace); n != 1 {
		t.Errorf("%d whole scopes on the Kubernetes cluster", n)
	}
}
