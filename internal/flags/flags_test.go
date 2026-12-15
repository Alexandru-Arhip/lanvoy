package flags

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

func TestAFlagIsRaisedChangedAndCleared(t *testing.T) {
	t.Parallel()
	s := New(recordtest.New(t).Core)
	ctx := t.Context()
	changes := 0
	s.OnChange(func() { changes++ })

	if err := s.Raise(ctx, "backups", Attention, "a backup is late"); err != nil {
		t.Fatalf("raise: %v", err)
	}
	_ = s.Raise(ctx, "certificate", Attention, "the certificate expires soon")
	_ = s.Raise(ctx, "backups", ActNow, "no backup in 26 hours")
	_ = s.Raise(ctx, "backups", ActNow, "no backup in 26 hours") // No change.
	list, err := s.List(ctx)
	if err != nil || len(list) != 2 || list[0].Subject != "backups" || list[0].Level != ActNow || list[0].Message != "no backup in 26 hours" {
		t.Errorf("the flags are %+v, %v; want the backups first, to act on now", list, err)
	}
	if changes != 3 {
		t.Errorf("%d changes were told, want 3", changes)
	}

	_ = s.Clear(ctx, "backups")
	_ = s.Clear(ctx, "backups") // Already clear.
	if list, _ := s.List(ctx); len(list) != 1 || list[0].Subject != "certificate" {
		t.Errorf("after clearing, the flags are %+v, want the certificate's alone", list)
	}
	if changes != 4 {
		t.Errorf("%d changes were told, want 4", changes)
	}
}

func TestFlagsListActNowFirstThenTheNewest(t *testing.T) {
	t.Parallel()
	s := New(recordtest.New(t).Core)
	ctx := t.Context()
	at := time.Now()
	s.SetClock(func() time.Time { return at })
	for _, f := range []struct {
		subject string
		level   Level
	}{{"a", Attention}, {"b", ActNow}, {"c", Attention}, {"d", ActNow}} {
		at = at.Add(time.Minute)
		_ = s.Raise(ctx, f.subject, f.level, f.subject)
	}
	list, _ := s.List(ctx)
	var order []string
	for _, f := range list {
		order = append(order, f.Subject)
	}
	if got := strings.Join(order, ""); got != "dbca" {
		t.Errorf("the flags list as %s, want dbca", got)
	}
}

// people adds two people, and returns them.
func people(t *testing.T, db *recordtest.DB) (grace, alan int64) {
	t.Helper()
	for _, p := range []struct {
		name string
		id   *int64
	}{{"Grace Example", &grace}, {"Alan Example", &alan}} {
		if err := db.Superuser.QueryRow(t.Context(), "INSERT INTO accounts.people (name) VALUES ($1) RETURNING id", p.name).Scan(p.id); err != nil {
			t.Fatal(err)
		}
	}
	return grace, alan
}

