package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/terminal"
)

// ListKubernetesClusters returns the connected Kubernetes clusters.
func (s *Server) ListKubernetesClusters(ctx context.Context, _ ListKubernetesClustersRequestObject) (ListKubernetesClustersResponseObject, error) {
	list, err := s.Machines.KubernetesClusters(ctx)
	if err != nil {
		return nil, err
	}
	out := make(ListKubernetesClusters200JSONResponse, len(list))
	for i, c := range list {
		sum := KubernetesClusterSummary{Id: c.ID, Name: c.Name, Server: c.Server, Reachable: c.Reachable}
		if !c.ReadAt.IsZero() {
			sum.ReadAt = &c.ReadAt
		}
		if c.Read != nil {
			sum.Version, sum.Nodes, sum.Workloads = c.Read.Version, len(c.Read.Nodes), len(c.Read.Workloads)
			for _, n := range c.Read.Nodes {
				if n.Ready == "True" {
					sum.ReadyNodes++
				}
			}
		}
		out[i] = sum
	}
	return out, nil
}

// GetKubernetesCluster returns one Kubernetes cluster, its nodes traced to
// their machines.
func (s *Server) GetKubernetesCluster(ctx context.Context, req GetKubernetesClusterRequestObject) (GetKubernetesClusterResponseObject, error) {
	c, err := s.Machines.KubernetesCluster(ctx, req.KubernetesCluster)
	if errors.Is(err, machines.ErrNoKubernetesCluster) {
		return nil, fail(http.StatusNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	fp, _ := kube.Fingerprint(c.Authority)
	out := KubernetesCluster{
		Id: c.ID, Name: c.Name, Server: c.Server, AuthorityFingerprint: fp, ConnectedAt: c.ConnectedAt, Reachable: c.Reachable,
		ReadError: c.ReadError, Nodes: []KubernetesNode{}, Namespaces: []string{}, Workloads: []KubernetesWorkload{},
	}
	if !c.ReadAt.IsZero() {
		out.ReadAt = &c.ReadAt
	}
	if c.Read == nil {
		return GetKubernetesCluster200JSONResponse(out), nil
	}
	out.Version, out.Namespaces = c.Read.Version, c.Read.Namespaces
	traces, err := s.Machines.TraceNodes(ctx, c.Read.Nodes)
	if err != nil {
		return nil, err
	}
	for i, n := range c.Read.Nodes {
		node := KubernetesNode{
			Name: n.Name, Ready: KubernetesNodeReady(n.Ready), Unschedulable: n.Unschedulable, Roles: n.Roles, Address: n.Address,
			Kubelet: n.Kubelet, OsImage: n.OSImage, MilliCpus: n.MilliCPUs, Memory: n.Memory, Pods: n.Pods,
		}
		if t := traces[i]; t.Machine != 0 {
			node.Machine, node.MachineName = &t.Machine, &t.MachineName
			node.Physical, node.PhysicalName = &t.Physical, &t.PhysicalName
		}
		out.Nodes = append(out.Nodes, node)
	}
	for _, w := range c.Read.Workloads {
		wl := KubernetesWorkload{Kind: KubernetesWorkloadKind(w.Kind), Namespace: w.Namespace, Name: w.Name, Desired: w.Desired,
			Ready: w.Ready, Failed: w.Failed, Pods: []KubernetesPod{}, Restartable: true}
		wl.Pace, _ = machines.Pace(w)
		if err := machines.Restartable(w); err != nil {
			wl.Restartable, wl.Refusal = false, optionalText(err.Error())
		}
		for _, p := range w.Pods {
			pod := KubernetesPod{Name: p.Name, Node: p.Node, Phase: p.Phase, Ready: p.Ready, Restarts: p.Restarts,
				Containers: p.Containers, Default: p.Default, Waiting: optionalText(p.Waiting)}
			if pod.Containers == nil {
				pod.Containers = []string{}
			}
			if !p.Started.IsZero() {
				pod.Started = &p.Started
			}
			wl.Pods = append(wl.Pods, pod)
		}
		out.Workloads = append(out.Workloads, wl)
	}
	return GetKubernetesCluster200JSONResponse(out), nil
}

// ListKubeconfigContexts reads a kubeconfig's contexts.
func (s *Server) ListKubeconfigContexts(_ context.Context, req ListKubeconfigContextsRequestObject) (ListKubeconfigContextsResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the kubeconfig"))
	}
	contexts, err := kube.Contexts([]byte(req.Body.Kubeconfig))
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	out := make(ListKubeconfigContexts200JSONResponse, len(contexts))
	for i, c := range contexts {
		out[i] = KubeconfigContext{Name: c.Name, Cluster: c.Cluster, Current: c.Current}
	}
	return out, nil
}

// PreviewConnectKubernetes previews connecting a Kubernetes cluster with a
// kubeconfig's context.
func (s *Server) PreviewConnectKubernetes(ctx context.Context, req PreviewConnectKubernetesRequestObject) (PreviewConnectKubernetesResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the kubeconfig"))
	}
	params, err := s.Machines.ConnectKubernetesParametersFor(ctx, []byte(req.Body.Kubeconfig), value(req.Body.Context), value(req.Body.Name))
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	params.RequestedBy = session(ctx).PersonID
	p, err := s.preview(ctx, machines.ConnectKubernetesKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewConnectKubernetes201JSONResponse{p}, nil
}

// PreviewRestartWorkload previews restarting a Kubernetes workload.
func (s *Server) PreviewRestartWorkload(ctx context.Context, req PreviewRestartWorkloadRequestObject) (PreviewRestartWorkloadResponseObject, error) {
	params, err := s.Machines.RestartWorkloadParametersFor(ctx, req.KubernetesCluster, req.Kind, req.Namespace, req.Name)
	if errors.Is(err, machines.ErrNoKubernetesCluster) {
		return nil, fail(http.StatusNotFound, err)
	}
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.RestartWorkloadKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewRestartWorkload201JSONResponse{p}, nil
}

// CheckPodLogs says whether the signed-in person may read a pod's
// container's logs now, or may not, and why.
func (s *Server) CheckPodLogs(ctx context.Context, req CheckPodLogsRequestObject) (CheckPodLogsResponseObject, error) {
	l := terminal.PodLogs{Cluster: req.KubernetesCluster, Namespace: req.Namespace, Pod: req.Pod, Container: value(req.Params.Container)}
	if req.Params.Previous != nil {
		l.Previous = *req.Params.Previous
	}
	_, err := s.Terminal.AllowedPodLogs(ctx, session(ctx).PersonID, l)
	switch {
	case err == nil:
		return CheckPodLogs200JSONResponse{State: Allowed, Reason: ""}, nil
	case errors.Is(err, terminal.ErrNotAllowed):
		return CheckPodLogs200JSONResponse{State: NotAllowed, Reason: err.Error()}, nil
	}
	return nil, fail(http.StatusNotFound, err)
}

// PreviewRemoveKubernetesScope previews the access change that removes a
// person's scope on a Kubernetes cluster.
func (s *Server) PreviewRemoveKubernetesScope(ctx context.Context, req PreviewRemoveKubernetesScopeRequestObject) (PreviewRemoveKubernetesScopeResponseObject, error) {
	if err := onlyAdmins(ctx, "remove scopes"); err != nil {
		return nil, err
	}
	if _, err := s.Access.Person(ctx, req.Person); err != nil {
		return nil, personError(err)
	}
	params, err := s.Access.RemoveKubernetesScopeParametersFor(ctx, req.Person, req.KubernetesCluster)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.Engine.Preview(ctx, session(ctx).PersonID, access.RemoveScopeKind, params)
	if err != nil {
		return nil, personError(err)
	}
	return PreviewRemoveKubernetesScope201JSONResponse{PreviewedJSONResponse(preview(p))}, nil
}
