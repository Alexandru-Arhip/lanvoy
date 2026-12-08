//go:build lab

package machines

import (
	"bufio"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// labDockerSetUp installs Debian's Docker and Compose on lab-1, builds an
// image of BusyBox from Debian's package, so nothing comes from Docker Hub,
// and starts the lab's containers: a stack of two, its web depending on its
// db, which has a health check; one alone that keeps running; one that keeps
// crashing; one that failed once; one stopped by hand; and one that refuses
// to start while a file on the machine says so.
const labDockerSetUp = `set -e
export DEBIAN_FRONTEND=noninteractive
sudo apt-get -q update >/dev/null
sudo apt-get -q -y install docker.io docker-compose busybox-static >/dev/null
work=$(mktemp -d)
mkdir -p "$work/image/bin" "$work/stack"
cp /bin/busybox "$work/image/bin/busybox"
for applet in sh echo sleep cat test true false; do ln -s busybox "$work/image/bin/$applet"; done
tar -C "$work/image" -c . | sudo docker import -c 'CMD ["/bin/sh"]' - lanvoy-lab/busybox:1 >/dev/null
cat >"$work/stack/compose.yaml" <<'EOF'
services:
  db:
    image: lanvoy-lab/busybox:1
    command: ["sh", "-c", "i=0; while true; do i=$$((i+1)); echo db tick $$i; sleep 1; done"]
    restart: unless-stopped
    healthcheck:
      test: ["CMD", "true"]
      interval: 2s
  web:
    image: lanvoy-lab/busybox:1
    command: ["sh", "-c", "i=0; while true; do i=$$((i+1)); echo web tick $$i; sleep 1; done"]
    restart: always
    depends_on:
      - db
EOF
(cd "$work/stack" && sudo docker-compose -p lab up -d >/dev/null 2>&1)
sudo mkdir -p /run/lanvoy-lab
sudo docker run -d --name lone --restart unless-stopped lanvoy-lab/busybox:1 sh -c 'while true; do echo lone; sleep 2; done' >/dev/null
sudo docker run -d --name crash --restart always lanvoy-lab/busybox:1 sh -c 'echo crashing; exit 3' >/dev/null
sudo docker run -d --name once lanvoy-lab/busybox:1 sh -c 'echo failed once; exit 2' >/dev/null
sudo docker run -d --name byhand --restart always lanvoy-lab/busybox:1 sh -c 'while true; do sleep 1; done' >/dev/null
sudo docker run -d --name fragile -v /run/lanvoy-lab:/flags lanvoy-lab/busybox:1 sh -c 'test ! -e /flags/broken || { echo "the lab broke me"; exit 1; }; while true; do sleep 1; done' >/dev/null
sleep 3
sudo docker stop byhand >/dev/null
for _ in $(seq 30); do
  [ "$(sudo docker inspect --format '{{.State.Health.Status}}' lab-db-1)" = healthy ] && break
  sleep 1
done
`

// labDockerTearDown removes Docker from lab-1, with its containers, images,
// bridge and firewall rules, so the lab tests after find lab-1 as before.
const labDockerTearDown = `export DEBIAN_FRONTEND=noninteractive
sudo systemctl start docker.service 2>/dev/null || true
ids=$(sudo docker ps -a -q 2>/dev/null); [ -z "$ids" ] || sudo docker rm -f $ids >/dev/null 2>&1
sudo systemctl stop docker.socket docker.service 2>/dev/null || true
sudo apt-get -q -y purge docker.io docker-compose busybox-static containerd runc >/dev/null 2>&1
sudo apt-get -q -y autoremove --purge >/dev/null 2>&1
sudo rm -rf /var/lib/docker /var/lib/containerd /run/lanvoy-lab
sudo ip link delete docker0 2>/dev/null || true
for table in filter nat; do sudo iptables -t "$table" -F 2>/dev/null; sudo iptables -t "$table" -X 2>/dev/null; done
sudo iptables -P FORWARD ACCEPT 2>/dev/null || true
sudo sysctl -q -w net.ipv4.ip_forward=0 || true
true`

func TestLabDockerContainersAndStacks(t *testing.T) {
	svc, engine, grace, m := labConnectAt(t, labAddress)
	svc.UseFlags(flags.New(svc.db))
	ctx := t.Context()
	// A restart changes the machine, which takes it adopted, which takes the
	// company's emergency keys.
	emergency, _ := newSSHKey(t)
	keyLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(emergency.PublicKey()))) + " lab-emergency"
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{keyLine}})
	})
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, AdoptKind, MachineParameters{Machine: m.ID})
	})
	t.Cleanup(func() { labByHand(t, labAddress, labDockerTearDown, nil) })
	labByHand(t, labAddress, labDockerSetUp, nil)
	read := func() *Docker {
		t.Helper()
		if err := svc.ObserveOnce(ctx); err != nil {
			t.Fatal(err)
		}
		m, _ = svc.Machine(ctx, m.ID)
		return m.Docker
	}

	// What Docker runs shows, with the stack in Compose's order.
	d := read()
	if d == nil || d.State != DockerRunning || d.Version == "" {
		t.Fatalf("lab-1's Docker: %+v", d)
	}
	for _, c := range d.Containers {
		t.Logf("%s: %s (exit code %d), %s, %d restarts, policy %s, stack %q", c.Name, c.State(), c.ExitCode, c.Health, c.RestartCount, c.Policy, c.Project)
	}
	stack, ok := d.Stack("lab")
	if !ok || !slices.Equal(containerNames(stack.Containers), []string{"lab-db-1", "lab-web-1"}) || stack.State() != StackRunning ||
		stack.Containers[0].Health != "healthy" || !slices.Equal(stack.Containers[1].DependsOn, []string{"db"}) {
		t.Fatalf("the stack: %+v %v", stack, ok)
	}
	states := map[string]string{"lone": "running", "crash": "restarting", "once": "exited", "byhand": ContainerStoppedByHand, "fragile": "running"}
	for name, state := range states {
		if c, ok := d.Container(name); !ok || c.State() != state {
			t.Errorf("%s is %s, want %s: %+v", name, c.State(), state, c)
		}
	}
	levels := map[string]flags.Level{"crash": flags.ActNow, "once": flags.Attention}
	for _, name := range []string{"lab-db-1", "lab-web-1", "lone", "crash", "once", "byhand", "fragile"} {
		message := labFlag(t, svc, containerFlag(m.ID, name))
		if (message != "") != (levels[name] != "") {
			t.Errorf("%s's flag: %q, want one at %q", name, message, levels[name])
		}
	}

	// The web's logs: the latest lines, then one written after the reading
	// opened, each with when Docker received it.
	time.Sleep(3 * time.Second)
	opened := time.Now()
	stream, err := svc.Logs(ctx, m.ID, Workload{Kind: WorkloadContainer, Name: "lab-web-1"})
	if err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 300)
	go func() {
		scanner := bufio.NewScanner(stream)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()
	var latest []string
	deadline := time.After(20 * time.Second)
	for live := false; !live; {
		select {
		case line := <-lines:
			latest = append(latest, line)
			at, text, _ := strings.Cut(line, " ")
			when, err := time.Parse(time.RFC3339Nano, at)
			live = err == nil && strings.HasPrefix(text, "web tick ") && when.After(opened)
		case <-deadline:
			t.Fatalf("no line written after the reading opened came within 20 seconds: %q", latest)
		}
	}
	t.Logf("the web's logs, %d lines, ending %q", len(latest), latest[max(0, len(latest)-3):])
	if len(latest) < 2 {
		t.Errorf("the logs gave no latest lines before the new one: %q", latest)
	}
	_ = stream.Close()
	time.Sleep(time.Second)
	// The bracket keeps the shell running pgrep out of what it counts.
	if left := labByHand(t, labAddress, "pgrep -fc '[d]ocker logs -n 200 -f --timestamps lab-web-1' || true", nil); strings.TrimSpace(left) != "0" {
		t.Errorf("%s docker logs processes follow the web after the reading closed", strings.TrimSpace(left))
	}

	started := func(name string) time.Time {
		at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(labByHand(t, labAddress, "sudo docker inspect --format '{{.State.StartedAt}}' "+name, nil)))
		if err != nil {
			t.Fatalf("when %s started: %v", name, err)
		}
		return at
	}
	// A container alone restarts without approval.
	before := started("lone")
	params, err := svc.RestartContainerParametersFor(ctx, m.ID, "lone")
	if err != nil {
		t.Fatal(err)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) {
		p, err := engine.Preview(ctx, grace, RestartContainerKind, params)
		if err == nil && len(p.ApprovalReasons) != 0 {
			t.Errorf("restarting lone needs approval: %q", p.ApprovalReasons)
		}
		return p, err
	})
	if after := started("lone"); !after.After(before) {
		t.Errorf("lone started at %s, as before its restart", after)
	}

	// The db, which the web depends on, takes approval, and turns healthy.
	params, err = svc.RestartContainerParametersFor(ctx, m.ID, "lab-db-1")
	if err != nil || !slices.Equal(params.Dependents, []string{"lab-web-1"}) {
		t.Fatalf("the db's parameters: %+v %v", params, err)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) {
		p, err := engine.Preview(ctx, grace, RestartContainerKind, params)
		if err == nil && len(p.ApprovalReasons) == 0 {
			t.Error("restarting the db, which the web depends on, needs no approval")
		}
		return p, err
	})

	// The stack restarts its db, then its web.
	stackParams, err := svc.RestartStackParametersFor(ctx, m.ID, "lab")
	if err != nil {
		t.Fatal(err)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, RestartStackKind, stackParams)
	})
	if db, web := started("lab-db-1"), started("lab-web-1"); !db.Before(web) {
		t.Errorf("the db started at %s, the web at %s: the db must come first", db, web)
	}

	// The fragile container, broken, exits at once: the step fails with its
	// logs, and it is flagged; mended, a retry restarts it.
	labByHand(t, labAddress, "sudo touch /run/lanvoy-lab/broken", nil)
	p, err := engine.Preview(ctx, grace, RestartContainerKind, RestartContainerParameters{Machine: m.ID, Container: "fragile", Dependents: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	report, err := engine.Start(ctx, p.ChangeID, grace)
	if err != nil {
		t.Fatal(err)
	}
	reason := report.Steps[0].Reason
	t.Logf("the broken container's restart: %s", reason)
	if report.State != changes.Failed || !strings.Contains(reason, "it is exited (exit code 1)") || !strings.Contains(reason, "the lab broke me") {
		t.Errorf("the broken container's restart: %s %q", report.State, reason)
	}
	if message := labFlag(t, svc, containerFlag(m.ID, "fragile")); !strings.Contains(message, "exited with code 1") {
		t.Errorf("the broken container's flag: %q", message)
	}
	labByHand(t, labAddress, "sudo rm -f /run/lanvoy-lab/broken", nil)
	if retried, err := engine.Retry(ctx, report.ChangeID, grace); err != nil || retried.State != changes.Succeeded {
		t.Fatalf("the retry: %v %+v", err, retried.Steps)
	}
	if message := labFlag(t, svc, containerFlag(m.ID, "fragile")); message != "" {
		t.Errorf("the mended container stays flagged: %q", message)
	}

	// The crashing container fails its restart: Docker starts it again.
	p, err = engine.Preview(ctx, grace, RestartContainerKind, RestartContainerParameters{Machine: m.ID, Container: "crash", Dependents: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	report, err = engine.Start(ctx, p.ChangeID, grace)
	if err != nil {
		t.Fatal(err)
	}
	reason = report.Steps[0].Reason
	t.Logf("the crashing container's restart: %s", reason)
	if report.State != changes.Failed || !strings.Contains(reason, "crashing") {
		t.Errorf("the crashing container's restart: %s %q", report.State, reason)
	}

	// The daemon stopped: Lanvoy's read leaves it stopped, and flags it.
	labByHand(t, labAddress, "sudo systemctl stop docker.socket docker.service", nil)
	if d := read(); d == nil || d.State != DockerStopped {
		t.Errorf("lab-1's Docker stopped: %+v", d)
	}
	if state := strings.TrimSpace(labByHand(t, labAddress, "systemctl is-active docker.service || true", nil)); state != "inactive" {
		t.Errorf("Lanvoy's read left Docker %s", state)
	}
	if message := labFlag(t, svc, dockerFlag(m.ID)); !strings.Contains(message, "does not run") {
		t.Errorf("the stopped daemon's flag: %q", message)
	}
	labByHand(t, labAddress, "sudo systemctl start docker.service", nil)
	if d := read(); d == nil || d.State != DockerRunning {
		t.Errorf("lab-1's Docker started again: %+v", d)
	}
	if message := labFlag(t, svc, dockerFlag(m.ID)); message != "" {
		t.Errorf("the daemon stays flagged once it runs: %q", message)
	}

	// lab-3, without Docker, shows none.
	_, _, _, lab3 := labConnectAt(t, "192.168.150.15")
	if lab3.Docker != nil {
		t.Errorf("lab-3, without Docker: %+v", lab3.Docker)
	}
}
