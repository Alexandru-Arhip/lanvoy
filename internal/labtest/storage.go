//go:build lab

package labtest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// seaweedFS is an S3-compatible server, pinned by digest: MinIO publishes no
// images any more, and another server shows Lanvoy needs only the S3 API.
const seaweedFS = "chrislusf/seaweedfs@sha256:7ca46aeae2f223b37e5d91593c17ab37738eec6df6ab69b48a0487f7643342b9"

// Storage is S3-compatible storage on the lab's own network, as a company's
// would be, over HTTPS with a certificate from a test authority.
type Storage struct {
	Endpoint  string
	Bucket    string
	AccessKey string // Lanvoy's, which may read and write.
	SecretKey string
	Authority string // The authority's certificate, in PEM.
	admin     *minio.Client
}

// StartStorage runs SeaweedFS in a container, listening on the lab
// network's own address, with a bucket named lanvoy; the test's cleanup
// removes it.
func StartStorage(t *testing.T) *Storage {
	t.Helper()
	const address, port, name = "192.168.150.1", "8333", "lanvoy-lab-storage"
	cert := NewCertificate(t, address)
	dir := t.TempDir()
	identities, _ := json.Marshal(map[string]any{"identities": []map[string]any{
		{"name": "lanvoy", "credentials": []map[string]string{{"accessKey": "lanvoy", "secretKey": "lab storage secret"}},
			"actions": []string{"Read", "Write", "List"}},
		{"name": "admin", "credentials": []map[string]string{{"accessKey": "admin", "secretKey": "lab storage admin"}},
			"actions": []string{"Admin", "Read", "Write", "List"}},
	}})
	for file, content := range map[string]string{"cert.pem": cert.Chain, "key.pem": cert.Key, "s3.json": string(identities)} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil { //nolint:gosec // The container's user reads them.
			t.Fatalf("write %s: %v", file, err)
		}
	}
	ctx := context.WithoutCancel(t.Context())
	_ = exec.CommandContext(ctx, "docker", "rm", "--force", name).Run()
	if out, err := exec.CommandContext(ctx, "docker", "run", "--detach", "--name", name,
		"--publish", address+":"+port+":"+port, "--volume", dir+":/config:ro", seaweedFS,
		"server", "-dir=/data", "-s3", "-s3.port="+port, "-s3.config=/config/s3.json",
		"-s3.cert.file=/config/cert.pem", "-s3.key.file=/config/key.pem").CombinedOutput(); err != nil {
		t.Fatalf("start the storage: %v %s", err, out)
	}
	t.Cleanup(func() { _ = exec.CommandContext(ctx, "docker", "rm", "--force", name).Run() })

	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(cert.Authority))
	admin, err := minio.New(address+":"+port, &minio.Options{
		Creds:     credentials.NewStaticV4("admin", "lab storage admin", ""),
		Secure:    true,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
	})
	if err != nil {
		t.Fatalf("reach the storage: %v", err)
	}
	s := &Storage{Endpoint: "https://" + address + ":" + port, Bucket: "lanvoy", AccessKey: "lanvoy",
		SecretKey: "lab storage secret", Authority: cert.Authority, admin: admin}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
		err := admin.MakeBucket(t.Context(), s.Bucket, minio.MakeBucketOptions{})
		if err == nil {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("make the bucket: %v", err)
		}
	}
}

// Object reads an object from the bucket.
func (s *Storage) Object(t *testing.T, name string) []byte {
	t.Helper()
	obj, err := s.admin.GetObject(t.Context(), s.Bucket, name, minio.GetObjectOptions{})
	if err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	defer func() { _ = obj.Close() }()
	data, err := io.ReadAll(obj)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return data
}
