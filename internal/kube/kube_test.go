package kube_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube/kubetest"
)

func lab(t *testing.T) *kubetest.Cluster {
	t.Helper()
	return kubetest.New(t, kubetest.State{
		Nodes: []kubetest.Node{
			{Name: "lab-1", SystemUUID: "8D81009B-2D94-4D01-BFD9-F92EBD3808C6", Ready: "True", Roles: []string{"control-plane", "master"}, Address: "192.168.150.11"},
			{Name: "lab-3", SystemUUID: "4c4c4544-0042-3510-8048-b4c04f4d3132", Ready: "False", Address: "192.168.150.15"},
		},
		Namespaces: []string{"shop"},
		Workloads: []kubetest.Workload{
			{Kind: "Deployment", Namespace: "shop", Name: "web", Desired: 2, Ready: 2, Pods: []kubetest.Pod{
				{Name: "web-7d4b9-b", Node: "lab-3", Phase: "Running", Ready: true},
				{Name: "web-7d4b9-a", Node: "lab-1", Phase: "Running", Ready: true, Restarts: 2},
			}},
			{Kind: "StatefulSet", Namespace: "shop", Name: "db", Desired: 1, Ready: 0, Pods: []kubetest.Pod{{Name: "db-0", Phase: "Pending"}}},
			{Kind: "DaemonSet", Namespace: "kube-system", Name: "agent", Desired: 2, Ready: 2},
			{Kind: "Job", Namespace: "shop", Name: "migrate", Desired: 1, Ready: 1},
		},
	})
}

func TestAKubeconfigsContextGivesTheClustersAccess(t *testing.T) {
	t.Parallel()
	c := lab(t)
	contexts, err := kube.Contexts(c.Kubeconfig(false))
	if err != nil || len(contexts) != 1 || contexts[0] != (kube.Context{Name: "default", Cluster: "default", Current: true}) {
		t.Fatalf("the contexts: %+v %v", contexts, err)
	}
	a, err := kube.AccessFor(c.Kubeconfig(false), "")
	if err != nil || a.Server != c.Server() || string(a.Authority) != string(c.Authority()) || a.Token != kubetest.AdminToken || a.Cluster != "default" {
		t.Fatalf("the access: %+v %v", a, err)
	}
	withCert, err := kube.AccessFor(c.Kubeconfig(true), "default")
	if err != nil || withCert.Token != "" || len(withCert.ClientCert) == 0 || len(withCert.ClientKey) == 0 {
		t.Fatalf("the access with a client certificate: %+v %v", withCert, err)
	}
}

func TestAContextLanvoyCannotUseIsRefusedWithWhy(t *testing.T) {
	t.Parallel()
	c := lab(t)
	good := string(c.Kubeconfig(false))
	authority := "    certificate-authority-data: " + base64.StdEncoding.EncodeToString(c.Authority()) + "\n"
	cases := map[string]struct{ kubeconfig, context, refusal string }{
		"a program": {strings.Replace(good, "    token: "+kubetest.AdminToken+"\n",
			"    exec:\n      apiVersion: client.authentication.k8s.io/v1beta1\n      command: aws\n      args: [eks, get-token]\n", 1), "",
			"signs in through a program, which Lanvoy does not run"},
		"no checks": {strings.Replace(good, authority, "    insecure-skip-tls-verify: true\n", 1), "", "skips checking the cluster's certificate"},
		"an authority in a file": {strings.Replace(good, authority, "    certificate-authority: /etc/rancher/k3s/ca.crt\n", 1), "",
			"names its certificate authority by a file on another computer"},
		"no authority":       {strings.Replace(good, authority, "", 1), "", "gives no certificate authority"},
		"a token in a file":  {strings.Replace(good, "    token: "+kubetest.AdminToken+"\n", "    tokenFile: /var/run/token\n", 1), "", "names its credentials by files on another computer"},
		"no credentials":     {strings.Replace(good, "    token: "+kubetest.AdminToken+"\n", "    username: admin\n", 1), "", "gives neither a token nor a client certificate"},
		"an unknown context": {good, "prod", "the kubeconfig has no context prod"},
		"no current context": {strings.Replace(good, "current-context: default\n", "", 1), "", "names no current context; choose one"},
		"plain HTTP":         {strings.Replace(good, "https://", "http://", 1), "", "is not an https URL"},
		"not YAML":           {"{{", "", "read the kubeconfig"},
	}
	for name, c := range cases {
		if _, err := kube.AccessFor([]byte(c.kubeconfig), c.context); err == nil || !strings.Contains(err.Error(), c.refusal) {
			t.Errorf("%s: %v, want %q", name, err, c.refusal)
		}
	}
}

