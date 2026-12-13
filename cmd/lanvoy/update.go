package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/updates"
)

const (
	// updateMarker exists while an update runs; Lanvoy starts no change
	// meanwhile, even once restarted, and a reboot clears it.
	updateMarker = "/run/lanvoy/updating"

	// updateSocket is where systemd starts the update helper for Lanvoy;
	// only the lanvoy user may connect.
	updateSocket = "/run/lanvoy/update.sock"

	// updateOutcomes is where the helper leaves how updates ended, for Lanvoy
	// to enter in the history.
	updateOutcomes = defaultStateDirectory + "/update-outcomes"

	// topLevel is where the helper mounts the root file system's top level,
	// which holds the snapshots, a copy of the EFI system partition with
	// each, and, across an undo, the outcomes.
	topLevel = "/run/lanvoy/btrfs"

	// keptSnapshots is how many snapshots stay, besides the root in use.
	keptSnapshots = 3

	// healthWait is how long Lanvoy has to answer after an update.
	healthWait = 2 * time.Minute
)

// updateHelperCommand checks for updates and installs them, as root, for
// Lanvoy: systemd starts it for each connection to updateSocket, with the
// connection as its input and output.
func updateHelperCommand(ctx context.Context, getenv func(string) string, t *terminal) error {
	// Lanvoy restarts during an update, and its end of the connection with
	// it; the update goes on.
	signal.Ignore(syscall.SIGPIPE)
	reply := func(r updates.Reply) {
		line, _ := json.Marshal(r)
		t.show("%s\n", line)
	}
	line, err := t.in.ReadString('\n')
	if err != nil {
		return fmt.Errorf("read the request: %w", err)
	}
	var req updates.Request
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		return fmt.Errorf("read the request: %w", err)
	}
	switch req.Action {
	case "check":
		reply(checkUpdates(ctx))
		return nil
	case "update":
		err := installUpdate(ctx, req, getenv, func(step string) { reply(updates.Reply{Step: step}) })
		if err != nil {
			reply(updates.Reply{Error: err.Error()})
			return err
		}
		reply(updates.Reply{Done: true})
		return nil
	case "delete-snapshots":
		if err := deleteSnapshots(ctx, req.Before); err != nil {
			reply(updates.Reply{Error: err.Error()})
			return err
		}
		reply(updates.Reply{Done: true})
		return nil
	}
	return fmt.Errorf("no such action: %q", req.Action)
}

// checkUpdates refreshes apt's lists, which checks the repository's
// signature, and reads the version of Lanvoy installed and the newest.
func checkUpdates(ctx context.Context) updates.Reply {
	r := updates.Reply{Installed: installedVersion(ctx)}
	if r.Refused, r.Unreachable = refreshLists(ctx); r.Refused != "" || r.Unreachable != "" {
		return r
	}
	r.Candidate = candidateVersion(ctx)
	return r
}

// refreshLists refreshes apt's lists, which checks the repository's
// signature, and returns why apt refused the repository or could not reach
// it. Without --error-on=any apt keeps its old lists and succeeds in both
// cases.
func refreshLists(ctx context.Context) (refused, unreachable string) {
	out, err := exec.CommandContext(ctx, "apt-get", "update", "-q", "--error-on=any").CombinedOutput()
	if err == nil {
		return "", ""
	}
	reason := aptErrors(out, err)
	if untrusted(out) {
		return reason, ""
	}
	return "", reason
}

func candidateVersion(ctx context.Context) string {
	out, _ := exec.CommandContext(ctx, "apt-cache", "policy", "lanvoy").Output()
	for _, line := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Candidate: "); ok && v != "(none)" {
			return v
		}
	}
	return ""
}

// untrusted reports whether apt refused the repository for its signature or
// its contents, rather than for not reaching it.
func untrusted(out []byte) bool {
	text := string(out)
	for _, sign := range []string{"signature", "is not signed", "NO_PUBKEY", "Hash Sum mismatch", "unexpected size"} {
		if strings.Contains(text, sign) {
			return true
		}
	}
	return false
}

