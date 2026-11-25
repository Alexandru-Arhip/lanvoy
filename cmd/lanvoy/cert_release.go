//go:build !dev

package main

import (
	"context"
	"io"

	"github.com/Alexandru-Arhip/lanvoy/internal/certificate"
)

// loadCertificate serves the certificate in the record, which the Lanvoy
// machine's setup puts there; a release build has no other.
func loadCertificate(ctx context.Context, certs *certificate.Service, _ func(string) string, _ io.Writer) error {
	return certs.Load(ctx)
}
