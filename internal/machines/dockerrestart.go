package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// The changes that restart Docker containers, as design/features/services.md
// describes: a container, or a Compose stack's containers one after the
// other, in the order Compose starts them, each checked before the next.
const (
	RestartContainerKind = "restart-container"
	RestartStackKind     = "restart-stack"
)

const (
	// restartContainerWait bounds how long docker restart may take.
	restartContainerWait = 3 * time.Minute
	// maxHealthWait bounds how long a restarted container's health check
	// may take to call it healthy.
	maxHealthWait = 5 * time.Minute
	// defaultHealthPoll is how often Lanvoy asks whether a restarted
	// container is healthy yet.
	defaultHealthPoll = 2 * time.Second
)

// RestartContainerParameters name the machine and the container, with the
// running containers of its stack that depend on it, as the preview found
// them, so a retry keeps to the preview.
type RestartContainerParameters struct {
	Machine    int64    `json:"machine"`
	Container  string   `json:"container"`
	Dependents []string `json:"dependents"`
}

// RestartStackParameters name the machine and the Compose project, with its
// containers in the order the preview found, which the restart keeps.
type RestartStackParameters struct {
	Machine    int64    `json:"machine"`
	Project    string   `json:"project"`
	Containers []string `json:"containers"`
}

// RestartContainerParametersFor returns the parameters that restart a
// container from a machine's last read.
func (s *Service) RestartContainerParametersFor(ctx context.Context, machine int64, name string) (RestartContainerParameters, error) {
	m, err := s.operable(ctx, machine, true)
	if err != nil {
		return RestartContainerParameters{}, err
	}
	c, err := restartableContainer(m, name)
	if err != nil {
		return RestartContainerParameters{}, err
	}
	return RestartContainerParameters{Machine: machine, Container: name, Dependents: m.Docker.dependents(c)}, nil
}

// RestartStackParametersFor returns the parameters that restart a Compose
// stack's containers from a machine's last read.
func (s *Service) RestartStackParametersFor(ctx context.Context, machine int64, project string) (RestartStackParameters, error) {
	m, err := s.operable(ctx, machine, true)
	if err != nil {
		return RestartStackParameters{}, err
	}
	stack, err := restartableStack(m, project)
	if err != nil {
		return RestartStackParameters{}, err
	}
	names := []string{}
	for _, c := range stack.Containers {
		names = append(names, c.Name)
	}
	return RestartStackParameters{Machine: machine, Project: project, Containers: names}, nil
}

// restartableContainer returns the container a machine's last read found,
// if Lanvoy offers to restart it.
func restartableContainer(m Machine, name string) (DockerContainer, error) {
	if m.Docker != nil && m.Docker.State == DockerStopped {
		return DockerContainer{}, fmt.Errorf("the Docker daemon on %s does not run; start it first", m.HostName)
	}
	c, ok := m.Docker.Container(name)
	switch {
	case !ok:
		return DockerContainer{}, fmt.Errorf("%s has no container %s among those Lanvoy read last", m.HostName, name)
	case !c.Restartable():
		return DockerContainer{}, fmt.Errorf("the container %s on %s is %s, which Docker cannot restart; remove it on the machine", name, m.HostName, c.Status)
	}
	return c, nil
}

// restartableStack returns the Compose stack a machine's last read found,
// with the containers Lanvoy restarts, if it restarts any.
func restartableStack(m Machine, project string) (Stack, error) {
	if m.Docker != nil && m.Docker.State == DockerStopped {
		return Stack{}, fmt.Errorf("the Docker daemon on %s does not run; start it first", m.HostName)
	}
	stack, ok := m.Docker.Stack(project)
	if !ok {
		return Stack{}, fmt.Errorf("%s has no Compose stack %s among those Lanvoy read last", m.HostName, project)
	}
	kept := stack.Containers[:0:0]
	for _, c := range stack.Containers {
		if c.Restartable() {
			kept = append(kept, c)
		}
	}
	if len(kept) == 0 {
		return Stack{}, fmt.Errorf("none of the containers of the stack %s on %s can be restarted", project, m.HostName)
	}
	stack.Containers = kept
	return stack, nil
}

func (s *Service) restartContainerAction(raw json.RawMessage) (changes.Action, error) {
	var p RestartContainerParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	switch {
	case p.Machine == 0:
		return nil, errors.New("restarting a container needs a machine")
	case !containerName.MatchString(p.Container):
		return nil, fmt.Errorf("%q is not a container's name", p.Container)
	}
	for _, d := range p.Dependents {
		if !containerName.MatchString(d) {
			return nil, fmt.Errorf("%q is not a container's name", d)
		}
	}
	return &restartContainer{s: s, p: p}, nil
}

func (s *Service) restartStackAction(raw json.RawMessage) (changes.Action, error) {
	var p RestartStackParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	switch {
	case p.Machine == 0:
		return nil, errors.New("restarting a Compose stack needs a machine")
	case !projectName.MatchString(p.Project):
		return nil, fmt.Errorf("%q is not a Compose project's name", p.Project)
	case len(p.Containers) == 0:
		return nil, fmt.Errorf("restarting the stack %s needs its containers", p.Project)
	}
	for _, c := range p.Containers {
		if !containerName.MatchString(c) {
			return nil, fmt.Errorf("%q is not a container's name", c)
		}
	}
	return &restartStack{s: s, p: p}, nil
}

