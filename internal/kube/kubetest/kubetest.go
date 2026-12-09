// Package kubetest is a pretend Kubernetes API, for the tests of what reads
// and changes a cluster: it serves HTTPS with a certificate its own
// certificate authority signed, takes an admin's token or client
// certificate and the tokens it issues, applies Lanvoy's account, and lists
// its nodes, namespaces, workloads and pods in pages.
package kubetest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// AdminToken is the token of the cluster's admin, as a kubeconfig gives it.
const AdminToken = "admin-token"

// State is what the pretend cluster holds.
type State struct {
	Version    string
	Nodes      []Node
	Namespaces []string
	Workloads  []Workload
}

// Node is a node of the pretend cluster.
type Node struct {
	Name       string
	SystemUUID string
	Ready      string
	Roles      []string
	Address    string
}

// Workload is a deployment, stateful set, daemon set or job, with its pods.
type Workload struct {
	Kind      string
	Namespace string
	Name      string
	Desired   int64
	Ready     int64
	// Strategy is how a restart replaces its pods: RollingUpdate, the
	// default, Recreate or OnDelete; MaxUnavailable and MaxSurge bound a
	// rolling update, empty for Kubernetes' defaults.
	Strategy       string
	MaxUnavailable string
	MaxSurge       string
	// FailNewPods: the pods a restart makes never become ready, as those
	// of a template that cannot start. CrashAfterReady: they are ready a
	// moment, then crash, as a container without a readiness probe that
	// exits right after it starts.
	FailNewPods     bool
	CrashAfterReady bool
	Pods            []Pod

	generation int64 // Its template's; a restart adds one.
	stalls     int   // Reads of its rollout without progress.
	lagging    bool  // Its status has yet to see its latest template.
}

// Pod is a pod of a workload.
type Pod struct {
	Name     string
	Node     string
	Phase    string
	Ready    bool
	Restarts int64
	// Containers are its containers; one called main when none is named.
	// Waiting is why its container waits. Log is its container's log, and
	// Previous the one of its run before.
	Containers []string
	Waiting    string
	Log        []string
	Previous   []string

	generation  int64 // Of the template it was made from.
	created     time.Time
	terminating int // Reads it takes to go, once it terminates.
}

// Cluster is a pretend cluster's API.
type Cluster struct {
	srv       *httptest.Server
	authority []byte
	admin     *x509.Certificate // The admin's client certificate.
	adminCert []byte
	adminKey  []byte

	mu       sync.Mutex
	state    State
	tokens   map[string]bool // Those it issued, still valid.
	applied  map[string]json.RawMessage
	asked    int // How often the token secret was read.
	requests []string
	pageSize int
	// followers are the readings of each pod's log that follow it, by
	// namespace and pod.
	followers map[string][]chan string
}

// New starts a pretend cluster holding state, with its kube-system,
// default and node namespaces besides those state names.
func New(t testing.TB, state State) *Cluster {
	t.Helper()
	c := &Cluster{state: state, tokens: map[string]bool{}, applied: map[string]json.RawMessage{}}
	if c.state.Version == "" {
		c.state.Version = "v1.34.2+k3s1"
	}
	for i := range c.state.Workloads {
		w := &c.state.Workloads[i]
		w.generation = 1
		for j := range w.Pods {
			p := &w.Pods[j]
			p.generation, p.created = 1, time.Date(2026, 11, 25, 9, 0, j, 0, time.UTC)
			if len(p.Containers) == 0 {
				p.Containers = []string{"main"}
			}
		}
	}
	c.followers = map[string][]chan string{}
	for _, ns := range []string{"default", "kube-system"} {
		if !slices.Contains(c.state.Namespaces, ns) {
			c.state.Namespaces = append(c.state.Namespaces, ns)
		}
	}
	authority, leaf, caCert, caKey := certificates(t)
	c.authority = authority
	c.adminCert, c.adminKey, c.admin = clientCertificate(t, caCert, caKey)
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	c.srv = httptest.NewUnstartedServer(http.HandlerFunc(c.serve))
	c.srv.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}, ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: pool, MinVersion: tls.VersionTLS12}
	c.srv.StartTLS()
	t.Cleanup(c.srv.Close)
	return c
}

// Server returns the API's address, as a kubeconfig gives it.
func (c *Cluster) Server() string { return c.srv.URL }

