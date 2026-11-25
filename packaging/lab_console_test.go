//go:build lab

package packaging

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/labtest"
)

// console runs Lanvoy's console on lab-2 over SSH, as systemd runs it on the
// machine's screen: as the lanvoy user, with the data key.
func (m *machine) console() *labtest.Console {
	m.t.Helper()
	cmd := exec.CommandContext(m.ctx(), "ssh", m.ssh("debian@"+lab2, "sudo systemd-run --pipe --wait --quiet --collect "+
		"--property=User=lanvoy --property=LoadCredentialEncrypted=data-key:/var/lib/lanvoy/data-key.cred lanvoy console")...)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		m.t.Fatalf("start the console: %v", err)
	}
	return labtest.NewConsole(m.t, out, in, "\n", func() error {
		_ = in.Close()
		return cmd.Wait()
	})
}

// companyCertificate is a certificate from a test authority, as a company's
// own authority issues one.
type companyCertificate struct {
	chain       string // The certificate, then the authority's.
	key         string
	fingerprint string
}

func newCompanyCertificate(t *testing.T, address string) companyCertificate {
	t.Helper()
	now := time.Now()
	authorityKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	authority := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Example Company Authority"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	authorityDER, err := x509.CreateCertificate(rand.Reader, authority, authority, &authorityKey.PublicKey, authorityKey)
	if err != nil {
		t.Fatalf("make the authority: %v", err)
	}
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: address},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IPAddresses: []net.IP{net.ParseIP(address)},
		KeyUsage:    x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, authority, &leafKey.PublicKey, authorityKey)
	if err != nil {
		t.Fatalf("make the certificate: %v", err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(leafKey)
	sum := sha256.Sum256(leafDER)
	pairs := make([]string, len(sum))
	for i, b := range sum {
		pairs[i] = fmt.Sprintf("%02X", b)
	}
	return companyCertificate{
		chain: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})) +
			string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authorityDER})),
		key:         string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})),
		fingerprint: strings.Join(pairs, ":"),
	}
}

// withKey returns the body that gives the certificate with key.
func (c companyCertificate) withKey(t *testing.T, key string) []byte {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"certificate": c.chain, "key": key})
	return body
}
