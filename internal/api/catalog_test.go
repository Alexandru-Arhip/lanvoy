package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestTheCatalogListsItsVersionsAndOnlyAdminsSetItsProxy(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	ada, _ := f.newPerson(t, "Ada Example", "ada", "engineer")
	resp, body := f.do(t, http.MethodGet, "/catalog", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the catalog: %d %s", resp.StatusCode, body)
	}
	c := decode[CatalogListing](t, body)
	ids := make([]string, len(c.Releases))
	for k, r := range c.Releases {
		ids[k] = r.Id
	}
	if !slices.Equal(ids, []string{"debian-13", "ubuntu-22.04", "ubuntu-24.04", "ubuntu-26.04", "proxmox-ve-9", "proxmox-backup-server-4"}) || c.Proxy != "" {
		t.Errorf("the catalog lists %q, proxy %q", ids, c.Proxy)
	}
	if r := c.Releases[0]; r.Name != "Debian 13" || r.Until.String() != "2028-08-09" || !r.Offered || r.State != "not downloaded" ||
		r.Cloud == nil || r.Cloud.Id != "debian-13-cloud" || r.Cloud.State != "not downloaded" || r.Template == nil || r.Template.Id != "debian-13-template" {
		t.Errorf("Debian 13 shows as %+v", r)
	}
	if r := c.Releases[1]; r.Cloud == nil || r.Template != nil {
		t.Errorf("Ubuntu 22.04, with a cloud image and no template, shows as %+v", r)
	}
	if r := c.Releases[4]; r.Cloud != nil || r.Template != nil {
		t.Errorf("Proxmox VE 9, an installer alone, shows as %+v", r)
	}
	if resp, _ := f.do(t, http.MethodPost, "/catalog/debian-12/download", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("downloading a release the catalog lacks: %d, want 404", resp.StatusCode)
	}
	if resp, _ := ada.do(t, http.MethodPost, "/catalog/proxy", `{"proxy": "http://proxy.example.com:3128"}`); resp.StatusCode != http.StatusForbidden {
		t.Errorf("an engineer setting the proxy: %d, want 403", resp.StatusCode)
	}
	if resp, body := f.do(t, http.MethodPost, "/catalog/proxy", `{"proxy": "proxy.example.com"}`); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "is not a proxy's address") {
		t.Errorf("a proxy that is no URL: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, "/catalog/proxy", `{"proxy": "http://proxy.example.com:3128"}`); resp.StatusCode != http.StatusCreated ||
		!strings.Contains(body, "Download the catalog's images through http://proxy.example.com:3128, in place of directly") {
		t.Errorf("an admin's proxy: %d %s", resp.StatusCode, body)
	}
}
