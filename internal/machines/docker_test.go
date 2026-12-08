package machines

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// pretendDocker is Docker Engine on a pretend machine: its daemon, running
// or stopped, and its containers, by name.
type pretendDocker struct {
	stopped    bool
	containers map[string]*pretendContainer
	// restarted are the containers Lanvoy restarted, in turn.
	restarted []string
}

// pretendContainer is a container, as docker inspect shows it, with its
// logs and how it takes a restart.
type pretendContainer struct {
	inspected
	logs      []string
	followers []chan string
	// failRestart is what it logs when it exits at once after a restart,
	// with code 1; empty when it keeps running. crashes: restarted, it
	// dies, and Docker starts it again. healthyAfter is how many reads of
	// its state its health check takes to call it healthy after a restart;
	// sickAfter, its health check fails after a restart.
	failRestart  string
	crashes      bool
	healthyAfter int
	sickAfter    bool
}

// ctr is a pretend container of image in status, started at 09:00, with no
// restart policy.
func ctr(name, status string) *pretendContainer {
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	c := &pretendContainer{inspected: inspected{
		Name: "/" + name, ID: fmt.Sprintf("%064x", len(name)), Created: at, Image: "lanvoy-lab/busybox:1", ImageID: "sha256:75db9ca6fd5a81e4",
		Status: status, StartedAt: at, Policy: "no", Labels: map[string]string{},
	}}
	if status == "exited" {
		c.FinishedAt = at.Add(time.Hour)
	}
	return c
}

// inStack puts the container in a Compose stack, as its service, depending
// on others.
func (c *pretendContainer) inStack(project, service string, dependsOn ...string) *pretendContainer {
	c.Labels["com.docker.compose.project"] = project
	c.Labels["com.docker.compose.service"] = service
	c.Labels["com.docker.compose.project.working_dir"] = "/srv/" + project
	var deps []string
	for _, d := range dependsOn {
		deps = append(deps, d+":service_started:false")
	}
	if len(deps) > 0 {
		c.Labels["com.docker.compose.depends_on"] = strings.Join(deps, ",")
	}
	return c
}

// policy sets its restart policy.
func (c *pretendContainer) policy(name string, maxRetries int) *pretendContainer {
	c.Policy, c.MaxRetries = name, maxRetries
	return c
}

// withHealth gives it a health check run every interval, in its verdict.
func (c *pretendContainer) withHealth(interval time.Duration, verdict string) *pretendContainer {
	c.Healthcheck = &healthcheck{Test: []string{"CMD", "true"}, Interval: interval}
	c.Health = verdict
	return c
}

// exited has it exited with code.
func (c *pretendContainer) exited(code int) *pretendContainer {
	c.Status, c.ExitCode = "exited", code
	return c
}

// withDocker gives the pretend machine Docker Engine, running, with its
// containers.
func (p *pretendMachine) withDocker(containers ...*pretendContainer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.docker = &pretendDocker{containers: map[string]*pretendContainer{}}
	for _, c := range containers {
		p.docker.containers[strings.TrimPrefix(c.Name, "/")] = c
	}
}

// changeDocker changes the pretend machine's Docker, as the machine would.
func (p *pretendMachine) changeDocker(change func(d *pretendDocker)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(p.docker)
}

// logLine adds a line to a container's logs, and sends it to its readings.
// The caller holds p.mu.
func (c *pretendContainer) logLine(line string) {
	line = "2026-11-25T09:00:00.000000000Z " + line
	c.logs = append(c.logs, line)
	for _, ch := range c.followers {
		ch <- line
	}
}

// dockerOutput prints what readDockerShell prints; nothing on a machine
// without Docker.
func (p *pretendMachine) dockerOutput() []byte {
	d := p.docker
	if d == nil {
		return nil
	}
	if d.stopped {
		return []byte("docker_server=\ndocker_read=yes\n")
	}
	out := []byte(`docker_server={"Platform":{"Name":""},"Components":[{"Name":"Engine","Version":"26.1.5+dfsg1"},{"Name":"containerd","Version":"1.7.24~ds1"}]}` + "\n")
	for _, name := range slices.Sorted(maps.Keys(d.containers)) {
		line, _ := json.Marshal(d.containers[name].inspected)
		out = fmt.Appendf(out, "container=%s\n", line)
	}
	return append(out, "docker_read=yes\n"...)
}

