//go:build lab

package image

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/labtest"
)

// repositoryAddress is where the image looks for Lanvoy's repository, as
// make image builds it for the lab.
const repositoryAddress = "192.168.150.1:8080"

// repository serves Lanvoy's repository on the lab's network, as the public
// one would be, and publishes new versions of it.
type repository struct {
	t       *testing.T
	root    atomic.Pointer[string]
	initial string
}

// startRepository serves the repository the image was built from.
func startRepository(t *testing.T) *repository {
	t.Helper()
	initial := os.Getenv("LANVOY_REPOSITORY")
	if initial == "" {
		t.Fatal("LANVOY_REPOSITORY is not set; run make lab-image")
	}
	r := &repository{t: t, initial: initial}
	r.root.Store(&initial)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", repositoryAddress)
	if err != nil {
		t.Fatalf("serve the repository at %s: %v", repositoryAddress, err)
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.FileServer(http.Dir(*r.root.Load())).ServeHTTP(w, req)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Shutdown(context.WithoutCancel(t.Context())) })
	return r
}

// serveInitial serves the repository the image was built from again.
func (r *repository) serveInitial() {
	r.root.Store(&r.initial)
}

// publish builds and serves a repository holding Lanvoy at version, signed
// with the key in gnupg, a folder on this computer. A broken Lanvoy fails
// its migrations, so installing it fails.
func (r *repository) publish(version string, broken bool, gnupg string) {
	t := r.t
	t.Helper()
	work := t.TempDir()
	repack(t, os.Getenv("LANVOY_PACKAGE"), filepath.Join(work, "lanvoy.deb"), version, broken)
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("find the repository's root: %v", err)
	}
	key := "/src/.dev/repository-gnupg"
	if gnupg != "" {
		if out, err := exec.CommandContext(t.Context(), "cp", "-r", gnupg, filepath.Join(work, "gnupg")).CombinedOutput(); err != nil {
			t.Fatalf("copy the key: %v %s", err, out)
		}
		key = "/work/gnupg"
	}
	script := fmt.Sprintf("repository/build.sh %s /work/lanvoy.deb %s /work/out /src/bin/repository-cache; s=$?; chown -R %d:%d /work /src/bin/repository-cache; exit $s",
		os.Getenv("LANVOY_SNAPSHOT"), key, os.Getuid(), os.Getgid())
	if out, err := exec.CommandContext(t.Context(), "docker", "run", "--rm", "--privileged",
		"--volume", repo+":/src", "--volume", work+":/work", "--workdir", "/src", "lanvoy-image-tools", "sh", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("build the repository with Lanvoy %s: %v %s", version, err, out)
	}
	out := filepath.Join(work, "out")
	r.root.Store(&out)
}

// anotherKey makes a signing key the machine does not trust.
func anotherKey(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "gnupg")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatalf("make a folder: %v", err)
	}
	if out, err := exec.CommandContext(t.Context(), "gpg", "--homedir", home, "--batch", "--passphrase", "",
		"--quick-generate-key", "Not Lanvoy <other@lanvoy.invalid>", "ed25519", "sign", "never").CombinedOutput(); err != nil {
		t.Fatalf("make another key: %v %s", err, out)
	}
	return home
}

