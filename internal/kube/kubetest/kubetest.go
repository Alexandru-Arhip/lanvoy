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
	Pods      []Pod
}

// Pod is a pod of a workload.
type Pod struct {
	Name     string
	Node     string
	Phase    string
	Ready    bool
	Restarts int64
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
}

// New starts a pretend cluster holding state, with its kube-system,
// default and node namespaces besides those state names.
func New(t testing.TB, state State) *Cluster {
	t.Helper()
	c := &Cluster{state: state, tokens: map[string]bool{}, applied: map[string]json.RawMessage{}}
	if c.state.Version == "" {
		c.state.Version = "v1.34.2+k3s1"
	}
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
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, r.Method+" "+r.URL.Path)
	who := c.who(r)
	if who == "" {
		refuse(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	path := r.URL.Path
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
			o := map[string]any{"metadata": map[string]string{"name": wl.Name, "namespace": wl.Namespace, "uid": uid(wl.Kind, wl.Namespace, wl.Name)}}
			switch kind {
			case "Deployment", "StatefulSet":
				o["spec"] = map[string]any{"replicas": wl.Desired}
				o["status"] = map[string]any{"readyReplicas": wl.Ready}
			case "DaemonSet":
				o["status"] = map[string]any{"desiredNumberScheduled": wl.Desired, "numberReady": wl.Ready}
			case "Job":
				o["spec"] = map[string]any{"completions": wl.Desired}
				o["status"] = map[string]any{"succeeded": wl.Ready}
			}
			items = append(items, o)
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
				ready := "False"
				if p.Ready {
					ready = "True"
				}
				items = append(items, map[string]any{
					"metadata": map[string]any{"name": p.Name, "namespace": wl.Namespace,
						"ownerReferences": []map[string]any{{"kind": ownerKind, "uid": owner, "controller": true}}},
					"spec": map[string]string{"nodeName": p.Node},
					"status": map[string]any{"phase": p.Phase, "startTime": "2026-11-25T09:00:00Z",
						"conditions":        []map[string]string{{"type": "Ready", "status": ready}},
						"containerStatuses": []map[string]any{{"restartCount": p.Restarts}}},
				})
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
