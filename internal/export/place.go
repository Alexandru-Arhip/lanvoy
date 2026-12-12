package export

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"path"
	"strconv"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// place is where exports are written.
type place interface {
	// put writes a file whole, so no reader finds half of it.
	put(ctx context.Context, name string, data []byte) error
	list(ctx context.Context) ([]string, error)
	remove(ctx context.Context, name string) error
	close() error
}

// dialTimeout bounds reaching a file server.
const dialTimeout = 30 * time.Second

// errHostKey stops a sign-in once the host key is read.
var errHostKey = errors.New("the host key is read")

// HostKey reads a file server's host key, for an admin to confirm and pin,
// in authorized_keys form, with its fingerprint.
func HostKey(ctx context.Context, host string, port int) (string, string, error) {
	var seen ssh.PublicKey
	config := &ssh.ClientConfig{
		User: "lanvoy",
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			seen = key
			return errHostKey
		},
		Timeout: dialTimeout,
	}
	conn, err := (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return "", "", fmt.Errorf("reaching %s:%d failed: %w", host, port, err)
	}
	defer func() { _ = conn.Close() }()
	_, _, _, err = ssh.NewClientConn(conn, net.JoinHostPort(host, strconv.Itoa(port)), config)
	if seen == nil {
		return "", "", fmt.Errorf("%s:%d gave no host key: %w", host, port, err)
	}
	line := string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(seen)))
	return line, ssh.FingerprintSHA256(seen), nil
}

// open reaches the place settings name.
func (s *Service) open(ctx context.Context, set Settings) (place, error) {
	if set.Kind == S3 {
		c, err := set.S3.Client()
		if err != nil {
			return nil, err
		}
		return &s3Place{c: c, bucket: set.S3.Bucket, prefix: set.S3.Prefix, where: set.Place()}, nil
	}
	signer, err := s.signer(ctx)
	if err != nil {
		return nil, err
	}
	pinned, _, _, _, err := ssh.ParseAuthorizedKey([]byte(set.HostKey))
	if err != nil {
		return nil, err
	}
	address := net.JoinHostPort(set.Host, strconv.Itoa(set.Port))
	conn, err := (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("reaching %s failed: %w", address, err)
	}
	sc, chans, reqs, err := ssh.NewClientConn(conn, address, &ssh.ClientConfig{
		User:            set.Username,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.FixedHostKey(pinned),
		Timeout:         dialTimeout,
	})
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("signing in to %s as %s failed: %w", address, set.Username, err)
	}
	client := ssh.NewClient(sc, chans, reqs)
	f, err := sftp.NewClient(client)
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("%s does not serve SFTP: %w", address, err)
	}
	return &sftpPlace{ssh: client, c: f, folder: set.Folder}, nil
}

type sftpPlace struct {
	ssh    *ssh.Client
	c      *sftp.Client
	folder string
}

func (p *sftpPlace) path(name string) string {
	if p.folder == "" {
		return name
	}
	return path.Join(p.folder, name)
}

func (p *sftpPlace) put(_ context.Context, name string, data []byte) error {
	temporary := p.path("." + name + ".part")
	f, err := p.c.Create(temporary)
	if err != nil {
		return fmt.Errorf("writing %s failed: %w", temporary, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = p.c.Remove(temporary)
		return fmt.Errorf("writing %s failed: %w", temporary, err)
	}
	if err := f.Close(); err != nil {
		_ = p.c.Remove(temporary)
		return fmt.Errorf("writing %s failed: %w", temporary, err)
	}
	if err := p.c.PosixRename(temporary, p.path(name)); err != nil {
		// A server without the rename that replaces: remove, then rename.
		_ = p.c.Remove(p.path(name))
		if err := p.c.Rename(temporary, p.path(name)); err != nil {
			_ = p.c.Remove(temporary)
			return fmt.Errorf("renaming %s to %s failed: %w", temporary, name, err)
		}
	}
	return nil
}

func (p *sftpPlace) list(context.Context) ([]string, error) {
	dir := p.folder
	if dir == "" {
		dir = "."
	}
	entries, err := p.c.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out, nil
}

func (p *sftpPlace) remove(_ context.Context, name string) error {
	return p.c.Remove(p.path(name))
}

func (p *sftpPlace) close() error {
	_ = p.c.Close()
	return p.ssh.Close()
}

type s3Place struct {
	c              *minio.Client
	bucket, prefix string
	where          string
}

// put writes an object, which S3 shows whole or not at all.
func (p *s3Place) put(ctx context.Context, name string, data []byte) error {
	_, err := p.c.PutObject(ctx, p.bucket, p.prefix+name, bytes.NewReader(data), int64(len(data)),
		minio.PutObjectOptions{ContentType: "application/zip"})
	if err != nil {
		return fmt.Errorf("writing %s to %s failed: %w", name, p.where, err)
	}
	return nil
}

func (p *s3Place) list(ctx context.Context) ([]string, error) {
	var out []string
	for o := range p.c.ListObjects(ctx, p.bucket, minio.ListObjectsOptions{Prefix: p.prefix}) {
		if o.Err != nil {
			return nil, o.Err
		}
		out = append(out, o.Key[len(p.prefix):])
	}
	return out, nil
}

func (p *s3Place) remove(ctx context.Context, name string) error {
	return p.c.RemoveObject(ctx, p.bucket, p.prefix+name, minio.RemoveObjectOptions{})
}

func (p *s3Place) close() error { return nil }
