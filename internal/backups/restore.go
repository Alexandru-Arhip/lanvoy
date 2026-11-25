package backups

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/minio/minio-go/v7"

	"github.com/Alexandru-Arhip/lanvoy/internal/certificate"
)

// Object is a backup in the storage.
type Object struct {
	Name string
	Size int64
	At   time.Time
}

// List lists the backups in the destination, newest first.
func List(ctx context.Context, d Destination) ([]Object, error) {
	c, err := d.client()
	if err != nil {
		return nil, err
	}
	var list []Object
	for info := range c.ListObjects(ctx, d.Bucket, minio.ListObjectsOptions{Prefix: d.Prefix + "lanvoy-"}) {
		if info.Err != nil {
			return nil, fmt.Errorf("list the backups in %s at %s: %w", d.Bucket, d.Endpoint, info.Err)
		}
		if strings.HasSuffix(info.Key, ".tar.age") {
			list = append(list, Object{Name: info.Key, Size: info.Size, At: info.LastModified})
		}
	}
	// The names hold the time each backup was made.
	slices.SortFunc(list, func(a, b Object) int { return strings.Compare(b.Name, a.Name) })
	return list, nil
}

// Download writes a backup, as it is stored, to w.
func Download(ctx context.Context, d Destination, name string, w io.Writer) error {
	c, err := d.client()
	if err != nil {
		return err
	}
	obj, err := c.GetObject(ctx, d.Bucket, name, minio.GetObjectOptions{})
	if err != nil {
		return fmt.Errorf("download %s: %w", name, err)
	}
	defer func() { _ = obj.Close() }()
	if _, err := io.Copy(w, obj); err != nil {
		return fmt.Errorf("download %s: %w", name, err)
	}
	return nil
}

// UnknownAuthority reports whether err means no trusted authority signed
// the storage's certificate.
func UnknownAuthority(err error) bool {
	var unknown x509.UnknownAuthorityError
	return errors.As(err, &unknown)
}

// PeerFingerprint returns the SHA-256 fingerprint of the certificate the
// storage at endpoint presents, so a person at the console can decide to
// trust it.
func PeerFingerprint(ctx context.Context, endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "", errors.New("the endpoint is an address such as https://s3.example.com")
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "443")
	}
	// Nothing is trusted on this connection: it only reads the certificate.
	dialer := &tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}} //nolint:gosec // Read, not trusted.
	conn, err := dialer.DialContext(ctx, "tcp", host)
	if err != nil {
		return "", fmt.Errorf("reach %s: %w", endpoint, err)
	}
	defer func() { _ = conn.Close() }()
	return certificate.Fingerprint(conn.(*tls.Conn).ConnectionState().PeerCertificates[0].Raw), nil
}

// pinned trusts only the certificate whose SHA-256 fingerprint is
// fingerprint, which a person at the console accepted.
func pinned(fingerprint string) *tls.Config {
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, //nolint:gosec // VerifyConnection checks the pinned fingerprint instead.
		// Called on every connection, resumed ones included.
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || certificate.Fingerprint(cs.PeerCertificates[0].Raw) != fingerprint {
				return errors.New("the storage presents another certificate than the one trusted")
			}
			return nil
		},
	}
}

// Archive is a backup opened with the recovery key: its meta and settings,
// and its record's dump, read as it is decrypted.
type Archive struct {
	Meta     Meta
	Settings []byte // Empty when the backup holds none.
	Record   io.Reader
}

// Open decrypts a backup with the recovery key and reads it up to its
// record's dump. age authenticates every chunk, so a damaged backup fails as
// it is read rather than restoring in part.
func Open(r io.Reader, recoveryKey age.Identity) (*Archive, error) {
	plain, err := age.Decrypt(r, recoveryKey)
	if err != nil {
		return nil, fmt.Errorf("the recovery key does not open this backup: %w", err)
	}
	a := &Archive{}
	tr := tar.NewReader(plain)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the backup holds no record")
		}
		if err != nil {
			return nil, fmt.Errorf("read the backup: %w", err)
		}
		switch h.Name {
		case metaFile:
			data, err := io.ReadAll(tr)
			if err != nil {
				return nil, fmt.Errorf("read the backup: %w", err)
			}
			if err := json.Unmarshal(data, &a.Meta); err != nil || a.Meta.Format != 1 {
				return nil, fmt.Errorf("the backup is in a form this Lanvoy does not read: %s", bytes.TrimSpace(data))
			}
		case settingsFile:
			if a.Settings, err = io.ReadAll(tr); err != nil {
				return nil, fmt.Errorf("read the backup: %w", err)
			}
		case recordFile:
			if a.Meta.Format == 0 {
				return nil, errors.New("the backup lacks its description")
			}
			a.Record = tr
			return a, nil
		}
	}
}
