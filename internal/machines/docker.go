package machines

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// Docker is what a read found of Docker Engine on a machine, as
// design/features/containers.md describes: its containers, grouped by
// Compose stack. A machine without Docker Engine has none.
type Docker struct {
	// State is running, or stopped when Docker is installed but its daemon
	// does not run.
	State   string `json:"state"`
	Version string `json:"version"`
	// Containers are those that need attention first, then the rest by
	// name; none while the daemon is stopped.
	Containers []DockerContainer `json:"containers"`
}

// The states of Docker's daemon.
const (
	DockerRunning = "running"
	DockerStopped = "stopped"
)

// DockerContainer is a container, as docker inspect shows it.
type DockerContainer struct {
	Name    string `json:"name"`
	ID      string `json:"id"`
	Image   string `json:"image"`
	ImageID string `json:"imageId"`
	// Status is Docker's: created, running, paused, restarting, removing,
	// exited or dead.
	Status    string `json:"status"`
	ExitCode  int    `json:"exitCode"`
	OOMKilled bool   `json:"oomKilled"`
	// Health is its health check's verdict: starting, healthy or
	// unhealthy; empty without a health check.
	Health string `json:"health"`
	// Since is when it entered its status.
	Since        time.Time `json:"since"`
	RestartCount int       `json:"restartCount"`
	// Policy is its restart policy: no, always, unless-stopped or
	// on-failure, with at most MaxRetries tries; 0 for no limit.
	Policy     string `json:"policy"`
	MaxRetries int    `json:"maxRetries"`
	// Project, Service and Folder are its Compose stack, its service in it
	// and the stack's folder, from the labels Compose puts on its
	// containers; empty outside a stack. DependsOn are the services of its
	// stack it depends on.
	Project   string   `json:"project"`
	Service   string   `json:"service"`
	Folder    string   `json:"folder"`
	DependsOn []string `json:"dependsOn"`
	// HealthWait is how long a health check may take to call it healthy
	// after a start: its start period and three checks; 0 without one.
	HealthWait time.Duration `json:"healthWait"`
}

// The states Lanvoy shows a container in, beyond Docker's own.
const (
	// ContainerStoppedByHand is a container whose restart policy restarts
	// it after any exit, yet that has exited: Docker restarts such a
	// container unless someone stopped it.
	ContainerStoppedByHand = "stopped by hand"
	// ContainerStopped is a container without a policy that keeps it
	// running, stopped by a signal, as docker stop stops it.
	ContainerStopped = "stopped"
)

// State is the container's state, as Lanvoy shows it.
func (c DockerContainer) State() string {
	if c.Status == "exited" {
		switch {
		case c.restartsAfterAnyExit():
			return ContainerStoppedByHand
		case c.stoppedBySignal():
			return ContainerStopped
		}
	}
	return c.Status
}

// restartsAfterAnyExit reports a restart policy under which Docker starts the
// container again after any exit, unless someone stopped it: always,
// unless-stopped, and on-failure without a limit.
func (c DockerContainer) restartsAfterAnyExit() bool {
	switch c.Policy {
	case "always", "unless-stopped":
		return true
	case "on-failure":
		return c.MaxRetries == 0
	}
	return false
}

// stoppedBySignal reports a container that exited on the signal docker stop
// sends, or on the kill that follows when it does not stop: 143 or 137,
// unless the kernel killed it for want of memory.
func (c DockerContainer) stoppedBySignal() bool {
	return !c.OOMKilled && (c.ExitCode == 143 || c.ExitCode == 137)
}

// gaveUp reports a container whose on-failure policy Docker used up: it
// exited with an error after its last try.
func (c DockerContainer) gaveUp() bool {
	return c.Status == "exited" && c.Policy == "on-failure" && c.MaxRetries > 0 && c.ExitCode != 0 && c.RestartCount >= c.MaxRetries
}

// flag says how the container is flagged, if it is, and why.
func (c DockerContainer) flag() (flags.Level, string) {
	switch {
	case c.Status == "restarting":
		return flags.ActNow, fmt.Sprintf("keeps stopping (exit code %d), and Docker keeps starting it again (%d restarts)", c.ExitCode, c.RestartCount)
	case c.Status == "dead":
		return flags.ActNow, "is dead: Docker could not stop or remove it"
	case c.OOMKilled && c.Status == "exited":
		return flags.ActNow, "was killed for want of memory"
	case c.Health == "unhealthy" && c.Status == "running":
		return flags.ActNow, "runs, but its health check fails"
	case c.gaveUp():
		return flags.ActNow, fmt.Sprintf("exited with code %d after Docker tried it %d times, as its restart policy allows", c.ExitCode, c.RestartCount)
	case c.Status == "exited" && c.ExitCode != 0 && c.State() == "exited":
		return flags.Attention, fmt.Sprintf("exited with code %d, and nothing starts it again", c.ExitCode)
	}
	return "", ""
}

