// Package mailtest is a pretend mail server for tests: it speaks enough SMTP
// to take emails over STARTTLS, TLS from the start or plain text, with or
// without signing in, keeps what it takes, and refuses when told to.
package mailtest

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/tlscert"
)

// Options say how the server behaves.
type Options struct {
	// TLS secures connections from the start; otherwise the server offers
	// STARTTLS, unless NoStartTLS.
	TLS        bool
	NoStartTLS bool
	// Username and Password, when set, are required before an email.
	Username string
	Password string
}

// Message is an email the server took.
type Message struct {
	From string
	To   []string
	Data string
}

// Server is a pretend mail server on 127.0.0.1.
type Server struct {
	// Host and Port are where it listens.
	Host string
	Port int
	// Authority is its certificate, in PEM, to trust.
	Authority string

	opts     Options
	listener net.Listener
	config   *tls.Config

	mu       sync.Mutex
	messages []Message
	refusal  string
	wg       sync.WaitGroup
}

// New starts a server that stops when the test ends.
func New(t testing.TB, opts Options) *Server {
	t.Helper()
	certPEM, keyPEM, err := tlscert.Generate([]string{"127.0.0.1"}, time.Now())
	if err != nil {
		t.Fatalf("make the mail server's certificate: %v", err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("load the mail server's certificate: %v", err)
	}
	config := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	if opts.TLS {
		l = tls.NewListener(l, config)
	}
	s := &Server{
		Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port, Authority: string(certPEM),
		opts: opts, listener: l, config: config,
	}
	s.wg.Go(s.serve)
	t.Cleanup(s.Close)
	return s
}

// Close stops the server: it no longer answers.
func (s *Server) Close() {
	_ = s.listener.Close()
	s.wg.Wait()
}

// Refuse makes the server answer every sender with answer, such as "550 5.7.1
// Relaying denied"; empty takes emails again.
func (s *Server) Refuse(answer string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusal = answer
}

// Messages returns the emails taken so far.
func (s *Server) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Message(nil), s.messages...)
}

func (s *Server) serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.wg.Go(func() { s.session(conn) })
	}
}

// session speaks SMTP with one client.
func (s *Server) session(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(time.Minute))
	text := textproto.NewConn(conn)
	reply := func(line string) bool { return text.PrintfLine("%s", line) == nil }
	secured := s.opts.TLS
	signedIn := false
	var m *Message
	if !reply("220 127.0.0.1 pretend mail server") {
		return
	}
	for {
		line, err := text.ReadLine()
		if err != nil {
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(verb) {
		case "EHLO", "HELO":
			lines := []string{"250-127.0.0.1"}
			if !secured && !s.opts.NoStartTLS {
				lines = append(lines, "250-STARTTLS")
			}
			if s.opts.Username != "" {
				lines = append(lines, "250-AUTH PLAIN")
			}
			lines = append(lines, "250 8BITMIME")
			for _, l := range lines {
				reply(l)
			}
		case "STARTTLS":
			if secured || s.opts.NoStartTLS {
				reply("503 5.5.1 TLS already active")
				continue
			}
			reply("220 2.0.0 ready to start TLS")
			tlsConn := tls.Server(conn, s.config)
			if tlsConn.HandshakeContext(context.Background()) != nil {
				return
			}
			conn, secured = tlsConn, true
			text = textproto.NewConn(conn)
			reply = func(line string) bool { return text.PrintfLine("%s", line) == nil }
		case "AUTH":
			mech, initial, _ := strings.Cut(arg, " ")
			raw, err := base64.StdEncoding.DecodeString(initial)
			parts := strings.Split(string(raw), "\x00")
			if strings.ToUpper(mech) != "PLAIN" || err != nil || len(parts) != 3 ||
				parts[1] != s.opts.Username || parts[2] != s.opts.Password {
				reply("535 5.7.8 Authentication credentials invalid")
				continue
			}
			signedIn = true
			reply("235 2.7.0 Authentication successful")
		case "MAIL":
			s.mu.Lock()
			refusal := s.refusal
			s.mu.Unlock()
			switch {
			case refusal != "":
				reply(refusal)
			case s.opts.Username != "" && !signedIn:
				reply("530 5.7.0 Authentication required")
			default:
				m = &Message{From: address(arg)}
				reply("250 2.1.0 OK")
			}
		case "RCPT":
			if m == nil {
				reply("503 5.5.1 MAIL first")
				continue
			}
			m.To = append(m.To, address(arg))
			reply("250 2.1.5 OK")
		case "DATA":
			if m == nil || len(m.To) == 0 {
				reply("503 5.5.1 RCPT first")
				continue
			}
			reply("354 go ahead")
			data, err := text.ReadDotBytes()
			if err != nil {
				return
			}
			m.Data = string(data)
			s.mu.Lock()
			s.messages = append(s.messages, *m)
			s.mu.Unlock()
			m = nil
			reply("250 2.0.0 OK: queued as " + strconv.Itoa(len(s.Messages())))
		case "RSET":
			m = nil
			reply("250 2.0.0 OK")
		case "NOOP":
			reply("250 2.0.0 OK")
		case "QUIT":
			reply("221 2.0.0 bye")
			return
		default:
			reply("502 5.5.2 not implemented")
		}
	}
}

// address takes the address out of "FROM:<a@example.com>".
func address(arg string) string {
	_, rest, _ := strings.Cut(arg, ":")
	rest = strings.TrimSpace(rest)
	rest, _, _ = strings.Cut(rest, " ")
	return strings.Trim(rest, "<>")
}
