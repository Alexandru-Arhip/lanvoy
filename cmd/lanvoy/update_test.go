package main

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestAnUpdateUndoneIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	top := t.TempDir()
	if err := os.MkdirAll(filepath.Join(top, ".lanvoy-snapshots", "20261126T100000Z-before-0.1.2"), 0o700); err != nil {
		t.Fatal(err)
	}
	for version, want := range map[string]bool{"0.1.2": true, "0.1.3": false, "1.2": false, "10.1.2": false} {
		if got := triedBefore(top, version); got != want {
			t.Errorf("tried before %s: %t, want %t", version, got, want)
		}
	}
}

func TestReplacingANameDeletesTheSnapshotsTakenBeforeItButTheOneInUse(t *testing.T) {
	t.Parallel()
	names := []string{"20261101T020000Z-before-0.1.1", "20261126T100000Z-before-0.1.2", "20261213T093000Z-before-0.1.3",
		"20261213T100000Z-before-0.1.4", "something-else"}
	before := time.Date(2026, 12, 13, 9, 45, 0, 0, time.UTC)
	got := takenBefore(names, before, "ID 260 gen 900 top level 5 path .lanvoy-snapshots/20261126T100000Z-before-0.1.2")
	if want := []string{"20261101T020000Z-before-0.1.1", "20261213T093000Z-before-0.1.3"}; !slices.Equal(got, want) {
		t.Errorf("the snapshots deleted are %q, want %q", got, want)
	}
}

func TestAptsRefusalIsToldFromAnUnreachableRepository(t *testing.T) {
	t.Parallel()
	// As apt 3.0 prints them with --error-on=any.
	refused := []byte(`Err:1 http://192.168.150.1:8080 trixie InRelease
  Sub-process /usr/bin/sqv returned an error code (1), error message is: Missing key CADBAF31, which is needed to verify signature.
W: An error occurred during the signature verification. The repository is not updated and the previous index files will be used.
E: Failed to fetch http://192.168.150.1:8080/dists/trixie/InRelease  Sub-process /usr/bin/sqv returned an error code (1), error message is: Missing key CADBAF31, which is needed to verify signature.
E: Some index files failed to download. They have been ignored, or old ones used instead.
`)
	unreachable := []byte(`Err:1 http://192.168.150.1:8080 trixie InRelease
  Could not connect to 192.168.150.1:8080 (192.168.150.1). - connect (111: Connection refused)
E: Failed to fetch http://192.168.150.1:8080/dists/trixie/InRelease  Unable to connect to 192.168.150.1:8080:
E: Some index files failed to download. They have been ignored, or old ones used instead.
`)
	if !untrusted(refused) || untrusted(unreachable) {
		t.Errorf("untrusted: refused %t, unreachable %t; want true, false", untrusted(refused), untrusted(unreachable))
	}
	want := "Failed to fetch http://192.168.150.1:8080/dists/trixie/InRelease  Unable to connect to 192.168.150.1:8080:"
	if got := aptErrors(unreachable, nil); got != want {
		t.Errorf("apt's errors read %q, want %q", got, want)
	}
}

// tree lists the files under dir with their contents.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		data, err := os.ReadFile(path) //nolint:gosec // The test's own folder.
		files[rel] = string(data)
		return err
	})
	if err != nil {
		t.Fatalf("list %s: %v", dir, err)
	}
	return files
}

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUndoingAnUpdateReturnsTheEFISystemPartition(t *testing.T) {
	t.Parallel()
	esp, saved := t.TempDir(), filepath.Join(t.TempDir(), "copy")
	before := map[string]string{
		"loader/loader.conf":                  "default lanvoy-6.12.118.conf\n",
		"loader/entries/lanvoy-6.12.118.conf": "linux /lanvoy/6.12.118/linux\n",
		"lanvoy/6.12.118/linux":               "the kernel before",
		"EFI/systemd/systemd-bootx64.efi":     "systemd-boot",
	}
	write(t, esp, before)
	if err := copyTree(esp, saved); err != nil {
		t.Fatalf("copy: %v", err)
	}
	// The update installs a newer kernel, changes the loader, and drops one.
	write(t, esp, map[string]string{
		"loader/loader.conf":                  "default lanvoy-6.12.120.conf\n",
		"loader/entries/lanvoy-6.12.120.conf": "linux /lanvoy/6.12.120/linux\n",
		"lanvoy/6.12.120/linux":               "the kernel after",
	})
	if err := os.Remove(filepath.Join(esp, "lanvoy", "6.12.118", "linux")); err != nil {
		t.Fatal(err)
	}
	if err := restoreTree(saved, esp); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got := tree(t, esp); !maps.Equal(got, before) {
		t.Errorf("the EFI system partition holds %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(before)))
	}
	if _, err := os.Stat(filepath.Join(esp, "lanvoy", "6.12.120")); err == nil {
		t.Error("the newer kernel's folder is still there")
	}
}
