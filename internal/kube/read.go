package kube

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Read is what Lanvoy reads of a cluster.
type Read struct {
	Version    string     `json:"version"`
	Nodes      []Node     `json:"nodes"`
	Namespaces []string   `json:"namespaces"`
	Workloads  []Workload `json:"workloads"`
}

// Node is a node, as the cluster reports it.
type Node struct {
	Name string `json:"name"`
	// SystemUUID is the system UUID its machine reports, which ties it to
	// the machine Lanvoy knows.
	SystemUUID string `json:"systemUuid"`
	// Ready is its Ready condition: True, False or Unknown.
	Ready         string   `json:"ready"`
	Unschedulable bool     `json:"unschedulable"`
	Roles         []string `json:"roles"`
	Address       string   `json:"address"`
	Kubelet       string   `json:"kubelet"`
	OSImage       string   `json:"osImage"`
	// MilliCPUs, Memory (in bytes) and Pods are what it can give
	// workloads.
	MilliCPUs int64 `json:"milliCpus"`
	Memory    int64 `json:"memory"`
	Pods      int64 `json:"pods"`
}

// The kinds of workload Lanvoy reads.
const (
	Deployment  = "Deployment"
	StatefulSet = "StatefulSet"
	DaemonSet   = "DaemonSet"
	Job         = "Job"
)

// Workload is a deployment, stateful set, daemon set or job, with its pods.
type Workload struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Desired and Ready are how many pods it wants and how many are
	// ready; for a job, Desired is its completions and Ready those
	// succeeded.
	Desired int64 `json:"desired"`
	Ready   int64 `json:"ready"`
	// Failed counts a job's failed pods.
	Failed int64 `json:"failed"`
	// Strategy is how Kubernetes replaces its pods: RollingUpdate,
	// Recreate for a deployment, or OnDelete for a stateful set or daemon
	// set; empty for a job. MaxUnavailable and MaxSurge are a rolling
	// update's bounds, as numbers or percentages; empty for the defaults.
	Strategy       string `json:"strategy,omitempty"`
	MaxUnavailable string `json:"maxUnavailable,omitempty"`
	MaxSurge       string `json:"maxSurge,omitempty"`
	Pods           []Pod  `json:"pods"`
}

// Pod is a pod of a workload.
type Pod struct {
	Name string `json:"name"`
	// Node is the node it runs on; empty while it waits for one.
	Node     string    `json:"node"`
	Phase    string    `json:"phase"`
	Ready    bool      `json:"ready"`
	Restarts int64     `json:"restarts"`
	Started  time.Time `json:"started"`
	// Created is when Kubernetes made it.
	Created time.Time `json:"created"`
	// Containers are its containers, by name, and Default the one
	// Kubernetes' tools read first. Waiting is why its first waiting
	// container waits, such as CrashLoopBackOff; empty for none.
	Containers []string `json:"containers"`
	Default    string   `json:"default"`
	Waiting    string   `json:"waiting,omitempty"`
}

// object is the metadata every object carries.
type object struct {
	Metadata struct {
		Name              string            `json:"name"`
		Namespace         string            `json:"namespace"`
		CreationTimestamp time.Time         `json:"creationTimestamp"`
		DeletionTimestamp *time.Time        `json:"deletionTimestamp"`
		UID               string            `json:"uid"`
		Labels            map[string]string `json:"labels"`
		Annotations       map[string]string `json:"annotations"`
		OwnerReferences   []struct {
			Kind       string `json:"kind"`
			Name       string `json:"name"`
			UID        string `json:"uid"`
			Controller bool   `json:"controller"`
		} `json:"ownerReferences"`
	} `json:"metadata"`
}

// owner returns the object's controller, if it has one.
func (o object) owner() (kind, uid string) {
	for _, r := range o.Metadata.OwnerReferences {
		if r.Controller {
			return r.Kind, r.UID
		}
	}
	return "", ""
}

