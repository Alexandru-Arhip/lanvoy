package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The index names every page; a page comes as HTML, generated now, which
// only Lanvoy's own pages may frame and which runs no script.
func TestTheDocumentationComesThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	cluster, _, guest := f.addCluster(t)

	_, body := f.do(t, http.MethodGet, "/documentation", "")
	groups := decode[[]DocumentationGroup](t, body)
	if len(groups) < 3 || groups[0].Name != "Company" || groups[0].Pages[0].Page != "overview" ||
		groups[1].Name != "Clusters" || groups[1].Pages[0].Page != fmt.Sprintf("cluster-%d", cluster) {
		t.Fatalf("the index: %s", body)
	}

	resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/documentation/cluster-%d?theme=dark", cluster), "")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("the cluster's page: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors 'self'") || !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "script-src") {
		t.Errorf("the page's policy: %s", csp)
	}
	for _, want := range []string{
		`<html lang="en" data-theme="dark">`, "<h1>lab-pve</h1>", "Generated on ", "<svg ",
		fmt.Sprintf(`<a href="/documentation/machine-%d" target="_top">db</a>`, guest),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the cluster's page lacks %s", want)
		}
	}
	if resp, body := f.do(t, http.MethodGet, "/documentation/machine-999", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a page the model lacks: %d %s", resp.StatusCode, body)
	}
	if resp, _ := f.another().do(t, http.MethodGet, "/documentation/overview", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("signed out: %d", resp.StatusCode)
	}
}