// dockerRun answers the scripts of Docker containers. The caller holds p.mu.
func (p *pretendMachine) dockerRun(privileged bool, script string, stdin []byte) ([]byte, bool, error) {
	input := strings.Split(strings.TrimRight(string(stdin), "\n"), "\n")
	switch script {
	case readDockerShell:
		return p.dockerOutput(), true, nil
	case asRoot(AccountName, containerRestartScript), asRoot(AccountName, containerStateScript), asRoot(AccountName, containerLogScript):
	default:
		return nil, false, nil
	}
	if !privileged {
		return nil, true, errors.New("exit status 1: sudo: a password is required")
	}
	c, ok := p.docker.containers[input[0]]
	if !ok {
		return nil, true, fmt.Errorf("exit status 1: Error response from daemon: No such container: %s", input[0])
	}
	switch script {
	case asRoot(AccountName, containerRestartScript):
		p.docker.restarted = append(p.docker.restarted, input[0])
		out := fmt.Appendf(nil, "%d\n", c.RestartCount)
		c.Status, c.ExitCode, c.StartedAt = "running", 0, time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
		c.logLine("started")
		switch {
		case c.failRestart != "":
			c.logLine(c.failRestart)
			c.Status, c.ExitCode = "exited", 1
		case c.crashes:
			c.logLine("Segmentation fault")
			c.RestartCount++
		}
		if c.Healthcheck != nil {
			c.Health = "starting"
			if c.sickAfter {
				c.Health = "unhealthy"
			}
		}
		return out, true, nil
	case asRoot(AccountName, containerStateScript):
		if c.Health == "starting" {
			if c.healthyAfter <= 0 {
				c.Health = "healthy"
			}
			c.healthyAfter--
		}
		health := "null"
		if c.Healthcheck != nil {
			health = fmt.Sprintf(`{"Status":%q}`, c.Health)
		}
		return fmt.Appendf(nil, `{"Status":%q,"ExitCode":%d,"OOMKilled":%t,"Health":%s} %d`+"\n", c.Status, c.ExitCode, c.OOMKilled, health, c.RestartCount), true, nil
	default:
		n, _ := strconv.Atoi(input[len(input)-1])
		var out []byte
		for _, line := range c.logs[max(0, len(c.logs)-n):] {
			out = fmt.Appendf(out, "%s\n", line)
		}
		return out, true, nil
	}
}

// containerFollowPattern finds the number of lines and the container in
// containerLogsScript.
var containerFollowPattern = regexp.MustCompile(`docker logs -n (\d+) -f --timestamps '([^']+)'`)

// followContainer follows a container's logs, as containerLogsScript does.
func (p *pretendMachine) followContainer(lines, name string) (io.ReadCloser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.docker.containers[name]
	if !ok {
		return nil, fmt.Errorf("the pretend machine has no container %s", name)
	}
	n, _ := strconv.Atoi(lines)
	ch := make(chan string, 1000)
	for _, line := range c.logs[max(0, len(c.logs)-n):] {
		ch <- line
	}
	c.followers = append(c.followers, ch)
	r, w := io.Pipe()
	go func() {
		for line := range ch {
			if _, err := w.Write([]byte(line + "\n")); err != nil {
				for range ch {
				}
				return
			}
		}
		_ = w.Close()
	}()
	return &pretendContainerFollow{PipeReader: r, p: p, c: c, ch: ch}, nil
}

// pretendContainerFollow is a reading of a pretend container's logs.
type pretendContainerFollow struct {
	*io.PipeReader
	p    *pretendMachine
	c    *pretendContainer
	ch   chan string
	once sync.Once
}

func (f *pretendContainerFollow) Close() error {
	f.once.Do(func() {
		f.p.mu.Lock()
		f.c.followers = slices.DeleteFunc(f.c.followers, func(c chan string) bool { return c == f.ch })
		close(f.ch)
		f.p.mu.Unlock()
		_ = f.PipeReader.Close()
	})
	return nil
}

// dockerRead parses a read of Docker kept in testdata.
func dockerRead(t *testing.T, name string) *Docker {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var server string
	var lines []string
	for line := range strings.Lines(string(data)) {
		key, value, _ := strings.Cut(strings.TrimRight(line, "\n"), "=")
		switch key {
		case "docker_server":
			server = value
		case "container":
			lines = append(lines, value)
		}
	}
	return parseDocker(server, lines)
}

func containerNames(cs []DockerContainer) []string {
	names := []string{}
	for _, c := range cs {
		names = append(names, c.Name)
	}
	return names
}

