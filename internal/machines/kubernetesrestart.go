package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
)

// RestartWorkloadKind restarts a Kubernetes workload, as
// design/features/services.md describes: Kubernetes replaces its pods as
// its own strategy says, and Lanvoy follows the rollout until every new pod
// is ready.
const RestartWorkloadKind = "restart-kubernetes-workload"

const (
	// defaultRolloutPoll is how often Lanvoy reads a rollout.
	defaultRolloutPoll = 2 * time.Second
	// defaultRolloutStall is how long a rollout may go without progress.
	defaultRolloutStall = 10 * time.Minute
	// failedPods is how many of a failed rollout's pods its report shows.
	failedPods = 3
)

// RestartWorkloadParameters name the cluster and the workload, with how
// many pods it had and how Kubernetes replaces them, as the preview found
// them, so a retry keeps to the preview.
type RestartWorkloadParameters struct {
	Cluster   int64  `json:"cluster"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Pods      int64  `json:"pods"`
	Pace      string `json:"pace"`
	// Stops: the workload stops altogether until its new pods are ready.
	Stops bool `json:"stops"`
}

// kindText names a kind of workload as people say it.
func kindText(kind string) string {
	return map[string]string{kube.Deployment: "deployment", kube.StatefulSet: "stateful set", kube.DaemonSet: "daemon set", kube.Job: "job"}[kind]
}

// Restartable returns why Lanvoy does not restart a workload, or nil.
func Restartable(w kube.Workload) error {
	what := fmt.Sprintf("the %s %s/%s", kindText(w.Kind), w.Namespace, w.Name)
	switch {
	case w.Kind == kube.Job:
		return fmt.Errorf("%s runs once; Lanvoy does not restart a job", what)
	case w.Strategy == "OnDelete":
		return fmt.Errorf("%s replaces a pod only once someone deletes it, as its update strategy, OnDelete, says", what)
	case w.Desired == 0:
		return fmt.Errorf("%s has no pods to restart", what)
	}
	return nil
}

// bound resolves a rolling update's bound, a number or a percentage of
// pods, rounding a percentage up or down as Kubernetes does.
func bound(text, fallback string, pods int64, up bool) int64 {
	if text == "" {
		text = fallback
	}
	if percent, ok := strings.CutSuffix(text, "%"); ok {
		n, _ := strconv.ParseFloat(percent, 64)
		share := n / 100 * float64(pods)
		if up {
			return int64(math.Ceil(share))
		}
		return int64(math.Floor(share))
	}
	n, _ := strconv.ParseInt(text, 10, 64)
	return n
}

// pods says a number of pods.
func pods(n int64) string {
	if n == 1 {
		return "1 pod"
	}
	return fmt.Sprintf("%d pods", n)
}

// Pace says how Kubernetes replaces a workload's pods, as its strategy
// says, and whether the workload stops altogether meanwhile: a single pod
// stopped before its replacement is ready, or every pod at once.
func Pace(w kube.Workload) (string, bool) {
	switch w.Kind {
	case kube.Deployment:
		if w.Strategy == "Recreate" {
			return "stopping all of them, then starting the new ones", true
		}
		surge := bound(w.MaxSurge, "25%", w.Desired, true)
		down := bound(w.MaxUnavailable, "25%", w.Desired, false)
		if surge == 0 && down == 0 {
			down = 1
		}
		switch {
		case down == 0:
			return fmt.Sprintf("starting up to %s before stopping old ones, so none stops before its replacement is ready", pods(surge)), false
		case surge == 0:
			return fmt.Sprintf("stopping up to %s at a time before their replacements start", pods(down)), w.Desired == 1
		}
		return fmt.Sprintf("starting up to %s at a time, with up to %s of the old ones stopped meanwhile", pods(surge), pods(down)), w.Desired == 1
	case kube.StatefulSet:
		return "one at a time, from the highest number down, each stopped before its replacement starts", w.Desired == 1
	case kube.DaemonSet:
		if bound(w.MaxSurge, "0", w.Desired, true) > 0 {
			return "starting each node's new pod before stopping its old one", false
		}
		return fmt.Sprintf("up to %s at a time, one node each, each stopped before its replacement starts",
			pods(max(bound(w.MaxUnavailable, "1", w.Desired, true), 1))), w.Desired == 1
	}
	return "", false
}

// workloadOf returns a workload of a cluster's last read.
func (s *Service) workloadOf(ctx context.Context, cluster int64, kind, namespace, name string) (KubernetesCluster, kube.Workload, error) {
	c, err := s.KubernetesCluster(ctx, cluster)
	if err != nil {
		return KubernetesCluster{}, kube.Workload{}, err
	}
	if c.Read != nil {
		for _, w := range c.Read.Workloads {
			if w.Kind == kind && w.Namespace == namespace && w.Name == name {
				return c, w, nil
			}
		}
	}
	return KubernetesCluster{}, kube.Workload{}, fmt.Errorf("the Kubernetes cluster %s has no %s %s/%s among those Lanvoy read last", c.Name, kindText(kind), namespace, name)
}

// RestartWorkloadParametersFor returns the parameters that restart a
// workload, from the cluster's last read.
func (s *Service) RestartWorkloadParametersFor(ctx context.Context, cluster int64, kind, namespace, name string) (RestartWorkloadParameters, error) {
	_, w, err := s.workloadOf(ctx, cluster, kind, namespace, name)
	if err != nil {
		return RestartWorkloadParameters{}, err
	}
	if err := Restartable(w); err != nil {
		return RestartWorkloadParameters{}, err
	}
	pace, stops := Pace(w)
	return RestartWorkloadParameters{Cluster: cluster, Kind: kind, Namespace: namespace, Name: name, Pods: w.Desired, Pace: pace, Stops: stops}, nil
}

func (s *Service) restartWorkloadAction(raw json.RawMessage) (changes.Action, error) {
	var p RestartWorkloadParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	switch {
	case p.Cluster == 0:
		return nil, errors.New("restarting a workload needs a Kubernetes cluster")
	case p.Kind != kube.Deployment && p.Kind != kube.StatefulSet && p.Kind != kube.DaemonSet:
		return nil, fmt.Errorf("Lanvoy restarts no %s", p.Kind) //nolint:staticcheck // Lanvoy is a name.
	case !kube.ValidLabel(p.Namespace) || !kube.ValidName(p.Name):
		return nil, fmt.Errorf("%s/%s is not a workload's name", p.Namespace, p.Name)
	}
	return &restartWorkload{s: s, p: p}, nil
}

type restartWorkload struct {
	s *Service
	p RestartWorkloadParameters
}

func (a *restartWorkload) Targets() []string {
	return []string{fmt.Sprintf("kubernetes:%d", a.p.Cluster)}
}

// ScopeTargets: a workload, which a scope on its cluster at any level covers.
func (a *restartWorkload) ScopeTargets() []string {
	return []string{fmt.Sprintf("kubernetes-workloads:%d", a.p.Cluster)}
}

func (a *restartWorkload) Access() bool { return false }

func (a *restartWorkload) Steps(ctx context.Context) ([]changes.Step, error) {
	c, w, err := a.s.workloadOf(ctx, a.p.Cluster, a.p.Kind, a.p.Namespace, a.p.Name)
	if err != nil {
		return nil, err
	}
	if err := Restartable(w); err != nil {
		return nil, err
	}
	return []changes.Step{&restartWorkloadStep{s: a.s, p: a.p, cluster: c.Name}}, nil
}

// restartWorkloadStep stamps the workload's template, then follows the
// rollout until every pod is new and ready.
type restartWorkloadStep struct {
	s       *Service
	p       RestartWorkloadParameters
	cluster string
}

func (st *restartWorkloadStep) what() string {
	return fmt.Sprintf("the %s %s/%s", kindText(st.p.Kind), st.p.Namespace, st.p.Name)
}

func (st *restartWorkloadStep) Name() string {
	return fmt.Sprintf("Restart %s on the Kubernetes cluster %s: Kubernetes replaces its %s %s; the step waits until every pod is new and ready, "+
		"and still so %s later, and fails if the rollout makes no progress for %s",
		st.what(), st.cluster, pods(st.p.Pods), st.p.Pace, secondsText(defaultServiceSettle), waitText(defaultRolloutStall))
}

// Effects: its pods being replaced is what the engineer chose; the workload
// stopping altogether makes the change risky.
func (st *restartWorkloadStep) Effects() changes.Effects {
	e := changes.Effects{Undoable: true}
	if st.p.Stops {
		e.Stops = []string{st.what() + ", until its new pods are ready"}
	}
	return e
}

// Done: a restart leaves nothing to tell it by, so a retry restarts again.
func (st *restartWorkloadStep) Done(context.Context) (bool, error) { return false, nil }

func (st *restartWorkloadStep) Do(ctx context.Context) error {
	client, err := st.s.kubernetesClient(ctx, st.p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	if err := client.Restart(ctx, st.p.Kind, st.p.Namespace, st.p.Name, st.s.now()); err != nil {
		return fmt.Errorf("restart %s: %w", st.what(), err)
	}
	return nil
}

// Check follows the rollout until every pod is new and ready, and still so a
// few seconds later, which catches pods that crash right after they start;
// it fails once Kubernetes says a deployment passed its progress deadline,
// or the rollout goes without progress for as long as allowed.
func (st *restartWorkloadStep) Check(ctx context.Context) error {
	client, err := st.s.kubernetesClient(ctx, st.p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	defer func() { _ = st.s.observeKubernetes(context.WithoutCancel(ctx), st.p.Cluster) }()
	last, since := int64(-1), time.Now()
	settled := false
	for {
		r, err := client.Rollout(ctx, st.p.Kind, st.p.Namespace, st.p.Name)
		if err != nil {
			return fmt.Errorf("read the rollout of %s: %w", st.what(), err)
		}
		wait := st.s.rolloutPoll
		switch {
		case r.Done && settled:
			return nil
		case r.Done:
			settled, wait = true, st.s.serviceSettle
		case settled:
			return st.failure(ctx, client, r, fmt.Sprintf("its new pods stopped being ready within %s of the rollout's end", secondsText(defaultServiceSettle)))
		case r.Stalled:
			return st.failure(ctx, client, r, "the rollout passed its progress deadline, Kubernetes says")
		case time.Since(since) >= st.s.rolloutStall && r.Progress() == last:
			return st.failure(ctx, client, r, "the rollout made no progress for "+waitText(defaultRolloutStall))
		}
		if r.Progress() != last {
			last, since = r.Progress(), time.Now()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// failure says how far the rollout came, with the pods that are not ready
// and their latest log lines.
func (st *restartWorkloadStep) failure(ctx context.Context, client *kube.Client, r kube.Rollout, why string) error {
	text := fmt.Sprintf("%s: %s: %d of its %d pods are of the new template, and %d of all its pods are ready",
		st.what(), why, r.Updated, r.Desired, r.Ready)
	if old := r.Total - r.Updated; st.p.Kind == kube.Deployment && old > 0 {
		text += fmt.Sprintf("; Kubernetes keeps its %s running", pods(old)) + " of the old template"
	}
	all, err := client.PodsOf(ctx, st.p.Namespace, r.Selector)
	if err != nil {
		return fmt.Errorf("%s; its pods could not be read: %w", text, err)
	}
	shown := 0
	for _, p := range all {
		if p.Ready || shown == failedPods {
			continue
		}
		shown++
		state := p.Waiting
		if state == "" {
			state = strings.ToLower(p.Phase)
		}
		text += fmt.Sprintf("\n\nthe pod %s on %s: %s, %d restarts", p.Name, cmpOr(p.Node, "no node yet"), state, p.Restarts)
		lines, err := client.PodLog(ctx, st.p.Namespace, p.Name, p.Default, false, serviceLogLines)
		if strings.TrimSpace(lines) == "" && p.Restarts > 0 {
			lines, err = client.PodLog(ctx, st.p.Namespace, p.Name, p.Default, true, serviceLogLines)
		}
		switch {
		case err != nil:
			text += fmt.Sprintf("; its logs could not be read: %v", err)
		case strings.TrimSpace(lines) != "":
			text += "; its latest log lines:\n" + strings.TrimRight(lines, "\n")
		}
	}
	return errors.New(text)
}

// ErrNoPod means a cluster's last read found no such pod.
var ErrNoPod = errors.New("no such pod")

// PodOf returns a pod of a cluster's last read, with its cluster.
func (s *Service) PodOf(ctx context.Context, cluster int64, namespace, pod string) (KubernetesCluster, kube.Pod, error) {
	c, err := s.KubernetesCluster(ctx, cluster)
	if err != nil {
		return KubernetesCluster{}, kube.Pod{}, err
	}
	if c.Read != nil {
		for _, w := range c.Read.Workloads {
			if w.Namespace != namespace {
				continue
			}
			if i := slices.IndexFunc(w.Pods, func(p kube.Pod) bool { return p.Name == pod }); i >= 0 {
				return c, w.Pods[i], nil
			}
		}
	}
	return c, kube.Pod{}, fmt.Errorf("%w: the Kubernetes cluster %s has no pod %s/%s among those Lanvoy read last", ErrNoPod, c.Name, namespace, pod)
}

// PodLogs follows the log of a pod's container, of its current run or of
// the one before, through Lanvoy's own account: its latest LogLines lines,
// then each new one, until the stream is closed or the container ends.
func (s *Service) PodLogs(ctx context.Context, cluster int64, namespace, pod, container string, previous bool) (io.ReadCloser, error) {
	c, p, err := s.PodOf(ctx, cluster, namespace, pod)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(p.Containers, container) {
		return nil, fmt.Errorf("%w: the pod %s/%s on %s has no container %s", ErrNoPod, namespace, pod, c.Name, container)
	}
	client, err := s.kubernetesClient(ctx, cluster)
	if err != nil {
		return nil, err
	}
	stream, err := client.FollowPodLog(ctx, namespace, pod, container, previous, LogLines)
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("follow the logs of the pod %s/%s: %w", namespace, pod, err)
	}
	return stream, nil
}

// kubeScopeStep gives the person who asked to connect a Kubernetes cluster
// the whole scope on it.
type kubeScopeStep struct {
	c    *connectKubernetes
	name string
}

func (st *kubeScopeStep) Name() string {
	return fmt.Sprintf("Give %s, who asked, the whole scope on the Kubernetes cluster %s", st.name, st.c.p.Name)
}

func (st *kubeScopeStep) Effects() changes.Effects { return changes.Effects{} }

func (st *kubeScopeStep) Done(ctx context.Context) (bool, error) {
	id, ok, err := st.c.recorded(ctx)
	if err != nil || !ok {
		return false, err
	}
	var given bool
	err = st.c.s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM accounts.scopes WHERE kubernetes_cluster_id = $1 AND person_id = $2 AND level = 'whole')",
		id, st.c.p.RequestedBy).Scan(&given)
	return given, err
}

func (st *kubeScopeStep) Do(ctx context.Context) error {
	id, ok, err := st.c.recorded(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("the cluster is not recorded")
	}
	_, err = st.c.s.db.Exec(ctx, `
		INSERT INTO accounts.scopes (person_id, kubernetes_cluster_id, level, given_at) VALUES ($1, $2, 'whole', $3)
		ON CONFLICT (person_id, kubernetes_cluster_id) DO UPDATE SET level = 'whole', given_at = EXCLUDED.given_at`,
		st.c.p.RequestedBy, id, st.c.s.now())
	return err
}

func (st *kubeScopeStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s holds no whole scope on the Kubernetes cluster %s", st.name, st.c.p.Name)
	}
	return err
}