// Read reads the cluster: its version, nodes, namespaces and workloads, with
// each workload's pods, deployments' through their replica sets.
func (c *Client) Read(ctx context.Context) (Read, error) {
	version, err := c.Version(ctx)
	if err != nil {
		return Read{}, err
	}
	r := Read{Version: version, Nodes: []Node{}, Namespaces: []string{}, Workloads: []Workload{}}
	if err := c.list(ctx, "/api/v1/nodes", func(raw json.RawMessage) error {
		n, err := parseNode(raw)
		r.Nodes = append(r.Nodes, n)
		return err
	}); err != nil {
		return Read{}, fmt.Errorf("read the nodes: %w", err)
	}
	if err := c.list(ctx, "/api/v1/namespaces", func(raw json.RawMessage) error {
		var o object
		err := json.Unmarshal(raw, &o)
		r.Namespaces = append(r.Namespaces, o.Metadata.Name)
		return err
	}); err != nil {
		return Read{}, fmt.Errorf("read the namespaces: %w", err)
	}
	// Each workload by its UID; a replica set leads to its deployment.
	byUID := map[string]*Workload{}
	var order []string
	for _, kind := range []struct{ name, path string }{
		{Deployment, "/apis/apps/v1/deployments"},
		{StatefulSet, "/apis/apps/v1/statefulsets"},
		{DaemonSet, "/apis/apps/v1/daemonsets"},
		{Job, "/apis/batch/v1/jobs"},
	} {
		if err := c.list(ctx, kind.path, func(raw json.RawMessage) error {
			w, uid, err := parseWorkload(kind.name, raw)
			if err != nil {
				return err
			}
			byUID[uid] = &w
			order = append(order, uid)
			return nil
		}); err != nil {
			return Read{}, fmt.Errorf("read the %s: %w", strings.ToLower(kind.name)+"s", err)
		}
	}
	replicaSets := map[string]string{} // Replica set's UID to its deployment's.
	if err := c.list(ctx, "/apis/apps/v1/replicasets", func(raw json.RawMessage) error {
		var o object
		if err := json.Unmarshal(raw, &o); err != nil {
			return err
		}
		if kind, uid := o.owner(); kind == Deployment {
			replicaSets[o.Metadata.UID] = uid
		}
		return nil
	}); err != nil {
		return Read{}, fmt.Errorf("read the replica sets: %w", err)
	}
	if err := c.list(ctx, "/api/v1/pods", func(raw json.RawMessage) error {
		var o object
		if err := json.Unmarshal(raw, &o); err != nil {
			return err
		}
		kind, uid := o.owner()
		if kind == "ReplicaSet" {
			uid = replicaSets[uid]
		}
		w, ok := byUID[uid]
		if !ok {
			return nil
		}
		p, err := parsePod(raw)
		w.Pods = append(w.Pods, p)
		return err
	}); err != nil {
		return Read{}, fmt.Errorf("read the pods: %w", err)
	}
	for _, uid := range order {
		w := byUID[uid]
		slices.SortFunc(w.Pods, func(a, b Pod) int { return cmp.Compare(a.Name, b.Name) })
		r.Workloads = append(r.Workloads, *w)
	}
	slices.SortFunc(r.Nodes, func(a, b Node) int { return cmp.Compare(a.Name, b.Name) })
	slices.Sort(r.Namespaces)
	slices.SortFunc(r.Workloads, func(a, b Workload) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind))
	})
	return r, nil
}

func parseNode(raw json.RawMessage) (Node, error) {
	var n struct {
		object
		Spec struct {
			Unschedulable bool `json:"unschedulable"`
		} `json:"spec"`
		Status struct {
			Allocatable map[string]string `json:"allocatable"`
			Conditions  []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
			Addresses []struct {
				Type    string `json:"type"`
				Address string `json:"address"`
			} `json:"addresses"`
			NodeInfo struct {
				SystemUUID     string `json:"systemUUID"`
				KubeletVersion string `json:"kubeletVersion"`
				OSImage        string `json:"osImage"`
			} `json:"nodeInfo"`
		} `json:"status"`
	}
	if err := json.Unmarshal(raw, &n); err != nil {
		return Node{}, err
	}
	node := Node{
		Name: n.Metadata.Name, SystemUUID: strings.ToLower(n.Status.NodeInfo.SystemUUID), Ready: "Unknown", Unschedulable: n.Spec.Unschedulable,
		Roles: []string{}, Kubelet: n.Status.NodeInfo.KubeletVersion, OSImage: n.Status.NodeInfo.OSImage,
		MilliCPUs: milliCPUs(n.Status.Allocatable["cpu"]), Memory: quantity(n.Status.Allocatable["memory"]), Pods: quantity(n.Status.Allocatable["pods"]),
	}
	for _, c := range n.Status.Conditions {
		if c.Type == "Ready" {
			node.Ready = c.Status
		}
	}
	for _, a := range n.Status.Addresses {
		if a.Type == "InternalIP" && node.Address == "" {
			node.Address = a.Address
		}
	}
	for label := range n.Metadata.Labels {
		if role, ok := strings.CutPrefix(label, "node-role.kubernetes.io/"); ok && role != "" {
			node.Roles = append(node.Roles, role)
		}
	}
	slices.Sort(node.Roles)
	return node, nil
}

