package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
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
			Ready: w.Ready, Failed: w.Failed, Pods: []KubernetesPod{}}
		for _, p := range w.Pods {
			pod := KubernetesPod{Name: p.Name, Node: p.Node, Phase: p.Phase, Ready: p.Ready, Restarts: p.Restarts}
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
	p, err := s.preview(ctx, machines.ConnectKubernetesKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewConnectKubernetes201JSONResponse{p}, nil
}
