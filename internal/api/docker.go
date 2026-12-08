package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/terminal"
)

// docker shows what the last read found of Docker Engine on a machine.
func docker(d *machines.Docker) *MachineDocker {
	if d == nil {
		return nil
	}
	out := &MachineDocker{State: MachineDockerState(d.State), Version: d.Version, Stacks: []ComposeStack{}, Containers: []DockerContainer{}}
	for _, s := range d.Stacks() {
		stack := ComposeStack{Project: s.Project, Folder: s.Folder, State: ComposeStackState(s.State()), Containers: []DockerContainer{}}
		for _, c := range s.Containers {
			stack.Containers = append(stack.Containers, container(c))
			stack.Restartable = stack.Restartable || c.Restartable()
		}
		out.Stacks = append(out.Stacks, stack)
	}
	for _, c := range d.Alone() {
		out.Containers = append(out.Containers, container(c))
	}
	return out
}

// container shows a container as the last read found it.
func container(c machines.DockerContainer) DockerContainer {
	policy := c.Policy
	if c.Policy == "on-failure" && c.MaxRetries > 0 {
		policy = fmt.Sprintf("on-failure:%d", c.MaxRetries)
	}
	return DockerContainer{
		Name: c.Name, Image: c.Image, ImageId: c.ImageID, State: DockerContainerState(c.State()), ExitCode: c.ExitCode,
		Health: c.Health, Since: c.Since, RestartCount: c.RestartCount, RestartPolicy: policy, Service: c.Service,
		Attention: c.Attention(), Restartable: c.Restartable(),
	}
}

// PreviewRestartContainer previews restarting a Docker container.
func (s *Server) PreviewRestartContainer(ctx context.Context, req PreviewRestartContainerRequestObject) (PreviewRestartContainerResponseObject, error) {
	params, err := s.Machines.RestartContainerParametersFor(ctx, req.Machine, req.Container)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.RestartContainerKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewRestartContainer201JSONResponse{p}, nil
}

// PreviewRestartStack previews restarting a Compose stack's containers.
func (s *Server) PreviewRestartStack(ctx context.Context, req PreviewRestartStackRequestObject) (PreviewRestartStackResponseObject, error) {
	params, err := s.Machines.RestartStackParametersFor(ctx, req.Machine, req.Stack)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.RestartStackKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewRestartStack201JSONResponse{p}, nil
}

// CheckContainerLogs says whether the signed-in person may read a
// container's logs now, or may not, and why.
func (s *Server) CheckContainerLogs(ctx context.Context, req CheckContainerLogsRequestObject) (CheckContainerLogsResponseObject, error) {
	err := s.Terminal.AllowedLogs(ctx, session(ctx).PersonID, req.Machine, machines.Workload{Kind: machines.WorkloadContainer, Name: req.Container})
	switch {
	case err == nil:
		return CheckContainerLogs200JSONResponse{State: Allowed, Reason: ""}, nil
	case errors.Is(err, terminal.ErrNotAllowed):
		return CheckContainerLogs200JSONResponse{State: NotAllowed, Reason: err.Error()}, nil
	}
	return nil, fail(http.StatusNotFound, err)
}