func parseWorkload(kind string, raw json.RawMessage) (Workload, string, error) {
	var o struct {
		object
		Spec struct {
			Replicas       *int64   `json:"replicas"`
			Completions    *int64   `json:"completions"`
			Strategy       strategy `json:"strategy"`
			UpdateStrategy strategy `json:"updateStrategy"`
		} `json:"spec"`
		Status struct {
			ReadyReplicas          int64 `json:"readyReplicas"`
			DesiredNumberScheduled int64 `json:"desiredNumberScheduled"`
			NumberReady            int64 `json:"numberReady"`
			Succeeded              int64 `json:"succeeded"`
			Failed                 int64 `json:"failed"`
		} `json:"status"`
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		return Workload{}, "", err
	}
	w := Workload{Kind: kind, Namespace: o.Metadata.Namespace, Name: o.Metadata.Name, Pods: []Pod{}}
	st := o.Spec.UpdateStrategy
	if kind == Deployment {
		st = o.Spec.Strategy
	}
	if kind != Job {
		w.Strategy, w.MaxUnavailable, w.MaxSurge = cmp.Or(st.Type, "RollingUpdate"), st.RollingUpdate.MaxUnavailable.text, st.RollingUpdate.MaxSurge.text
	}
	switch kind {
	case Deployment, StatefulSet:
		w.Desired, w.Ready = 1, o.Status.ReadyReplicas
		if o.Spec.Replicas != nil {
			w.Desired = *o.Spec.Replicas
		}
	case DaemonSet:
		w.Desired, w.Ready = o.Status.DesiredNumberScheduled, o.Status.NumberReady
	case Job:
		w.Desired, w.Ready, w.Failed = 1, o.Status.Succeeded, o.Status.Failed
		if o.Spec.Completions != nil {
			w.Desired = *o.Spec.Completions
		}
	}
	return w, o.Metadata.UID, nil
}

func parsePod(raw json.RawMessage) (Pod, error) {
	var p struct {
		object
		Spec struct {
			NodeName   string `json:"nodeName"`
			Containers []struct {
				Name string `json:"name"`
			} `json:"containers"`
		} `json:"spec"`
		Status struct {
			Phase      string    `json:"phase"`
			StartTime  time.Time `json:"startTime"`
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
			ContainerStatuses []struct {
				RestartCount int64 `json:"restartCount"`
				State        struct {
					Waiting *struct {
						Reason string `json:"reason"`
					} `json:"waiting"`
				} `json:"state"`
			} `json:"containerStatuses"`
		} `json:"status"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return Pod{}, err
	}
	pod := Pod{Name: p.Metadata.Name, Node: p.Spec.NodeName, Phase: p.Status.Phase, Started: p.Status.StartTime, Created: p.Metadata.CreationTimestamp,
		Containers: []string{}}
	for _, c := range p.Spec.Containers {
		pod.Containers = append(pod.Containers, c.Name)
	}
	// A pod being deleted shows so, as kubectl shows it.
	if p.Metadata.DeletionTimestamp != nil {
		pod.Phase = "Terminating"
	}
	pod.Default = p.Metadata.Annotations["kubectl.kubernetes.io/default-container"]
	if !slices.Contains(pod.Containers, pod.Default) && len(pod.Containers) > 0 {
		pod.Default = pod.Containers[0]
	}
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" {
			pod.Ready = c.Status == "True"
		}
	}
	for _, c := range p.Status.ContainerStatuses {
		pod.Restarts += c.RestartCount
		if c.State.Waiting != nil && pod.Waiting == "" {
			pod.Waiting = c.State.Waiting.Reason
		}
	}
	return pod, nil
}

// strategy is a workload's update strategy.
type strategy struct {
	Type          string `json:"type"`
	RollingUpdate struct {
		MaxUnavailable intOrString `json:"maxUnavailable"`
		MaxSurge       intOrString `json:"maxSurge"`
	} `json:"rollingUpdate"`
}

// intOrString is a number or a percentage, as Kubernetes writes either.
type intOrString struct{ text string }

func (v *intOrString) UnmarshalJSON(data []byte) error {
	var s string
	if json.Unmarshal(data, &s) == nil {
		v.text = s
		return nil
	}
	var n int64
	if err := json.Unmarshal(data, &n); err != nil {
		return err
	}
	v.text = strconv.FormatInt(n, 10)
	return nil
}

// suffixes are the multiples Kubernetes' quantities take.
var suffixes = []struct {
	suffix string
	factor int64
}{
	{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"Pi", 1 << 50},
	{"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}, {"P", 1e15},
}

// quantity reads a whole Kubernetes quantity, such as 2014504Ki or 110; 0
// when it cannot.
func quantity(text string) int64 {
	for _, s := range suffixes {
		if number, ok := strings.CutSuffix(text, s.suffix); ok {
			n, err := strconv.ParseInt(number, 10, 64)
			if err != nil {
				return 0
			}
			return n * s.factor
		}
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// milliCPUs reads a CPU quantity, such as 2 or 1500m, in thousandths of a
// CPU.
func milliCPUs(text string) int64 {
	if number, ok := strings.CutSuffix(text, "m"); ok {
		n, _ := strconv.ParseInt(number, 10, 64)
		return n
	}
	return quantity(text) * 1000
}
