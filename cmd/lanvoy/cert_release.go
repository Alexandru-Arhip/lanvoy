//go:build !dev

package main

import (
	"crypto/tls"
	"fmt"
	"io"
)

// certificate loads the certificate Lanvoy serves: the company's own, or the
// one step 2's setup will make.
func certificate(certFile, keyFile string, _ io.Writer) (tls.Certificate, error) {
	if certFile == "" || keyFile == "" {
		return tls.Certificate{}, fmt.Errorf("%s and %s must both be set", certVariable, tlsKeyVariable)
	}
	return tls.LoadX509KeyPair(certFile, keyFile)
}
