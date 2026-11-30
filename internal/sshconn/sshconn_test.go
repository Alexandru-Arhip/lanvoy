package sshconn

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// reply is what the test server answers to a command.
type reply struct {
	stdout, stderr string
	status         uint32
	wait           bool // Holds the command until the client gives up.
}

// testServer is an SSH server inside the test.
type testServer struct {
	address string
	hostKey ssh.PublicKey
}

const testPassword = "correct horse battery"

func newKey(t *testing.T) (ssh.Signer, []byte) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatalf("make a signer: %v", err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatalf("encode the key: %v", err)
	}
	return signer, pem.EncodeToMemory(block)
}

// startServer accepts the user debian with testPassword or the authorized
// key, and answers each command with answer(command, stdin).
func startServer(t *testing.T, authorized ssh.PublicKey, answer func(command string, stdin []byte) reply) *testServer {
	t.Helper()
	hostSigner, _ := newKey(t)
	config := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			if c.User() == "debian" && string(password) == testPassword {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("refused")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if c.User() == "debian" && authorized != nil && bytes.Equal(key.Marshal(), authorized.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("refused")
		},
	}
	config.AddHostKey(hostSigner)

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serve(conn, config, answer)
		}
	}()
	return &testServer{address: listener.Addr().String(), hostKey: hostSigner.PublicKey()}
}

func serve(conn net.Conn, config *ssh.ServerConfig, answer func(string, []byte) reply) {
	_, chans, reqs, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for newChannel := range chans {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "sessions only")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = channel.Close() }()
			for req := range requests {
				if req.Type != "exec" {
					_ = req.Reply(false, nil)
					continue
				}
				var exec struct{ Command string }
				_ = ssh.Unmarshal(req.Payload, &exec)
				_ = req.Reply(true, nil)
				stdin, _ := io.ReadAll(channel)
				r := answer(exec.Command, stdin)
				if r.wait {
					time.Sleep(5 * time.Second)
				}
				_, _ = io.WriteString(channel, r.stdout)
				_, _ = io.WriteString(channel.Stderr(), r.stderr)
				_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{r.status}))
				return
			}
		}()
	}
}

// echo answers with the command and its input.
func echo(command string, stdin []byte) reply {
	return reply{stdout: command + "|" + string(stdin)}
}

func dial(t *testing.T, s *testServer, auth Auth, hostKey ssh.PublicKey) (Machine, error) {
	t.Helper()
	m, err := Client{}.Dial(t.Context(), s.address, "debian", auth, hostKey)
	if err == nil {
		t.Cleanup(func() { _ = m.Close() })
	}
	return m, err
}

func TestDialWithAPasswordAndRunACommand(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil, echo)

	m, err := dial(t, s, Auth{Password: testPassword}, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	out, err := m.Run(t.Context(), "cat", []byte("the input"))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if got, want := string(out), "cat|the input"; got != want {
		t.Errorf("printed %q, want %q", got, want)
	}
	if !bytes.Equal(m.HostKey().Marshal(), s.hostKey.Marshal()) {
		t.Error("the host key reported is not the one the machine showed")
	}
}

func TestDialWithAPrivateKey(t *testing.T) {
	t.Parallel()
	signer, private := newKey(t)
	s := startServer(t, signer.PublicKey(), echo)

	if _, err := dial(t, s, Auth{PrivateKey: private}, nil); err != nil {
		t.Errorf("dial with the authorized key: %v", err)
	}
	_, other := newKey(t)
	if _, err := dial(t, s, Auth{PrivateKey: other}, nil); !errors.Is(err, ErrAuthFailed) {
		t.Errorf("dial with another key returned %v, want ErrAuthFailed", err)
	}
}

func TestDialRefusesWrongCredentials(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil, echo)

	if _, err := dial(t, s, Auth{Password: "wrong horse battery"}, nil); !errors.Is(err, ErrAuthFailed) {
		t.Errorf("a wrong password returned %v, want ErrAuthFailed", err)
	}
	if _, err := dial(t, s, Auth{}, nil); err == nil {
		t.Error("dialing without credentials succeeded")
	}
}

func TestDialChecksTheRecordedHostKey(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil, echo)

	if _, err := dial(t, s, Auth{Password: testPassword}, s.hostKey); err != nil {
		t.Errorf("dial with the recorded host key: %v", err)
	}
	other, _ := newKey(t)
	if _, err := dial(t, s, Auth{Password: testPassword}, other.PublicKey()); !errors.Is(err, ErrHostKeyChanged) {
		t.Errorf("dial with another recorded host key returned %v, want ErrHostKeyChanged", err)
	}
}

func TestAFailingCommandReturnsWhatItSaid(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil, func(string, []byte) reply {
		return reply{stdout: "partial", stderr: "useradd: Permission denied\n", status: 1}
	})
	m, err := dial(t, s, Auth{Password: testPassword}, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	out, err := m.Run(t.Context(), "useradd lanvoy", nil)
	if err == nil || !strings.Contains(err.Error(), "useradd: Permission denied") {
		t.Errorf("returned %v, want the command's error message", err)
	}
	if string(out) != "partial" {
		t.Errorf("printed %q, want what the command printed before failing", out)
	}
}

func TestRunStopsWithItsContext(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil, func(string, []byte) reply { return reply{wait: true} })
	m, err := dial(t, s, Auth{Password: testPassword}, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := m.Run(ctx, "sleep 60", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("returned %v, want the context's deadline", err)
	}
}

func TestDialFailsWhenNothingAnswers(t *testing.T) {
	t.Parallel()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	address := listener.Addr().String()
	_ = listener.Close()

	if _, err := (Client{}).Dial(t.Context(), address, "debian", Auth{Password: testPassword}, nil); err == nil ||
		errors.Is(err, ErrAuthFailed) {
		t.Errorf("dialing a closed port returned %v, want an error reaching it", err)
	}
}

func TestDialGivesUpOnAMachineThatNeverAnswersTheHandshake(t *testing.T) {
	t.Parallel()
	// A machine still starting: it accepts the connection, then says nothing.
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := (Client{}).Dial(ctx, listener.Addr().String(), "debian", Auth{Password: testPassword}, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("dial succeeded against a silent machine")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("dial still waits 3 seconds after its context ended")
	}
}

func TestAMachineWithSeveralHostKeysShowsTheOneLanvoyTrusts(t *testing.T) {
	ed, _ := newKey(t)
	ecdsaKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ec, err := ssh.NewSignerFromKey(ecdsaKey)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		if c.User() == "debian" && string(password) == testPassword {
			return &ssh.Permissions{}, nil
		}
		return nil, errors.New("refused")
	}}
	config.AddHostKey(ec)
	config.AddHostKey(ed)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serve(conn, config, echo)
		}
	}()
	for _, trusted := range []ssh.Signer{ed, ec} {
		m, err := Client{}.Dial(t.Context(), listener.Addr().String(), "debian", Auth{Password: testPassword}, trusted.PublicKey())
		if err != nil {
			t.Errorf("trusting its %s key: %v", trusted.PublicKey().Type(), err)
			continue
		}
		if m.HostKey().Type() != trusted.PublicKey().Type() {
			t.Errorf("trusting its %s key, it showed %s", trusted.PublicKey().Type(), m.HostKey().Type())
		}
		_ = m.Close()
	}
}
