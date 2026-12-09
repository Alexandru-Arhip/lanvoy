package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/kube/kubetest"
)

// withKubernetes records a Kubernetes cluster, lab, as connecting and a read
// leave it: two nodes, one on lab-1, the other on a machine Lanvoy does not
// know, and a deployment with a pod on each.
func (f *fixture) withKubernetes(t *testing.T, lab1 int64) int64 {
	t.Helper()
	k := kubetest.New(t, kubetest.State{})
	var uuid string
	if err := f.db.Superuser.QueryRow(t.Context(), "SELECT system_uuid::text FROM live.machines WHERE id = $1", lab1).Scan(&uuid); err != nil {
		t.Fatal(err)
	}
	read := fmt.Sprintf(`{"version": "v1.34.2+k3s1", "namespaces": ["default", "kube-system", "shop"],
		"nodes": [
		  {"name": "k3s-server", "systemUuid": %q, "ready": "True", "roles": ["control-plane"], "address": "192.168.150.11",
		   "kubelet": "v1.34.2+k3s1", "osImage": "Debian GNU/Linux 13 (trixie)", "milliCpus": 2000, "memory": 2062852096, "pods": 110},
		  {"name": "k3s-agent", "systemUuid": "4c4c4544-0042-3510-8048-b4c04f4d3132", "ready": "False", "roles": [], "address": "192.168.150.15",
		   "kubelet": "v1.34.2+k3s1", "osImage": "Ubuntu 24.04.3 LTS", "milliCpus": 2000, "memory": 1031426048, "pods": 110}],
		"workloads": [{"kind": "Deployment", "namespace": "shop", "name": "web", "desired": 2, "ready": 1, "failed": 0, "pods": [
		  {"name": "web-7d4b9-a", "node": "k3s-server", "phase": "Running", "ready": true, "restarts": 0, "started": "2026-11-25T09:00:00Z",
		   "containers": ["web", "sidecar"], "default": "web"},
		  {"name": "web-7d4b9-b", "node": "k3s-agent", "phase": "Running", "ready": false, "restarts": 4, "started": "2026-11-25T09:00:00Z",
		   "containers": ["web", "sidecar"], "default": "web", "waiting": "CrashLoopBackOff"}]},
		  {"kind": "Job", "namespace": "shop", "name": "migrate", "desired": 1, "ready": 1, "failed": 0, "pods": []}]}`, uuid)
	var id int64
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.kubernetes_clusters (name, platform_id, server, authority, connected_at, read_at, read)
		VALUES ('lab', 'kube-system-uid', $1, $2, now(), now(), $3) RETURNING id`, k.Server(), string(k.Authority()), read).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestKubernetesClustersShowTheirNodesTracedAndTheirWorkloads(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	id := f.withKubernetes(t, lab1)

	_, body := f.do(t, http.MethodGet, "/kubernetes-clusters", "")
	list := decode[[]KubernetesClusterSummary](t, body)
	if len(list) != 1 || list[0].Name != "lab" || list[0].Version != "v1.34.2+k3s1" || list[0].Nodes != 2 || list[0].ReadyNodes != 1 ||
		list[0].Workloads != 2 || !list[0].Reachable || list[0].ReadAt == nil {
		t.Fatalf("the list: %+v", list)
	}
	resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/kubernetes-clusters/%d", id), "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the cluster: %d %s", resp.StatusCode, body)
	}
	c := decode[KubernetesCluster](t, body)
	if len(c.AuthorityFingerprint) != 95 || len(c.Namespaces) != 3 || len(c.Nodes) != 2 || len(c.Workloads) != 2 {
		t.Fatalf("the cluster: %+v", c)
	}
	server, agent := c.Nodes[0], c.Nodes[1]
	if server.Machine == nil || *server.Machine != lab1 || *server.MachineName != "lab-1" || *server.Physical != lab1 || server.Ready != KubernetesNodeReadyTrue {
		t.Errorf("the server's node: %+v", server)
	}
	if agent.Machine != nil || agent.Physical != nil || agent.Ready != KubernetesNodeReadyFalse {
		t.Errorf("the agent's node, on a machine Lanvoy does not know: %+v", agent)
	}
	if w := c.Workloads[0]; w.Kind != Deployment || w.Ready != 1 || len(w.Pods) != 2 || w.Pods[1].Node != "k3s-agent" || w.Pods[1].Restarts != 4 ||
		!w.Restartable || w.Pace != "starting up to 1 pod before stopping old ones, so none stops before its replacement is ready" ||
		w.Pods[1].Default != "web" || len(w.Pods[1].Containers) != 2 || value(w.Pods[1].Waiting) != "CrashLoopBackOff" {
		t.Errorf("the workload: %+v", w)
	}
	if j := c.Workloads[1]; j.Restartable || value(j.Refusal) != "the job shop/migrate runs once; Lanvoy does not restart a job" {
		t.Errorf("the job: %+v", j)
	}
	// lab-1's page says it is a node.
	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d", lab1), "")
	if n := decode[Machine](t, body).KubernetesNode; n == nil || n.Cluster != id || n.ClusterName != "lab" || n.Node != "k3s-server" {
		t.Errorf("lab-1 as a node: %+v", n)
	}
	if resp, _ := f.do(t, http.MethodGet, "/kubernetes-clusters/999999", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("an unknown cluster: %d, want 404", resp.StatusCode)
	}
}

func TestAKubeconfigsContextsAreOfferedAndAContextLanvoyCannotUseIsRefused(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	k := kubetest.New(t, kubetest.State{})
	kubeconfig, _ := json.Marshal(map[string]string{"kubeconfig": string(k.Kubeconfig(false))})
	resp, body := f.do(t, http.MethodPost, "/kubernetes-clusters/contexts", string(kubeconfig))
	if contexts := decode[[]KubeconfigContext](t, body); resp.StatusCode != http.StatusOK || len(contexts) != 1 || !contexts[0].Current || contexts[0].Name != "default" {
		t.Errorf("the contexts: %d %s", resp.StatusCode, body)
	}
	// Connecting is previewed as an access change, which needs approval.
	request, _ := json.Marshal(map[string]string{"kubeconfig": string(k.Kubeconfig(false)), "name": "lab"})
	resp, body = f.do(t, http.MethodPost, "/kubernetes-clusters/connect", string(request))
	if p := decode[Preview](t, body); resp.StatusCode != http.StatusCreated || !p.Access || len(p.Steps) != 4 || len(p.ApprovalReasons) == 0 ||
		!strings.HasPrefix(p.Steps[0].Name, "Record the Kubernetes cluster lab at "+k.Server()) {
		t.Errorf("the preview: %d %s", resp.StatusCode, body)
	}
	program := strings.Replace(string(k.Kubeconfig(false)), "    token: "+kubetest.AdminToken+"\n",
		"    exec:\n      apiVersion: client.authentication.k8s.io/v1beta1\n      command: gke-gcloud-auth-plugin\n", 1)
	request, _ = json.Marshal(map[string]string{"kubeconfig": program})
	resp, body = f.do(t, http.MethodPost, "/kubernetes-clusters/connect", string(request))
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "signs in through a program, which Lanvoy does not run") {
		t.Errorf("a context that runs a program: %d %s", resp.StatusCode, body)
	}
}

func TestAWorkloadsRestartIsPreviewedAndAPodsLogsNeedAScopeOnTheCluster(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	id := f.withKubernetes(t, lab1)
	resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/kubernetes-clusters/%d/workloads/shop/Deployment/web/restart", id), "")
	if p := decode[Preview](t, body); resp.StatusCode != http.StatusCreated || len(p.Steps) != 1 ||
		!strings.HasPrefix(p.Steps[0].Name, "Restart the deployment shop/web on the Kubernetes cluster lab: Kubernetes replaces its 2 pods") {
		t.Errorf("the restart's preview: %d %s", resp.StatusCode, body)
	}
	resp, body = f.do(t, http.MethodPost, fmt.Sprintf("/kubernetes-clusters/%d/workloads/shop/Job/migrate/restart", id), "")
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "runs once; Lanvoy does not restart a job") {
		t.Errorf("restarting a job: %d %s", resp.StatusCode, body)
	}
	check := func(query string) TerminalCheck {
		t.Helper()
		resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/kubernetes-clusters/%d/pods/shop/web-7d4b9-b/logs/check%s", id, query), "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("the check: %d %s", resp.StatusCode, body)
		}
		return decode[TerminalCheck](t, body)
	}
	if c := check(""); c.State != NotAllowed || c.Reason != "no logs may open there: your scopes do not cover the Kubernetes cluster lab" {
		t.Errorf("without a scope: %+v", c)
	}
	resp, body = f.do(t, http.MethodGet, fmt.Sprintf("/kubernetes-clusters/%d/pods/shop/web-7d4b9-b/logs", id), "", upgrade...)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "your scopes do not cover the Kubernetes cluster lab") {
		t.Errorf("the socket answers %d %s, want 403 with the reason", resp.StatusCode, body)
	}

	// An admin gives Grace the workloads scope on the cluster: then the logs
	// open, of the pod's run before too, since it restarted.
	resp, body = f.do(t, http.MethodPost, fmt.Sprintf("/people/%d/scopes", f.grace), fmt.Sprintf(`{"kubernetes": %d, "level": "workloads"}`, id))
	if p := decode[Preview](t, body); resp.StatusCode != http.StatusCreated || len(p.Steps) != 1 ||
		p.Steps[0].Name != "Give Grace Example (grace) the workloads scope on the Kubernetes cluster lab" {
		t.Fatalf("giving the scope: %d %s", resp.StatusCode, body)
	}
	if _, err := f.db.Superuser.Exec(t.Context(), "INSERT INTO accounts.scopes (person_id, kubernetes_cluster_id, level, given_at) VALUES ($1, $2, 'workloads', now())",
		f.grace, id); err != nil {
		t.Fatal(err)
	}
	if c := check("?container=sidecar&previous=true"); c.State != Allowed {
		t.Errorf("with the workloads scope: %+v", c)
	}
	if c := check("?container=nginx"); c.State != NotAllowed || c.Reason != "no logs may open there: the pod shop/web-7d4b9-b has no container nginx" {
		t.Errorf("a container the pod lacks: %+v", c)
	}
	_, body = f.do(t, http.MethodGet, "/people", "")
	var found bool
	for _, a := range decode[[]Account](t, body) {
		for _, sc := range a.Scopes {
			found = found || (a.Person == f.grace && sc.Kubernetes != nil && *sc.Kubernetes == id && value(sc.KubernetesName) == "lab")
		}
	}
	if !found {
		t.Errorf("Grace's scope on the Kubernetes cluster is not listed: %s", body)
	}
	resp, body = f.do(t, http.MethodPost, fmt.Sprintf("/people/%d/kubernetes-scopes/%d/remove", f.grace, id), "")
	if p := decode[Preview](t, body); resp.StatusCode != http.StatusCreated || len(p.Steps) != 1 ||
		p.Steps[0].Name != "Remove the workloads scope of Grace Example (grace) on the Kubernetes cluster lab" {
		t.Errorf("removing the scope: %d %s", resp.StatusCode, body)
	}
}
