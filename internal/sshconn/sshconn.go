// Package sshconn signs in to machines over SSH and runs commands on them:
// the transport of the SSH connector, which internal/machines builds on.
package sshconn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// ConnectTimeout bounds signing in to a machine.
const ConnectTimeout = 10 * time.Second

var (
	// ErrAuthFailed means the machine refused the credentials.
	ErrAuthFailed = errors.New("the machine refused the credentials")

	// ErrHostKeyChanged means the machine showed a host key other than the
	// one recorded for it, which may mean another machine answers in its
	// place.
	ErrHostKeyChanged = errors.New("the machine's host key changed")
)

// Auth is how to sign in: a password, a private key in OpenSSH or PEM form,
// or both.
type Auth struct {
	Password   string
	PrivateKey []byte
}

// Dialer signs in to machines.
type Dialer interface {
	// Dial signs in to the machine at address as username. With a hostKey,
	// the machine must show that key; without one, any key is accepted and
	// Machine.HostKey reports it, for the first connection to a machine.
	Dial(ctx context.Context, address, username string, auth Auth, hostKey ssh.PublicKey) (Machine, error)
}

// Machine is a signed-in connection to a machine.
type Machine interface {
	// Run runs script with the account's shell, gives it stdin, and returns
	// what it printed. A script that fails returns an error holding what it
	// printed to its standard error.
	Run(ctx context.Context, script string, stdin []byte) ([]byte, error)

	// HostKey returns the host key the machine showed.
	HostKey() ssh.PublicKey

	Close() error
}

// Fingerprint returns a host key's SHA-256 fingerprint, as ssh-keygen shows
// it.
func Fingerprint(key ssh.PublicKey) string {
	return ssh.FingerprintSHA256(key)
}

// Client is the Dialer that reaches real machines.
type Client struct{}

// Dial signs in over TCP. An address without a port uses port 22.
func (Client) Dial(ctx context.Context, address, username string, auth Auth, hostKey ssh.PublicKey) (Machine, error) {
	methods, err := authMethods(auth)
	if err != nil {
		return nil, err
	}
	var shown ssh.PublicKey
	config := &ssh.ClientConfig{
		User:    username,
		Auth:    methods,
		Timeout: ConnectTimeout,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			shown = key
			if hostKey != nil && !bytes.Equal(key.Marshal(), hostKey.Marshal()) {
				return ErrHostKeyChanged
			}
			return nil
		},
	}

	if _, _, err := net.SplitHostPort(address); err != nil {
		address = net.JoinHostPort(address, "22")
	}
	dialer := net.Dialer{Timeout: ConnectTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("reach %s: %w", address, err)
	}
	// The handshake gets the same bounds as the connection: a machine still
	// starting may accept it and then say nothing.
	deadline := time.Now().Add(ConnectTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	c, chans, reqs, err := ssh.NewClientConn(conn, address, config)
	stop()
	if err != nil {
		_ = conn.Close()
		switch {
		case ctx.Err() != nil:
			return nil, fmt.Errorf("sign in to %s: %w", address, ctx.Err())
		case errors.Is(err, ErrHostKeyChanged):
			return nil, ErrHostKeyChanged
		case strings.Contains(err.Error(), "unable to authenticate"):
			return nil, ErrAuthFailed
		}
		return nil, fmt.Errorf("sign in to %s: %w", address, err)
	}
	_ = conn.SetDeadline(time.Time{})
	return &machine{client: ssh.NewClient(c, chans, reqs), hostKey: shown}, nil
}

func authMethods(auth Auth) ([]ssh.AuthMethod, error) {
	var methods []ssh.AuthMethod
	if len(auth.PrivateKey) > 0 {
		signer, err := ssh.ParsePrivateKey(auth.PrivateKey)
		if err != nil {
			return nil, fmt.Errorf("read the private key: %w", err)
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}
	if auth.Password != "" {
		methods = append(methods, ssh.Password(auth.Password))
	}
	if len(methods) == 0 {
		return nil, errors.New("a password or a private key is needed")
	}
	return methods, nil
}

type machine struct {
	client  *ssh.Client
	hostKey ssh.PublicKey
}

func (m *machine) Run(ctx context.Context, script string, stdin []byte) ([]byte, error) {
	session, err := m.client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("open a session: %w", err)
	}
	defer func() { _ = session.Close() }()
	var stdout, stderr bytes.Buffer
	session.Stdin = bytes.NewReader(stdin)
	session.Stdout = &stdout
	session.Stderr = &stderr

	done := make(chan error, 1)
	go func() { done <- session.Run(script) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = session.Close()
		return nil, ctx.Err()
	}
	if err != nil {
		if message := strings.TrimSpace(stderr.String()); message != "" {
			return stdout.Bytes(), fmt.Errorf("%w: %s", err, message)
		}
		return stdout.Bytes(), err
	}
	return stdout.Bytes(), nil
}

func (m *machine) HostKey() ssh.PublicKey {
	return m.hostKey
}

func (m *machine) Close() error {
	return m.client.Close()
}
