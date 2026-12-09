package kube

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RestartedAt is the annotation kubectl rollout restart stamps on a
// workload's pod template, which makes Kubernetes replace its pods.
const RestartedAt = "kubectl.kubernetes.io/restartedAt"

// Names as Kubernetes forms them: a namespace or container is a DNS label, a
// pod or workload a DNS subdomain. They keep a name safe in a path.
var (
	labelName     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	subdomainName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
)

// ValidLabel reports whether name is a namespace's or container's name.
func ValidLabel(name string) bool { return len(name) <= 63 && labelName.MatchString(name) }

// ValidName reports whether name is a pod's or workload's name.
func ValidName(name string) bool { return len(name) <= 253 && subdomainName.MatchString(name) }

// workloadPath returns the API path of a deployment, stateful set or daemon
// set.
func workloadPath(kind, namespace, name string) (string, error) {
	resource := map[string]string{Deployment: "deployments", StatefulSet: "statefulsets", DaemonSet: "daemonsets"}[kind]
	switch {
	case resource == "":
		return "", fmt.Errorf("Kubernetes restarts no %s", kind) //nolint:staticcheck // Kubernetes is a name.
	case !ValidLabel(namespace) || !ValidName(name):
		return "", fmt.Errorf("%s/%s is not a workload's name", namespace, name)
	}
	return "/apis/apps/v1/namespaces/" + namespace + "/" + resource + "/" + name, nil
}

// Restart stamps at on the workload's pod template, as kubectl rollout
// restart does, so Kubernetes replaces its pods as its strategy says.
func (c *Client) Restart(ctx context.Context, kind, namespace, name string, at time.Time) error {
	path, err := workloadPath(kind, namespace, name)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{
		"metadata": map[string]any{"annotations": map[string]string{RestartedAt: at.UTC().Format(time.RFC3339)}},
	}}})
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPatch, path+"?fieldManager="+fieldManager, "application/strategic-merge-patch+json", body, nil)
}

// Rollout is where a workload's replacement of its pods stands.
type Rollout struct {
	// Desired is how many pods it wants; Updated, how many are of its
	// latest template; Ready, how many of all its pods are ready; Total,
	// how many pods it has, old ones included.
	Desired, Updated, Ready, Total int64
	// Done: every pod is of the latest template and ready.
	Done bool
	// Stalled: Kubernetes says the rollout of the current template passed
	// its progress deadline.
	Stalled bool
	// Selector picks its pods.
	Selector map[string]string
}

// Progress is a number that grows whenever the rollout moves on.
func (r Rollout) Progress() int64 { return r.Updated*100000 + r.Ready }

// Rollout reads where the workload's replacement of its pods stands.
func (c *Client) Rollout(ctx context.Context, kind, namespace, name string) (Rollout, error) {
	path, err := workloadPath(kind, namespace, name)
	if err != nil {
		return Rollout{}, err
	}
	var w struct {
		Metadata struct {
			Generation int64 `json:"generation"`
		} `json:"metadata"`
		Spec struct {
			Replicas *int64 `json:"replicas"`
			Selector struct {
				MatchLabels map[string]string `json:"matchLabels"`
			} `json:"selector"`
		} `json:"spec"`
		Status struct {
			ObservedGeneration     int64  `json:"observedGeneration"`
			Replicas               int64  `json:"replicas"`
			UpdatedReplicas        int64  `json:"updatedReplicas"`
			ReadyReplicas          int64  `json:"readyReplicas"`
			AvailableReplicas      int64  `json:"availableReplicas"`
			CurrentRevision        string `json:"currentRevision"`
			UpdateRevision         string `json:"updateRevision"`
			DesiredNumberScheduled int64  `json:"desiredNumberScheduled"`
			CurrentNumberScheduled int64  `json:"currentNumberScheduled"`
			UpdatedNumberScheduled int64  `json:"updatedNumberScheduled"`
			NumberReady            int64  `json:"numberReady"`
			NumberAvailable        int64  `json:"numberAvailable"`
			Conditions             []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
				Reason string `json:"reason"`
			} `json:"conditions"`
		} `json:"status"`
	}
	if err := c.Get(ctx, path, &w); err != nil {
		return Rollout{}, err
	}
	r := Rollout{Selector: w.Spec.Selector.MatchLabels}
	observed := w.Status.ObservedGeneration >= w.Metadata.Generation
	st := w.Status
	switch kind {
	case Deployment, StatefulSet:
		r.Desired = 1
		if w.Spec.Replicas != nil {
			r.Desired = *w.Spec.Replicas
		}
		r.Updated, r.Ready, r.Total = st.UpdatedReplicas, st.ReadyReplicas, st.Replicas
		if kind == Deployment {
			r.Done = observed && st.UpdatedReplicas == r.Desired && st.Replicas == r.Desired && st.ReadyReplicas == r.Desired && st.AvailableReplicas == r.Desired
			for _, cond := range st.Conditions {
				// Only the verdict on its current template counts: one left
				// from a rollout before stays until Kubernetes sees the new.
				if observed && cond.Type == "Progressing" && cond.Status == "False" && cond.Reason == "ProgressDeadlineExceeded" {
					r.Stalled = true
				}
			}
		} else {
			r.Done = observed && st.UpdateRevision != "" && st.CurrentRevision == st.UpdateRevision && st.UpdatedReplicas == r.Desired && st.ReadyReplicas == r.Desired
		}
	case DaemonSet:
		r.Desired, r.Updated, r.Ready, r.Total = st.DesiredNumberScheduled, st.UpdatedNumberScheduled, st.NumberReady, st.CurrentNumberScheduled
		r.Done = observed && st.UpdatedNumberScheduled == r.Desired && st.NumberReady == r.Desired && st.NumberAvailable == r.Desired
	}
	return r, nil
}

