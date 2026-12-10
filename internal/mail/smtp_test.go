package mail

import (
	"io"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/mail/mailtest"
)

// read parses an email the pretend server took, and decodes its body.
func read(t *testing.T, m mailtest.Message) (*mail.Message, string) {
	t.Helper()
	parsed, err := mail.ReadMessage(strings.NewReader(m.Data))
	if err != nil {
		t.Fatalf("parse the email: %v\n%s", err, m.Data)
	}
	body, err := io.ReadAll(quotedprintable.NewReader(parsed.Body))
	if err != nil {
		t.Fatalf("decode the body: %v", err)
	}
	return parsed, string(body)
}

func TestAnEmailGoesThroughEachKindOfConnection(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		opts     mailtest.Options
		security Security
	}{
		{"STARTTLS, signed in", mailtest.Options{Username: "lanvoy", Password: "correct horse"}, StartTLS},
		{"TLS, signed in", mailtest.Options{TLS: true, Username: "lanvoy", Password: "correct horse"}, TLS},
		{"no encryption", mailtest.Options{NoStartTLS: true}, None},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := mailtest.New(t, c.opts)
			server := Server{Host: m.Host, Port: m.Port, Security: c.security, Authority: m.Authority, Username: c.opts.Username, Password: c.opts.Password}
			if err := Check(t.Context(), server); err != nil {
				t.Fatalf("check: %v", err)
			}
			at := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
			body := "The disk sda on lab-1 is failing.\nA line that is longer than seventy-six characters, which quoted-printable folds, ends here.\n.\nÉté"
			if err := Send(t.Context(), server, Message{
				From: "lanvoy@example.com", To: []string{"ops@example.com", "grace@example.com"}, Subject: "Lanvoy: 1 flag — to act on now", Body: body,
			}, at); err != nil {
				t.Fatalf("send: %v", err)
			}
			taken := m.Messages()
			if len(taken) != 1 || taken[0].From != "lanvoy@example.com" || strings.Join(taken[0].To, " ") != "ops@example.com grace@example.com" {
				t.Fatalf("the server took %+v", taken)
			}
			parsed, got := read(t, taken[0])
			subject, _ := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
			if subject != "Lanvoy: 1 flag — to act on now" || parsed.Header.Get("To") != "ops@example.com, grace@example.com" {
				t.Errorf("the headers are %v", parsed.Header)
			}
			if date, _ := parsed.Header.Date(); !date.Equal(at) {
				t.Errorf("the email is dated %v, want %v", date, at)
			}
			if strings.TrimSuffix(got, "\n") != body {
				t.Errorf("the body reads %q", got)
			}
		})
	}
}

func TestAServerThatCannotBeTrustedIsRefused(t *testing.T) {
	t.Parallel()
	m := mailtest.New(t, mailtest.Options{Username: "lanvoy", Password: "correct horse"})
	good := Server{Host: m.Host, Port: m.Port, Security: StartTLS, Authority: m.Authority, Username: "lanvoy", Password: "correct horse"}

	untrusted := good
	untrusted.Authority = ""
	if err := Check(t.Context(), untrusted); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("a certificate no trusted authority signed: %v, want a refusal", err)
	}
	wrong := good
	wrong.Password = "wrong"
	if err := Check(t.Context(), wrong); err == nil || !strings.Contains(err.Error(), "535") {
		t.Errorf("a wrong password: %v, want the server's answer", err)
	}
	plain := mailtest.New(t, mailtest.Options{NoStartTLS: true, Username: "lanvoy", Password: "correct horse"})
	downgraded := good
	downgraded.Port = plain.Port
	if err := Check(t.Context(), downgraded); err == nil || !strings.Contains(err.Error(), "does not offer STARTTLS") {
		t.Errorf("a server without STARTTLS: %v, want a refusal rather than plain text", err)
	}
	gone := mailtest.New(t, mailtest.Options{})
	gone.Close()
	silent := good
	silent.Port = gone.Port
	if err := Check(t.Context(), silent); err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Errorf("a server that does not answer: %v", err)
	}
	m.Refuse("550 5.7.1 Relaying denied")
	if err := Send(t.Context(), good, Message{From: "lanvoy@example.com", To: []string{"ops@example.com"}, Subject: "s", Body: "b"}, time.Now()); err == nil ||
		!strings.Contains(err.Error(), "550 5.7.1 Relaying denied") {
		t.Errorf("a server that refuses the sender: %v, want its answer", err)
	}
}

func TestSettingsAreChecked(t *testing.T) {
	t.Parallel()
	good := Settings{
		Server: Server{Host: "mail.example.com", Port: 587, Security: StartTLS, Username: "lanvoy", Password: "p"},
		Sender: "lanvoy@example.com", Recipients: []string{"ops@example.com"}, Link: "https://lanvoy.example.com",
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("good settings: %v", err)
	}
	many := make([]string, MaxRecipients+1)
	for i := range many {
		many[i] = "ops@example.com"
	}
	for name, change := range map[string]func(*Settings){
		"no host":                     func(s *Settings) { s.Host = "" },
		"a host with a port":          func(s *Settings) { s.Host = "mail.example.com:25" },
		"port 0":                      func(s *Settings) { s.Port = 0 },
		"an unknown security":         func(s *Settings) { s.Security = "ssl" },
		"a user name alone":           func(s *Settings) { s.Password = "" },
		"a password in plain text":    func(s *Settings) { s.Security = None },
		"an authority that is no PEM": func(s *Settings) { s.Authority = "not a certificate" },
		"a sender with a name":        func(s *Settings) { s.Sender = "Lanvoy <lanvoy@example.com>" },
		"a header in the sender":      func(s *Settings) { s.Sender = "lanvoy@example.com\r\nBcc: x@example.com" },
		"no recipient":                func(s *Settings) { s.Recipients = nil },
		"too many recipients":         func(s *Settings) { s.Recipients = many },
		"a recipient that is no mail": func(s *Settings) { s.Recipients = []string{"ops"} },
		"a link over HTTP":            func(s *Settings) { s.Link = "http://lanvoy.example.com" },
	} {
		s := good
		change(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	plain := good
	plain.Security, plain.Username, plain.Password = None, "", ""
	if err := plain.Validate(); err != nil {
		t.Errorf("an unencrypted relay without signing in: %v", err)
	}
}
