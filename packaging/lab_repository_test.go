//go:build lab

package packaging

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// repositoryAddress is where the test serves the repository, on the lab's
// own network, as image builds for the lab expect it.
const repositoryAddress = "192.168.150.1:8080"

// TestLabRepository installs Lanvoy on lab-2 from Lanvoy's repository alone,
// trusting only its key, then finds apt refusing the repository unsigned,
// signed with another key, and with a package altered.
func TestLabRepository(t *testing.T) {
	repository := os.Getenv("LANVOY_REPOSITORY")
	if repository == "" {
		t.Fatal("LANVOY_REPOSITORY is not set; run make lab-test")
	}
	other := signWithAnotherKey(t, filepath.Join(repository, "dists", "trixie", "Release"))
	serveRepository(t, repository, other)
	m := &machine{t: t}

	// lab-2 forgets Debian's repositories and trusts only Lanvoy's key.
	m.copy(filepath.Join(repository, "lanvoy-archive-keyring.pgp"), "/var/tmp/lanvoy-archive-keyring.pgp")
	m.run("", "sudo install -m 0644 /var/tmp/lanvoy-archive-keyring.pgp /usr/share/keyrings/ && "+
		"sudo mv /etc/apt/sources.list.d/debian.sources /var/tmp/debian.sources")
	t.Cleanup(func() {
		m.runQuietly("sudo apt-get purge -y -q lanvoy; sudo rm -f /etc/apt/sources.list.d/lanvoy.sources /usr/share/keyrings/lanvoy-archive-keyring.pgp; " +
			"sudo mv /var/tmp/debian.sources /etc/apt/sources.list.d/; sudo apt-get update -q")
	})
	use := func(variant string) {
		m.run("", "printf 'Types: deb\\nURIs: http://"+repositoryAddress+"/"+variant+"/\\nSuites: trixie\\nComponents: main\\n"+
			"Signed-By: /usr/share/keyrings/lanvoy-archive-keyring.pgp\\n' | sudo tee /etc/apt/sources.list.d/lanvoy.sources >/dev/null")
	}

	use("signed")
	m.run("", "sudo apt-get update -q && sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -q lanvoy")
	if origin := m.run("", "apt-cache policy lanvoy"); !strings.Contains(origin, repositoryAddress) {
		t.Errorf("lanvoy comes from %q, want Lanvoy's repository", origin)
	}

	for variant, want := range map[string]string{
		"unsigned": "is not signed",
		// Debian 13's apt checks signatures with sqv, which names the key it
		// lacks.
		"other-key": "which is needed to verify signature",
	} {
		use(variant)
		out, err := m.try("sudo apt-get update -q 2>&1")
		if err == nil || !strings.Contains(out, want) {
			t.Errorf("the repository %s: %v\n%s\nwant apt to refuse it", variant, err, out)
		}
	}
	use("altered")
	// Without its cache, apt downloads the package again rather than reuse
	// the copy it installed.
	m.run("", "sudo apt-get update -q && sudo apt-get clean")
	out, err := m.try("sudo DEBIAN_FRONTEND=noninteractive apt-get install --reinstall -y -q lanvoy 2>&1")
	if err == nil || !strings.Contains(out, "mismatch") {
		t.Errorf("an altered package: %v\n%s\nwant apt to refuse it", err, out)
	}
}

// signWithAnotherKey signs Release with a key apt does not trust, as InRelease
// and Release.gpg, and returns the two.
func signWithAnotherKey(t *testing.T, release string) map[string][]byte {
	t.Helper()
	home := t.TempDir()
	gpg := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "gpg", append([]string{"--homedir", home, "--batch", "--passphrase", ""}, args...)...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("gpg %v: %v %s", args, err, stderr.String())
		}
		return out
	}
	gpg("--quick-generate-key", "Not Lanvoy <other@lanvoy.invalid>", "ed25519", "sign", "never")
	return map[string][]byte{
		"InRelease":   gpg("--clearsign", "--output", "-", release),
		"Release.gpg": gpg("--detach-sign", "--armor", "--output", "-", release),
	}
}

// serveRepository serves the repository on the lab's network in four forms:
// as built, unsigned, signed with another key, and with Lanvoy's package
// altered.
func serveRepository(t *testing.T, root string, other map[string][]byte) {
	t.Helper()
	files := http.FileServer(http.Dir(root))
	mux := http.NewServeMux()
	mux.Handle("/signed/", http.StripPrefix("/signed", files))
	mux.Handle("/unsigned/", http.StripPrefix("/unsigned", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name := filepath.Base(r.URL.Path); name == "InRelease" || name == "Release.gpg" {
			http.NotFound(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})))
	mux.Handle("/other-key/", http.StripPrefix("/other-key", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if signed, ok := other[filepath.Base(r.URL.Path)]; ok && strings.HasPrefix(r.URL.Path, "/dists/") {
			http.ServeContent(w, r, filepath.Base(r.URL.Path), time.Time{}, bytes.NewReader(signed))
			return
		}
		files.ServeHTTP(w, r)
	})))
	mux.Handle("/altered/", http.StripPrefix("/altered", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/lanvoy_") && strings.HasSuffix(r.URL.Path, ".deb") {
			// http.Dir keeps the path inside the repository.
			f, err := http.Dir(root).Open(r.URL.Path)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			defer func() { _ = f.Close() }()
			data, err := io.ReadAll(f)
			if err != nil || len(data) == 0 {
				http.NotFound(w, r)
				return
			}
			data[len(data)/2] ^= 1
			http.ServeContent(w, r, filepath.Base(r.URL.Path), time.Time{}, bytes.NewReader(data))
			return
		}
		files.ServeHTTP(w, r)
	})))
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", repositoryAddress)
	if err != nil {
		t.Fatalf("serve the repository at %s: %v", repositoryAddress, err)
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Shutdown(context.WithoutCancel(t.Context())) })
}