func TestTheDockerReadFindsContainersAndStacks(t *testing.T) {
	t.Parallel()
	// Read on lab-1, Debian 13 with Debian's Docker: a stack of two, its
	// web depending on its db, and containers in every state.
	d := dockerRead(t, "docker-lab-1.txt")
	if d == nil || d.State != DockerRunning || d.Version != "26.1.5+dfsg1" {
		t.Fatalf("lab-1's Docker: %+v", d)
	}
	// Those flagged first, then by name.
	want := []string{"crash", "limited", "once", "sick", "byhand", "done", "lone", "made", "paused", "shop-db-1", "shop-web-1"}
	if got := containerNames(d.Containers); !slices.Equal(got, want) {
		t.Errorf("the containers: %q", got)
	}
	states := map[string]string{
		"crash": "restarting", "limited": "exited", "once": "exited", "sick": "running", "byhand": ContainerStoppedByHand,
		"done": "exited", "lone": "running", "made": "created", "paused": "paused", "shop-db-1": "running",
	}
	for name, state := range states {
		if c, _ := d.Container(name); c.State() != state {
			t.Errorf("%s is %s, want %s: %+v", name, c.State(), state, c)
		}
	}
	levels := map[string]flags.Level{"crash": flags.ActNow, "limited": flags.ActNow, "sick": flags.ActNow, "once": flags.Attention}
	for _, c := range d.Containers {
		if level, why := c.flag(); level != levels[c.Name] {
			t.Errorf("%s is flagged %q (%s), want %q", c.Name, level, why, levels[c.Name])
		}
	}
	if c, _ := d.Container("sick"); c.Health != "unhealthy" || c.Policy != "always" {
		t.Errorf("sick: %+v", c)
	}

	stacks := d.Stacks()
	if len(stacks) != 1 || stacks[0].Project != "shop" || !strings.HasSuffix(stacks[0].Folder, "/stack") || stacks[0].State() != StackRunning ||
		!slices.Equal(containerNames(stacks[0].Containers), []string{"shop-db-1", "shop-web-1"}) {
		t.Fatalf("the stacks: %+v", stacks)
	}
	db, web := stacks[0].Containers[0], stacks[0].Containers[1]
	if db.Service != "db" || db.Health != "healthy" || db.HealthWait != 15*time.Second || len(db.DependsOn) != 0 {
		t.Errorf("the stack's db: %+v", db)
	}
	if web.Service != "web" || !slices.Equal(web.DependsOn, []string{"db"}) || web.HealthWait != 0 || web.Image != "lanvoy-lab/busybox:1" {
		t.Errorf("the stack's web: %+v", web)
	}
	if got := d.dependents(db); !slices.Equal(got, []string{"shop-web-1"}) {
		t.Errorf("db's dependents: %q", got)
	}
	if alone := containerNames(d.Alone()); len(alone) != 9 || slices.Contains(alone, "shop-db-1") {
		t.Errorf("the containers alone: %q", alone)
	}
}

func TestAContainersStateTellsAStopFromAFailure(t *testing.T) {
	t.Parallel()
	cases := []struct {
		c     *pretendContainer
		state string
		level flags.Level
	}{
		// Docker restarts these after any exit, unless someone stopped them.
		{ctr("a", "running").policy("always", 0).exited(137), ContainerStoppedByHand, ""},
		{ctr("b", "running").policy("unless-stopped", 0).exited(0), ContainerStoppedByHand, ""},
		{ctr("c", "running").policy("on-failure", 0).exited(1), ContainerStoppedByHand, ""},
		// Without such a policy, docker stop's signal is a stop.
		{ctr("d", "running").exited(143), ContainerStopped, ""},
		{ctr("e", "running").exited(137), ContainerStopped, ""},
		// Killed for want of memory is a failure, whatever the code.
		{func() *pretendContainer { c := ctr("f", "running").exited(137); c.OOMKilled = true; return c }(), "exited", flags.ActNow},
		{ctr("g", "running").exited(1), "exited", flags.Attention},
		{ctr("h", "running").exited(0), "exited", ""},
		// An on-failure limit used up is a failure; under it, Docker is
		// still trying.
		{func() *pretendContainer {
			c := ctr("i", "running").policy("on-failure", 3).exited(2)
			c.RestartCount = 3
			return c
		}(), "exited", flags.ActNow},
		{ctr("j", "created"), "created", ""},
		{ctr("k", "dead"), "dead", flags.ActNow},
		{ctr("l", "running").withHealth(time.Second, "starting"), "running", ""},
	}
	for _, c := range cases {
		line, _ := json.Marshal(c.c.inspected)
		got, ok := parseContainer(string(line))
		if !ok {
			t.Fatalf("%s is not read", c.c.Name)
		}
		if level, why := got.flag(); got.State() != c.state || level != c.level {
			t.Errorf("%s: %s, flagged %q (%s); want %s, %q", got.Name, got.State(), level, why, c.state, c.level)
		}
	}
}