// aptErrors reads apt's errors from what it printed.
func aptErrors(out []byte, err error) string {
	var reasons []string
	for _, line := range strings.Split(string(out), "\n") {
		line, ok := strings.CutPrefix(strings.TrimSpace(line), "E: ")
		if ok && !strings.HasPrefix(line, "Some index files failed to download") {
			reasons = append(reasons, line)
		}
	}
	if len(reasons) == 0 {
		return err.Error()
	}
	return strings.Join(slices.Compact(reasons), "; ")
}

func installedVersion(ctx context.Context) string {
	out, _ := exec.CommandContext(ctx, "dpkg-query", "--show", "--showformat=${Version}", "lanvoy").Output()
	return strings.TrimSpace(string(out))
}

// installUpdate snapshots the machine, upgrades it from the repository, and
// checks Lanvoy answers at the version asked for. If anything fails, it
// returns the machine to the snapshot by booting it.
func installUpdate(ctx context.Context, req updates.Request, getenv func(string) string, step func(string)) error {
	if req.To == "" {
		return errors.New("the request names no version")
	}
	if err := os.WriteFile(updateMarker, []byte(req.To+"\n"), 0o644); err != nil { //nolint:gosec // Lanvoy reads it.
		return fmt.Errorf("mark the update: %w", err)
	}
	// The marker stays only across the reboot into the snapshot, which
	// clears it.
	rebooting := false
	defer func() {
		if !rebooting {
			_ = os.Remove(updateMarker)
		}
	}()
	outcome := updates.Outcome{At: time.Now().UTC(), StartedBy: req.StartedBy, From: req.From, To: req.To, Kind: req.Kind}

	// Nothing has changed yet, so a repository refused or out of reach, or
	// one that now offers another version, leaves the machine as it is.
	step("Refreshing the lists from Lanvoy's repository")
	refused, unreachable := refreshLists(ctx)
	newest := candidateVersion(ctx)
	switch {
	case refused != "":
		return fmt.Errorf("Lanvoy's repository was refused: %s", refused) //nolint:staticcheck // Lanvoy is a name.
	case unreachable != "":
		return fmt.Errorf("Lanvoy's repository is out of reach: %s", unreachable) //nolint:staticcheck // Lanvoy is a name.
	case newest != req.To:
		return fmt.Errorf("the repository now offers %s, not %s; the next check takes it", newest, req.To)
	}

	var top, snapshot, esp, bootCopy string
	if fsType(ctx) == "btrfs" {
		var err error
		if top, err = mountTopLevel(ctx); err != nil {
			return err
		}
		// Should Lanvoy lose the outcome of an update undone, it would ask
		// again at every boot.
		if triedBefore(top, req.To) {
			return fmt.Errorf("the update to %s was tried and undone before; the next version published replaces it", req.To)
		}
		step("Taking a snapshot of the machine")
		name := outcome.At.Format("20060102T150405Z") + "-before-" + req.To
		snapshot = filepath.Join(top, ".lanvoy-snapshots", name)
		// The kernel and its initrd live on the EFI system partition, which
		// the snapshot does not reach: a copy goes with it.
		if esp = espPath(ctx); esp != "" {
			bootCopy = filepath.Join(top, ".lanvoy-boot", name)
			if err := copyTree(esp, bootCopy); err != nil {
				_ = os.RemoveAll(bootCopy)
				return fmt.Errorf("copy the EFI system partition: %w", err)
			}
		}
		if err := os.MkdirAll(filepath.Dir(snapshot), 0o700); err != nil {
			return err
		}
		if err := runQuiet(ctx, "btrfs", "subvolume", "snapshot", "/", snapshot); err != nil {
			_ = os.RemoveAll(bootCopy)
			return fmt.Errorf("take a snapshot: %w", err)
		}
	}

	step("Upgrading from Lanvoy's repository")
	reason := upgrade(ctx)
	if reason == "" {
		step("Checking that Lanvoy answers")
		reason = healthy(ctx, getenv, req.To)
	}
	// The outcome comes last: Lanvoy takes it as the update's end.
	if reason == "" {
		outcome.Succeeded = true
		if top != "" {
			pruneSnapshots(ctx, top)
			_ = runQuiet(ctx, "umount", top)
		}
		_ = os.Remove(updateMarker)
		return writeOutcome(updateOutcomes, outcome, true)
	}

	outcome.Reason = reason
	if snapshot == "" {
		// Without Btrfs there is no snapshot to return to.
		_ = os.Remove(updateMarker)
		_ = writeOutcome(updateOutcomes, outcome, true)
		return errors.New(reason)
	}
	step("Returning to the snapshot taken before the update")
	// The machine stays held, even should the return fail: the upgrade has
	// left it as it is.
	rebooting = true
	if bootCopy != "" {
		if err := restoreTree(bootCopy, esp); err != nil {
			outcome.Reason += "; the EFI system partition could not be returned: " + err.Error()
		}
	}
	if err := writeOutcome(filepath.Join(top, ".lanvoy-outcomes"), outcome, false); err != nil {
		return err
	}
	if err := runQuiet(ctx, "btrfs", "subvolume", "set-default", snapshot); err != nil {
		return fmt.Errorf("make the snapshot the default subvolume: %w", err)
	}
	_ = runQuiet(ctx, "sync")
	return runQuiet(ctx, "systemctl", "reboot")
}