func TestAnAcknowledgedFlagStaysWithItsNoteUntilItRisesOrClears(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	s := New(db.Core)
	ctx := t.Context()
	grace, _ := people(t, db)
	changes := 0
	s.OnChange(func() { changes++ })

	if err := s.Acknowledge(ctx, "warranty:1", grace, "ordered"); !errors.Is(err, ErrNoFlag) {
		t.Errorf("acknowledging a flag that is not raised: %v, want ErrNoFlag", err)
	}
	_ = s.Raise(ctx, "warranty:1", Attention, "The warranty of r1 ends in 20 days.")
	for _, note := range []string{"", "  \n", strings.Repeat("x", MaxNote+1)} {
		if err := s.Acknowledge(ctx, "warranty:1", grace, note); err == nil {
			t.Errorf("acknowledging with the note %.10q: no error", note)
		}
	}
	changes = 0
	if err := s.Acknowledge(ctx, "warranty:1", grace, "  Renewal ordered, arrives Friday.\n"); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}
	if err := s.Acknowledge(ctx, "warranty:1", grace, "again"); !errors.Is(err, ErrAcknowledged) {
		t.Errorf("acknowledging twice: %v, want ErrAcknowledged", err)
	}
	f, err := s.Get(ctx, "warranty:1")
	if err != nil || f.Acknowledgment == nil || f.Acknowledgment.PersonName != "Grace Example" ||
		f.Acknowledgment.Note != "Renewal ordered, arrives Friday." || f.Acknowledgment.Level != Attention || f.Acknowledgment.At.IsZero() {
		t.Errorf("the acknowledged flag is %+v %+v, %v", f, f.Acknowledgment, err)
	}
	if changes != 1 {
		t.Errorf("%d changes were told, want 1", changes)
	}

	// A new message at the same level keeps the acknowledgment.
	_ = s.Raise(ctx, "warranty:1", Attention, "The warranty of r1 ends in 19 days.")
	if f, _ := s.Get(ctx, "warranty:1"); f.Acknowledgment == nil {
		t.Error("a new message at the same level dropped the acknowledgment")
	}
	// Rising to act now makes it new again.
	_ = s.Raise(ctx, "warranty:1", ActNow, "The warranty of r1 ended.")
	if f, _ := s.Get(ctx, "warranty:1"); f.Acknowledgment != nil {
		t.Errorf("a flag that rose to act now kept its acknowledgment: %+v", f.Acknowledgment)
	}
	// An act-now acknowledgment holds when the flag falls back.
	_ = s.Acknowledge(ctx, "warranty:1", grace, "Renewal signed.")
	_ = s.Raise(ctx, "warranty:1", Attention, "The warranty of r1 ends in 30 days.")
	if f, _ := s.Get(ctx, "warranty:1"); f.Acknowledgment == nil || f.Acknowledgment.Level != ActNow {
		t.Errorf("a flag that fell lost its acknowledgment: %+v", f.Acknowledgment)
	}
	// Clearing takes it along: raised again, the flag is new.
	_ = s.Clear(ctx, "warranty:1")
	_ = s.Raise(ctx, "warranty:1", Attention, "The warranty of r1 ends in 20 days.")
	if f, _ := s.Get(ctx, "warranty:1"); f.Acknowledgment != nil {
		t.Errorf("a flag raised again after clearing kept its acknowledgment: %+v", f.Acknowledgment)
	}

	var entries int
	if err := db.Core.QueryRow(ctx, `
		SELECT count(*) FROM history.entries WHERE kind = 'flag acknowledged' AND person_id = $1
		  AND summary = 'The warranty of r1 ends in 20 days. Note: Renewal ordered, arrives Friday.'`, grace).Scan(&entries); err != nil || entries != 1 {
		t.Errorf("the history holds %d entries of the first acknowledgment, %v; want 1", entries, err)
	}
}

func TestOnlyWhoeverAcknowledgedOrAnAdminWithdraws(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	s := New(db.Core)
	ctx := t.Context()
	grace, alan := people(t, db)
	_ = s.Raise(ctx, "backups", ActNow, "Lanvoy is not backed up.")

	if err := s.Withdraw(ctx, "backups", grace, false); !errors.Is(err, ErrNotAcknowledged) {
		t.Errorf("withdrawing from a new flag: %v, want ErrNotAcknowledged", err)
	}
	if err := s.Withdraw(ctx, "nothing", grace, true); !errors.Is(err, ErrNoFlag) {
		t.Errorf("withdrawing from no flag: %v, want ErrNoFlag", err)
	}
	_ = s.Acknowledge(ctx, "backups", grace, "Storage is being bought.")
	if err := s.Withdraw(ctx, "backups", alan, false); !errors.Is(err, ErrNotYours) {
		t.Errorf("an engineer withdrawing someone else's: %v, want ErrNotYours", err)
	}
	if err := s.Withdraw(ctx, "backups", grace, false); err != nil {
		t.Errorf("withdrawing one's own: %v", err)
	}
	if f, _ := s.Get(ctx, "backups"); f.Acknowledgment != nil {
		t.Errorf("the withdrawn acknowledgment stays: %+v", f.Acknowledgment)
	}
	_ = s.Acknowledge(ctx, "backups", grace, "Storage is ordered.")
	if err := s.Withdraw(ctx, "backups", alan, true); err != nil {
		t.Errorf("an admin withdrawing someone else's: %v", err)
	}

	var who, about []int64
	rows, _ := db.Core.Query(ctx, `
		SELECT person_id, about_person_id FROM history.entries WHERE kind = 'acknowledgment withdrawn' ORDER BY at, key`)
	for rows.Next() {
		var w, a int64
		_ = rows.Scan(&w, &a)
		who, about = append(who, w), append(about, a)
	}
	if len(who) != 2 || who[0] != grace || who[1] != alan || about[0] != grace || about[1] != grace {
		t.Errorf("the withdrawals are by %v about %v, want by Grace then Alan, both about Grace", who, about)
	}
}