// Authority returns the cluster's certificate authority, in PEM.
func (c *Cluster) Authority() []byte { return c.authority }

// Stop stops answering, as a cluster that went down.
func (c *Cluster) Stop() { c.srv.Close() }

// Kubeconfig returns a kubeconfig with one context, default, signing in
// with the admin's token, or with the admin's client certificate.
func (c *Cluster) Kubeconfig(withCertificate bool) []byte {
	user := "    token: " + AdminToken + "\n"
	if withCertificate {
		user = "    client-certificate-data: " + base64.StdEncoding.EncodeToString(c.adminCert) + "\n" +
			"    client-key-data: " + base64.StdEncoding.EncodeToString(c.adminKey) + "\n"
	}
	return []byte("apiVersion: v1\nkind: Config\nclusters:\n- name: default\n  cluster:\n    server: " + c.Server() + "\n" +
		"    certificate-authority-data: " + base64.StdEncoding.EncodeToString(c.authority) + "\n" +
		"contexts:\n- name: default\n  context:\n    cluster: default\n    user: default\n" +
		"current-context: default\nusers:\n- name: default\n  user:\n" + user)
}

// Update changes what the cluster holds.
func (c *Cluster) Update(change func(*State)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(&c.state)
}

// RevokeTokens refuses every token the cluster issued, as deleting
// Lanvoy's token secret does.
func (c *Cluster) RevokeTokens() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tokens = map[string]bool{}
}

// Tokens returns how many tokens the cluster issued that still work.
func (c *Cluster) Tokens() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.tokens)
}

// Applied returns what was applied at path, if anything.
func (c *Cluster) Applied(path string) (json.RawMessage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, ok := c.applied[path]
	return raw, ok
}

// Requests returns the requests made so far, as method and path.
func (c *Cluster) Requests() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

// SetPageSize makes lists answer at most n objects a page, whatever they
// are asked for; 0 for what they are asked.
func (c *Cluster) SetPageSize(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pageSize = n
}