type restartContainer struct {
	s *Service
	p RestartContainerParameters
}

func (a *restartContainer) Targets() []string { return []string{machineTarget(a.p.Machine)} }

// ScopeTargets: a container is a workload, which a scope on its machine at
// any level covers.
func (a *restartContainer) ScopeTargets() []string {
	return []string{fmt.Sprintf("workloads:%d", a.p.Machine)}
}

func (a *restartContainer) Access() bool { return false }

func (a *restartContainer) Steps(ctx context.Context) ([]changes.Step, error) {
	m, err := a.s.operable(ctx, a.p.Machine, true)
	if err != nil {
		return nil, err
	}
	c, err := restartableContainer(m, a.p.Container)
	if err != nil {
		return nil, err
	}
	return []changes.Step{&restartContainerStep{s: a.s, m: m, c: c, dependents: a.p.Dependents}}, nil
}

type restartStack struct {
	s *Service
	p RestartStackParameters
}

func (a *restartStack) Targets() []string { return []string{machineTarget(a.p.Machine)} }

// ScopeTargets: a stack's containers are workloads.
func (a *restartStack) ScopeTargets() []string {
	return []string{fmt.Sprintf("workloads:%d", a.p.Machine)}
}

func (a *restartStack) Access() bool { return false }

func (a *restartStack) Steps(ctx context.Context) ([]changes.Step, error) {
	m, err := a.s.operable(ctx, a.p.Machine, true)
	if err != nil {
		return nil, err
	}
	if _, err := restartableStack(m, a.p.Project); err != nil {
		return nil, err
	}
	steps := make([]changes.Step, 0, len(a.p.Containers))
	for _, name := range a.p.Containers {
		c, err := restartableContainer(m, name)
		if err != nil {
			return nil, err
		}
		if c.Project != a.p.Project {
			return nil, fmt.Errorf("the container %s on %s is no longer part of the stack %s", name, m.HostName, a.p.Project)
		}
		steps = append(steps, &restartContainerStep{s: a.s, m: m, c: c, stack: a.p.Project})
	}
	return steps, nil
}

// restartContainerStep restarts a container, then checks it is still running
// a few seconds later, and healthy, if it has a health check.
type restartContainerStep struct {
	s *Service
	m Machine
	c DockerContainer
	// stack is the Compose project being restarted, of which this is one
	// container; empty for a container restarted alone.
	stack string
	// dependents are the running containers that depend on this one.
	dependents []string
	// restarts is how often Docker had restarted it on its own right after
	// Lanvoy restarted it.
	restarts string
}

func (st *restartContainerStep) Name() string {
	what := "the container " + st.c.Name
	if st.stack != "" {
		what += " of the stack " + st.stack
	}
	name := fmt.Sprintf("Restart %s on %s and check it is still running %s later", what, st.m.HostName, secondsText(defaultServiceSettle))
	if st.c.HealthWait > 0 {
		name += fmt.Sprintf(", and healthy within %s", waitText(min(st.c.HealthWait, maxHealthWait)))
	}
	return name
}

// waitText says a duration in minutes and seconds.
func waitText(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Minute {
		return secondsText(d)
	}
	minutes := int(d / time.Minute)
	text := strconv.Itoa(minutes) + " minute"
	if minutes != 1 {
		text += "s"
	}
	if rest := d % time.Minute; rest > 0 {
		text += " " + secondsText(rest)
	}
	return text
}

// Effects: the container itself stopping is what the engineer chose; the
// containers that depend on it lose what it serves while it restarts, which
// makes the change risky.
func (st *restartContainerStep) Effects() changes.Effects {
	e := changes.Effects{Undoable: true}
	for _, d := range st.dependents {
		e.Stops = append(e.Stops, fmt.Sprintf("what %s gets from %s, which it depends on", d, st.c.Name))
	}
	return e
}

// Done: a restart leaves nothing to tell it by, so a retry restarts again.
func (st *restartContainerStep) Done(context.Context) (bool, error) { return false, nil }

// containerRestartScript restarts the container on its input, as root, then
// prints how often Docker has restarted it on its own since. It holds no
// single quote.
const containerRestartScript = `IFS= read -r name
docker restart "$name" >/dev/null || exit
docker inspect --format "{{.RestartCount}}" "$name"`

func (st *restartContainerStep) Do(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, restartContainerWait)
	defer cancel()
	out, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, containerRestartScript), []byte(st.c.Name+"\n"))
	if err != nil {
		return st.failure(context.WithoutCancel(ctx), fmt.Sprintf("restarting it failed: %v", err))
	}
	st.restarts = strings.TrimSpace(string(out))
	return nil
}