func TestAnActNowFlagIsEmailedOnceUntilItRisesAgain(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	s := New(db.Core)
	ctx := t.Context()
	grace, _ := people(t, db)
	at := time.Now().Truncate(time.Second)
	s.SetClock(func() time.Time { return at })

	subjects := func() string {
		list, err := s.Unsent(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, f := range list {
			out = append(out, f.Subject)
		}
		return strings.Join(out, " ")
	}
	_ = s.Raise(ctx, "a", ActNow, "a")
	at = at.Add(time.Second)
	_ = s.Raise(ctx, "b", Attention, "b")
	_ = s.Raise(ctx, "c", ActNow, "c")
	_ = s.Raise(ctx, "d", ActNow, "d")
	_ = s.Acknowledge(ctx, "d", grace, "known")
	if got := subjects(); got != "a c" {
		t.Errorf("the unsent flags are %q, want a and c, not the attention or acknowledged flags", got)
	}
	if list, _ := s.Unsent(ctx); len(list) == 0 || !list[0].ActNowSince.Equal(at.Add(-time.Second)) {
		t.Errorf("the first unsent flag is %+v, want act now since it was raised", list)
	}

	_ = s.MarkEmailed(ctx, []string{"a", "c"}, at)
	at = at.Add(time.Second)
	_ = s.Raise(ctx, "a", ActNow, "a, worse") // Still act now: not emailed again.
	_ = s.Raise(ctx, "b", ActNow, "b")        // Rose: emailed.
	if got := subjects(); got != "b" {
		t.Errorf("the unsent flags are %q, want b alone", got)
	}
	at = at.Add(time.Second)
	_ = s.Raise(ctx, "c", Attention, "c")
	_ = s.Raise(ctx, "c", ActNow, "c") // Fell and rose again: emailed again.
	_ = s.Withdraw(ctx, "d", grace, false)
	if got := subjects(); got != "d b c" {
		t.Errorf("the unsent flags are %q, want d, act now the longest, then b, then c, which rose last", got)
	}
}

func TestEachFlagIsOnTheThingItsSubjectNames(t *testing.T) {
	t.Parallel()
	db := recordtest.New(t)
	s := New(db.Core)
	ctx := t.Context()
	var machine, server, cluster, kube, asset, subnet, attachment, job int64
	for _, q := range []struct {
		sql string
		id  *int64
	}{
		{`INSERT INTO live.machines (system_uuid, address, state, connected_at, host_name, distribution, version, kernel, time_zone)
		  VALUES (gen_random_uuid(), '192.168.150.11', 'adopted', now(), 'lab-1', 'debian', '13', '6.12', 'Etc/UTC') RETURNING id`, &machine},
		{`INSERT INTO live.machines (system_uuid, address, state, connected_at, host_name, distribution, version, kernel, time_zone)
		  VALUES (gen_random_uuid(), '192.168.150.20', 'adopted', now(), 'lab-pbs', 'debian', '13', '6.12', 'Etc/UTC') RETURNING id`, &server},
		{`INSERT INTO live.clusters (platform_id, name, authority, connected_at) VALUES ('office', 'office', 'authority', now()) RETURNING id`, &cluster},
		{`INSERT INTO live.kubernetes_clusters (name, platform_id, server, authority, connected_at) VALUES ('k3s', 'k3s', 'https://192.168.150.11:6443', 'authority', now()) RETURNING id`, &kube},
		{`INSERT INTO facts.assets (name, kind) VALUES ('Rack server r1', 'server') RETURNING id`, &asset},
		{`INSERT INTO facts.subnets (network) VALUES ('10.20.0.0/24') RETURNING id`, &subnet},
	} {
		if err := db.Superuser.QueryRow(ctx, q.sql).Scan(q.id); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	if _, err := db.Superuser.Exec(ctx, "INSERT INTO live.backup_servers (machine_id, fingerprint, connected_at) VALUES ($1, 'f', now())", server); err != nil {
		t.Fatal(err)
	}
	if err := db.Superuser.QueryRow(ctx, `
		INSERT INTO live.backup_attachments (server_id, cluster_id, storage, datastore, encryption_key, key_fingerprint, key_created_at, attached_at)
		VALUES ($1, $2, 'lanvoy', 'store', '\x00', 'f', now(), now()) RETURNING id`, server, cluster).Scan(&attachment); err != nil {
		t.Fatal(err)
	}
	if err := db.Superuser.QueryRow(ctx, `
		INSERT INTO live.backup_jobs (cluster_id, attachment_id, name, days, at, time_zone, covers, created_at)
		VALUES ($1, $2, 'nightly', '{mon}', '02:00', 'Etc/UTC', 'all', now()) RETURNING id`, cluster, attachment).Scan(&job); err != nil {
		t.Fatal(err)
	}

	want := map[string]Thing{
		fmt.Sprintf("security updates:%d", machine):      {MachineThing, machine, "lab-1"},
		fmt.Sprintf("service:%d:ssh.service", machine):   {MachineThing, machine, "lab-1"},
		fmt.Sprintf("pool health:%d:pve1:tank", cluster): {ClusterThing, cluster, "office"},
		fmt.Sprintf("kubernetes:%d", kube):               {KubernetesThing, kube, "k3s"},
		fmt.Sprintf("warranty:%d", asset):                {AssetThing, asset, "Rack server r1"},
		fmt.Sprintf("unknown addresses:%d", subnet):      {SubnetThing, subnet, "10.20.0.0/24"},
		fmt.Sprintf("backup key:%d", attachment):         {MachineThing, server, "lab-pbs"},
		fmt.Sprintf("backup job missed:%d", job):         {ClusterThing, cluster, "office"},
		"backups":                                        {BackupsThing, 0, "Lanvoy's backups"},
		"mail":                                           {EmailThing, 0, "Lanvoy's email"},
		"lanvoy machine":                                 {LanvoyThing, 0, "the Lanvoy machine"},
		"machine:999":                                    {}, // Gone from the model.
		"something new":                                  {},
	}
	for subject := range want {
		_ = s.Raise(ctx, subject, Attention, subject)
	}
	list, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range list {
		if f.Thing != want[f.Subject] {
			t.Errorf("the flag %s is on %+v, want %+v", f.Subject, f.Thing, want[f.Subject])
		}
	}
	if len(list) != len(want) {
		t.Errorf("%d flags are listed, want %d", len(list), len(want))
	}

	// An acknowledgment of a flag on a machine shows in the machine's
	// history.
	grace, _ := people(t, db)
	_ = s.Acknowledge(ctx, fmt.Sprintf("security updates:%d", machine), grace, "Applied tonight.")
	var on int64
	if err := db.Core.QueryRow(ctx, "SELECT machine_id FROM history.entries WHERE kind = 'flag acknowledged'").Scan(&on); err != nil || on != machine {
		t.Errorf("the acknowledgment is on the machine %d, %v; want %d", on, err, machine)
	}
}

func TestThresholdsRiseAtEachAndFallBackOnlyAMarginBelow(t *testing.T) {
	t.Parallel()
	th := Thresholds{Attention: 0.8, ActNow: 0.9, Margin: 0.05}
	for _, c := range []struct {
		value   float64
		current Level
		want    Level
	}{
		{0.79, "", ""},
		{0.80, "", Attention},
		{0.90, "", ActNow},
		{0.89, Attention, Attention},
		{0.86, ActNow, ActNow},
		{0.85, ActNow, ActNow},
		{0.84, ActNow, Attention},
		{0.76, Attention, Attention},
		{0.76, ActNow, Attention},
		{0.74, Attention, ""},
		{0.76, "", ""},
	} {
		if got := th.Level(c.value, c.current); got != c.want {
			t.Errorf("at %.2f from %q, the level is %q, want %q", c.value, c.current, got, c.want)
		}
	}
}

func TestAMeasuredFlagKeepsItsLevelWithinTheMargin(t *testing.T) {
	t.Parallel()
	s := New(recordtest.New(t).Core)
	ctx := t.Context()
	th := Thresholds{Attention: 0.8, ActNow: 0.9, Margin: 0.05}
	message := func(l Level) string { return "the pool is full, " + string(l) }
	for _, step := range []struct {
		value float64
		want  Level
	}{{0.5, ""}, {0.92, ActNow}, {0.87, ActNow}, {0.82, Attention}, {0.7, ""}} {
		if err := s.Measure(ctx, "pool space:1:pve1:tank", th, step.value, message); err != nil {
			t.Fatal(err)
		}
		level, err := s.Current(ctx, "pool space:1:pve1:tank")
		if err != nil || level != step.want {
			t.Errorf("at %.2f, the flag is %q, %v; want %q", step.value, level, err, step.want)
		}
	}
}
