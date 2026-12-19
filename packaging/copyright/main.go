// Command copyright writes the copyright file of Lanvoy's Debian package to
// its standard output: Lanvoy's license and name, where the sources of the
// Debian packages Lanvoy carries are, and, in full, the license of each Go
// module built into Lanvoy and its installer and of each npm package built
// into its interface. `make package` runs it from the repository's root once
// the interface is built, so web/node_modules holds what the interface
// bundles. A module or a package without a license file stops it. See
// CONTRIBUTING.md.
//
//	copyright SNAPSHOT
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// snapshotName is a Debian snapshot's name, as the Makefile's SNAPSHOT.
var snapshotName = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z$`)

// licenseName is a license file's name, as projects call it: LICENSE,
// LICENSE.md, LICENSE-MIT, COPYING, NOTICE, PATENTS and the like.
var licenseName = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents|unlicense)(-[a-z0-9.-]+)?(\.(md|txt|markdown|rst))?$`)

// rule opens each license in the file.
var rule = strings.Repeat("-", 78)

// header opens the file; the snapshot fills it in.
const header = `Lanvoy™
https://github.com/Alexandru-Arhip/lanvoy

Copyright © 2026 Alexandru Arhip

Lanvoy is free software, licensed under the GNU Affero General Public
License, version 3 only (AGPL-3.0-only), whose text closes this file.
Lanvoy™ and its logo are trademarks of Alexandru Arhip, which the license
does not cover.

Debian's packages

Lanvoy's boot image, /usr/lib/lanvoy/boot.img, holds packages of Debian 13,
as do the Lanvoy machine image and Lanvoy's package repository, each under
its own license, which its /usr/share/doc/PACKAGE/copyright gives. The boot
image's firmware for network cards comes from Debian's non-free-firmware
section, under its makers' terms. Their sources are in Debian's snapshot
archive, at the snapshot this version of Lanvoy is built from:

  https://snapshot.debian.org/archive/debian/%[1]s/
  https://snapshot.debian.org/archive/debian-security/%[1]s/

What Lanvoy builds in

Lanvoy and its installer build in the Go standard library and the Go
modules below, and its interface the npm packages below, each under the
license that follows its name.
`

func main() {
	if len(os.Args) != 2 || !snapshotName.MatchString(os.Args[1]) {
		fmt.Fprintln(os.Stderr, "usage: copyright SNAPSHOT, a Debian snapshot such as 20261125T000000Z")
		os.Exit(2)
	}
	out := bufio.NewWriter(os.Stdout)
	err := write(context.Background(), out, ".", os.Args[1])
	if err == nil {
		err = out.Flush()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "copyright: %v\n", err)
		os.Exit(1)
	}
}

// A notice is one license file of what Lanvoy builds in.
type notice struct {
	// what names it: the module or the package, its version, and the file's
	// path within it.
	what string
	// file is the file's path on this computer.
	file string
}

// write writes the copyright file of the repository in repo.
func write(ctx context.Context, w io.Writer, repo, snapshot string) error {
	packages, err := goPackages(ctx, repo)
	if err != nil {
		return err
	}
	goroot, goversion, err := goToolchain(ctx, repo)
	if err != nil {
		return err
	}
	notices, err := modules(packages, goroot, goversion)
	if err != nil {
		return err
	}
	bundled, err := npmPackages(filepath.Join(repo, "web"))
	if err != nil {
		return err
	}
	notices = append(notices, bundled...)
	notices = append(notices, notice{what: "Lanvoy, LICENSE", file: filepath.Join(repo, "LICENSE")})
	if _, err := fmt.Fprintf(w, header, snapshot); err != nil {
		return err
	}
	for _, n := range notices {
		text, err := os.ReadFile(filepath.Clean(n.file))
		if err != nil {
			return err
		}
		if !bytes.HasSuffix(text, []byte("\n")) {
			text = append(text, '\n')
		}
		if _, err := fmt.Fprintf(w, "\n%s\n%s\n\n%s", rule, n.what, text); err != nil {
			return err
		}
	}
	return nil
}

// A listed package is one `go list` names, with what of it the file needs.
type listed struct {
	ImportPath string
	Dir        string
	Standard   bool
	Module     *module
}

// A module is a listed package's.
type module struct {
	Path    string
	Version string
	Dir     string
	Main    bool
	Replace *module
}

// goPackages lists the packages Lanvoy and its installer build in, as their
// release builds do.
func goPackages(ctx context.Context, repo string) ([]listed, error) {
	list := exec.CommandContext(ctx, "go", "list", "-deps", "-tags", "webui", "-json=ImportPath,Dir,Standard,Module", "./cmd/...")
	list.Dir = repo
	list.Stderr = os.Stderr
	out, err := list.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	var packages []listed
	for d := json.NewDecoder(bytes.NewReader(out)); ; {
		var p listed
		if err := d.Decode(&p); errors.Is(err, io.EOF) {
			return packages, nil
		} else if err != nil {
			return nil, fmt.Errorf("go list: %w", err)
		}
		packages = append(packages, p)
	}
}