// repack copies a package with another version, and when broken, a Lanvoy
// that exits at once.
func repack(t *testing.T, from, to, version string, broken bool) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "root")
	if out, err := exec.CommandContext(t.Context(), "dpkg-deb", "--raw-extract", from, root).CombinedOutput(); err != nil {
		t.Fatalf("extract the package: %v %s", err, out)
	}
	control := filepath.Join(root, "DEBIAN", "control")
	data, err := os.ReadFile(control)
	if err != nil {
		t.Fatalf("read the control file: %v", err)
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "Version: ") {
			line = "Version: " + version
		}
		lines = append(lines, line)
	}
	if err := os.WriteFile(control, []byte(strings.Join(lines, "\n")), 0o644); err != nil { //nolint:gosec // A control file is public.
		t.Fatalf("write the control file: %v", err)
	}
	// Each version writes to the EFI system partition as it installs, as a
	// kernel would: undoing the update must remove what it wrote.
	preinst := filepath.Join(root, "DEBIAN", "preinst")
	script, err := os.ReadFile(preinst)
	if err != nil {
		t.Fatalf("read the preinst script: %v", err)
	}
	mark := fmt.Sprintf("set -eu\n[ \"$1\" != upgrade ] || touch \"$(bootctl --print-esp-path)/lanvoy-update-%s\"\n", version)
	if !strings.Contains(string(script), "set -eu\n") {
		t.Fatal("the preinst script does not set -eu")
	}
	if err := os.WriteFile(preinst, []byte(strings.Replace(string(script), "set -eu\n", mark, 1)), 0o755); err != nil { //nolint:gosec // A maintainer script.
		t.Fatalf("write the preinst script: %v", err)
	}
	if broken {
		program := []byte("#!/bin/sh\necho 'this Lanvoy is broken on purpose' >&2\nexit 1\n")
		if err := os.WriteFile(filepath.Join(root, "usr", "bin", "lanvoy"), program, 0o755); err != nil { //nolint:gosec // A program.
			t.Fatalf("break Lanvoy: %v", err)
		}
	}
	if err := os.Chmod(root, 0o755); err != nil { //nolint:gosec // The package root stands for the machine's /.
		t.Fatalf("set the root's mode: %v", err)
	}
	if out, err := exec.CommandContext(t.Context(), "dpkg-deb", "--root-owner-group", "--build", root, to).CombinedOutput(); err != nil {
		t.Fatalf("build the package: %v %s", err, out)
	}
}

// updatesState is the state of updates, as the API gives it.
type updatesState struct {
	Installed string
	Newest    string
	Kind      string
	Refused   string
	Updating  bool
	Updates   []struct {
		StartedBy, From, To, Kind, Outcome, Reason string
	}
}

// checkUpdates asks Lanvoy to check for updates now.
func checkUpdates(t *testing.T, a *labtest.Admin) updatesState {
	t.Helper()
	status, body := a.Do(t, http.MethodPost, "/updates/check", nil)
	if status != http.StatusOK {
		t.Fatalf("check for updates: %d %s", status, body)
	}
	var st updatesState
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatalf("read the updates: %v", err)
	}
	return st
}

// waitForUpdates waits until the state of updates meets want, while Lanvoy
// may restart or the machine reboot.
func waitForUpdates(t *testing.T, a *labtest.Admin, limit time.Duration, want func(updatesState) bool) updatesState {
	t.Helper()
	deadline := time.Now().Add(limit)
	var st updatesState
	for {
		if status, body, err := a.TryDo(t, http.MethodGet, "/updates", nil); err == nil && status == http.StatusOK {
			st = updatesState{}
			if json.Unmarshal(body, &st) == nil && want(st) {
				return st
			}
		}
		if time.Now().After(deadline) {
			_, flags, _ := a.TryDo(t, http.MethodGet, "/flags", nil)
			t.Fatalf("the updates did not reach what the test waits for within %s: %+v; the flags: %s", limit, st, flags)
		}
		time.Sleep(3 * time.Second)
	}
}

