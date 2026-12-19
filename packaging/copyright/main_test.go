package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// put writes each file under root, its text its own path.
func put(t *testing.T, root string, paths ...string) {
	t.Helper()
	for _, path := range paths {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(path+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// whats gives what each notice names.
func whats(notices []notice) []string {
	var names []string
	for _, n := range notices {
		names = append(names, n.what)
	}
	return names
}

func TestLicenseFilesClimbToTheirRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	put(t, root, "mod/LICENSE", "mod/PATENTS", "mod/go.mod", "mod/sub/LICENSE-MIT", "mod/sub/README.md",
		"mod/sub/pkg/NOTICE.txt", "mod/sub/pkg/license.go", "other/LICENSE")
	files, err := licenseFiles(filepath.Join(root, "mod/sub/pkg"), filepath.Join(root, "mod"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		got = append(got, within(root, f))
	}
	want := []string{"mod/LICENSE", "mod/PATENTS", "mod/sub/LICENSE-MIT", "mod/sub/pkg/NOTICE.txt"}
	if !slices.Equal(got, want) {
		t.Errorf("license files: %q, want %q", got, want)
	}
	if _, err := licenseFiles(filepath.Join(root, "other"), filepath.Join(root, "mod")); err == nil {
		t.Error("a folder outside its module: no error, want one")
	}
}

func TestModulesNameEachLicenseOnce(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	put(t, root, "go/LICENSE", "go/PATENTS", "go/README.md", "a/LICENSE", "a/internal/snap/LICENSE", "c/COPYING")
	a := &module{Path: "example.com/a", Version: "v1.0.0", Dir: filepath.Join(root, "a")}
	packages := []listed{
		{ImportPath: "fmt", Dir: filepath.Join(root, "go/src/fmt"), Standard: true},
		{ImportPath: "github.com/Alexandru-Arhip/lanvoy/cmd/lanvoy", Module: &module{Path: "github.com/Alexandru-Arhip/lanvoy", Main: true}},
		{ImportPath: "example.com/a", Dir: a.Dir, Module: a},
		{ImportPath: "example.com/a/internal/snap", Dir: filepath.Join(root, "a/internal/snap"), Module: a},
		{ImportPath: "example.com/a/zstd", Dir: filepath.Join(root, "a/zstd"), Module: a},
		{ImportPath: "example.com/b", Dir: filepath.Join(root, "c"), Module: &module{
			Path: "example.com/b", Version: "v1.0.0", Replace: &module{Path: "example.com/c", Version: "v2.0.0", Dir: filepath.Join(root, "c")},
		}},
	}
	if err := os.MkdirAll(filepath.Join(root, "a/zstd"), 0o750); err != nil {
		t.Fatal(err)
	}
	notices, err := modules(packages, filepath.Join(root, "go"), "go1.27.5")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Go standard library go1.27.5, LICENSE",
		"Go standard library go1.27.5, PATENTS",
		"example.com/a v1.0.0, LICENSE",
		"example.com/a v1.0.0, internal/snap/LICENSE",
		"example.com/c v2.0.0, COPYING",
	}
	if got := whats(notices); !slices.Equal(got, want) {
		t.Errorf("notices: %q, want %q", got, want)
	}
}

func TestModulesStopAtAPackageWithoutALicense(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	put(t, root, "d/d.go")
	packages := []listed{{ImportPath: "example.com/d", Dir: filepath.Join(root, "d"), Module: &module{Path: "example.com/d", Version: "v0.1.0", Dir: filepath.Join(root, "d")}}}
	if _, err := modules(packages, root, "go1.27.5"); err == nil || !strings.Contains(err.Error(), "example.com/d") {
		t.Errorf("a module without a license: %v, want an error naming it", err)
	}
}

// lock is a package-lock.json: the project, what the interface bundles,
// nested too, its tools, and another platform's optional package.
const lock = `{
  "lockfileVersion": 3,
  "packages": {
    "": {"name": "lanvoy-web"},
    "node_modules/react": {"version": "19.0.0", "license": "MIT"},
    "node_modules/@scope/font": {"version": "1.0.0", "license": "OFL-1.1"},
    "node_modules/a/node_modules/b": {"version": "2.0.0"},
    "node_modules/vite": {"version": "7.0.0", "dev": true},
    "node_modules/fsevents": {"version": "2.3.3", "devOptional": true, "optional": true},
    "node_modules/@rollup/rollup-darwin-arm64": {"version": "4.0.0", "optional": true}
  }
}`

func TestNPMPackagesAreWhatTheInterfaceBundles(t *testing.T) {
	t.Parallel()
	web := t.TempDir()
	put(t, web, "node_modules/react/LICENSE", "node_modules/react/index.js",
		"node_modules/@scope/font/LICENSE", "node_modules/@scope/font/NOTICE", "node_modules/a/node_modules/b/LICENSE.md",
		"node_modules/vite/LICENSE.md")
	if err := os.WriteFile(filepath.Join(web, "package-lock.json"), []byte(lock), 0o600); err != nil {
		t.Fatal(err)
	}
	notices, err := npmPackages(web)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"@scope/font 1.0.0 (npm), LICENSE",
		"@scope/font 1.0.0 (npm), NOTICE",
		"b 2.0.0 (npm), LICENSE.md",
		"react 19.0.0 (npm), LICENSE",
	}
	if got := whats(notices); !slices.Equal(got, want) {
		t.Errorf("notices: %q, want %q", got, want)
	}
}

func TestNPMPackagesStopWithoutALicenseOrInstalled(t *testing.T) {
	t.Parallel()
	for name, files := range map[string][]string{
		"without a license": {"node_modules/react/LICENSE", "node_modules/@scope/font/index.css", "node_modules/a/node_modules/b/LICENSE"},
		"not installed":     {"node_modules/react/LICENSE", "node_modules/a/node_modules/b/LICENSE"},
	} {
		web := t.TempDir()
		put(t, web, files...)
		if err := os.WriteFile(filepath.Join(web, "package-lock.json"), []byte(lock), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := npmPackages(web); err == nil || !strings.Contains(err.Error(), "@scope/font 1.0.0") {
			t.Errorf("a package %s: %v, want an error naming it", name, err)
		}
	}
}