func TestTheReadTiesPodsToTheirWorkloads(t *testing.T) {
	t.Parallel()
	c := lab(t)
	// Small pages: the read follows them to the end.
	c.SetPageSize(1)
	a, err := kube.AccessFor(c.Kubeconfig(false), "")
	if err != nil {
		t.Fatal(err)
	}
	client, err := kube.New(a)
	if err != nil {
		t.Fatal(err)
	}
	r, err := client.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != "v1.34.2+k3s1" || !slices.Equal(r.Namespaces, []string{"default", "kube-system", "shop"}) || len(r.Nodes) != 2 {
		t.Fatalf("the read: %+v", r)
	}
	n := r.Nodes[0]
	if n.Name != "lab-1" || n.SystemUUID != "8d81009b-2d94-4d01-bfd9-f92ebd3808c6" || n.Ready != "True" || !slices.Equal(n.Roles, []string{"control-plane", "master"}) ||
		n.MilliCPUs != 2000 || n.Memory != 2014504<<10 || n.Pods != 110 || n.Address != "192.168.150.11" {
		t.Errorf("lab-1's node: %+v", n)
	}
	var names []string
	for _, w := range r.Workloads {
		names = append(names, w.Kind+" "+w.Namespace+"/"+w.Name)
	}
	if want := []string{"DaemonSet kube-system/agent", "StatefulSet shop/db", "Job shop/migrate", "Deployment shop/web"}; !slices.Equal(names, want) {
		t.Errorf("the workloads: %q", names)
	}
	web := r.Workloads[3]
	if web.Desired != 2 || web.Ready != 2 || len(web.Pods) != 2 || web.Pods[0].Name != "web-7d4b9-a" || web.Pods[0].Node != "lab-1" ||
		web.Pods[0].Restarts != 2 || !web.Pods[0].Ready {
		t.Errorf("the web's pods, through its replica set: %+v", web)
	}
	if db := r.Workloads[1]; len(db.Pods) != 1 || db.Pods[0].Node != "" || db.Pods[0].Phase != "Pending" || db.Ready != 0 {
		t.Errorf("the db: %+v", db)
	}
	pages := 0
	for _, req := range c.Requests() {
		if req == "GET /api/v1/pods" {
			pages++
		}
	}
	if pages < 3 {
		t.Errorf("the pods came in %d pages of one", pages)
	}
}

func TestLanvoysAccountReadsButNeverSecrets(t *testing.T) {
	t.Parallel()
	c := lab(t)
	a, _ := kube.AccessFor(c.Kubeconfig(true), "")
	admin, err := kube.New(a)
	if err != nil {
		t.Fatal(err)
	}
	token, err := admin.CreateAccount(t.Context())
	if err != nil || token == "" {
		t.Fatalf("the account: %q %v", token, err)
	}
	// Applied again, as a retry would: the same token.
	again, err := admin.CreateAccount(t.Context())
	if err != nil || again != token {
		t.Errorf("applied again: %q %v, want %q", again, err, token)
	}
	raw, ok := c.Applied("/apis/rbac.authorization.k8s.io/v1/clusterroles/lanvoy")
	var role struct {
		Rules []struct {
			Resources []string `json:"resources"`
		} `json:"rules"`
	}
	if !ok || json.Unmarshal(raw, &role) != nil || len(role.Rules) != len(kube.Rules) {
		t.Fatalf("the cluster role: %s", raw)
	}
	for _, r := range role.Rules {
		if slices.Contains(r.Resources, "secrets") || slices.Contains(r.Resources, "configmaps") {
			t.Errorf("the role reaches %q", r.Resources)
		}
	}
	lanvoy, err := kube.New(kube.Access{Server: a.Server, Authority: a.Authority, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lanvoy.Read(t.Context()); err != nil {
		t.Errorf("Lanvoy's account cannot read the cluster: %v", err)
	}
	if id, err := lanvoy.ID(t.Context()); err != nil || id == "" {
		t.Errorf("the cluster's ID: %q %v", id, err)
	}
	if may, err := lanvoy.MayReadSecrets(t.Context()); err != nil || may {
		t.Errorf("Lanvoy's account may read secrets: %t %v", may, err)
	}
	if may, err := admin.MayReadSecrets(t.Context()); err != nil || !may {
		t.Errorf("the admin may not read secrets: %t %v", may, err)
	}
	c.RevokeTokens()
	if _, err := lanvoy.Version(t.Context()); !errors.Is(err, kube.ErrUnauthorized) {
		t.Errorf("a revoked token: %v", err)
	}
}

func TestAClientTrustsTheClustersAuthorityAlone(t *testing.T) {
	t.Parallel()
	c, other := lab(t), lab(t)
	a, _ := kube.AccessFor(c.Kubeconfig(false), "")
	a.Authority = other.Authority()
	client, err := kube.New(a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Version(t.Context()); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("another authority is trusted: %v", err)
	}
	if fp, err := kube.Fingerprint(c.Authority()); err != nil || len(fp) != 95 {
		t.Errorf("the fingerprint: %q %v", fp, err)
	}
}

func TestNamesThatAreNotKubernetesNamesAreRefusedBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	c := lab(t)
	a, _ := kube.AccessFor(c.Kubeconfig(false), "")
	client, err := kube.New(a)
	if err != nil {
		t.Fatal(err)
	}
	before := len(c.Requests())
	for _, n := range []struct{ namespace, pod, container string }{
		{"shop", "../secrets", "main"}, {"shop", "web?x=1", "main"}, {"Shop", "web", "main"}, {"shop", "web", "main/../x"}, {"shop", "", "main"},
	} {
		if _, err := client.PodLog(t.Context(), n.namespace, n.pod, n.container, false, 1); err == nil {
			t.Errorf("the log of %+v is asked for", n)
		}
		if _, err := client.FollowPodLog(t.Context(), n.namespace, n.pod, n.container, false, 1); err == nil {
			t.Errorf("the log of %+v is followed", n)
		}
	}
	if err := client.Restart(t.Context(), kube.Deployment, "shop", "web/../db", time.Now()); err == nil {
		t.Error("a workload with a path in its name is restarted")
	}
	if after := len(c.Requests()); after != before {
		t.Errorf("%d requests were sent for names Kubernetes does not take", after-before)
	}
	for name, valid := range map[string]bool{"web-7d4b9-a": true, "db-0": true, "web.v2": true, "-web": false, "Web": false, "a/b": false} {
		if kube.ValidName(name) != valid {
			t.Errorf("%q valid: %t", name, !valid)
		}
	}
}