func TestOnlyDockerEngineCounts(t *testing.T) {
	t.Parallel()
	if d := parseDocker(`{"Platform":{"Name":"Docker Engine - Community"},"Components":[{"Name":"Engine","Version":"29.1.0"}]}`, nil); d == nil || d.Version != "29.1.0" {
		t.Errorf("Docker's own packages: %+v", d)
	}
	// Podman's stand-in answers the docker command too.
	podman := `{"Platform":{"Name":"linux/amd64/fedora-41"},"Components":[{"Name":"Podman Engine","Version":"5.4.0"}]}`
	if d := parseDocker(podman, nil); d != nil {
		t.Errorf("Podman counts as Docker Engine: %+v", d)
	}
	if d := parseDocker(`{"Platform":{"Name":"Podman Engine"},"Components":[{"Name":"Engine","Version":"5.4.0"}]}`, nil); d != nil {
		t.Errorf("a server naming itself Podman counts: %+v", d)
	}
	if d := parseDocker("", nil); d == nil || d.State != DockerStopped || len(d.Containers) != 0 {
		t.Errorf("a stopped daemon: %+v", d)
	}
}

func TestStacksStartInComposeOrder(t *testing.T) {
	t.Parallel()
	// web needs api and cache; api needs db; worker needs nothing; two
	// containers of api.
	var lines []string
	for _, c := range []*pretendContainer{
		ctr("shop-web-1", "running").inStack("shop", "web", "api", "cache"),
		ctr("shop-api-2", "running").inStack("shop", "api", "db"),
		ctr("shop-api-1", "running").inStack("shop", "api", "db"),
		ctr("shop-cache-1", "exited").inStack("shop", "cache"),
		ctr("shop-db-1", "running").inStack("shop", "db"),
		ctr("shop-worker-1", "running").inStack("shop", "worker"),
		// A one-off run of a service, as docker compose run makes, is none
		// of the stack's own containers.
		func() *pretendContainer {
			c := ctr("shop-web-run-1a2b", "running").inStack("shop", "web", "api", "cache")
			c.Labels["com.docker.compose.oneoff"] = "True"
			return c
		}(),
	} {
		line, _ := json.Marshal(c.inspected)
		lines = append(lines, string(line))
	}
	d := parseDocker(`{"Components":[{"Name":"Engine","Version":"26.1.5"}]}`, lines)
	s, ok := d.Stack("shop")
	want := []string{"shop-cache-1", "shop-db-1", "shop-worker-1", "shop-api-1", "shop-api-2", "shop-web-1"}
	if !ok || !slices.Equal(containerNames(s.Containers), want) {
		t.Errorf("the start order: %q", containerNames(s.Containers))
	}
	if s.State() != StackPartlyRunning || s.Folder != "/srv/shop" {
		t.Errorf("the stack: %s %s", s.State(), s.Folder)
	}
}

func TestTheDockerScriptReadsWhatDockerShows(t *testing.T) {
	t.Parallel()
	fake, err := filepath.Abs("testdata/fake-docker")
	if err != nil {
		t.Fatal(err)
	}
	// What the script needs besides the stand-ins, so that the docker
	// command on the computer running the test stays out of reach.
	tools := t.TempDir()
	for _, tool := range []string{"sh", "id", "xargs", "sed", "cat"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(tools, tool)); err != nil {
			t.Fatal(err)
		}
	}
	run := func(daemon string, withDocker bool) (string, bool) {
		t.Helper()
		asked := filepath.Join(t.TempDir(), "asked")
		path := filepath.Join(fake, "no-docker") + ":" + tools
		if withDocker {
			path = fake + ":" + tools
		}
		cmd := exec.CommandContext(t.Context(), filepath.Join(tools, "sh"), "-c", readDockerShell)
		cmd.Env = []string{"PATH=" + path, "FAKE_DOCKER=" + daemon, "FAKE_DOCKER_ASKED=" + asked}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("the script: %v %s", err, out)
		}
		_, statErr := os.Stat(asked)
		return string(out), statErr == nil
	}

	// Without the docker command, nothing.
	if out, _ := run("running", false); out != "" {
		t.Errorf("without Docker the script printed %q", out)
	}
	// Running: the server, then each container, inspected with a template
	// Docker's own record answers.
	out, _ := run("running", true)
	want := `docker_server={"Platform":{"Name":""},"Components":[{"Name":"Engine","Version":"26.1.5+dfsg1"}]}` + "\n" +
		`container={"name":"/lone","status":"running"}` + "\n" +
		`container={"name":"/shop-db-1","status":"running"}` + "\n" +
		"docker_read=yes\n"
	if out != want {
		t.Errorf("the script printed:\n%s\nwant:\n%s", out, want)
	}
	// Stopped by systemd: Docker is not asked, which would start it again
	// through its socket.
	out, asked := run("stopped", true)
	if out != "docker_server=\ndocker_read=yes\n" || asked {
		t.Errorf("with the daemon stopped the script printed %q, and asked Docker: %t", out, asked)
	}
}