// PodsOf lists the pods of a namespace that a selector picks, the newest
// first.
func (c *Client) PodsOf(ctx context.Context, namespace string, selector map[string]string) ([]Pod, error) {
	if !ValidLabel(namespace) {
		return nil, fmt.Errorf("%q is not a namespace's name", namespace)
	}
	var terms []string
	for _, k := range slices.Sorted(maps.Keys(selector)) {
		terms = append(terms, k+"="+selector[k])
	}
	path := "/api/v1/namespaces/" + namespace + "/pods"
	if len(terms) > 0 {
		path += "?labelSelector=" + url.QueryEscape(strings.Join(terms, ","))
	}
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := c.Get(ctx, path, &list); err != nil {
		return nil, err
	}
	pods := []Pod{}
	for _, raw := range list.Items {
		p, err := parsePod(raw)
		if err != nil {
			return nil, err
		}
		pods = append(pods, p)
	}
	slices.SortFunc(pods, func(a, b Pod) int { return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(a.Name, b.Name)) })
	return pods, nil
}

// logPath returns the path of a pod's container's log.
func logPath(namespace, pod, container string, previous bool, lines int, follow bool) (string, error) {
	if !ValidLabel(namespace) || !ValidName(pod) || !ValidLabel(container) {
		return "", fmt.Errorf("%s/%s, container %s, is not a pod's container", namespace, pod, container)
	}
	query := url.Values{"container": {container}, "tailLines": {strconv.Itoa(lines)}, "timestamps": {"true"}}
	if previous {
		query.Set("previous", "true")
	}
	if follow {
		query.Set("follow", "true")
	}
	return "/api/v1/namespaces/" + namespace + "/pods/" + pod + "/log?" + query.Encode(), nil
}

// PodLog returns the latest lines of a pod's container's log, of its
// current run, or of the one before.
func (c *Client) PodLog(ctx context.Context, namespace, pod, container string, previous bool, lines int) (string, error) {
	path, err := logPath(namespace, pod, container, previous, lines, false)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.server+path, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.send(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	return string(data), err
}

// FollowPodLog follows a pod's container's log: its latest lines, then each
// new one, until the stream is closed or the container ends.
func (c *Client) FollowPodLog(ctx context.Context, namespace, pod, container string, previous bool, lines int) (io.ReadCloser, error) {
	path, err := logPath(namespace, pod, container, previous, lines, !previous)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.server+path, nil)
	if err != nil {
		return nil, err
	}
	// A log followed has no time limit.
	resp, err := (&http.Client{Transport: c.http.Transport}).Do(c.authorize(req))
	if err != nil {
		return nil, err
	}
	if err := refused(resp, req.Method, path); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	return resp.Body, nil
}

// authorize adds the client's token to a request.
func (c *Client) authorize(req *http.Request) *http.Request {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return req
}

// send sends a request and returns its answer, unless the cluster refused it.
func (c *Client) send(req *http.Request) (*http.Response, error) {
	resp, err := c.http.Do(c.authorize(req))
	if err != nil {
		return nil, err
	}
	if err := refused(resp, req.Method, req.URL.Path); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

// refused returns the error an answer carries, if the cluster refused.
func refused(resp *http.Response, method, path string) error {
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if resp.StatusCode < 300 {
		return nil
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var status struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(data, &status)
	bare, _, _ := strings.Cut(path, "?")
	return &Error{Method: method, Path: bare, Status: resp.StatusCode, Message: status.Message}
}