// goToolchain gives the Go toolchain's folder and version.
func goToolchain(ctx context.Context, repo string) (root, version string, err error) {
	env := exec.CommandContext(ctx, "go", "env", "GOROOT", "GOVERSION")
	env.Dir = repo
	out, err := env.Output()
	if err != nil {
		return "", "", fmt.Errorf("go env: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		return "", "", fmt.Errorf("go env gave %q", out)
	}
	return strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1]), nil
}

// modules gives the license files of the Go standard library, from goroot,
// and of each module the packages come from, each file once. Each package
// must find one in its folder or above it, up to its module's.
func modules(packages []listed, goroot, goversion string) ([]notice, error) {
	var notices []notice
	var missing []string
	seen := map[string]bool{}
	standard := false
	for _, p := range packages {
		if p.Standard {
			standard = true
			continue
		}
		m := p.Module
		if m == nil || m.Main {
			continue
		}
		if m.Replace != nil {
			m = m.Replace
		}
		files, err := licenseFiles(p.Dir, m.Dir)
		if err != nil {
			return nil, err
		}
		if len(files) == 0 {
			missing = append(missing, p.ImportPath)
		}
		for _, f := range files {
			if !seen[f] {
				seen[f] = true
				notices = append(notices, notice{what: strings.TrimSpace(m.Path+" "+m.Version) + ", " + within(m.Dir, f), file: f})
			}
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("no license file for the Go packages %s", strings.Join(missing, ", "))
	}
	slices.SortFunc(notices, func(a, b notice) int { return strings.Compare(a.what, b.what) })
	if !standard {
		return notices, nil
	}
	files, err := licenseFiles(goroot, goroot)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no license file for the Go standard library in %s", goroot)
	}
	var std []notice
	for _, f := range files {
		std = append(std, notice{what: "Go standard library " + goversion + ", " + within(goroot, f), file: f})
	}
	return append(std, notices...), nil
}

// npmPackages gives the license files of each package the interface bundles,
// as npm installed it in web/node_modules: each package-lock.json does not
// mark as for development alone. Another platform's optional package is not
// installed, and is left out.
func npmPackages(web string) ([]notice, error) {
	data, err := fs.ReadFile(os.DirFS(web), "package-lock.json")
	if err != nil {
		return nil, err
	}
	var lock struct {
		Packages map[string]struct {
			Version     string `json:"version"`
			Dev         bool   `json:"dev"`
			DevOptional bool   `json:"devOptional"`
			Optional    bool   `json:"optional"`
			Link        bool   `json:"link"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, fmt.Errorf("package-lock.json: %w", err)
	}
	const installed = "node_modules/"
	var notices []notice
	var missing []string
	for key, p := range lock.Packages {
		at := strings.LastIndex(key, installed)
		if at < 0 || p.Dev || p.DevOptional || p.Link {
			continue
		}
		name := key[at+len(installed):] + " " + p.Version + " (npm)"
		dir := filepath.Join(web, filepath.FromSlash(key))
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			if p.Optional {
				continue
			}
			return nil, fmt.Errorf("%s is not installed: run npm ci in %s first", name, web)
		}
		files, err := licenseFiles(dir, dir)
		if err != nil {
			return nil, err
		}
		if len(files) == 0 {
			missing = append(missing, name)
		}
		for _, f := range files {
			notices = append(notices, notice{what: name + ", " + within(dir, f), file: f})
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return nil, fmt.Errorf("no license file for the npm packages %s", strings.Join(missing, ", "))
	}
	slices.SortFunc(notices, func(a, b notice) int { return strings.Compare(a.what, b.what) })
	return notices, nil
}

// licenseFiles gives the license files in dir and in each folder above it up
// to root, sorted.
func licenseFiles(dir, root string) ([]string, error) {
	dir, root = filepath.Clean(dir), filepath.Clean(root)
	if up, err := filepath.Rel(root, dir); err != nil || up == ".." || strings.HasPrefix(up, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("%s is not within %s", dir, root)
	}
	var files []string
	for {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.Type().IsRegular() && licenseName.MatchString(e.Name()) {
				files = append(files, filepath.Join(dir, e.Name()))
			}
		}
		if dir == root {
			break
		}
		dir = filepath.Dir(dir)
	}
	slices.Sort(files)
	return files, nil
}

// within gives file's path from root, with forward slashes.
func within(root, file string) string {
	path, err := filepath.Rel(root, file)
	if err != nil {
		return file
	}
	return filepath.ToSlash(path)
}