// dockerFixture is lab-1, adopted, running Docker with a stack and
// containers in every state, flagged.
func dockerFixture(t *testing.T) (*fixture, Machine) {
	t.Helper()
	f := newFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	f.machines.serviceSettle = 10 * time.Millisecond
	f.machines.healthPoll = time.Millisecond
	f.lab1.withDocker(
		ctr("shop-db-1", "running").inStack("shop", "db").policy("unless-stopped", 0).withHealth(5*time.Second, "healthy"),
		ctr("shop-web-1", "running").inStack("shop", "web", "db").policy("always", 0),
		ctr("lone", "running").policy("unless-stopped", 0),
		func() *pretendContainer {
			c := ctr("crash", "restarting").policy("always", 0)
			c.ExitCode, c.RestartCount = 3, 8
			return c
		}(),
		ctr("once", "running").exited(2),
		ctr("byhand", "running").policy("always", 0).exited(137),
		ctr("done", "running").exited(0),
		ctr("sick", "running").policy("always", 0).withHealth(2*time.Second, "unhealthy"),
		ctr("gone", "dead"),
	)
	lab1, _ := f.adopted(t)
	// Connecting reads them already.
	if d := f.machine(t, lab1.ID).Docker; d == nil || len(d.Containers) == 0 {
		t.Fatalf("lab-1's Docker after connecting: %+v", d)
	}
	f.observeOnce(t)
	return f, f.machine(t, lab1.ID)
}

func TestAMachinesContainersAreReadAndFlagged(t *testing.T) {
	t.Parallel()
	f, lab1 := dockerFixture(t)
	if lab1.Docker == nil || lab1.Docker.State != DockerRunning || len(lab1.Docker.Containers) != 9 {
		t.Fatalf("lab-1's Docker: %+v", lab1.Docker)
	}
	flagged := map[string]struct {
		level   flags.Level
		message string
	}{
		"crash": {flags.ActNow, "The container crash on lab-1 keeps stopping (exit code 3), and Docker keeps starting it again (8 restarts). " +
			"Restart it, or remove it if it is no longer needed."},
		"sick": {flags.ActNow, "The container sick on lab-1 runs, but its health check fails. Restart it, or remove it if it is no longer needed."},
		"gone": {flags.ActNow, "The container gone on lab-1 is dead: Docker could not stop or remove it. Restart it, or remove it if it is no longer needed."},
		"once": {flags.Attention, "The container once on lab-1 exited with code 2, and nothing starts it again. Restart it, or remove it if it is no longer needed."},
	}
	for name, w := range flagged {
		if level, message := f.flag(t, containerFlag(lab1.ID, name)); level != w.level || message != w.message {
			t.Errorf("%s's flag: %s %q", name, level, message)
		}
	}
	for _, name := range []string{"shop-db-1", "shop-web-1", "lone", "byhand", "done"} {
		if level, message := f.flag(t, containerFlag(lab1.ID, name)); level != "" {
			t.Errorf("%s is flagged: %q", name, message)
		}
	}
	// A machine without Docker shows none.
	if plain := newFixture(t).connected(t); plain.Docker != nil {
		t.Errorf("a machine without Docker: %+v", plain.Docker)
	}

	// A container removed takes its flag; one that runs again clears it.
	f.lab1.changeDocker(func(d *pretendDocker) {
		delete(d.containers, "once")
		d.containers["crash"].Status = "running"
	})
	f.observeOnce(t)
	for _, name := range []string{"once", "crash"} {
		if level, message := f.flag(t, containerFlag(lab1.ID, name)); level != "" {
			t.Errorf("%s stays flagged: %q", name, message)
		}
	}

	// The daemon stopped: its flag says how many containers ran, and the
	// containers' own flags clear, until it starts again.
	f.lab1.changeDocker(func(d *pretendDocker) { d.stopped = true })
	f.observeOnce(t)
	if level, message := f.flag(t, dockerFlag(lab1.ID)); level != flags.ActNow ||
		message != "Docker's daemon on lab-1 does not run, so the 5 containers that ran at the last read no longer run. "+
			"Start docker.service, or remove Docker if it is no longer needed." {
		t.Errorf("the daemon's flag: %s %q", level, message)
	}
	if d := f.machine(t, lab1.ID).Docker; d == nil || d.State != DockerStopped || len(d.Containers) != 0 {
		t.Errorf("lab-1's Docker stopped: %+v", d)
	}
	if level, _ := f.flag(t, containerFlag(lab1.ID, "sick")); level != "" {
		t.Error("a container stays flagged while the daemon is stopped")
	}
	f.lab1.changeDocker(func(d *pretendDocker) { d.stopped = false })
	f.observeOnce(t)
	if level, _ := f.flag(t, dockerFlag(lab1.ID)); level != "" {
		t.Error("the daemon stays flagged once it runs")
	}
	if level, _ := f.flag(t, containerFlag(lab1.ID, "sick")); level != flags.ActNow {
		t.Error("sick is not flagged again once the daemon runs")
	}
}