// upgrade installs what Lanvoy's repository holds newer, keeping settings an
// admin changed; it returns why it failed, or nothing.
func upgrade(ctx context.Context) string {
	cmd := exec.CommandContext(ctx, "apt-get", "full-upgrade", "-q", "-y",
		"-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold")
	cmd.Env = append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "apt-get full-upgrade failed: " + lastLines(out, 3)
	}
	return ""
}

// healthy waits until Lanvoy runs at version and answers over HTTPS; it
// returns why it did not, or nothing.
func healthy(ctx context.Context, getenv func(string) string, version string) string {
	if got := installedVersion(ctx); got != version {
		return fmt.Sprintf("Lanvoy is at %s after the update, not %s", got, version)
	}
	listen := getenv(listenVariable)
	if listen == "" {
		listen = defaultListen
	}
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Sprintf("read the address Lanvoy listens on: %v", err)
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // Lanvoy's own, on this machine.
	}}
	deadline := time.Now().Add(healthWait)
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+net.JoinHostPort("127.0.0.1", port)+"/api/v1/session", nil)
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusUnauthorized {
				return ""
			}
		}
		if time.Now().After(deadline) {
			return fmt.Sprintf("Lanvoy did not answer within %s after the update", healthWait)
		}
		time.Sleep(2 * time.Second)
	}
}

