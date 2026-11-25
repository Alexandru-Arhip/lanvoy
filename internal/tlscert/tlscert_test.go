package tlscert

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"slices"
	"testing"
	"time"
)

func TestGenerateMakesACertificateForItsHosts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	certPEM, keyPEM, err := Generate([]string{"localhost", "127.0.0.1", "::1"}, now)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("the certificate and key do not match: %v", err)
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !slices.Equal(cert.DNSNames, []string{"localhost"}) || len(cert.IPAddresses) != 2 || !cert.IPAddresses[0].Equal(net.ParseIP("127.0.0.1")) {
		t.Errorf("the certificate names %v and %v, want localhost, 127.0.0.1 and ::1", cert.DNSNames, cert.IPAddresses)
	}
	if err := cert.VerifyHostname("localhost"); err != nil {
		t.Errorf("verify localhost: %v", err)
	}
	if !cert.NotAfter.Equal(now.Add(Lifetime)) || cert.IsCA {
		t.Errorf("valid until %s, a CA %t; want a year, no CA", cert.NotAfter, cert.IsCA)
	}
	if _, _, err := Generate(nil, now); err == nil {
		t.Error("a certificate for no host was made")
	}
}
