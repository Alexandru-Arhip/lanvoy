package kube

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Lanvoy's own account on a cluster: a service account in a namespace of
// its own, bound to a cluster role of its own, with a token that does not
// expire, as design/features/containers.md describes.
const (
	Namespace      = "lanvoy"
	ServiceAccount = "lanvoy"
	ClusterRole    = "lanvoy"
	TokenSecret    = "lanvoy-token" //nolint:gosec // The name of the secret that holds the token, not a token.
)

// rule is one rule of a cluster role.
type rule struct {
	APIGroups []string `json:"apiGroups"`
	Resources []string `json:"resources"`
	Verbs     []string `json:"verbs"`
}

// Rules are what Lanvoy's account may do: read what Lanvoy shows, read
// pods' logs and restart workloads; never secrets or config maps.
var Rules = []rule{
	{APIGroups: []string{""}, Resources: []string{"nodes", "namespaces", "pods"}, Verbs: []string{"get", "list", "watch"}},
	{APIGroups: []string{""}, Resources: []string{"pods/log"}, Verbs: []string{"get"}},
	{APIGroups: []string{"apps"}, Resources: []string{"deployments", "statefulsets", "daemonsets", "replicasets"}, Verbs: []string{"get", "list", "watch"}},
	{APIGroups: []string{"apps"}, Resources: []string{"deployments", "statefulsets", "daemonsets"}, Verbs: []string{"patch"}},
	{APIGroups: []string{"batch"}, Resources: []string{"jobs"}, Verbs: []string{"get", "list", "watch"}},
}

// RulesText says what Lanvoy's account may do, as people say it.
const RulesText = "which may read nodes, namespaces, pods, deployments, stateful sets, daemon sets, replica sets and jobs, " +
	"read pods' logs, and restart deployments, stateful sets and daemon sets, but neither secrets nor config maps"

// The paths of Lanvoy's own objects on a cluster.
const (
	namespacePath      = "/api/v1/namespaces/" + Namespace
	serviceAccountPath = namespacePath + "/serviceaccounts/" + ServiceAccount
	clusterRolePath    = "/apis/rbac.authorization.k8s.io/v1/clusterroles/" + ClusterRole
	bindingPath        = "/apis/rbac.authorization.k8s.io/v1/clusterrolebindings/" + ClusterRole
	tokenPath          = namespacePath + "/secrets/" + TokenSecret
)

// labels mark what Lanvoy made.
var labels = map[string]string{"app.kubernetes.io/managed-by": "lanvoy"}

// tokenWait bounds how long Kubernetes may take to fill in the token.
var tokenWait = 30 * time.Second

// CreateAccount creates Lanvoy's own account on the cluster, or brings it in
// line, with the credentials the client holds, and returns its token, which
// Kubernetes fills in a moment after its secret is made.
func (c *Client) CreateAccount(ctx context.Context) (string, error) {
	meta := func(name string, namespaced bool) map[string]any {
		m := map[string]any{"name": name, "labels": labels}
		if namespaced {
			m["namespace"] = Namespace
		}
		return m
	}
	objects := []struct {
		path   string
		object map[string]any
	}{
		{namespacePath, map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": meta(Namespace, false)}},
		{serviceAccountPath, map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": meta(ServiceAccount, true)}},
		{clusterRolePath, map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": meta(ClusterRole, false), "rules": Rules}},
		{bindingPath, map[string]any{
			"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding", "metadata": meta(ClusterRole, false),
			"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": ClusterRole},
			"subjects": []map[string]any{{"kind": "ServiceAccount", "name": ServiceAccount, "namespace": Namespace}},
		}},
		{tokenPath, map[string]any{
			"apiVersion": "v1", "kind": "Secret", "type": "kubernetes.io/service-account-token",
			"metadata": map[string]any{"name": TokenSecret, "namespace": Namespace, "labels": labels,
				"annotations": map[string]string{"kubernetes.io/service-account.name": ServiceAccount}},
		}},
	}
	for _, o := range objects {
		if err := c.Apply(ctx, o.path, o.object); err != nil {
			return "", fmt.Errorf("create %s: %w", o.path, err)
		}
	}
	deadline := time.Now().Add(tokenWait)
	for {
		var secret struct {
			Data map[string]string `json:"data"`
		}
		if err := c.Get(ctx, tokenPath, &secret); err != nil {
			return "", fmt.Errorf("read Lanvoy's token: %w", err)
		}
		if encoded := secret.Data["token"]; encoded != "" {
			token, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return "", fmt.Errorf("read Lanvoy's token: %w", err)
			}
			return string(token), nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("Kubernetes did not fill in Lanvoy's token within %s", tokenWait) //nolint:staticcheck // Kubernetes is a name.
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// MayReadSecrets reports whether the client's credentials may list the
// secrets of Lanvoy's own namespace, which Lanvoy's account must not.
func (c *Client) MayReadSecrets(ctx context.Context) (bool, error) {
	err := c.Get(ctx, namespacePath+"/secrets?limit=1", nil)
	var refused *Error
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &refused) && refused.Status == http.StatusForbidden:
		return false, nil
	}
	return false, err
}