func TestRestartingAContainerChecksItIsStillRunning(t *testing.T) {
	t.Parallel()
	f, lab1 := dockerFixture(t)
	ctx := t.Context()

	// A container stopped by hand starts again; no other depends on it.
	params, err := f.machines.RestartContainerParametersFor(ctx, lab1.ID, "byhand")
	if err != nil || len(params.Dependents) != 0 {
		t.Fatalf("the parameters: %+v %v", params, err)
	}
	p, report := f.previewAndRun(t, RestartContainerKind, params)
	if names := stepNames(p.Steps); len(p.ApprovalReasons) != 0 || len(names) != 1 ||
		names[0] != "Restart the container byhand on lab-1 and check it is still running 5 seconds later" {
		t.Errorf("the preview: %q, approval %q", names, p.ApprovalReasons)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the restart: %+v", report.Steps)
	}
	// Its result shows at once.
	if c, _ := f.machine(t, lab1.ID).Docker.Container("byhand"); c.State() != "running" {
		t.Errorf("byhand after its restart: %+v", c)
	}

	// The stack's db: its web depends on it, which makes it risky; its
	// health check must call it healthy, which takes a few reads.
	f.lab1.changeDocker(func(d *pretendDocker) { d.containers["shop-db-1"].healthyAfter = 3 })
	params, err = f.machines.RestartContainerParametersFor(ctx, lab1.ID, "shop-db-1")
	if err != nil || !slices.Equal(params.Dependents, []string{"shop-web-1"}) {
		t.Fatalf("the db's parameters: %+v %v", params, err)
	}
	p, err = f.engine.Preview(ctx, f.grace, RestartContainerKind, params)
	if err != nil {
		t.Fatal(err)
	}
	if names := stepNames(p.Steps); len(names) != 1 ||
		names[0] != "Restart the container shop-db-1 on lab-1 and check it is still running 5 seconds later, and healthy within 15 seconds" ||
		!slices.Equal(p.Steps[0].Effects.Stops, []string{"what shop-web-1 gets from shop-db-1, which it depends on"}) || len(p.ApprovalReasons) == 0 {
		t.Errorf("the db's preview: %q, stops %q, approval %q", names, p.Steps[0].Effects.Stops, p.ApprovalReasons)
	}
	if report := f.approveAndStart(t, p); report.State != changes.Succeeded {
		t.Errorf("the db's restart: %+v", report.Steps)
	}

	// Its flag clears once it runs.
	if report := f.restartContainer(t, lab1.ID, "crash"); report.State != changes.Succeeded {
		t.Errorf("crash's restart: %+v", report.Steps)
	}
	if level, _ := f.flag(t, containerFlag(lab1.ID, "crash")); level != "" {
		t.Error("crash stays flagged")
	}

	// A dead container, and one the read did not find, offer no restart.
	for name, refusal := range map[string]string{
		"gone":  "the container gone on lab-1 is dead, which Docker cannot restart; remove it on the machine",
		"nginx": "lab-1 has no container nginx among those Lanvoy read last",
	} {
		if _, err := f.machines.RestartContainerParametersFor(ctx, lab1.ID, name); err == nil || err.Error() != refusal {
			t.Errorf("restarting %s: %v", name, err)
		}
	}
}

