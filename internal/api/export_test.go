package api

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
)

func zipNames(t *testing.T, data string) []string {
	t.Helper()
	r, err := zip.NewReader(bytes.NewReader([]byte(data)), int64(len(data)))
	if err != nil {
		t.Fatalf("not an archive: %v", err)
	}
	var out []string
	for _, f := range r.File {
		out = append(out, f.Name)
	}
	return out
}

// Any engineer downloads the documentation; an admin sets the daily export
// up through a previewed access change; "Export now" needs it set up.
func TestTheDocumentationIsExportedThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	cluster, _, _ := f.addCluster(t)

	resp, body := f.do(t, http.MethodGet, "/documentation/archive/html", "")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/zip" ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), `attachment; filename="lanvoy-documentation-`) {
		t.Fatalf("the bundle: %d %v", resp.StatusCode, resp.Header)
	}
	names := strings.Join(zipNames(t, body), " ")
	for _, want := range []string{"/index.html", "/print.html", fmt.Sprintf("/cluster-%d.html", cluster)} {
		if !strings.Contains(names, want) {
			t.Errorf("the bundle lacks %s: %s", want, names)
		}
	}
	_, body = f.do(t, http.MethodGet, "/documentation/archive/markdown", "")
	if names := strings.Join(zipNames(t, body), " "); !strings.Contains(names, "/README.md") || !strings.Contains(names, "-markdown/") {
		t.Errorf("the Markdown: %s", names)
	}
	resp, body = f.do(t, http.MethodGet, fmt.Sprintf("/documentation/cluster-%d/download/html", cluster), "")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") || !strings.Contains(body, "<h1>lab-pve</h1>") {
		t.Errorf("the cluster's page: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	resp, body = f.do(t, http.MethodGet, fmt.Sprintf("/documentation/cluster-%d/download/markdown", cluster), "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(strings.Join(zipNames(t, body), " "), fmt.Sprintf("cluster-%d/cluster-%d.md", cluster, cluster)) {
		t.Errorf("the cluster's Markdown: %d", resp.StatusCode)
	}
	if resp, _ := f.do(t, http.MethodGet, "/documentation/machine-999/download/html", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a page the model lacks: %d", resp.StatusCode)
	}

	_, body = f.do(t, http.MethodGet, "/documentation-export", "")
	setup := decode[ExportSetup](t, body)
	if !strings.HasPrefix(setup.PublicKey, "ssh-ed25519 ") || setup.KeepDays != 14 || setup.Settings != nil {
		t.Errorf("the export's setup: %s", body)
	}
	if resp, body := f.do(t, http.MethodPost, "/documentation-export/run", ""); resp.StatusCode != http.StatusConflict {
		t.Errorf("an export before it is set up: %d %s", resp.StatusCode, body)
	}
	// A place that speaks no SSH gives no host key.
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		if c, err := l.Accept(); err == nil {
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = l.Close() })
	_, port, _ := net.SplitHostPort(l.Addr().String())
	if resp, body := f.do(t, http.MethodPost, "/documentation-export/host-key", `{"host": "127.0.0.1", "port": `+port+`}`); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("a place without SSH: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, "/documentation-export", `{"enabled": true, "at": "25:00", "kind": "sftp"}`); resp.StatusCode != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "the time is hours and minutes") {
		t.Errorf("a time that is none: %d %s", resp.StatusCode, body)
	}
	// Turned off, it keeps its place: an S3 bucket here, not reached.
	resp, body = f.do(t, http.MethodPost, "/documentation-export", `{"enabled": false, "at": "02:30", "kind": "s3", "endpoint": "https://s3.lab",
		"bucket": "docs", "prefix": "lanvoy/", "accessKey": "access", "secretKey": "a secret key"}`)
	if resp.StatusCode != http.StatusCreated || !strings.Contains(body, "Export the documentation on request only") {
		t.Fatalf("the preview: %d %s", resp.StatusCode, body)
	}
	ada, _ := f.newPerson(t, "Ada Example", "ada", "engineer")
	if resp, _ := ada.do(t, http.MethodPost, "/documentation-export", `{"enabled": false, "at": "02:30", "kind": "s3"}`); resp.StatusCode != http.StatusForbidden {
		t.Errorf("an engineer sets the export up: %d", resp.StatusCode)
	}
	if resp, _ := ada.do(t, http.MethodGet, "/documentation/archive/html", ""); resp.StatusCode != http.StatusOK {
		t.Errorf("an engineer downloads the documentation: %d", resp.StatusCode)
	}
}
