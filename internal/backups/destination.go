package backups

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// Destination is S3-compatible storage the company chooses for backups.
type Destination struct {
	// Endpoint is the storage's HTTPS address, such as
	// https://s3.example.com:9000.
	Endpoint string
	Bucket   string
	// Prefix starts every object's name, such as lanvoy/.
	Prefix    string
	AccessKey string
	SecretKey string
	// Authority is the company's own authority certificate, in PEM, for
	// storage whose certificate it signed; empty trusts the usual
	// authorities.
	Authority string
	// Fingerprint, when set, trusts only the storage certificate with this
	// SHA-256 fingerprint, as a person at the console accepted for a
	// restore.
	Fingerprint string
}

// checkObject is what Lanvoy writes to check a destination: one fixed
// object, overwritten each time, since Lanvoy deletes nothing there.
const checkObject = "lanvoy-destination-check"

var bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

// Validate checks the destination's form, without reaching it.
func (d Destination) Validate() error {
	u, err := url.Parse(d.Endpoint)
	switch {
	case err != nil || u.Host == "":
		return errors.New("the endpoint is an address such as https://s3.example.com")
	case u.Scheme != "https":
		return errors.New("backups go over HTTPS only; the endpoint starts with https://")
	case u.Path != "" && u.Path != "/", u.RawQuery != "", u.User != nil:
		return errors.New("the endpoint is a scheme, a host and a port, with nothing after them")
	case !bucketName.MatchString(d.Bucket):
		return errors.New("the bucket's name is 3 to 63 lowercase letters, digits, dots and hyphens")
	case strings.HasPrefix(d.Prefix, "/"):
		return errors.New("the prefix does not start with a slash")
	case d.AccessKey == "" || d.SecretKey == "":
		return errors.New("the access key and its secret are both needed")
	}
	if d.Authority != "" {
		if _, err := d.roots(); err != nil {
			return err
		}
	}
	return nil
}

// roots are the authorities trusted to sign the storage's certificate.
func (d Destination) roots() (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if d.Authority != "" && !pool.AppendCertsFromPEM([]byte(d.Authority)) {
		return nil, errors.New("the authority certificate is not a certificate in PEM")
	}
	return pool, nil
}

// client returns an S3 client for the destination.
func (d Destination) client() (*minio.Client, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	roots, err := d.roots()
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(d.Endpoint)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	if d.Fingerprint != "" {
		transport.TLSClientConfig = pinned(d.Fingerprint)
	}
	return minio.New(u.Host, &minio.Options{
		Creds:     credentials.NewStaticV4(d.AccessKey, d.SecretKey, ""),
		Secure:    true,
		Transport: transport,
	})
}

// Check writes the check object to the destination and reads it back, so a
// destination that cannot take backups is refused before it is set.
func Check(ctx context.Context, d Destination, now time.Time) error {
	c, err := d.client()
	if err != nil {
		return err
	}
	content := fmt.Appendf(nil, "Lanvoy checks that it can write here, at %s. It deletes nothing here.\n", now.UTC().Format(time.RFC3339))
	if _, err := c.PutObject(ctx, d.Bucket, d.Prefix+checkObject, bytes.NewReader(content), int64(len(content)),
		minio.PutObjectOptions{ContentType: "text/plain"}); err != nil {
		return fmt.Errorf("writing to the bucket %s at %s failed: %w", d.Bucket, d.Endpoint, err)
	}
	obj, err := c.GetObject(ctx, d.Bucket, d.Prefix+checkObject, minio.GetObjectOptions{})
	if err != nil {
		return fmt.Errorf("reading back from the bucket %s at %s failed: %w", d.Bucket, d.Endpoint, err)
	}
	defer func() { _ = obj.Close() }()
	back, err := io.ReadAll(obj)
	if err != nil {
		return fmt.Errorf("reading back from the bucket %s at %s failed: %w", d.Bucket, d.Endpoint, err)
	}
	if !bytes.Equal(back, content) {
		return fmt.Errorf("what was read back from the bucket %s at %s differs from what was written", d.Bucket, d.Endpoint)
	}
	return nil
}

// Client returns an S3 client for the destination, for others that write
// to storage of this kind, such as the documentation's export.
func (d Destination) Client() (*minio.Client, error) {
	return d.client()
}
