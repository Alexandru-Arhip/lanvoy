package mail

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/mail/mailtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

type fixture struct {
	db    *recordtest.DB
	flags *flags.Service
	mail  *Service
	at    time.Time
	grace int64
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, err := secrets.New(key)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{db: db, flags: flags.New(db.Core), at: time.Now().Truncate(time.Second)}
	f.flags.SetClock(func() time.Time { return f.at })
	f.mail = New(db.Core, box, f.flags, DefaultOptions)
	f.mail.SetClock(func() time.Time { return f.at })
	if err := db.Superuser.QueryRow(t.Context(), "INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id").Scan(&f.grace); err != nil {
		t.Fatal(err)
	}
	return f
}

// settingsFor returns settings that send through the pretend server.
func settingsFor(m *mailtest.Server) Settings {
	return Settings{
		Server: Server{Host: m.Host, Port: m.Port, Security: StartTLS, Authority: m.Authority, Username: "lanvoy", Password: "correct horse"},
		Sender: "lanvoy@example.com", Recipients: []string{"ops@example.com"}, Link: "https://192.168.150.1:8443/",
	}
}

// set keeps settings and runs the change that sets them.
func (f *fixture) set(t *testing.T, s Settings) int64 {
	t.Helper()
	ctx := t.Context()
	id, err := f.mail.Add(ctx, s)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	p, err := f.mail.SetParametersFor(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(p)
	action, err := f.mail.setAction(raw)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := action.Steps(ctx)
	if err != nil || len(steps) != 1 {
		t.Fatalf("steps: %v, %v", steps, err)
	}
	if err := steps[0].Do(ctx); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := steps[0].Check(ctx); err != nil {
		t.Fatalf("check: %v", err)
	}
	return id
}

// round runs a round and returns the emails the server took since the last
// call.
func (f *fixture) round(t *testing.T, m *mailtest.Server, before int) []mailtest.Message {
	t.Helper()
	if err := f.mail.Round(t.Context()); err != nil {
		t.Fatalf("round: %v", err)
	}
	return m.Messages()[before:]
}

func TestActNowFlagsAreEmailedTogetherAMinuteAfterTheFirst(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	m := mailtest.New(t, mailtest.Options{Username: "lanvoy", Password: "correct horse"})

	// Before email is set up, flags wait.
	_ = f.flags.Raise(ctx, "backups", flags.ActNow, "Lanvoy is not backed up: no backup destination is set.")
	f.at = f.at.Add(10 * time.Minute)
	if err := f.mail.Round(ctx); err != nil {
		t.Fatalf("a round without settings: %v", err)
	}
	f.set(t, settingsFor(m))

	// The flag waiting since before the setup goes with the next ones.
	_ = f.flags.Raise(ctx, "hardware:1", flags.ActNow, "The disk sda on lab-1 is failing.")
	_ = f.flags.Raise(ctx, "warranty:1", flags.Attention, "The warranty of r1 ends in 20 days.")
	_ = f.flags.Raise(ctx, "machine:2", flags.ActNow, "lab-3 does not answer.")
	_ = f.flags.Acknowledge(ctx, "machine:2", f.grace, "Being rebuilt.")
	sent := f.round(t, m, 0)
	if len(sent) != 1 {
		t.Fatalf("%d emails, want 1", len(sent))
	}
	parsed, body := read(t, sent[0])
	if subject := parsed.Header.Get("Subject"); subject != "Lanvoy: 2 flags to act on now" {
		t.Errorf("the subject is %q", subject)
	}
	for _, want := range []string{
		"- Lanvoy is not backed up: no backup destination is set.\n  On Lanvoy's backups, raised ",
		"- The disk sda on lab-1 is failing.\n  Raised ",
		"at https://192.168.150.1:8443/flags\n",
		"at most once every 5 minutes.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the email lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "warranty") || strings.Contains(body, "lab-3") || strings.Contains(body, "correct horse") {
		t.Errorf("the email tells of more than the new act-now flags:\n%s", body)
	}

	// Each flag is emailed once.
	f.at = f.at.Add(10 * time.Minute)
	if sent := f.round(t, m, 1); len(sent) != 0 {
		t.Errorf("%d emails for flags already emailed, want none", len(sent))
	}

	// A new flag waits a minute, so the flags of one failure share an
	// email, then the next email waits 5 minutes after the last.
	_ = f.flags.Raise(ctx, "machine:3", flags.ActNow, "lab-pve does not answer.")
	f.at = f.at.Add(59 * time.Second)
	if sent := f.round(t, m, 1); len(sent) != 0 {
		t.Errorf("%d emails before the minute is up, want none", len(sent))
	}
	_ = f.flags.Raise(ctx, "cluster majority:1", flags.ActNow, "The cluster office has no majority.")
	f.at = f.at.Add(time.Second)
	if sent := f.round(t, m, 1); len(sent) != 1 {
		t.Fatalf("%d emails a minute after the first flag, want 1", len(sent))
	} else if _, body := read(t, sent[0]); !strings.Contains(body, "lab-pve") || !strings.Contains(body, "majority") {
		t.Errorf("the second email lacks a flag:\n%s", body)
	}
	_ = f.flags.Raise(ctx, "machine:4", flags.ActNow, "lab-m1 does not answer.")
	f.at = f.at.Add(4 * time.Minute)
	if sent := f.round(t, m, 2); len(sent) != 0 {
		t.Errorf("%d emails 4 minutes after the last, want none", len(sent))
	}
	f.at = f.at.Add(time.Minute)
	if sent := f.round(t, m, 2); len(sent) != 1 {
		t.Errorf("%d emails 5 minutes after the last, want 1", len(sent))
	}
}

func TestAnEmailThatCannotBeSentIsFlaggedUntilOneGoesThrough(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	m := mailtest.New(t, mailtest.Options{Username: "lanvoy", Password: "correct horse"})
	f.set(t, settingsFor(m))

	m.Refuse("550 5.7.1 Relaying denied")
	_ = f.flags.Raise(ctx, "hardware:1", flags.ActNow, "The disk sda on lab-1 is failing.")
	f.at = f.at.Add(time.Minute)
	if err := f.mail.Round(ctx); err != nil {
		t.Fatal(err)
	}
	flag, err := f.flags.Get(ctx, FlagSubject)
	if err != nil || flag.Level != flags.Attention || !strings.Contains(flag.Message, "550 5.7.1 Relaying denied") ||
		!strings.Contains(flag.Message, "every 5 minutes") || flag.Thing.Kind != flags.EmailThing {
		t.Errorf("the flag is %+v, %v; want one for attention, with the server's answer, on Lanvoy's email", flag, err)
	}
	// The flag itself, for attention, is never emailed; the act-now flag
	// waits for the next attempt, 5 minutes on.
	m.Refuse("")
	f.at = f.at.Add(4 * time.Minute)
	_ = f.mail.Round(ctx)
	if len(m.Messages()) != 0 {
		t.Error("an attempt came before 5 minutes passed")
	}
	f.at = f.at.Add(time.Minute)
	_ = f.mail.Round(ctx)
	if sent := m.Messages(); len(sent) != 1 {
		t.Fatalf("%d emails once the server takes them, want 1", len(sent))
	} else if _, body := read(t, sent[0]); !strings.Contains(body, "sda") {
		t.Errorf("the email after a failure lacks the waiting flag:\n%s", body)
	}
	if _, err := f.flags.Get(ctx, FlagSubject); err == nil {
		t.Error("the flag stays after an email went through")
	}
}

func TestATestEmailUsesTheCurrentSettingsAndClearsTheFlag(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	if err := f.mail.Test(ctx, "Grace Example"); !errors.Is(err, ErrNoSettings) {
		t.Errorf("a test without settings: %v, want ErrNoSettings", err)
	}
	m := mailtest.New(t, mailtest.Options{Username: "lanvoy", Password: "correct horse"})
	f.set(t, settingsFor(m))
	_ = f.flags.Raise(ctx, FlagSubject, flags.Attention, "Lanvoy could not email act-now flags.")
	if err := f.mail.Test(ctx, "Grace Example"); err != nil {
		t.Fatalf("test: %v", err)
	}
	sent := m.Messages()
	if len(sent) != 1 {
		t.Fatalf("%d emails, want 1", len(sent))
	}
	parsed, body := read(t, sent[0])
	if parsed.Header.Get("Subject") != "Lanvoy: a test email" || !strings.Contains(body, "Grace Example sent this test from Lanvoy at https://192.168.150.1:8443/.") ||
		!strings.Contains(body, "reach ops@example.com.") {
		t.Errorf("the test email reads %v\n%s", parsed.Header, body)
	}
	if _, err := f.flags.Get(ctx, FlagSubject); err == nil {
		t.Error("the flag stays after a test email went through")
	}
	m.Refuse("554 5.7.1 Rejected")
	if err := f.mail.Test(ctx, "Grace Example"); err == nil || !strings.Contains(err.Error(), "554 5.7.1 Rejected") {
		t.Errorf("a refused test: %v, want the server's answer", err)
	}
}

func TestSettingsAreKeptWithThePasswordSealedAndUndone(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	m := mailtest.New(t, mailtest.Options{Username: "lanvoy", Password: "correct horse"})
	first := f.set(t, settingsFor(m))

	var sealed []byte
	if err := f.db.Core.QueryRow(ctx, "SELECT password FROM facts.mail_settings WHERE id = $1", first).Scan(&sealed); err != nil ||
		len(sealed) == 0 || bytes.Contains(sealed, []byte("correct horse")) {
		t.Errorf("the password is kept as %q, %v; want it sealed", sealed, err)
	}
	info, err := f.mail.Current(ctx)
	if err != nil || info.ID != first || info.Username != "lanvoy" || !info.HasAuthority || info.Security != StartTLS {
		t.Errorf("the current settings are %+v, %v", info, err)
	}

	// New settings show what they replace, and undoing sets the first
	// again.
	plain := mailtest.New(t, mailtest.Options{NoStartTLS: true})
	second, err := f.mail.Add(ctx, Settings{
		Server: Server{Host: plain.Host, Port: plain.Port, Security: None},
		Sender: "lanvoy@example.com", Recipients: []string{"ops@example.com", "grace@example.com"}, Link: "https://lanvoy.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := f.mail.SetParametersFor(ctx, second)
	raw, _ := json.Marshal(p)
	action, _ := f.mail.setAction(raw)
	steps, _ := action.Steps(ctx)
	name := steps[0].Name()
	for _, want := range []string{
		"Send Lanvoy's emails through 127.0.0.1:",
		" unencrypted, so emails cross the network readable, from lanvoy@example.com to ops@example.com, grace@example.com, in place of ",
		" with STARTTLS, signed in as lanvoy, from lanvoy@example.com to ops@example.com",
	} {
		if !strings.Contains(name, want) {
			t.Errorf("the step reads %q, lacking %q", name, want)
		}
	}
	if !steps[0].Effects().Undoable || !action.Access() {
		t.Errorf("the step's effects are %+v, access %v; want undoable, an access change", steps[0].Effects(), action.Access())
	}
	if err := steps[0].Do(ctx); err != nil {
		t.Fatal(err)
	}
	kind, undo := action.(interface{ Undo() (string, any) }).Undo()
	raw, _ = json.Marshal(undo)
	back, _ := f.mail.Kinds()[kind](raw)
	steps, _ = back.Steps(ctx)
	if err := steps[0].Do(ctx); err != nil {
		t.Fatal(err)
	}
	if info, _ := f.mail.Current(ctx); info.ID != first {
		t.Errorf("after undoing, the settings are %d, want %d", info.ID, first)
	}

	// Settings given for a change that never used them are forgotten after
	// a day; used ones stay.
	unused, _ := f.mail.Add(ctx, settingsFor(m))
	f.at = f.at.Add(UnusedLifetime + time.Minute)
	if err := f.mail.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	var left []int64
	rows, _ := f.db.Core.Query(ctx, "SELECT id FROM facts.mail_settings ORDER BY id")
	for rows.Next() {
		var id int64
		_ = rows.Scan(&id)
		left = append(left, id)
	}
	if len(left) != 2 || left[0] != first || left[1] != second {
		t.Errorf("after the sweep, the settings kept are %v, want %d and %d, not %d", left, first, second, unused)
	}
}

func TestSettingTheMailServerChecksItFirst(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	m := mailtest.New(t, mailtest.Options{Username: "lanvoy", Password: "correct horse"})
	wrong := settingsFor(m)
	wrong.Password = "wrong"
	id, _ := f.mail.Add(ctx, wrong)
	p, _ := f.mail.SetParametersFor(ctx, id)
	raw, _ := json.Marshal(p)
	action, _ := f.mail.setAction(raw)
	steps, _ := action.Steps(ctx)
	if err := steps[0].Do(ctx); err == nil || !strings.Contains(err.Error(), "535") {
		t.Errorf("setting a server that refuses signing in: %v, want its answer", err)
	}
	if _, err := f.mail.Current(ctx); !errors.Is(err, ErrNoSettings) {
		t.Errorf("after a failed setting, the current settings: %v, want none", err)
	}
}