// Attention reports a container shown first: one that is flagged.
func (c DockerContainer) Attention() bool {
	level, _ := c.flag()
	return level != ""
}

// Restartable reports whether Lanvoy offers to restart it: any container but
// a dead one, or one being removed.
func (c DockerContainer) Restartable() bool {
	return c.Status != "dead" && c.Status != "removing"
}

// DockerContainer returns the container called name, if the read found it.
func (d *Docker) Container(name string) (DockerContainer, bool) {
	if d == nil {
		return DockerContainer{}, false
	}
	i := slices.IndexFunc(d.Containers, func(c DockerContainer) bool { return c.Name == name })
	if i < 0 {
		return DockerContainer{}, false
	}
	return d.Containers[i], true
}

// Stack is a Compose stack, as a read found its containers.
type Stack struct {
	Project string
	Folder  string
	// Containers are in the order Compose starts them: each after those it
	// depends on.
	Containers []DockerContainer
}

// The states of a Compose stack.
const (
	StackRunning       = "running"
	StackPartlyRunning = "partly running"
	StackStopped       = "stopped"
)

// State is running when all its containers run, partly running when some
// do, stopped when none do.
func (s Stack) State() string {
	running := 0
	for _, c := range s.Containers {
		if c.Status == "running" {
			running++
		}
	}
	switch running {
	case len(s.Containers):
		return StackRunning
	case 0:
		return StackStopped
	}
	return StackPartlyRunning
}

// Stacks groups the containers of Compose stacks by project, by name.
func (d *Docker) Stacks() []Stack {
	if d == nil {
		return nil
	}
	byProject := map[string][]DockerContainer{}
	for _, c := range d.Containers {
		if c.Project != "" {
			byProject[c.Project] = append(byProject[c.Project], c)
		}
	}
	stacks := []Stack{}
	for _, project := range slices.Sorted(maps.Keys(byProject)) {
		containers := startOrder(byProject[project])
		stacks = append(stacks, Stack{Project: project, Folder: containers[0].Folder, Containers: containers})
	}
	return stacks
}

// Stack returns the Compose stack called project, if the read found it.
func (d *Docker) Stack(project string) (Stack, bool) {
	for _, s := range d.Stacks() {
		if s.Project == project {
			return s, true
		}
	}
	return Stack{}, false
}

// Alone returns the containers outside any Compose stack, as read.
func (d *Docker) Alone() []DockerContainer {
	if d == nil {
		return nil
	}
	alone := []DockerContainer{}
	for _, c := range d.Containers {
		if c.Project == "" {
			alone = append(alone, c)
		}
	}
	return alone
}

// startOrder orders a stack's containers as Compose starts them: a service
// after those it depends on, services that wait for nothing by name, and a
// service's containers by name. A cycle, which Compose refuses, is broken by
// name.
func startOrder(containers []DockerContainer) []DockerContainer {
	byService := map[string][]DockerContainer{}
	for _, c := range containers {
		byService[c.Service] = append(byService[c.Service], c)
	}
	for _, cs := range byService {
		slices.SortFunc(cs, func(a, b DockerContainer) int { return cmp.Compare(a.Name, b.Name) })
	}
	services := slices.Sorted(maps.Keys(byService))
	placed := map[string]bool{}
	var order []DockerContainer
	for len(placed) < len(services) {
		progressed := false
		for _, svc := range services {
			if placed[svc] {
				continue
			}
			ready := true
			for _, dep := range byService[svc][0].DependsOn {
				if _, ok := byService[dep]; ok && !placed[dep] && dep != svc {
					ready = false
				}
			}
			if ready {
				placed[svc] = true
				order = append(order, byService[svc]...)
				progressed = true
			}
		}
		if !progressed {
			for _, svc := range services {
				if !placed[svc] {
					placed[svc] = true
					order = append(order, byService[svc]...)
					break
				}
			}
		}
	}
	return order
}

// dependents returns the running containers of c's stack that depend on c's
// service, by name.
func (d *Docker) dependents(c DockerContainer) []string {
	if c.Project == "" {
		return []string{}
	}
	names := []string{}
	for _, other := range d.Containers {
		if other.Project == c.Project && other.Name != c.Name && other.Status == "running" && slices.Contains(other.DependsOn, c.Service) {
			names = append(names, other.Name)
		}
	}
	slices.Sort(names)
	return names
}