// writeOutcome leaves an outcome in dir, for Lanvoy when forLanvoy, which
// may then remove it.
func writeOutcome(dir string, o updates.Outcome, forLanvoy bool) error {
	data, _ := json.Marshal(o)
	name := filepath.Join(dir, fmt.Sprintf("%d.json", o.At.UnixNano()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if !forLanvoy {
		return os.WriteFile(name, data, 0o600)
	}
	if err := runQuiet(context.Background(), "chown", "lanvoy:lanvoy", dir); err != nil {
		return err
	}
	return writeOwned(name, data, 0o600, "lanvoy", "lanvoy")
}

// triedBefore reports whether an update to version was tried before: its
// snapshot remains, and an update that succeeded is not asked for again.
func triedBefore(top, version string) bool {
	tried, _ := filepath.Glob(filepath.Join(top, ".lanvoy-snapshots", "*-before-"+version))
	return len(tried) > 0
}

// fsType names the root file system's type.
func fsType(ctx context.Context) string {
	out, _ := exec.CommandContext(ctx, "findmnt", "--noheadings", "--output", "FSTYPE", "/").Output()
	return strings.TrimSpace(string(out))
}

// mountTopLevel mounts the root file system's top level at topLevel, which
// holds the snapshots whatever subvolume the machine runs from.
func mountTopLevel(ctx context.Context) (string, error) {
	if err := runQuiet(ctx, "mountpoint", "--quiet", topLevel); err == nil {
		return topLevel, nil
	}
	out, err := exec.CommandContext(ctx, "findmnt", "--noheadings", "--output", "SOURCE", "/").Output()
	if err != nil {
		return "", fmt.Errorf("find the root device: %w", err)
	}
	// A subvolume shows as /dev/vda2[/path].
	device, _, _ := strings.Cut(strings.TrimSpace(string(out)), "[")
	if err := os.MkdirAll(topLevel, 0o700); err != nil {
		return "", err
	}
	if err := runQuiet(ctx, "mount", "-o", "subvolid=5", device, topLevel); err != nil {
		return "", fmt.Errorf("mount the top level: %w", err)
	}
	return topLevel, nil
}

// pruneSnapshots deletes all but the newest keptSnapshots snapshots, and
// never the one the machine runs from, each with its copy of the EFI system
// partition.
func pruneSnapshots(ctx context.Context, top string) {
	entries, err := os.ReadDir(filepath.Join(top, ".lanvoy-snapshots"))
	if err != nil {
		return
	}
	out, _ := exec.CommandContext(ctx, "btrfs", "subvolume", "get-default", top).Output() //nolint:gosec // The helper's own mount.
	current := strings.TrimSpace(string(out))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	for i, name := range names {
		if i >= len(names)-keptSnapshots || strings.HasSuffix(current, "/"+name) {
			continue
		}
		if runQuiet(ctx, "btrfs", "subvolume", "delete", filepath.Join(top, ".lanvoy-snapshots", name)) == nil {
			_ = os.RemoveAll(filepath.Join(top, ".lanvoy-boot", name))
		}
	}
}

// deleteSnapshots deletes the snapshots taken before a time, except the one
// the machine runs from, each with its copy of the EFI system partition. A
// machine without Btrfs has none.
func deleteSnapshots(ctx context.Context, before time.Time) error {
	if before.IsZero() {
		return errors.New("no time to delete the snapshots before")
	}
	if fsType(ctx) != "btrfs" {
		return nil
	}
	top, err := mountTopLevel(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = runQuiet(ctx, "umount", top) }()
	entries, err := os.ReadDir(filepath.Join(top, ".lanvoy-snapshots"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	out, _ := exec.CommandContext(ctx, "btrfs", "subvolume", "get-default", top).Output() //nolint:gosec // The helper's own mount.
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	for _, name := range takenBefore(names, before, strings.TrimSpace(string(out))) {
		if err := runQuiet(ctx, "btrfs", "subvolume", "delete", filepath.Join(top, ".lanvoy-snapshots", name)); err != nil {
			return fmt.Errorf("delete the snapshot %s: %w", name, err)
		}
		_ = os.RemoveAll(filepath.Join(top, ".lanvoy-boot", name))
	}
	return nil
}

// takenBefore picks the snapshots taken before a time, by their names, but
// never current, the subvolume the machine runs from.
func takenBefore(names []string, before time.Time, current string) []string {
	var picked []string
	for _, name := range names {
		stamp, _, _ := strings.Cut(name, "-before-")
		taken, err := time.Parse("20060102T150405Z", stamp)
		if err != nil || !taken.Before(before) || strings.HasSuffix(current, "/"+name) {
			continue
		}
		picked = append(picked, name)
	}
	return picked
}

// espPath returns where the EFI system partition is mounted, or nothing on
// a machine without one.
func espPath(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "bootctl", "--print-esp-path").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// copyTree copies the folders and files under from to to.
func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		return copyFile(path, target)
	})
}

// restoreTree makes to hold what from holds. It copies every file back
// first, so the earlier boot files are whole at every moment, then removes
// what from lacks, such as a newer kernel.
func restoreTree(from, to string) error {
	if err := copyTree(from, to); err != nil {
		return err
	}
	var extra []string
	err := filepath.WalkDir(to, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(to, path)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(filepath.Join(from, rel)); errors.Is(err, fs.ErrNotExist) {
			extra = append(extra, path)
			if d.IsDir() {
				return filepath.SkipDir
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, path := range extra {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}

// copyFile copies a file whole: through a temporary file, renamed once
// written and synced.
func copyFile(from, to string) error {
	src, err := os.Open(from) //nolint:gosec // The helper's own trees.
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	temp := to + ".lanvoy-new"
	dst, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // The helper's own trees.
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	return os.Rename(temp, to)
}

// runQuiet runs a command, and returns what it printed on failure.
func runQuiet(ctx context.Context, name string, args ...string) error {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput() //nolint:gosec // The helper's own commands.
	if err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, lastLines(out, 3))
	}
	return nil
}

// lastLines returns the last n lines of out, on one line.
func lastLines(out []byte, n int) string {
	lines := strings.Split(strings.TrimSpace(string(bytes.TrimSpace(out))), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], " / ")
}
