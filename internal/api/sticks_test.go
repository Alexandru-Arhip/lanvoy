package api

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sticksServed has the fixture's Lanvoy make USB sticks from a pretend boot
// image, at the addresses of a subnet of its plan, and returns the subnet.
func (f *fixture) sticksServed(t *testing.T) int64 {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "lanvoy"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	f.server.Machines.UseSticks(t.Context(), 8443, func() (*x509.Certificate, error) { return cert, nil })
	area := append([]byte("LANVOY-BOOT-SETTINGS-1\n"), bytes.Repeat([]byte("#"), 8192-23)...)
	image := filepath.Join(t.TempDir(), "boot.img")
	if err := os.WriteFile(image, append(append(bytes.Repeat([]byte{0xEB}, 4096), area...), 0x90), 0o600); err != nil {
		t.Fatal(err)
	}
	f.server.Machines.UseBootImage(image)
	var subnet int64
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO facts.subnets (network, gateway, dns_servers, domain, purpose) VALUES ('127.0.0.0/8', NULL, '{}', '', 'tests') RETURNING id`).Scan(&subnet); err != nil {
		t.Fatal(err)
	}
	return subnet
}

func TestAStickIsMadeListedAndDownloadedByWhoMadeIt(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	subnet := f.sticksServed(t)
	if resp, body := f.do(t, http.MethodPost, "/sticks", ``); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a stick without a request: %d %s", resp.StatusCode, body)
	}
	resp, body := f.do(t, http.MethodPost, "/sticks", fmt.Sprintf(`{"subnet": %d}`, subnet))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("making a stick: %d %s", resp.StatusCode, body)
	}
	var k Stick
	if err := json.Unmarshal([]byte(body), &k); err != nil {
		t.Fatal(err)
	}
	if k.MadeBy != f.grace || k.MadeByName == "" || k.Subnet != subnet || !strings.HasPrefix(k.Address, "127.0.0.") ||
		k.ExpiresAt.Sub(k.MadeAt) != 24*time.Hour || k.Machine != nil {
		t.Errorf("the stick: %+v", k)
	}
	resp, body = f.do(t, http.MethodGet, "/sticks", "")
	var waiting []Stick
	if err := json.Unmarshal([]byte(body), &waiting); err != nil || resp.StatusCode != http.StatusOK || len(waiting) != 1 || waiting[0].Id != k.Id {
		t.Errorf("the sticks waiting: %d %s", resp.StatusCode, body)
	}
	resp, body = f.do(t, http.MethodGet, fmt.Sprintf("/sticks/%d/image", k.Id), "")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/octet-stream" ||
		resp.Header.Get("Content-Disposition") != fmt.Sprintf(`attachment; filename="lanvoy-stick-%d.img"`, k.Id) ||
		!strings.Contains(body, "address="+k.Address+"/8\n") || !strings.Contains(body, "lanvoy_port=8443\n") {
		t.Errorf("the download: %d %v", resp.StatusCode, resp.Header)
	}
	if resp, body := f.do(t, http.MethodGet, "/sticks/9999/image", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("an unknown stick: %d %s", resp.StatusCode, body)
	}
	resp, body = f.do(t, http.MethodGet, "/history", "")
	if resp.StatusCode != http.StatusOK || strings.Count(body, `"kind":"USB stick"`) != 2 {
		t.Errorf("the history: %d %s", resp.StatusCode, body)
	}
}