// restartContainer previews restarting a container and runs it.
func (f *fixture) restartContainer(t *testing.T, machine int64, name string) changes.Report {
	t.Helper()
	params, err := f.machines.RestartContainerParametersFor(t.Context(), machine, name)
	if err != nil {
		t.Fatal(err)
	}
	_, report := f.previewAndRun(t, RestartContainerKind, params)
	return report
}

func TestAContainerThatDoesNotComeBackFailsWithItsLatestLogLines(t *testing.T) {
	t.Parallel()
	f, lab1 := dockerFixture(t)
	f.lab1.changeDocker(func(d *pretendDocker) {
		c := d.containers["lone"]
		for i := range 30 {
			c.logLine(fmt.Sprintf("line %d", i))
		}
		c.crashes = true
	})
	report := f.restartContainer(t, lab1.ID, "lone")
	reason := report.Steps[0].Reason
	if report.State != changes.Failed ||
		!strings.Contains(reason, "the container lone on lab-1: it stopped and Docker started it again within 5 seconds of its restart; its latest log lines:\n") ||
		!strings.HasSuffix(reason, "Z Segmentation fault") || strings.Count(reason, "\n") != serviceLogLines || strings.Contains(reason, "line 11\n") {
		t.Errorf("a container that crashes: %s %q", report.State, reason)
	}

	// One that exits at once fails with its exit code and what it logged,
	// which its flag then shows, until a retry restarts it.
	f.lab1.changeDocker(func(d *pretendDocker) {
		d.containers["once"].failRestart = "error: the configuration file is missing"
	})
	report = f.restartContainer(t, lab1.ID, "once")
	reason = report.Steps[0].Reason
	if report.State != changes.Failed || !strings.Contains(reason, "the container once on lab-1: it is exited (exit code 1) 5 seconds after its restart; its latest log lines:\n") ||
		!strings.HasSuffix(reason, "error: the configuration file is missing") {
		t.Errorf("a container that exits: %s %q", report.State, reason)
	}
	if level, message := f.flag(t, containerFlag(lab1.ID, "once")); level != flags.Attention || !strings.Contains(message, "exited with code 1") {
		t.Errorf("once's flag: %s %q", level, message)
	}
	f.lab1.changeDocker(func(d *pretendDocker) { d.containers["once"].failRestart = "" })
	retried, err := f.engine.Retry(t.Context(), report.ChangeID, f.grace)
	if err != nil || retried.State != changes.Succeeded {
		t.Fatalf("the retry: %v %+v", err, retried.Steps)
	}

	// A health check that fails after the restart fails the step.
	f.lab1.changeDocker(func(d *pretendDocker) { d.containers["sick"].sickAfter = true })
	report = f.restartContainer(t, lab1.ID, "sick")
	if reason := report.Steps[0].Reason; report.State != changes.Failed ||
		!strings.Contains(reason, "the container sick on lab-1: its health check calls it unhealthy after its restart") {
		t.Errorf("a container whose health check fails: %s %q", report.State, reason)
	}
}

func TestRestartingAStackGoesInComposeOrderAndStopsAtAFailure(t *testing.T) {
	t.Parallel()
	f, lab1 := dockerFixture(t)
	ctx := t.Context()
	params, err := f.machines.RestartStackParametersFor(ctx, lab1.ID, "shop")
	if err != nil || !slices.Equal(params.Containers, []string{"shop-db-1", "shop-web-1"}) {
		t.Fatalf("the parameters: %+v %v", params, err)
	}
	p, report := f.previewAndRun(t, RestartStackKind, params)
	want := []string{
		"Restart the container shop-db-1 of the stack shop on lab-1 and check it is still running 5 seconds later, and healthy within 15 seconds",
		"Restart the container shop-web-1 of the stack shop on lab-1 and check it is still running 5 seconds later",
	}
	if names := stepNames(p.Steps); !slices.Equal(names, want) || len(p.ApprovalReasons) != 0 {
		t.Errorf("the preview: %q, approval %q", names, p.ApprovalReasons)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the restart: %+v", report.Steps)
	}
	f.lab1.mu.Lock()
	restarted := slices.Clone(f.lab1.docker.restarted)
	f.lab1.mu.Unlock()
	if !slices.Equal(restarted, []string{"shop-db-1", "shop-web-1"}) {
		t.Errorf("restarted, in turn: %q", restarted)
	}

	// The db does not come back: its web is not restarted.
	f.lab1.changeDocker(func(d *pretendDocker) {
		d.restarted = nil
		d.containers["shop-db-1"].failRestart = "FATAL: could not open the data folder"
	})
	_, report = f.previewAndRun(t, RestartStackKind, params)
	f.lab1.mu.Lock()
	restarted = slices.Clone(f.lab1.docker.restarted)
	f.lab1.mu.Unlock()
	if report.State != changes.Failed || report.Steps[1].Result != changes.NotRun || !slices.Equal(restarted, []string{"shop-db-1"}) ||
		!strings.HasSuffix(report.Steps[0].Reason, "FATAL: could not open the data folder") {
		t.Errorf("a stack whose db fails: %s %+v, restarted %q", report.State, report.Steps, restarted)
	}

	if _, err := f.machines.RestartStackParametersFor(ctx, lab1.ID, "blog"); err == nil || err.Error() != "lab-1 has no Compose stack blog among those Lanvoy read last" {
		t.Errorf("an unknown stack: %v", err)
	}
}