// testUpdates installs a fix within the window, refuses a repository signed
// with another key, undoes a fix whose Lanvoy fails, by booting the snapshot
// taken before it, and has an admin apply a feature update.
func testUpdates(t *testing.T, repo *repository, grace *labtest.Admin, console *labtest.Console, host string) {
	t.Helper()
	window, _ := json.Marshal(map[string]any{
		"days":      []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"},
		"startHour": time.Now().UTC().Hour(),
	})
	grace.RunChange(t, http.MethodPost, "/updates/window", window)

	// A fix installs itself within the window.
	repo.publish("0.1.1", false, "")
	if st := checkUpdates(t, grace); st.Kind != "fix" || st.Newest != "0.1.1" {
		t.Fatalf("the check found %+v, want a fix to 0.1.1", st)
	}
	st := waitForUpdates(t, grace, 5*time.Minute, func(st updatesState) bool {
		return st.Installed == "0.1.1" && len(st.Updates) > 0
	})
	if u := st.Updates[0]; u.To != "0.1.1" || u.Kind != "fix" || u.Outcome != "succeeded" {
		t.Errorf("the history's latest update is %+v, want the fix succeeded", u)
	}
	// Preparing the new version restarts the console, which shows the
	// address again; what the console shows next comes from a boot.
	console.WaitForWithin("Open Lanvoy in a browser at:", 2*time.Minute)
	labtest.WaitForHTTPS(t, host)
	grace.SignIn(t)

	// A repository signed with another key is refused.
	repo.publish("0.1.2", false, anotherKey(t))
	if st := checkUpdates(t, grace); st.Refused == "" || len(st.Updates) == 0 || st.Updates[0].Outcome != "refused" {
		t.Errorf("a repository signed with another key: %+v, want it refused and recorded", st)
	}
	if !hasFlag(t, grace, "was refused") {
		t.Error("no flag tells of the repository refused")
	}

	// A fix whose Lanvoy fails is undone: the machine boots back into 0.1.1.
	repo.publish("0.1.2", true, "")
	if st := checkUpdates(t, grace); st.Kind != "fix" || st.Newest != "0.1.2" {
		t.Fatalf("the check found %+v, want a fix to 0.1.2", st)
	}
	console.WaitForWithin("Open Lanvoy in a browser at:", 6*time.Minute)
	labtest.WaitForHTTPS(t, host)
	st = waitForUpdates(t, grace, 3*time.Minute, func(st updatesState) bool {
		return len(st.Updates) > 0 && st.Updates[0].To == "0.1.2"
	})
	if u := st.Updates[0]; st.Installed != "0.1.1" || u.Outcome != "failed" || !strings.Contains(u.Reason, "apt-get") {
		t.Errorf("after the update undone: installed %s, latest %+v; want 0.1.1, and the failure", st.Installed, u)
	}
	if !hasFlag(t, grace, "failed and was undone") {
		t.Error("no flag tells of the update undone")
	}
	grace.SignIn(t)

	// A feature update waits for an admin, who applies it at once.
	repo.publish("0.2.0", false, "")
	if st := checkUpdates(t, grace); st.Kind != "feature" || st.Newest != "0.2.0" {
		t.Fatalf("the check found %+v, want a feature update to 0.2.0", st)
	}
	if !hasFlag(t, grace, "A feature update to 0.2.0 waits for an admin") {
		t.Error("no flag tells of the feature update waiting")
	}
	apply, _ := json.Marshal(map[string]string{"version": "0.2.0"})
	if status, body := grace.Do(t, http.MethodPost, "/updates/apply", apply); status != http.StatusAccepted {
		t.Fatalf("apply 0.2.0: %d %s", status, body)
	}
	st = waitForUpdates(t, grace, 5*time.Minute, func(st updatesState) bool {
		return st.Installed == "0.2.0" && len(st.Updates) > 0 && st.Updates[0].To == "0.2.0"
	})
	if u := st.Updates[0]; u.Kind != "feature" || u.Outcome != "succeeded" || u.StartedBy != "Grace Example" {
		t.Errorf("the history's latest update is %+v, want the feature update Grace applied, succeeded", u)
	}
	console.WaitForWithin("Open Lanvoy in a browser at:", 2*time.Minute)
	labtest.WaitForHTTPS(t, host)
	grace.SignIn(t)
	for deadline := time.Now().Add(time.Minute); hasFlag(t, grace, "waits for an admin"); time.Sleep(3 * time.Second) {
		if time.Now().After(deadline) {
			t.Error("the flag still says a feature update waits")
			break
		}
	}

	// What follows runs on the version the image was built with.
	repo.serveInitial()
}

func hasFlag(t *testing.T, a *labtest.Admin, text string) bool {
	t.Helper()
	for _, f := range a.Flags(t) {
		if strings.Contains(f.Message, text) {
			return true
		}
	}
	return false
}
