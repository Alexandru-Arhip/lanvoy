//go:build lab

package mail

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// The lab's mail server, which make mail-up starts from compose.yaml.
const (
	mailpitAPI      = "http://127.0.0.1:8025/api/v1"
	mailpitPassword = "correct-horse-battery"
)

// mailpitMessage is an email as Mailpit's API lists it.
type mailpitMessage struct {
	ID      string
	Subject string
	To      []struct{ Address string }
}

// mailpit asks Mailpit's API, and decodes its answer into out unless nil.
func mailpit(t *testing.T, method, path string, out any) {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), method, mailpitAPI+path, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Mailpit's API: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Mailpit's API answers %s %s with %s", method, path, resp.Status)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("read Mailpit's answer: %v", err)
		}
	}
}

// inbox lists the emails Mailpit holds, newest first.
func inbox(t *testing.T) []mailpitMessage {
	t.Helper()
	var list struct{ Messages []mailpitMessage }
	mailpit(t, http.MethodGet, "/messages", &list)
	return list.Messages
}

// text reads an email's body.
func text(t *testing.T, id string) string {
	t.Helper()
	var m struct{ Text string }
	mailpit(t, http.MethodGet, "/message/"+id, &m)
	return m.Text
}

// dockerCompose runs docker compose on the lab's mail server.
func dockerCompose(t *testing.T, args ...string) {
	t.Helper()
	// Without the test's context, which ends before its cleanup runs.
	cmd := exec.Command("docker", append([]string{"compose", "--profile", "lab"}, args...)...) //nolint:noctx // Also runs in the cleanup.
	cmd.Dir = "../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("docker compose %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// TestLabActNowFlagsReachTheLabsMailServer sends through Mailpit, over
// STARTTLS, signed in: the act-now flags of a minute arrive as one email,
// an acknowledged flag sends none, and a mail server that stops answering
// raises the flag for attention until an email goes through again.
func TestLabActNowFlagsReachTheLabsMailServer(t *testing.T) {
	certificate := os.Getenv("LANVOY_LAB_MAIL_AUTHORITY")
	authority, err := os.ReadFile(certificate) //nolint:gosec // make lab-test names the certificate it made.
	if err != nil {
		t.Fatalf("read the lab mail server's certificate, which make lab-test gives: %v", err)
	}
	t.Cleanup(func() { dockerCompose(t, "up", "--detach", "--wait", "mailpit") })
	mailpit(t, http.MethodDelete, "/messages", nil)
	f := newFixture(t)
	ctx := t.Context()

	set := Settings{
		Server: Server{Host: "127.0.0.1", Port: 1025, Security: StartTLS, Authority: string(authority), Username: "lanvoy", Password: mailpitPassword},
		Sender: "lanvoy@lab.invalid", Recipients: []string{"ops@lab.invalid"}, Link: "https://192.168.150.1:8443",
	}
	wrong := set
	wrong.Password = "wrong"
	if err := Check(ctx, wrong.Server); err == nil {
		t.Error("Mailpit took a wrong password")
	}
	plain := set
	plain.Authority = ""
	if err := Check(ctx, plain.Server); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("Mailpit's certificate, not given to trust: %v, want a refusal", err)
	}
	f.set(t, set)

	_ = f.flags.Raise(ctx, "hardware:1", flags.ActNow, "The disk sda on lab-1 is failing.")
	_ = f.flags.Raise(ctx, "machine:2", flags.ActNow, "lab-3 does not answer.")
	_ = f.flags.Raise(ctx, "machine:3", flags.ActNow, "lab-pve does not answer.")
	if err := f.flags.Acknowledge(ctx, "machine:3", f.grace, "Being rebuilt."); err != nil {
		t.Fatal(err)
	}
	f.at = f.at.Add(time.Minute)
	if err := f.mail.Round(ctx); err != nil {
		t.Fatal(err)
	}
	got := inbox(t)
	if len(got) != 1 || got[0].Subject != "Lanvoy: 2 flags to act on now" || len(got[0].To) != 1 || got[0].To[0].Address != "ops@lab.invalid" {
		t.Fatalf("Mailpit holds %+v, want one email of 2 flags to ops@lab.invalid", got)
	}
	body := text(t, got[0].ID)
	if !strings.Contains(body, "The disk sda on lab-1 is failing.") || !strings.Contains(body, "lab-3 does not answer.") ||
		strings.Contains(body, "lab-pve") || !strings.Contains(body, "https://192.168.150.1:8443/flags") {
		t.Errorf("the email reads:\n%s", body)
	}

	// Mailpit stops: the next email cannot go, which the flag says.
	dockerCompose(t, "stop", "mailpit")
	_ = f.flags.Raise(ctx, "cluster majority:1", flags.ActNow, "The cluster office has no majority.")
	f.at = f.at.Add(5 * time.Minute)
	if err := f.mail.Round(ctx); err != nil {
		t.Fatal(err)
	}
	flag, err := f.flags.Get(ctx, FlagSubject)
	if err != nil || flag.Level != flags.Attention || !strings.Contains(flag.Message, "does not answer") {
		t.Errorf("with Mailpit stopped, the flag is %+v, %v; want one for attention saying it does not answer", flag, err)
	}

	// It answers again: the waiting flag goes, and the flag clears.
	dockerCompose(t, "start", "mailpit")
	dockerCompose(t, "up", "--detach", "--wait", "mailpit")
	mailpit(t, http.MethodDelete, "/messages", nil)
	f.at = f.at.Add(5 * time.Minute)
	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		if err := f.mail.Round(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := f.flags.Get(ctx, FlagSubject); err != nil {
			break
		}
		select {
		case <-waitCtx.Done():
			t.Fatal("the flag stays after Mailpit answers again")
		case <-time.After(time.Second):
			f.at = f.at.Add(5 * time.Minute)
		}
	}
	got = inbox(t)
	if len(got) != 1 || got[0].Subject != "Lanvoy: 1 flag to act on now" || !strings.Contains(text(t, got[0].ID), "no majority") {
		t.Errorf("after Mailpit answers again, it holds %+v, want the waiting flag's email alone", got)
	}
}
