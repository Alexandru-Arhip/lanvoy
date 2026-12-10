// Package mail emails act-now flags through the company's own mail server,
// as design/features/dashboard.md describes: to the addresses an admin sets,
// one email for the flags that became act now within a minute, at most one
// every 5 minutes, and a flag for attention when an email cannot be sent.
package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	netmail "net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"time"
)

// Security is how the connection to the mail server is secured.
type Security string

// The ways to secure the connection.
const (
	// StartTLS starts in plain text and switches to TLS before anything
	// else, on port 587 for most servers.
	StartTLS Security = "starttls"
	// TLS is TLS from the start, on port 465.
	TLS Security = "tls"
	// None sends in plain text, chosen only explicitly, for a relay on a
	// trusted network: emails cross the network readable.
	None Security = "none"
)

// exchangeTimeout bounds a whole exchange with the mail server.
const exchangeTimeout = 30 * time.Second

// Server is the company's own mail server.
type Server struct {
	Host     string
	Port     int
	Security Security
	// Authority is the company's own authority certificate, in PEM, for a
	// server whose certificate it signed; empty trusts the usual
	// authorities.
	Authority string
	// Username and Password sign in; both empty sign in to nothing.
	Username string
	Password string
}

// Validate checks the server's settings, without reaching it.
func (s Server) Validate() error {
	switch {
	case s.Host == "" || strings.ContainsAny(s.Host, " \t\r\n/:@") && net.ParseIP(s.Host) == nil:
		return errors.New("the mail server is a host name or an address, such as mail.example.com")
	case s.Port < 1 || s.Port > 65535:
		return errors.New("the port is a number from 1 to 65535")
	case s.Security != StartTLS && s.Security != TLS && s.Security != None:
		return errors.New("the connection is secured with STARTTLS or TLS, or explicitly not at all")
	case (s.Username == "") != (s.Password == ""):
		return errors.New("signing in needs both a user name and a password")
	case s.Security == None && s.Username != "":
		return errors.New("a password crosses only an encrypted connection: choose STARTTLS or TLS to sign in")
	}
	if s.Authority != "" {
		if _, err := s.roots(); err != nil {
			return err
		}
	}
	return nil
}

func (s Server) address() string {
	return net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
}

// roots are the authorities trusted to sign the server's certificate.
func (s Server) roots() (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if s.Authority != "" && !pool.AppendCertsFromPEM([]byte(s.Authority)) {
		return nil, errors.New("the authority certificate is not a certificate in PEM")
	}
	return pool, nil
}

// connect opens a session with the server: secured as it says, and signed
// in if it says so. The session ends with ctx or after exchangeTimeout.
func (s Server) connect(ctx context.Context) (*smtp.Client, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	roots, err := s.roots()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, exchangeTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.address())
	if err != nil {
		return nil, fmt.Errorf("the mail server at %s does not answer: %w", s.address(), err)
	}
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	config := &tls.Config{ServerName: s.Host, RootCAs: roots, MinVersion: tls.VersionTLS12}
	if s.Security == TLS {
		secured := tls.Client(conn, config)
		if err := secured.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("TLS with the mail server at %s failed: %w", s.address(), err)
		}
		conn = secured
	}
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("the mail server at %s did not greet: %w", s.address(), err)
	}
	fail := func(format string, err error) (*smtp.Client, error) {
		_ = c.Close()
		return nil, fmt.Errorf(format, s.address(), answer(err))
	}
	if err := c.Hello(helloName()); err != nil {
		return fail("the mail server at %s refused Lanvoy's greeting: %w", err)
	}
	if s.Security == StartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fail("the mail server at %s %w", errors.New("does not offer STARTTLS"))
		}
		if err := c.StartTLS(config); err != nil {
			return fail("STARTTLS with the mail server at %s failed: %w", err)
		}
	}
	if s.Username != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return fail("the mail server at %s %w", errors.New("offers no signing in"))
		}
		if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, s.Host)); err != nil {
			return fail("the mail server at %s refused signing in: %w", err)
		}
	}
	return c, nil
}

// serverAnswer is a mail server's answer, as it wrote it.
type serverAnswer struct{ answer *textproto.Error }

func (a serverAnswer) Error() string {
	return fmt.Sprintf("%d %s", a.answer.Code, a.answer.Msg)
}

func (a serverAnswer) Unwrap() error {
	return a.answer
}

// answer gives a server's answer as it wrote it, such as "550 5.7.1 Relaying
// denied", and other errors as they are.
func answer(err error) error {
	var e *textproto.Error
	if errors.As(err, &e) {
		return serverAnswer{e}
	}
	return err
}

// helloName is what Lanvoy calls itself to the server: the machine's name.
func helloName() string {
	if name, err := os.Hostname(); err == nil && name != "" {
		return name
	}
	return "lanvoy"
}

// Check connects to the server, secured and signed in as its settings say,
// and leaves without sending anything.
func Check(ctx context.Context, s Server) error {
	c, err := s.connect(ctx)
	if err != nil {
		return err
	}
	if err := c.Quit(); err != nil {
		return fmt.Errorf("the mail server at %s: %w", s.address(), err)
	}
	return nil
}

// Message is an email.
type Message struct {
	From    string
	To      []string
	Subject string
	Body    string
}

// Send sends an email through the server.
func Send(ctx context.Context, s Server, m Message, at time.Time) error {
	c, err := s.connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	fail := func(what string, err error) error {
		return fmt.Errorf("the mail server at %s refused %s: %w", s.address(), what, answer(err))
	}
	if err := c.Mail(m.From); err != nil {
		return fail("the sender "+m.From, err)
	}
	for _, to := range m.To {
		if err := c.Rcpt(to); err != nil {
			return fail("the recipient "+to, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return fail("the email", err)
	}
	if _, err := w.Write(compose(m, at)); err != nil {
		return fail("the email", err)
	}
	if err := w.Close(); err != nil {
		return fail("the email", err)
	}
	if err := c.Quit(); err != nil {
		return fmt.Errorf("the mail server at %s: %w", s.address(), err)
	}
	return nil
}

// compose writes an email in plain text, encoded so any line and character
// survives.
func compose(m Message, at time.Time) []byte {
	var b bytes.Buffer
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	fmt.Fprintf(&b, "From: %s\r\n", m.From)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(m.To, ", "))
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", m.Subject))
	fmt.Fprintf(&b, "Date: %s\r\n", at.Format(time.RFC1123Z))
	fmt.Fprintf(&b, "Message-ID: <%s@lanvoy>\r\n", hex.EncodeToString(id))
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
	w := quotedprintable.NewWriter(&b)
	_, _ = w.Write([]byte(strings.ReplaceAll(m.Body, "\n", "\r\n")))
	_ = w.Close()
	return b.Bytes()
}

// ValidAddress checks that a is a bare email address, such as
// ops@example.com.
func ValidAddress(a string) error {
	parsed, err := netmail.ParseAddress(a)
	if err != nil || parsed.Address != a || parsed.Name != "" {
		return fmt.Errorf("%q is not an email address such as ops@example.com", a)
	}
	return nil
}