// containerStateScript prints the state of the container on its input, and
// how often Docker restarted it, as root. It holds no single quote.
const containerStateScript = `IFS= read -r name
docker inspect --format "{{json .State}} {{.RestartCount}}" "$name"`

// containerLogScript prints the latest lines of a container's logs, as
// root, from the container and the number of lines on its input. It holds
// no single quote.
const containerLogScript = `IFS= read -r name
IFS= read -r lines
docker logs -n "$lines" --timestamps "$name" 2>&1`

// containerState is a container's state, as docker inspect shows it.
type containerState struct {
	Status    string `json:"Status"`
	ExitCode  int    `json:"ExitCode"`
	OOMKilled bool   `json:"OOMKilled"`
	Health    *struct {
		Status string `json:"Status"`
	} `json:"Health"`
	restarts string
}

// state reads the container's state.
func (st *restartContainerStep) state(ctx context.Context) (containerState, error) {
	out, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, containerStateScript), []byte(st.c.Name+"\n"))
	if err != nil {
		return containerState{}, err
	}
	text := strings.TrimSpace(string(out))
	i := strings.LastIndex(text, " ")
	var state containerState
	if i < 0 || json.Unmarshal([]byte(text[:i]), &state) != nil {
		return containerState{}, fmt.Errorf("docker inspect printed %q", text)
	}
	state.restarts = text[i+1:]
	return state, nil
}

// Check waits, then reads the container: it must run, and Docker must not
// have restarted it on its own since; with a health check, it must turn
// healthy in time.
func (st *restartContainerStep) Check(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(st.s.serviceSettle):
	}
	state, err := st.state(ctx)
	if err != nil {
		return fmt.Errorf("after restarting %s, Lanvoy cannot read it on %s: %w", st.c.Name, st.m.HostName, err)
	}
	if err := st.running(ctx, state); err != nil {
		return err
	}
	if st.c.HealthWait > 0 {
		wait := min(st.c.HealthWait, maxHealthWait)
		deadline := time.Now().Add(wait)
		for state.Health != nil && state.Health.Status != "healthy" {
			switch {
			case state.Health.Status == "unhealthy":
				return st.failure(ctx, "its health check calls it unhealthy after its restart")
			case time.Now().After(deadline):
				return st.failure(ctx, fmt.Sprintf("its health check does not call it healthy within %s of its restart", waitText(wait)))
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(st.s.healthPoll):
			}
			if state, err = st.state(ctx); err != nil {
				return fmt.Errorf("after restarting %s, Lanvoy cannot read it on %s: %w", st.c.Name, st.m.HostName, err)
			}
			if err := st.running(ctx, state); err != nil {
				return err
			}
		}
	}
	st.s.refreshDocker(ctx, st.m)
	return nil
}

// running fails unless the container runs, unrestarted since Lanvoy
// restarted it.
func (st *restartContainerStep) running(ctx context.Context, state containerState) error {
	settle := secondsText(defaultServiceSettle)
	switch {
	case state.Status != "running":
		why := fmt.Sprintf("it is %s (exit code %d) %s after its restart", state.Status, state.ExitCode, settle)
		if state.OOMKilled {
			why += ", killed for want of memory"
		}
		return st.failure(ctx, why)
	case st.restarts != "" && state.restarts != st.restarts:
		return st.failure(ctx, fmt.Sprintf("it stopped and Docker started it again within %s of its restart", settle))
	}
	return nil
}

// failure says why the restart failed, with the container's latest log
// lines, and reads the machine's containers again, so its page and flags
// show the container as it is.
func (st *restartContainerStep) failure(ctx context.Context, why string) error {
	defer st.s.refreshDocker(ctx, st.m)
	text := fmt.Sprintf("the container %s on %s: %s", st.c.Name, st.m.HostName, why)
	out, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, containerLogScript), fmt.Appendf(nil, "%s\n%d\n", st.c.Name, serviceLogLines))
	if err != nil {
		return fmt.Errorf("%s; its logs could not be read: %w", text, err)
	}
	if lines := strings.TrimRight(string(out), "\n"); lines != "" {
		text += "; its latest log lines:\n" + lines
	}
	return errors.New(text)
}

// refreshDocker reads a machine's containers now and records them, with
// their flags, so a change's result shows before the next read.
func (s *Service) refreshDocker(ctx context.Context, m Machine) {
	out, err := s.runAsLanvoy(ctx, m, readDockerShell, nil)
	if err != nil {
		return
	}
	var server string
	var lines []string
	read := false
	for line := range strings.Lines(string(out)) {
		key, value, _ := strings.Cut(strings.TrimRight(line, "\n"), "=")
		switch key {
		case "docker_server":
			server = value
		case "container":
			lines = append(lines, value)
		case "docker_read":
			read = value == "yes"
		}
	}
	if !read {
		return
	}
	docker := parseDocker(server, lines)
	if _, err := s.db.Exec(ctx, "UPDATE live.machines SET docker = $2 WHERE id = $1", m.ID, docker); err != nil {
		return
	}
	s.flagDocker(ctx, m, m.Docker, docker)
	s.notify(m.ID)
}