func TestAContainersNameTakesNoCommand(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, name := range []string{"shop-web-1", "lone", "a.b_c"} {
		if _, err := f.machines.restartContainerAction(fmt.Appendf(nil, `{"machine": 1, "container": %q}`, name)); err != nil {
			t.Errorf("the container %s: %v", name, err)
		}
	}
	for _, name := range []string{"a'; reboot; '", "x $(reboot)", "-rf", "/lone", ""} {
		if _, err := f.machines.restartContainerAction(fmt.Appendf(nil, `{"machine": 1, "container": %q}`, name)); err == nil {
			t.Errorf("the container %q is taken", name)
		}
		if _, err := f.machines.restartStackAction(fmt.Appendf(nil, `{"machine": 1, "project": "shop", "containers": [%q]}`, name)); err == nil {
			t.Errorf("the stack's container %q is taken", name)
		}
		line, _ := json.Marshal(ctr("x", "running").inspected)
		if _, ok := parseContainer(strings.Replace(string(line), `"/x"`, strconv.Quote("/"+name), 1)); ok && name != "/lone" {
			t.Errorf("a read of the container %q is kept", name)
		}
	}
	if _, err := f.machines.restartStackAction([]byte(`{"machine": 1, "project": "Shop; reboot", "containers": ["a"]}`)); err == nil {
		t.Error("a project's name with a command is taken")
	}
}

func TestAContainersLogsAreFollowed(t *testing.T) {
	t.Parallel()
	f, lab1 := dockerFixture(t)
	f.lab1.changeDocker(func(d *pretendDocker) {
		for i := range 250 {
			d.containers["shop-web-1"].logLine(fmt.Sprintf("line %d", i))
		}
	})
	stream, err := f.machines.Logs(t.Context(), lab1.ID, Workload{Kind: WorkloadContainer, Name: "shop-web-1"})
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stream)
	var first []string
	for len(first) < LogLines && lines.Scan() {
		first = append(first, lines.Text())
	}
	if len(first) != LogLines || !strings.HasSuffix(first[0], "line 50") || !strings.HasSuffix(first[LogLines-1], "line 249") {
		t.Fatalf("the latest lines: %d, from %q to %q", len(first), first[0], first[len(first)-1])
	}
	f.lab1.changeDocker(func(d *pretendDocker) { d.containers["shop-web-1"].logLine("GET /cart 200") })
	if !lines.Scan() || !strings.HasSuffix(lines.Text(), "GET /cart 200") {
		t.Errorf("the new line: %q", lines.Text())
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	f.lab1.mu.Lock()
	open := len(f.lab1.docker.containers["shop-web-1"].followers)
	f.lab1.mu.Unlock()
	if open != 0 {
		t.Errorf("%d readings stay open after closing", open)
	}
	for _, name := range []string{"nginx", "x'; reboot; '"} {
		if _, err := f.machines.Logs(t.Context(), lab1.ID, Workload{Kind: WorkloadContainer, Name: name}); !errors.Is(err, ErrNoContainer) {
			t.Errorf("the logs of %s: %v", name, err)
		}
	}
}

func TestTheContainerLogsScriptEndsWithTheContainer(t *testing.T) {
	t.Parallel()
	script := containerLogsScript("shop-web-1", 200)
	for _, want := range []string{"docker logs -n 200 -f --timestamps 'shop-web-1' </dev/null 2>&1 &", `cat <&3 >/dev/null; kill "$reader"`,
		`wait "$reader"` + "\necho '" + containerLogsLine + "'"} {
		if !strings.Contains(script, want) {
			t.Errorf("the script lacks %q:\n%s", want, script)
		}
	}
}