// who returns who makes the request: admin, lanvoy, or nobody.
func (c *Cluster) who(r *http.Request) string {
	if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 && r.TLS.PeerCertificates[0].Equal(c.admin) {
		return "admin"
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch {
	case ok && token == AdminToken:
		return "admin"
	case ok && c.tokens[token]:
		return "lanvoy"
	}
	return ""
}

// lanvoyMay reports whether Lanvoy's cluster role, as applied, lets it do
// verb on resource.
func (c *Cluster) lanvoyMay(verb, resource string) bool {
	raw, ok := c.applied["/apis/rbac.authorization.k8s.io/v1/clusterroles/lanvoy"]
	if !ok {
		return false
	}
	var role struct {
		Rules []struct {
			Resources []string `json:"resources"`
			Verbs     []string `json:"verbs"`
		} `json:"rules"`
	}
	if json.Unmarshal(raw, &role) != nil {
		return false
	}
	for _, r := range role.Rules {
		if slices.Contains(r.Resources, resource) && slices.Contains(r.Verbs, verb) {
			return true
		}
	}
	return false
}

func (c *Cluster) serve(w http.ResponseWriter, r *http.Request) {
	// A log followed holds its request open; it takes the lock itself.
	if strings.HasSuffix(r.URL.Path, "/log") && r.URL.Query().Get("follow") == "true" {
		c.followLog(w, r)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, r.Method+" "+r.URL.Path)
	who := c.who(r)
	if who == "" {
		refuse(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	path := r.URL.Path
	if r.Method == http.MethodPatch && r.Header.Get("Content-Type") == "application/strategic-merge-patch+json" {
		c.restart(w, r, who)
		return
	}
	if r.Method == http.MethodPatch {
		if who != "admin" {
			refuse(w, http.StatusForbidden, "forbidden")
			return
		}
		if r.Header.Get("Content-Type") != "application/apply-patch+yaml" || r.URL.Query().Get("fieldManager") != "lanvoy" {
			refuse(w, http.StatusUnsupportedMediaType, "an apply needs its content type and field manager")
			return
		}
		body, _ := io.ReadAll(r.Body)
		c.applied[path] = body
		answer(w, map[string]any{})
		return
	}
	if r.Method != http.MethodGet {
		refuse(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	resource := map[string]string{
		"/api/v1/nodes": "nodes", "/api/v1/namespaces": "namespaces", "/api/v1/pods": "pods",
		"/apis/apps/v1/deployments": "deployments", "/apis/apps/v1/statefulsets": "statefulsets", "/apis/apps/v1/daemonsets": "daemonsets",
		"/apis/apps/v1/replicasets": "replicasets", "/apis/batch/v1/jobs": "jobs",
		"/api/v1/namespaces/lanvoy/secrets": "secrets",
	}[path]
	switch {
	case path == "/version":
		answer(w, map[string]string{"gitVersion": c.state.Version})
	case path == "/api/v1/namespaces/kube-system":
		if who == "lanvoy" && !c.lanvoyMay("get", "namespaces") {
			refuse(w, http.StatusForbidden, "forbidden")
			return
		}
		answer(w, map[string]any{"metadata": map[string]string{"name": "kube-system", "uid": "6f1d2c43-kube-system"}})
	case path == "/api/v1/namespaces/lanvoy/secrets/lanvoy-token":
		if who != "admin" {
			refuse(w, http.StatusForbidden, "forbidden")
			return
		}
		if _, ok := c.applied[path]; !ok {
			refuse(w, http.StatusNotFound, `secrets "lanvoy-token" not found`)
			return
		}
		// Kubernetes fills in the token a moment after the secret is made.
		c.asked++
		if c.asked < 2 {
			answer(w, map[string]any{"data": map[string]string{}})
			return
		}
		token := fmt.Sprintf("lanvoy-token-%d", len(c.tokens)+1)
		for t := range c.tokens {
			token = t
		}
		c.tokens[token] = true
		answer(w, map[string]any{"data": map[string]string{"token": base64.StdEncoding.EncodeToString([]byte(token))}})
	case strings.HasPrefix(path, "/apis/apps/v1/namespaces/"):
		c.serveWorkload(w, path, who)
	case strings.HasPrefix(path, "/api/v1/namespaces/") && strings.HasSuffix(path, "/pods"):
		if who == "lanvoy" && !c.lanvoyMay("list", "pods") {
			refuse(w, http.StatusForbidden, "pods is forbidden")
			return
		}
		namespace := strings.Split(path, "/")[4]
		app := strings.TrimPrefix(r.URL.Query().Get("labelSelector"), "app=")
		items := []map[string]any{}
		for _, wl := range c.state.Workloads {
			if wl.Namespace == namespace && (app == "" || wl.Name == app) {
				for _, p := range wl.Pods {
					items = append(items, podObject(wl, p))
				}
			}
		}
		answer(w, map[string]any{"items": items})
	case strings.HasPrefix(path, "/api/v1/namespaces/") && strings.HasSuffix(path, "/log"):
		c.serveLog(w, r, who)
	case resource != "":
		if who == "lanvoy" && !c.lanvoyMay("list", resource) {
			refuse(w, http.StatusForbidden, fmt.Sprintf("%s is forbidden", resource))
			return
		}
		c.list(w, r, c.items(resource))
	default:
		refuse(w, http.StatusNotFound, "the server could not find the requested resource")
	}
}

// list answers a page of items, as limit and continue ask.
func (c *Cluster) list(w http.ResponseWriter, r *http.Request, items []map[string]any) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if c.pageSize > 0 {
		limit = c.pageSize
	}
	from, _ := strconv.Atoi(r.URL.Query().Get("continue"))
	to := len(items)
	if limit > 0 {
		to = min(from+limit, len(items))
	}
	next := ""
	if to < len(items) {
		next = strconv.Itoa(to)
	}
	answer(w, map[string]any{"metadata": map[string]string{"continue": next}, "items": items[from:to]})
}

// items returns the objects of a resource, as Kubernetes shows them.
func (c *Cluster) items(resource string) []map[string]any {
	items := []map[string]any{}
	switch resource {
	case "nodes":
		for _, n := range c.state.Nodes {
			labels := map[string]string{}
			for _, role := range n.Roles {
				labels["node-role.kubernetes.io/"+role] = "true"
			}
			items = append(items, map[string]any{
				"metadata": map[string]any{"name": n.Name, "labels": labels},
				"status": map[string]any{
					"allocatable": map[string]string{"cpu": "2", "memory": "2014504Ki", "pods": "110"},
					"conditions":  []map[string]string{{"type": "Ready", "status": n.Ready}},
					"addresses":   []map[string]string{{"type": "InternalIP", "address": n.Address}},
					"nodeInfo":    map[string]string{"systemUUID": n.SystemUUID, "kubeletVersion": c.state.Version, "osImage": "Debian GNU/Linux 13 (trixie)"},
				},
			})
		}
	case "namespaces":
		for _, ns := range c.state.Namespaces {
			items = append(items, map[string]any{"metadata": map[string]string{"name": ns}})
		}
	case "deployments", "statefulsets", "daemonsets", "jobs":
		kind := map[string]string{"deployments": "Deployment", "statefulsets": "StatefulSet", "daemonsets": "DaemonSet", "jobs": "Job"}[resource]
		for _, wl := range c.state.Workloads {
			if wl.Kind != kind {
				continue
			}
			items = append(items, workloadObject(wl))
		}
	case "replicasets":
		for _, wl := range c.state.Workloads {
			if wl.Kind == "Deployment" {
				items = append(items, map[string]any{"metadata": map[string]any{
					"name": wl.Name + "-7d4b9", "namespace": wl.Namespace, "uid": uid("ReplicaSet", wl.Namespace, wl.Name),
					"ownerReferences": []map[string]any{{"kind": "Deployment", "name": wl.Name, "uid": uid(wl.Kind, wl.Namespace, wl.Name), "controller": true}},
				}})
			}
		}
	case "pods":
		for _, wl := range c.state.Workloads {
			ownerKind, owner := wl.Kind, uid(wl.Kind, wl.Namespace, wl.Name)
			if wl.Kind == "Deployment" {
				ownerKind, owner = "ReplicaSet", uid("ReplicaSet", wl.Namespace, wl.Name)
			}
			for _, p := range wl.Pods {
				o := podObject(wl, p)
				o["metadata"].(map[string]any)["ownerReferences"] = []map[string]any{{"kind": ownerKind, "uid": owner, "controller": true}}
				items = append(items, o)
			}
		}
		// A pod no workload owns, as a static pod, belongs to none.
		items = append(items, map[string]any{"metadata": map[string]any{"name": "etcd-alone", "namespace": "kube-system"},
			"spec": map[string]string{"nodeName": "alone"}, "status": map[string]string{"phase": "Running"}})
	case "secrets":
		items = append(items, map[string]any{"metadata": map[string]string{"name": "lanvoy-token"}})
	}
	return items
}

// podObject is a pod, as Kubernetes shows it.
func podObject(wl Workload, p Pod) map[string]any {
	ready := "False"
	if p.Ready {
		ready = "True"
	}
	var containers []map[string]string
	for _, name := range p.Containers {
		containers = append(containers, map[string]string{"name": name})
	}
	status := map[string]any{"restartCount": p.Restarts, "state": map[string]any{}}
	if p.Waiting != "" {
		status["state"] = map[string]any{"waiting": map[string]string{"reason": p.Waiting}}
	}
	return map[string]any{
		"metadata": map[string]any{"name": p.Name, "namespace": wl.Namespace, "labels": map[string]string{"app": wl.Name},
			"creationTimestamp": p.created.Format(time.RFC3339)},
		"spec": map[string]any{"nodeName": p.Node, "containers": containers},
		"status": map[string]any{"phase": p.Phase, "startTime": "2026-11-25T09:00:00Z",
			"conditions":        []map[string]string{{"type": "Ready", "status": ready}},
			"containerStatuses": []map[string]any{status}},
	}
}

// workloadObject is a workload, as Kubernetes shows it, its status counted
// from its pods.
func workloadObject(wl Workload) map[string]any {
	var updated, ready int64
	oldest := wl.generation
	for _, p := range wl.Pods {
		if p.generation == wl.generation {
			updated++
		}
		if p.Ready {
			ready++
		}
		oldest = min(oldest, p.generation)
	}
	total := int64(len(wl.Pods))
	rolling := map[string]any{}
	if wl.MaxUnavailable != "" {
		rolling["maxUnavailable"] = intOrPercent(wl.MaxUnavailable)
	}
	if wl.MaxSurge != "" {
		rolling["maxSurge"] = intOrPercent(wl.MaxSurge)
	}
	strategy := map[string]any{"type": cmpOr(wl.Strategy, "RollingUpdate"), "rollingUpdate": rolling}
	o := map[string]any{"metadata": map[string]any{"name": wl.Name, "namespace": wl.Namespace, "uid": uid(wl.Kind, wl.Namespace, wl.Name), "generation": wl.generation}}
	selector := map[string]any{"matchLabels": map[string]string{"app": wl.Name}}
	switch wl.Kind {
	case "Deployment":
		var conditions []map[string]string
		if wl.stalls >= 3 {
			conditions = append(conditions, map[string]string{"type": "Progressing", "status": "False", "reason": "ProgressDeadlineExceeded"})
		}
		o["spec"] = map[string]any{"replicas": wl.Desired, "selector": selector, "strategy": strategy}
		// Kubernetes sees a new template a moment after it is stamped.
		observed := wl.generation
		if wl.lagging {
			observed--
		}
		o["status"] = map[string]any{"observedGeneration": observed, "replicas": total, "updatedReplicas": updated,
			"readyReplicas": ready, "availableReplicas": ready, "conditions": conditions}
	case "StatefulSet":
		o["spec"] = map[string]any{"replicas": wl.Desired, "selector": selector, "updateStrategy": strategy}
		o["status"] = map[string]any{"observedGeneration": wl.generation, "replicas": total, "updatedReplicas": updated, "readyReplicas": ready,
			"currentRevision": fmt.Sprintf("r%d", oldest), "updateRevision": fmt.Sprintf("r%d", wl.generation)}
	case "DaemonSet":
		o["spec"] = map[string]any{"selector": selector, "updateStrategy": strategy}
		o["status"] = map[string]any{"observedGeneration": wl.generation, "desiredNumberScheduled": wl.Desired, "currentNumberScheduled": total,
			"updatedNumberScheduled": updated, "numberReady": ready, "numberAvailable": ready}
	case "Job":
		o["spec"] = map[string]any{"completions": wl.Desired}
		o["status"] = map[string]any{"succeeded": wl.Ready}
	}
	return o
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// intOrPercent writes a bound as Kubernetes does: a number, or a string
// percentage.
func intOrPercent(text string) any {
	if n, err := strconv.Atoi(text); err == nil {
		return n
	}
	return text
}

// workload returns the workload a path of the apps API names, if any.
func (c *Cluster) workload(path string) (*Workload, string, bool) {
	parts := strings.Split(strings.TrimPrefix(path, "/apis/apps/v1/namespaces/"), "/")
	if len(parts) != 3 {
		return nil, "", false
	}
	kind := map[string]string{"deployments": "Deployment", "statefulsets": "StatefulSet", "daemonsets": "DaemonSet"}[parts[1]]
	for i := range c.state.Workloads {
		w := &c.state.Workloads[i]
		if w.Kind == kind && w.Namespace == parts[0] && w.Name == parts[2] {
			return w, parts[1], true
		}
	}
	return nil, parts[1], false
}

// restart stamps a workload's template, as a strategic merge patch does,
// which starts its rollout.
func (c *Cluster) restart(w http.ResponseWriter, r *http.Request, who string) {
	wl, resource, ok := c.workload(r.URL.Path)
	switch {
	case who == "lanvoy" && !c.lanvoyMay("patch", resource):
		refuse(w, http.StatusForbidden, resource+" is forbidden")
		return
	case !ok:
		refuse(w, http.StatusNotFound, "not found")
		return
	}
	body, _ := io.ReadAll(r.Body)
	if !strings.Contains(string(body), "kubectl.kubernetes.io/restartedAt") {
		refuse(w, http.StatusUnprocessableEntity, "the pretend cluster takes no other patch")
		return
	}
	wl.generation++
	// The verdict on the rollout before stays until the status sees the new
	// template, at the next read.
	wl.lagging = true
	answer(w, workloadObject(*wl))
}

// serveWorkload answers one workload, moving its rollout on by a pod: a
// rolling update replaces an old pod with a new one; a template that cannot
// start makes a pod that never becomes ready, and keeps the old ones of a
// deployment.
func (c *Cluster) serveWorkload(w http.ResponseWriter, path, who string) {
	wl, resource, ok := c.workload(path)
	switch {
	case who == "lanvoy" && !c.lanvoyMay("get", resource):
		refuse(w, http.StatusForbidden, resource+" is forbidden")
		return
	case !ok:
		refuse(w, http.StatusNotFound, "not found")
		return
	}
	if wl.lagging {
		// This read still shows the rollout before, its verdict included.
		answer(w, workloadObject(*wl))
		wl.lagging, wl.stalls = false, 0
		return
	}
	old := slices.IndexFunc(wl.Pods, func(p Pod) bool { return p.generation < wl.generation })
	failing := slices.ContainsFunc(wl.Pods, func(p Pod) bool { return p.generation == wl.generation && !p.Ready })
	switch {
	case old < 0 && wl.CrashAfterReady && wl.generation > 1:
		// Its rollout ended: its pods crash.
		for i := range wl.Pods {
			wl.Pods[i].Ready, wl.Pods[i].Waiting, wl.Pods[i].Restarts = false, "CrashLoopBackOff", 1
			wl.Pods[i].Log = []string{"2026-11-25T10:00:01Z panic: no configuration"}
		}
	case old < 0:
	case wl.FailNewPods && failing:
		wl.stalls++
	case wl.FailNewPods:
		node := wl.Pods[old].Node
		if wl.Kind != "Deployment" {
			wl.Pods = slices.Delete(wl.Pods, old, old+1)
		}
		wl.Pods = append(wl.Pods, Pod{Name: fmt.Sprintf("%s-g%d-%d", wl.Name, wl.generation, len(wl.Pods)), Node: node, Phase: "Running",
			Containers: []string{"main"}, Waiting: "CrashLoopBackOff", Restarts: 4, generation: wl.generation, created: time.Now(),
			// Waiting to start again, its current run has written nothing.
			Previous: []string{"2026-11-25T09:59:00Z FATAL: could not open the data folder"}})
	case wl.Kind == "Deployment":
		// A deployment surges: a new pod starts first; with more pods than
		// it wants, an old one terminates, still counted, then goes.
		updated := int64(0)
		for _, p := range wl.Pods {
			if p.generation == wl.generation {
				updated++
			}
		}
		switch {
		case updated < wl.Desired && int64(len(wl.Pods)) <= wl.Desired:
			wl.Pods = append(wl.Pods, Pod{Name: fmt.Sprintf("%s-g%d-%d", wl.Name, wl.generation, updated), Node: wl.Pods[old].Node, Phase: "Running",
				Ready: true, Containers: wl.Pods[old].Containers, generation: wl.generation, created: time.Now(), Log: []string{"2026-11-25T10:00:00Z started"}})
		case wl.Pods[old].Ready:
			// Terminating takes a few reads, as it takes Kubernetes a few
			// seconds.
			wl.Pods[old].Ready, wl.Pods[old].Phase, wl.Pods[old].terminating = false, "Terminating", 3
		case wl.Pods[old].terminating > 1:
			wl.Pods[old].terminating--
		default:
			wl.Pods = slices.Delete(wl.Pods, old, old+1)
		}
	default:
		p := wl.Pods[old]
		name := fmt.Sprintf("%s-g%d-%d", wl.Name, wl.generation, old)
		if wl.Kind == "StatefulSet" {
			name = p.Name
		}
		wl.Pods = slices.Delete(wl.Pods, old, old+1)
		wl.Pods = append(wl.Pods, Pod{Name: name, Node: p.Node, Phase: "Running", Ready: true, Containers: p.Containers,
			generation: wl.generation, created: time.Now(), Log: []string{"2026-11-25T10:00:00Z started"}})
	}
	answer(w, workloadObject(*wl))
}

// pod returns the pod a log path names, with its workload.
func (c *Cluster) pod(path string) (*Pod, string, bool) {
	parts := strings.Split(strings.TrimPrefix(path, "/api/v1/namespaces/"), "/")
	if len(parts) != 4 {
		return nil, "", false
	}
	for i := range c.state.Workloads {
		wl := &c.state.Workloads[i]
		if wl.Namespace != parts[0] {
			continue
		}
		for j := range wl.Pods {
			if wl.Pods[j].Name == parts[2] {
				return &wl.Pods[j], parts[0] + "/" + parts[2], true
			}
		}
	}
	return nil, "", false
}

// logLines returns the lines a log request asks for: the latest, of the
// current run or the one before.
func logLines(p *Pod, r *http.Request) ([]string, int, string) {
	if !slices.Contains(p.Containers, r.URL.Query().Get("container")) {
		return nil, http.StatusBadRequest, "container " + r.URL.Query().Get("container") + " is not valid for pod " + p.Name
	}
	lines := p.Log
	if r.URL.Query().Get("previous") == "true" {
		if p.Previous == nil {
			return nil, http.StatusBadRequest, "previous terminated container not found"
		}
		lines = p.Previous
	}
	if n, err := strconv.Atoi(r.URL.Query().Get("tailLines")); err == nil && n < len(lines) {
		lines = lines[len(lines)-n:]
	}
	return slices.Clone(lines), 0, ""
}

// serveLog answers a pod's log, at once.
func (c *Cluster) serveLog(w http.ResponseWriter, r *http.Request, who string) {
	if who == "lanvoy" && !c.lanvoyMay("get", "pods/log") {
		refuse(w, http.StatusForbidden, "pods/log is forbidden")
		return
	}
	p, _, ok := c.pod(r.URL.Path)
	if !ok {
		refuse(w, http.StatusNotFound, "pod not found")
		return
	}
	lines, status, message := logLines(p, r)
	if status != 0 {
		refuse(w, status, message)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	for _, line := range lines {
		_, _ = fmt.Fprintln(w, line) //nolint:gosec // The pretend pod's own log, as plain text.
	}
}

// followLog follows a pod's log: its latest lines, then each new one, until
// the reading closes.
func (c *Cluster) followLog(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	who := c.who(r)
	c.requests = append(c.requests, r.Method+" "+r.URL.Path)
	if who == "" || who == "lanvoy" && !c.lanvoyMay("get", "pods/log") {
		c.mu.Unlock()
		refuse(w, http.StatusForbidden, "pods/log is forbidden")
		return
	}
	p, key, ok := c.pod(r.URL.Path)
	if !ok {
		c.mu.Unlock()
		refuse(w, http.StatusNotFound, "pod not found")
		return
	}
	lines, status, message := logLines(p, r)
	if status != 0 {
		c.mu.Unlock()
		refuse(w, status, message)
		return
	}
	ch := make(chan string, 100)
	c.followers[key] = append(c.followers[key], ch)
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.followers[key] = slices.DeleteFunc(c.followers[key], func(f chan string) bool { return f == ch })
		c.mu.Unlock()
	}()
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	for _, line := range lines {
		_, _ = fmt.Fprintln(w, line) //nolint:gosec // The pretend pod's own log, as plain text.
	}
	if flusher != nil {
		flusher.Flush()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case line := <-ch:
			if _, err := fmt.Fprintln(w, line); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

// Log adds a line to a pod's log, and sends it to its readings.
func (c *Cluster) Log(namespace, pod, line string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p, key, ok := c.pod("/api/v1/namespaces/" + namespace + "/pods/" + pod + "/log"); ok {
		p.Log = append(p.Log, line)
		for _, ch := range c.followers[key] {
			ch <- line
		}
	}
}

// Followers returns how many readings follow a pod's log.
func (c *Cluster) Followers(namespace, pod string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.followers[namespace+"/"+pod])
}

// Workload returns a workload as the cluster holds it now.
func (c *Cluster) Workload(kind, namespace, name string) (Workload, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, w := range c.state.Workloads {
		if w.Kind == kind && w.Namespace == namespace && w.Name == name {
			w.Pods = slices.Clone(w.Pods)
			return w, true
		}
	}
	return Workload{}, false
}

// uid is an object's UID, made from what names it.
func uid(kind, namespace, name string) string { return kind + "/" + namespace + "/" + name }

func answer(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(data)
}

func refuse(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "status": "Failure", "message": message, "code": status})
}

// certificates makes the cluster's certificate authority and the API's
// certificate, for 127.0.0.1, where the test server listens.
func certificates(t testing.TB) ([]byte, tls.Certificate, *x509.Certificate, *ecdsa.PrivateKey) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "k3s-server-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "k3s"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"kubernetes"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: key}, ca, caKey
}

// clientCertificate makes the admin's client certificate, which the
// cluster's authority signs, with its key, both in PEM.
func clientCertificate(t testing.TB, ca *x509.Certificate, caKey *ecdsa.PrivateKey) ([]byte, []byte, *x509.Certificate) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: "system:admin", Organization: []string{"system:masters"}},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), parsed
}