// containerName is a container's name as Docker forms them, which keeps it
// safe to quote in a script.
var containerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// projectName is a Compose project's name as Compose forms them.
var projectName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// containerFormat is what docker inspect prints of a container, on one line.
// It names fields as Docker's own record does, ID and not Id: a template
// that fails on that record falls back to the raw one, where a field a
// container lacks, such as its health, fails it.
const containerFormat = `{"name":{{json .Name}},"id":{{json .ID}},"created":{{json .Created}},"image":{{json .Config.Image}},"imageId":{{json .Image}},` +
	`"status":{{json .State.Status}},"exitCode":{{json .State.ExitCode}},"oomKilled":{{json .State.OOMKilled}},` +
	`"startedAt":{{json .State.StartedAt}},"finishedAt":{{json .State.FinishedAt}},` +
	`"health":{{with .State.Health}}{{json .Status}}{{else}}""{{end}},"restartCount":{{json .RestartCount}},` +
	`"policy":{{json .HostConfig.RestartPolicy.Name}},"maxRetries":{{json .HostConfig.RestartPolicy.MaximumRetryCount}},` +
	`"labels":{{json .Config.Labels}},"healthcheck":{{json .Config.Healthcheck}}}`

// readDockerShell prints, on a machine with the docker command, what its
// daemon tells of itself, empty when it does not run, then each container
// on a line of its own. A daemon systemd stopped is not asked, since asking
// would start it again through its socket.
const readDockerShell = `if command -v docker >/dev/null 2>&1; then
  if [ "$(id -u)" -eq 0 ]; then as_root=; else as_root="sudo -n"; fi
  server=
  if ! systemctl cat docker.service >/dev/null 2>&1 || systemctl is-active --quiet docker.service; then
    server=$($as_root docker version --format '{{json .Server}}' 2>/dev/null)
  fi
  printf 'docker_server=%s\n' "$server"
  case $server in
    ''|null) ;;
    *) $as_root docker ps -a -q --no-trunc 2>/dev/null | xargs -r $as_root docker inspect --format '` + containerFormat + `' 2>/dev/null | sed 's/^/container=/' ;;
  esac
  printf 'docker_read=yes\n'
fi
`

// dockerServer is what docker version tells of the daemon.
type dockerServer struct {
	Platform struct {
		Name string `json:"Name"`
	} `json:"Platform"`
	Components []struct {
		Name    string `json:"Name"`
		Version string `json:"Version"`
	} `json:"Components"`
}

// inspected is a container, as containerFormat prints it.
type inspected struct {
	Name         string            `json:"name"`
	ID           string            `json:"id"`
	Created      time.Time         `json:"created"`
	Image        string            `json:"image"`
	ImageID      string            `json:"imageId"`
	Status       string            `json:"status"`
	ExitCode     int               `json:"exitCode"`
	OOMKilled    bool              `json:"oomKilled"`
	StartedAt    time.Time         `json:"startedAt"`
	FinishedAt   time.Time         `json:"finishedAt"`
	Health       string            `json:"health"`
	RestartCount int               `json:"restartCount"`
	Policy       string            `json:"policy"`
	MaxRetries   int               `json:"maxRetries"`
	Labels       map[string]string `json:"labels"`
	Healthcheck  *healthcheck      `json:"healthcheck"`
}

// healthcheck is a container's health check, as its image or its maker set
// it: Test NONE turns the image's off.
type healthcheck struct {
	Test        []string      `json:"Test"`
	Interval    time.Duration `json:"Interval"`
	StartPeriod time.Duration `json:"StartPeriod"`
}

// defaultHealthInterval is how often Docker runs a health check that does
// not set its own interval.
const defaultHealthInterval = 30 * time.Second

// parseContainer reads one container line of readDockerShell.
func parseContainer(line string) (DockerContainer, bool) {
	var in inspected
	if err := json.Unmarshal([]byte(line), &in); err != nil {
		return DockerContainer{}, false
	}
	c := DockerContainer{
		Name: strings.TrimPrefix(in.Name, "/"), ID: in.ID, Image: in.Image, ImageID: in.ImageID, Status: in.Status,
		ExitCode: in.ExitCode, OOMKilled: in.OOMKilled, Health: in.Health, RestartCount: in.RestartCount,
		Policy: in.Policy, MaxRetries: in.MaxRetries, DependsOn: []string{},
	}
	if !containerName.MatchString(c.Name) {
		return DockerContainer{}, false
	}
	if c.Policy == "" {
		c.Policy = "no"
	}
	switch c.Status {
	case "running", "paused", "restarting":
		c.Since = in.StartedAt
	case "exited", "dead":
		c.Since = in.FinishedAt
	default:
		c.Since = in.Created
	}
	if project := in.Labels["com.docker.compose.project"]; projectName.MatchString(project) && in.Labels["com.docker.compose.oneoff"] != "True" {
		c.Project, c.Service, c.Folder = project, in.Labels["com.docker.compose.service"], in.Labels["com.docker.compose.project.working_dir"]
		// service:condition:restart, comma-separated.
		for dep := range strings.SplitSeq(in.Labels["com.docker.compose.depends_on"], ",") {
			if name, _, _ := strings.Cut(dep, ":"); name != "" {
				c.DependsOn = append(c.DependsOn, name)
			}
		}
	}
	if h := in.Healthcheck; h != nil && len(h.Test) > 0 && h.Test[0] != "NONE" {
		interval := h.Interval
		if interval == 0 {
			interval = defaultHealthInterval
		}
		c.HealthWait = h.StartPeriod + 3*interval
	}
	return c, true
}

