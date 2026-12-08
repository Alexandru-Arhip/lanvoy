// Package sshconn signs in to machines over SSH and runs commands on them:
// the transport of the SSH connector, which internal/machines builds on.
package sshconn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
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
// or both. With a Certificate, the private key signs in through it.
type Auth struct {
	Password    string
	PrivateKey  []byte
	Certificate *ssh.Certificate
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

	// Stream runs script as Run does, reading its stdin from r as it goes,
	// for input too large to hold, such as an image.
	Stream(ctx context.Context, script string, r io.Reader) ([]byte, error)

	// HostKey returns the host key the machine showed.
	HostKey() ssh.PublicKey

	// Shell opens the account's login shell on a terminal of cols by rows,
	// as a person at a keyboard would.
	Shell(ctx context.Context, cols, rows int) (Shell, error)

	// Follow runs script and returns what it prints as it prints it, its
	// standard error merged in, until it ends. Closing the stream closes the
	// script's input, which a script that runs until stopped watches.
	Follow(ctx context.Context, script string) (io.ReadCloser, error)

	Close() error
}

// Shell is a login shell on a terminal.
type Shell interface {
	// Input is what is typed; Output is what the terminal shows, its
	// standard error merged in.
	Input() io.WriteCloser
	Output() io.Reader
	// Resize tells the shell the terminal's new size.
	Resize(cols, rows int) error
	// Wait returns once the shell ends.
	Wait() error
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
	if hostKey != nil {
		// A machine shows the one key Lanvoy trusts, whatever other keys
		// it holds, as a freshly installed system does.
		config.HostKeyAlgorithms = algorithmsFor(hostKey)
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

// algorithmsFor returns the host key algorithms that ask a machine for a key
// of key's type.
func algorithmsFor(key ssh.PublicKey) []string {
	if key.Type() == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
	}
	return []string{key.Type()}
}

func authMethods(auth Auth) ([]ssh.AuthMethod, error) {
	var methods []ssh.AuthMethod
	if len(auth.PrivateKey) > 0 {
		signer, err := ssh.ParsePrivateKey(auth.PrivateKey)
		if err != nil {
			return nil, fmt.Errorf("read the private key: %w", err)
		}
		if auth.Certificate != nil {
			if signer, err = ssh.NewCertSigner(auth.Certificate, signer); err != nil {
				return nil, fmt.Errorf("use the certificate: %w", err)
			}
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
	return m.Stream(ctx, script, bytes.NewReader(stdin))
}

func (m *machine) Stream(ctx context.Context, script string, r io.Reader) ([]byte, error) {
	session, err := m.client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("open a session: %w", err)
	}
	defer func() { _ = session.Close() }()
	var stdout, stderr bytes.Buffer
	session.Stdin = r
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

func (m *machine) Shell(ctx context.Context, cols, rows int) (Shell, error) {
	session, err := m.client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("open a session: %w", err)
	}
	modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 38400, ssh.TTY_OP_OSPEED: 38400}
	if err := session.RequestPty("xterm-256color", rows, cols, modes); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("ask for a terminal: %w", err)
	}
	input, err := session.StdinPipe()
	if err != nil {
		_ = session.Close()
		return nil, err
	}
	output, writer := io.Pipe()
	session.Stdout, session.Stderr = writer, writer
	if err := session.Shell(); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("start the shell: %w", err)
	}
	s := &shell{session: session, input: input, output: output, writer: writer, done: make(chan struct{})}
	// When the shell ends, what it showed ends too.
	go func() {
		s.err = session.Wait()
		_ = writer.CloseWithError(io.EOF)
		close(s.done)
	}()
	stop := context.AfterFunc(ctx, func() { _ = s.Close() })
	s.stop = stop
	return s, nil
}

type shell struct {
	session *ssh.Session
	input   io.WriteCloser
	output  *io.PipeReader
	writer  *io.PipeWriter
	stop    func() bool
	done    chan struct{}
	err     error
}

func (s *shell) Input() io.WriteCloser { return s.input }
func (s *shell) Output() io.Reader     { return s.output }

func (s *shell) Resize(cols, rows int) error {
	return s.session.WindowChange(rows, cols)
}

func (s *shell) Wait() error {
	<-s.done
	return s.err
}

func (s *shell) Close() error {
	s.stop()
	_ = s.writer.CloseWithError(io.EOF)
	return s.session.Close()
}

func (m *machine) Follow(_ context.Context, script string) (io.ReadCloser, error) {
	session, err := m.client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("open a session: %w", err)
	}
	input, err := session.StdinPipe()
	if err != nil {
		_ = session.Close()
		return nil, err
	}
	output, writer := io.Pipe()
	session.Stdout, session.Stderr = writer, writer
	if err := session.Start(script); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("start the script: %w", err)
	}
	// When the script ends, what it printed ends too.
	go func() {
		err := session.Wait()
		if err == nil {
			err = io.EOF
		}
		_ = writer.CloseWithError(err)
	}()
	return &follow{session: session, input: input, output: output}, nil
}

// follow is a script's output as it runs.
type follow struct {
	session *ssh.Session
	input   io.WriteCloser
	output  *io.PipeReader
	once    sync.Once
}

func (f *follow) Read(p []byte) (int, error) { return f.output.Read(p) }

func (f *follow) Close() error {
	f.once.Do(func() {
		_ = f.input.Close()
		_ = f.session.Close()
		_ = f.output.Close()
	})
	return nil
}

func (m *machine) Close() error {
	return m.client.Close()
}
