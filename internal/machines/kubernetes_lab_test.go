//go:build lab

package machines

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
)

// The k3s release the lab runs, with the SHA-256 of what it downloads, as
// the release's sha256sum-amd64.txt gives them.
const (
	labK3sVersion   = "v1.37.3+k3s1"
	labK3sSum       = "08ff1663d3e1aa392785c3d8928a33b296ccb6753037e00b490ce35a9810ec3c"
	labK3sImagesSum = "0dc2fb9892e27f19c72ef640310afa20ee418b653a0049b44dce21bafbd8a308"
	labK3sImages    = "k3s-airgap-images-amd64.tar.zst"
	// labBusyBox is the BusyBox image the air-gap images hold.
	labBusyBox = "docker.io/rancher/mirrored-library-busybox:1.38.0"
	labLab3    = "192.168.150.15"
)

// labK3sDownload returns the file of the k3s release named, downloaded once
// into .dev/k3s and checked against its SHA-256.
func labK3sDownload(t *testing.T, name, sum string) []byte {
	t.Helper()
	dir := filepath.Join("..", "..", ".dev", "k3s", labK3sVersion)
	path := filepath.Join(dir, name)
	check := func(data []byte) bool {
		got := sha256.Sum256(data)
		return hex.EncodeToString(got[:]) == sum
	}
	if data, err := os.ReadFile(path); err == nil && check(data) {
		return data
	}
	url := "https://github.com/k3s-io/k3s/releases/download/" + strings.ReplaceAll(labK3sVersion, "+", "%2B") + "/" + name
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("download %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("download %s: %d %v", url, resp.StatusCode, err)
	}
	if !check(data) {
		t.Fatalf("%s does not match its SHA-256 %s", url, sum)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return data
}

// labK3sUnit runs k3s as a server or an agent, as k3s's own installer would.
func labK3sUnit(args string) string {
	return `[Unit]
Description=k3s, for Lanvoy's lab test
Wants=network-online.target
After=network-online.target

[Service]
Type=notify
ExecStart=/usr/local/bin/k3s ` + args + `
KillMode=process
Delegate=yes
LimitNOFILE=1048576
TasksMax=infinity
TimeoutStartSec=0
Restart=always
RestartSec=5s

[Install]
WantedBy=multi-user.target
`
}

// labK3sTearDown removes k3s from a lab machine, with its containers, mounts,
// network and firewall rules, so the lab tests after find it as before.
// k3s, its containerd and the containers' shims all run in k3s.service,
// and the containers in kubepods.slice.
const labK3sTearDown = `sudo systemctl kill --kill-whom=all -s KILL k3s.service 2>/dev/null || true
sudo systemctl disable --now k3s.service 2>/dev/null || true
sudo systemctl stop kubepods.slice 2>/dev/null || true
grep -E ' /(var/lib/kubelet|run/k3s|var/lib/rancher|run/netns/cni)' /proc/mounts | awk '{print $2}' | sort -r | xargs -r sudo umount -l 2>/dev/null || true
for link in cni0 flannel.1 kube-ipvs0; do sudo ip link delete "$link" 2>/dev/null || true; done
for table in filter nat mangle; do sudo iptables -t "$table" -F 2>/dev/null; sudo iptables -t "$table" -X 2>/dev/null; done
sudo iptables -P FORWARD ACCEPT 2>/dev/null || true
sudo rm -rf /var/lib/rancher /etc/rancher /var/lib/kubelet /run/k3s /run/flannel /var/lib/cni /etc/cni \
  /etc/systemd/system/k3s.service /usr/local/bin/k3s /etc/lanvoy-lab-k3s-token /run/lanvoy-lab
sudo systemctl daemon-reload
sudo sysctl -q -w net.ipv4.ip_forward=0 || true
true`

// labWorkloads are the lab's workloads: one of each kind Lanvoy reads, from
// the air-gap images' BusyBox, so nothing is pulled.
const labWorkloads = `apiVersion: v1
kind: Namespace
metadata:
  name: shop
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: shop
spec:
  replicas: 2
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
      - {name: web, image: ` + labBusyBox + `, imagePullPolicy: Never, command: ["sh", "-c", "i=0; while true; do i=$((i+1)); echo tick $i; sleep 1; done"]}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: fragile
  namespace: shop
spec:
  replicas: 2
  progressDeadlineSeconds: 30
  selector: {matchLabels: {app: fragile}}
  template:
    metadata: {labels: {app: fragile}}
    spec:
      volumes:
      - {name: flags, hostPath: {path: /run/lanvoy-lab, type: DirectoryOrCreate}}
      containers:
      - name: fragile
        image: ` + labBusyBox + `
        imagePullPolicy: Never
        command: ["sh", "-c", "test ! -e /flags/broken || { echo 'the lab broke me'; exit 1; }; touch /tmp/started; while true; do sleep 5; done"]
        readinessProbe:
          exec: {command: ["test", "-e", "/tmp/started"]}
          periodSeconds: 2
        volumeMounts:
        - {name: flags, mountPath: /flags}
---
apiVersion: v1
kind: Service
metadata:
  name: db
  namespace: shop
spec:
  clusterIP: None
  selector: {app: db}
---
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: db
  namespace: shop
spec:
  serviceName: db
  replicas: 1
  selector: {matchLabels: {app: db}}
  template:
    metadata: {labels: {app: db}}
    spec:
      containers:
      - {name: db, image: ` + labBusyBox + `, imagePullPolicy: Never, command: ["sh", "-c", "while true; do sleep 5; done"]}
---
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: agent
  namespace: shop
spec:
  selector: {matchLabels: {app: agent}}
  template:
    metadata: {labels: {app: agent}}
    spec:
      containers:
      - {name: agent, image: ` + labBusyBox + `, imagePullPolicy: Never, command: ["sh", "-c", "while true; do sleep 5; done"]}
---
apiVersion: batch/v1
kind: Job
metadata:
  name: migrate
  namespace: shop
spec:
  template:
    spec:
      restartPolicy: Never
      containers:
      - {name: migrate, image: ` + labBusyBox + `, imagePullPolicy: Never, command: ["sh", "-c", "echo migrated"]}
`

func TestLabAKubernetesClusterIsConnectedReadAndTraced(t *testing.T) {
	k3s := labK3sDownload(t, "k3s", labK3sSum)
	images := labK3sDownload(t, labK3sImages, labK3sImagesSum)
	svc, engine, grace, lab1 := labConnectAt(t, labAddress)
	svc.UseFlags(flags.New(svc.db))
	ctx := t.Context()

	t.Cleanup(func() {
		labByHand(t, labLab3, labK3sTearDown, nil)
		labByHand(t, labAddress, labK3sTearDown, nil)
	})
	// k3s on lab-1, its server, and lab-3, its agent, from the release's
	// binary and air-gap images; without its ingress, load balancer and
	// metrics server, which the lab's memory does not spare.
	for _, address := range []string{labAddress, labLab3} {
		labByHand(t, address, "sudo install -D -m 0755 /dev/stdin /usr/local/bin/k3s", k3s)
		labByHand(t, address, "sudo install -D -m 0644 /dev/stdin /var/lib/rancher/k3s/agent/images/"+labK3sImages, images)
	}
	labByHand(t, labAddress, "sudo tee /etc/systemd/system/k3s.service >/dev/null",
		[]byte(labK3sUnit("server --disable=traefik,servicelb,metrics-server --tls-san="+labAddress)))
	labByHand(t, labAddress, "sudo systemctl daemon-reload && sudo systemctl enable --now k3s.service 2>&1", nil)
	token := labByHand(t, labAddress, "for _ in $(seq 120); do sudo test -s /var/lib/rancher/k3s/server/node-token && break; sleep 1; done; sudo cat /var/lib/rancher/k3s/server/node-token", nil)
	labByHand(t, labLab3, "sudo install -D -m 0600 /dev/stdin /etc/lanvoy-lab-k3s-token", []byte(strings.TrimSpace(token)+"\n"))
	labByHand(t, labLab3, "sudo tee /etc/systemd/system/k3s.service >/dev/null",
		[]byte(labK3sUnit("agent --server https://"+labAddress+":6443 --token-file /etc/lanvoy-lab-k3s-token")))
	labByHand(t, labLab3, "sudo systemctl daemon-reload && sudo systemctl enable --now k3s.service 2>&1", nil)
	kubectl := "sudo /usr/local/bin/k3s kubectl "
	labByHand(t, labAddress, `for _ in $(seq 180); do [ "$(`+kubectl+`get nodes --no-headers 2>/dev/null | wc -l)" -eq 2 ] && break; sleep 1; done
`+kubectl+`wait --for=condition=Ready node --all --timeout=300s`, nil)
	labByHand(t, labAddress, kubectl+"apply -f -", []byte(labWorkloads))
	labByHand(t, labAddress, kubectl+"-n shop rollout status deployment/web --timeout=300s && "+
		kubectl+"-n shop rollout status deployment/fragile --timeout=300s && "+
		kubectl+"-n shop rollout status statefulset/db --timeout=300s && "+
		kubectl+"-n shop rollout status daemonset/agent --timeout=300s && "+
		kubectl+"-n shop wait --for=condition=Complete job/migrate --timeout=300s", nil)

	// The kubeconfig k3s writes, reaching the API at lab-1's address.
	kubeconfig := strings.ReplaceAll(labByHand(t, labAddress, "sudo cat /etc/rancher/k3s/k3s.yaml", nil), "https://127.0.0.1:6443", "https://"+labAddress+":6443")
	params, err := svc.ConnectKubernetesParametersFor(ctx, []byte(kubeconfig), "", "lab")
	if err != nil {
		t.Fatal(err)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) {
		p, err := engine.Preview(ctx, grace, ConnectKubernetesKind, params)
		for _, s := range p.Steps {
			t.Logf("connect-kubernetes: %s", s.Name)
		}
		return p, err
	})
	var kept int
	if err := svc.db.QueryRow(ctx, "SELECT count(*) FROM engine.given_credentials").Scan(&kept); err != nil || kept != 0 {
		t.Errorf("%d given credentials are kept: %v", kept, err)
	}
	// Lanvoy's account holds its rights alone.
	for check, want := range map[string]string{
		"list pods":         "yes",
		"patch deployments": "yes",
		"get pods/log":      "yes",
		"list secrets":      "no",
		"get configmaps":    "no",
		"delete pods":       "no",
	} {
		verb, resource, _ := strings.Cut(check, " ")
		got := strings.TrimSpace(labByHand(t, labAddress, kubectl+"auth can-i "+verb+" "+resource+" --all-namespaces --as=system:serviceaccount:lanvoy:lanvoy || true", nil))
		if got != want {
			t.Errorf("Lanvoy's account may %s: %s, want %s", check, got, want)
		}
	}

	clusters, err := svc.KubernetesClusters(ctx)
	if err != nil || len(clusters) != 1 || clusters[0].Read == nil {
		t.Fatalf("the clusters: %+v %v", clusters, err)
	}
	c := clusters[0]
	t.Logf("Kubernetes %s, nodes %d, namespaces %q", c.Read.Version, len(c.Read.Nodes), c.Read.Namespaces)
	if !strings.HasPrefix(c.Read.Version, "v1.37.3+k3s1") || len(c.Read.Nodes) != 2 || !slices.Contains(c.Read.Namespaces, "shop") || !slices.Contains(c.Read.Namespaces, kube.Namespace) {
		t.Errorf("the read: %+v", c.Read)
	}
	byName := map[string]kube.Workload{}
	for _, w := range c.Read.Workloads {
		if w.Namespace == "shop" {
			byName[w.Name] = w
			var pods []string
			for _, p := range w.Pods {
				pods = append(pods, fmt.Sprintf("%s on %s, %s", p.Name, p.Node, p.Phase))
			}
			t.Logf("%s %s: %d of %d, pods %q", w.Kind, w.Name, w.Ready, w.Desired, pods)
		}
	}
	for name, kind := range map[string]string{"web": kube.Deployment, "fragile": kube.Deployment, "db": kube.StatefulSet, "agent": kube.DaemonSet, "migrate": kube.Job} {
		w, ok := byName[name]
		if !ok || w.Kind != kind || w.Ready != w.Desired || len(w.Pods) == 0 {
			t.Errorf("%s: %+v", name, w)
		}
		for _, p := range w.Pods {
			if p.Node != "lab-1" && p.Node != "lab-3" {
				t.Errorf("%s's pod %s runs on %q", name, p.Name, p.Node)
			}
		}
	}
	if agent := byName["agent"]; len(agent.Pods) != 2 || agent.Pods[0].Node == agent.Pods[1].Node {
		t.Errorf("the daemon set's pods: %+v", agent.Pods)
	}
	if len(byName["web"].Pods) != 2 {
		t.Errorf("the deployment's pods, through its replica set: %+v", byName["web"].Pods)
	}

	// lab-1's node traces to lab-1; lab-3, which Lanvoy does not know, is
	// not traced.
	traces, err := svc.TraceNodes(ctx, c.Read.Nodes)
	if err != nil {
		t.Fatal(err)
	}
	for i, n := range c.Read.Nodes {
		t.Logf("node %s, system UUID %s, ready %s: traced to %+v", n.Name, n.SystemUUID, n.Ready, traces[i])
		switch n.Name {
		case "lab-1":
			if traces[i].Machine != lab1.ID {
				t.Errorf("lab-1's node traces to %+v, want machine %d", traces[i], lab1.ID)
			}
		case "lab-3":
			if traces[i] != (NodeTrace{}) {
				t.Errorf("lab-3's node traces to %+v, though Lanvoy does not know lab-3", traces[i])
			}
		default:
			t.Errorf("an unexpected node %s", n.Name)
		}
	}
	if node, err := svc.KubernetesNodeOf(ctx, lab1); err != nil || node == nil || node.Node != "lab-1" {
		t.Errorf("lab-1 as a node: %+v %v", node, err)
	}
	if message := labFlag(t, svc, kubernetesFlag(c.ID)); message != "" {
		t.Errorf("the cluster is flagged: %q", message)
	}

	// A pod's logs: the latest lines, then one written after the reading
	// opened, each with its time.
	podsOf := func(app string) []string {
		return strings.Fields(labByHand(t, labAddress, kubectl+"-n shop get pods -l app="+app+" -o jsonpath='{.items[*].metadata.name}'", nil))
	}
	opened := time.Now()
	stream, err := svc.PodLogs(ctx, c.ID, "shop", byName["web"].Pods[0].Name, "web", false)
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
			live = err == nil && strings.HasPrefix(text, "tick ") && when.After(opened)
		case <-deadline:
			t.Fatalf("no line written after the reading opened came within 20 seconds: %q", latest)
		}
	}
	t.Logf("the web's logs, %d lines, ending %q", len(latest), latest[max(0, len(latest)-2):])
	if len(latest) < 2 {
		t.Errorf("the logs gave no latest lines before the new one: %q", latest)
	}
	_ = stream.Close()

	// Restarting the deployment of two pods replaces both, and every pod
	// ends ready; it needs no approval, since none stops before its
	// replacement is ready.
	before := podsOf("web")
	restart, err := svc.RestartWorkloadParametersFor(ctx, c.ID, kube.Deployment, "shop", "web")
	if err != nil {
		t.Fatal(err)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) {
		p, err := engine.Preview(ctx, grace, RestartWorkloadKind, restart)
		if err == nil && len(p.ApprovalReasons) != 0 {
			t.Errorf("restarting the web needs approval: %q", p.ApprovalReasons)
		}
		return p, err
	})
	// The old pods may still be terminating a moment.
	after := podsOf("web")
	for wait := time.Now().Add(time.Minute); len(after) != 2 && time.Now().Before(wait); after = podsOf("web") {
		time.Sleep(time.Second)
	}
	if len(after) != 2 || slices.ContainsFunc(after, func(p string) bool { return slices.Contains(before, p) }) {
		t.Errorf("the web's pods %q after its restart, %q before", after, before)
	}
	if ready := strings.TrimSpace(labByHand(t, labAddress, kubectl+"-n shop get deployment web -o jsonpath='{.status.readyReplicas}'", nil)); ready != "2" {
		t.Errorf("%s of the web's pods are ready after its restart", ready)
	}

	// The stateful set's single pod stops before its replacement starts:
	// the preview says so, and needs approval.
	restart, err = svc.RestartWorkloadParametersFor(ctx, c.ID, kube.StatefulSet, "shop", "db")
	if err != nil {
		t.Fatal(err)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) {
		p, err := engine.Preview(ctx, grace, RestartWorkloadKind, restart)
		if err == nil && (len(p.Steps) != 1 || len(p.Steps[0].Effects.Stops) != 1 || len(p.ApprovalReasons) == 0) {
			t.Errorf("the stateful set's preview: %+v, approval %q", p.Steps, p.ApprovalReasons)
		}
		return p, err
	})

	// Broken on both nodes, the fragile deployment's new pods cannot start:
	// the restart fails with their logs once its progress deadline passes,
	// while its old pods keep running; mended, a retry restarts it.
	for _, address := range []string{labAddress, labLab3} {
		labByHand(t, address, "sudo mkdir -p /run/lanvoy-lab && sudo touch /run/lanvoy-lab/broken", nil)
	}
	restart, err = svc.RestartWorkloadParametersFor(ctx, c.ID, kube.Deployment, "shop", "fragile")
	if err != nil {
		t.Fatal(err)
	}
	p, err := engine.Preview(ctx, grace, RestartWorkloadKind, restart)
	if err != nil {
		t.Fatal(err)
	}
	report, err := engine.Start(ctx, p.ChangeID, grace)
	if err != nil {
		t.Fatal(err)
	}
	reason := report.Steps[0].Reason
	t.Logf("the broken restart: %s", reason)
	if report.State != changes.Failed || !strings.Contains(reason, "Kubernetes keeps its 2 pods running of the old template") || !strings.Contains(reason, "the lab broke me") {
		t.Errorf("the broken restart: %s %q", report.State, reason)
	}
	if ready := strings.TrimSpace(labByHand(t, labAddress, kubectl+"-n shop get deployment fragile -o jsonpath='{.status.readyReplicas}'", nil)); ready != "2" {
		t.Errorf("%s of the fragile deployment's old pods run after the failed restart", ready)
	}
	for _, address := range []string{labAddress, labLab3} {
		labByHand(t, address, "sudo rm -f /run/lanvoy-lab/broken", nil)
	}
	if retried, err := engine.Retry(ctx, report.ChangeID, grace); err != nil || retried.State != changes.Succeeded {
		t.Fatalf("the retry: %v %+v", err, retried.Steps)
	}
}