// parseDocker reads what readDockerShell printed: nil unless the daemon is
// Docker Engine's, or does not run. A server that names itself otherwise,
// as Podman's stand-in does, is none of Docker Engine's.
func parseDocker(server string, lines []string) *Docker {
	if server == "" || server == "null" {
		return &Docker{State: DockerStopped, Containers: []DockerContainer{}}
	}
	var s dockerServer
	if err := json.Unmarshal([]byte(server), &s); err != nil || strings.Contains(strings.ToLower(s.Platform.Name), "podman") {
		return nil
	}
	i := slices.IndexFunc(s.Components, func(c struct {
		Name    string `json:"Name"`
		Version string `json:"Version"`
	}) bool {
		return c.Name == "Engine"
	})
	if i < 0 {
		return nil
	}
	d := &Docker{State: DockerRunning, Version: s.Components[i].Version, Containers: []DockerContainer{}}
	for _, line := range lines {
		if c, ok := parseContainer(line); ok {
			d.Containers = append(d.Containers, c)
		}
	}
	slices.SortFunc(d.Containers, func(a, b DockerContainer) int {
		if a.Attention() != b.Attention() {
			if a.Attention() {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return d
}

// containerFlag is the subject of a container's flag on a machine.
func containerFlag(machine int64, name string) string {
	return fmt.Sprintf("container:%d:%s", machine, name)
}

// dockerFlag is the subject of the flag of a machine's stopped daemon.
func dockerFlag(machine int64) string { return fmt.Sprintf("docker:%d", machine) }

// flagDocker flags a machine's containers as the containers feature says,
// and its daemon once it stops; the flags of containers that no longer need
// them, or are gone, clear. before is the machine's Docker as last read,
// which tells how many containers ran when the daemon stops.
func (s *Service) flagDocker(ctx context.Context, m Machine, before, read *Docker) {
	if s.flags == nil {
		return
	}
	current := map[string]bool{}
	switch {
	case read == nil:
	case read.State == DockerStopped:
		subject := dockerFlag(m.ID)
		current[subject] = true
		ran := 0
		if before != nil {
			for _, c := range before.Containers {
				if c.Status == "running" || c.Status == "restarting" {
					ran++
				}
			}
		}
		what := "none of its containers run"
		switch {
		case ran == 1:
			what = "the container that ran at the last read no longer runs"
		case ran > 1:
			what = fmt.Sprintf("the %d containers that ran at the last read no longer run", ran)
		}
		_ = s.flags.Raise(ctx, subject, flags.ActNow, fmt.Sprintf("Docker's daemon on %s does not run, so %s. Start docker.service, or remove Docker if it is no longer needed.", m.HostName, what))
	default:
		for _, c := range read.Containers {
			level, why := c.flag()
			if level == "" {
				continue
			}
			subject := containerFlag(m.ID, c.Name)
			current[subject] = true
			_ = s.flags.Raise(ctx, subject, level, fmt.Sprintf("The container %s on %s %s. Restart it, or remove it if it is no longer needed.", c.Name, m.HostName, why))
		}
	}
	s.clearDockerFlags(ctx, m.ID, current)
}

// clearDockerFlags clears a machine's Docker flags but those kept, as when a
// machine is wiped or gone, with none kept.
func (s *Service) clearDockerFlags(ctx context.Context, machine int64, kept map[string]bool) {
	if s.flags == nil {
		return
	}
	rows, err := s.db.Query(ctx, "SELECT subject FROM live.flags WHERE subject LIKE $1 OR subject = $2",
		fmt.Sprintf("container:%d:%%", machine), dockerFlag(machine))
	if err != nil {
		return
	}
	subjects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, subject := range subjects {
		if !kept[subject] {
			_ = s.flags.Clear(ctx, subject)
		}
	}
}
