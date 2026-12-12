package history

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

// world is a small history, written as the core writes it.
type world struct {
	db              *recordtest.DB
	grace, ada      int64 // Grace is an admin; Ada an engineer.
	lab1, lab2      int64
	connect, zone   int64 // Changes.
	before, after   time.Time
	firstAt, lastAt time.Time
}

func newWorld(t *testing.T) *world {
	t.Helper()
	db := recordtest.New(t)
	w := &world{db: db}
	ctx := t.Context()
	one := func(sql string, args ...any) int64 {
		t.Helper()
		var id int64
		if err := db.Core.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return id
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Core.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	at := func() time.Time {
		t.Helper()
		var now time.Time
		if err := db.Core.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			t.Fatalf("read the time: %v", err)
		}
		return now
	}

	w.before = at()
	w.grace = one("INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id")
	w.ada = one("INSERT INTO accounts.people (name) VALUES ('Ada Example') RETURNING id")
	exec("INSERT INTO history.account_creations (person_id, role) VALUES ($1, 'admin')", w.grace)
	exec("INSERT INTO history.account_creations (person_id, role, created_by) VALUES ($1, 'engineer', $2)", w.ada, w.grace)

	// Grace connects lab-1: an access change, whose target is an address.
	w.connect = one(`INSERT INTO history.changes (requested_by, action, parameters, targets, access)
		VALUES ($1, 'connect-machine', '{}', '{address:192.168.150.11}', true) RETURNING id`, w.grace)
	exec(`INSERT INTO history.change_steps (change_id, position, name, stops, destroys, undoable)
		VALUES ($1, 1, 'Record the machine lab-1', '{}', '{}', false)`, w.connect)
	exec("INSERT INTO history.approvals (change_id, approved_by, self_approval, reason) VALUES ($1, $2, true, 'the lab')", w.connect, w.grace)
	exec("INSERT INTO history.change_runs (change_id, attempt, started_by) VALUES ($1, 1, $2)", w.connect, w.grace)
	machine := `INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, connected_by,
		host_name, distribution, version, kernel, started_at, time_zone)
		VALUES (gen_random_uuid(), $1, 'observed', now(), now(), $2, $3, 'debian', '13', '6.12', now(), 'Etc/UTC') RETURNING id`
	w.lab1 = one(machine, "192.168.150.11", w.connect, "lab-1")
	w.lab2 = one(machine, "192.168.150.12", nil, "lab-2")
	w.firstAt = at()

	// Ada changes lab-1's time zone; someone changes it on lab-2 by hand.
	w.zone = one(`INSERT INTO history.changes (requested_by, action, parameters, targets, access)
		VALUES ($1, 'set-time-zone', '{}', $2, false) RETURNING id`, w.ada, []string{"machine:" + itoa(w.lab1)})
	exec(`INSERT INTO history.change_steps (change_id, position, name, stops, destroys, undoable)
		VALUES ($1, 1, 'Set the time zone of lab-1 from Etc/UTC to Europe/Bucharest', '{}', '{}', true)`, w.zone)
	exec("INSERT INTO history.change_runs (change_id, attempt, started_by) VALUES ($1, 1, $2)", w.zone, w.ada)
	exec(`INSERT INTO history.outside_changes (machine_id, fact, before, after)
		VALUES ($1, 'time zone', 'Etc/UTC', 'America/New_York')`, w.lab2)
	w.lastAt = at()
	exec("INSERT INTO history.machine_reachability (machine_id, event, reason) VALUES ($1, 'lost', 'no route to host')", w.lab2)
	exec("INSERT INTO history.sign_in_locks (person_id, locked_until) VALUES ($1, now() + interval '15 minutes')", w.ada)
	w.after = at()
	return w
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}

func (w *world) list(t *testing.T, f Filter) []Entry {
	t.Helper()
	entries, err := List(t.Context(), w.db.Core, f)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	return entries
}

func kinds(entries []Entry) []string {
	list := make([]string, len(entries))
	for i, e := range entries {
		list[i] = e.Kind
	}
	return list
}

func TestTheHistoryListsEverythingNewestFirst(t *testing.T) {
	t.Parallel()
	w := newWorld(t)

	want := []string{
		SignInLock, MachineLost, OutsideChange, Run, Change,
		Run, SelfApproval, AccessChange, AccountCreated, AccountCreated,
	}
	entries := w.list(t, Filter{})
	if got := kinds(entries); !slices.Equal(got, want) {
		t.Errorf("the history lists %v, want %v", got, want)
	}

	outside := entries[2]
	if outside.Who() != "outside Lanvoy" || outside.MachineName != "lab-2" || outside.Summary != "time zone: Etc/UTC → America/New_York" {
		t.Errorf("the outside change reads %q by %q on %q", outside.Summary, outside.Who(), outside.MachineName)
	}
	if first := entries[len(entries)-1]; first.Who() != "the Lanvoy machine's console" || first.AboutPersonName != "Grace Example" {
		t.Errorf("the first admin's creation reads %q about %q", first.Who(), first.AboutPersonName)
	}
}

func TestTheHistoryFiltersByMachine(t *testing.T) {
	t.Parallel()
	w := newWorld(t)

	// The connect change targets an address; it belongs to the machine it
	// connected.
	got := kinds(w.list(t, Filter{Thing: Thing{Kind: MachineThing, ID: w.lab1}}))
	if want := []string{Run, Change, Run, SelfApproval, AccessChange}; !slices.Equal(got, want) {
		t.Errorf("lab-1's history lists %v, want %v", got, want)
	}
	if got := kinds(w.list(t, Filter{Thing: Thing{Kind: MachineThing, ID: w.lab2}})); !slices.Equal(got, []string{MachineLost, OutsideChange}) {
		t.Errorf("lab-2's history lists %v, want the machine lost and the outside change", got)
	}
}

func TestTheHistoryFiltersByPerson(t *testing.T) {
	t.Parallel()
	w := newWorld(t)

	// Ada acted on lab-1, and two entries concern her.
	got := kinds(w.list(t, Filter{Person: w.ada}))
	if want := []string{SignInLock, Run, Change, AccountCreated}; !slices.Equal(got, want) {
		t.Errorf("Ada's history lists %v, want %v", got, want)
	}
}

func TestTheHistoryFiltersByTime(t *testing.T) {
	t.Parallel()
	w := newWorld(t)

	got := w.list(t, Filter{From: w.firstAt, To: w.lastAt})
	if want := []string{OutsideChange, Run, Change}; !slices.Equal(kinds(got), want) {
		t.Errorf("the middle of the history lists %v, want %v", kinds(got), want)
	}
	if got := w.list(t, Filter{From: w.after}); len(got) != 0 {
		t.Errorf("the history after the last entry lists %v, want nothing", kinds(got))
	}
	if got := w.list(t, Filter{To: w.before}); len(got) != 0 {
		t.Errorf("the history before the first entry lists %v, want nothing", kinds(got))
	}
}

func TestTheHistoryComesAPageAtATime(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	all := w.list(t, Filter{})

	first, second := w.list(t, Filter{Limit: 4}), w.list(t, Filter{Limit: 4, Offset: 4})
	if !slices.Equal(kinds(append(first, second...)), kinds(all[:8])) {
		t.Errorf("two pages of 4 list %v and %v, want the first 8 entries", kinds(first), kinds(second))
	}
}

func TestAReplacedNameShowsItsLabelEverywhere(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	if _, err := w.db.Core.Exec(t.Context(), "UPDATE accounts.people SET name = 'former engineer 7' WHERE id = $1", w.ada); err != nil {
		t.Fatalf("replace the name: %v", err)
	}
	for _, e := range w.list(t, Filter{Person: w.ada}) {
		if e.PersonName == "Ada Example" || e.AboutPersonName == "Ada Example" {
			t.Errorf("a %s entry still names Ada", e.Kind)
		}
		if e.PersonID == w.ada && e.PersonName != "former engineer 7" {
			t.Errorf("a %s entry names %q, want the label", e.Kind, e.PersonName)
		}
	}
}

func TestARecoveryIsTheConsolesDoing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	if _, err := w.db.Core.Exec(t.Context(),
		"INSERT INTO history.recoveries (person_id, kind) VALUES ($1, 'restored')", w.grace); err != nil {
		t.Fatalf("record a recovery: %v", err)
	}
	e := w.list(t, Filter{Person: w.grace})[0]
	if e.Kind != Recovery || e.Who() != "the Lanvoy machine's console" || e.AboutPersonName != "Grace Example" ||
		e.Summary != "restored an admin's access" {
		t.Errorf("the recovery reads %q, %q by %q about %q", e.Kind, e.Summary, e.Who(), e.AboutPersonName)
	}
}

func TestTheHistoryFiltersByThingAndKind(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	one := func(sql string, args ...any) int64 {
		t.Helper()
		var id int64
		if err := w.db.Superuser.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return id
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := w.db.Superuser.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// lab-1 is a member of the cluster office; a change acts on office, and
	// office was lost once.
	office := one("INSERT INTO live.clusters (platform_id, name, authority, connected_at) VALUES ('office', 'office', 'a', now()) RETURNING id")
	exec("UPDATE live.machines SET cluster_id = $1, member_name = 'lab-1' WHERE id = $2", office, w.lab1)
	pool := one(`INSERT INTO history.changes (requested_by, action, parameters, targets, access)
		VALUES ($1, 'create-pool', '{}', $2, false) RETURNING id`, w.grace, []string{"cluster:" + itoa(office)})
	exec("INSERT INTO history.cluster_reachability (cluster_id, event, reason) VALUES ($1, 'lost', 'no route to host')", office)
	// A Kubernetes cluster's deployment restarts, and a pod's logs are read.
	kube := one(`INSERT INTO live.kubernetes_clusters (name, platform_id, server, authority, connected_at)
		VALUES ('k3s', 'k3s', 'https://192.168.150.11:6443', 'a', now()) RETURNING id`)
	restart := one(`INSERT INTO history.changes (requested_by, action, parameters, targets, access)
		VALUES ($1, 'restart-kubernetes-workloads', '{}', $2, false) RETURNING id`, w.ada, []string{"kubernetes-workloads:" + itoa(kube), "kubernetes:" + itoa(kube)})
	exec(`INSERT INTO history.log_readings (person_id, kubernetes_cluster_id, namespace, pod, container)
		VALUES ($1, $2, 'shop', 'web-1', 'web')`, w.ada, kube)
	// lab-2's asset is edited.
	asset := one("INSERT INTO facts.assets (name, kind, machine_id) VALUES ('Rack server r2', 'server', $1) RETURNING id", w.lab2)
	exec(`INSERT INTO history.inventory_edits (person_id, asset_id, part, before, after)
		VALUES ($1, $2, 'owner', 'none', 'Ada Example')`, w.ada, asset)

	keys := func(f Filter) []string {
		t.Helper()
		var out []string
		for _, e := range w.list(t, f) {
			out = append(out, e.Kind+" "+itoa(e.ChangeID))
		}
		slices.Sort(out)
		return out
	}
	// The cluster: its own entries, and those of its member lab-1.
	got := keys(Filter{Thing: Thing{Kind: ClusterThing, ID: office}})
	for _, want := range []string{"change " + itoa(pool), "cluster lost 0", "access change " + itoa(w.connect), "change " + itoa(w.zone)} {
		if !slices.Contains(got, want) {
			t.Errorf("office's history %q lacks %q", got, want)
		}
	}
	if slices.Contains(got, "outside change 0") || slices.Contains(got, "change "+itoa(restart)) {
		t.Errorf("office's history %q holds lab-2's or the Kubernetes cluster's entries", got)
	}
	// The Kubernetes cluster: the restart and the log reading.
	if got := keys(Filter{Thing: Thing{Kind: KubernetesThing, ID: kube}}); !slices.Equal(got, []string{"change " + itoa(restart), "log reading 0"}) {
		t.Errorf("the Kubernetes cluster's history is %q", got)
	}
	// The asset: its edit, and its machine lab-2's entries.
	got = keys(Filter{Thing: Thing{Kind: AssetThing, ID: asset}})
	if !slices.Contains(got, "inventory edit 0") || !slices.Contains(got, "outside change 0") || !slices.Contains(got, "machine lost 0") ||
		slices.Contains(got, "change "+itoa(w.zone)) {
		t.Errorf("the asset's history is %q", got)
	}
	// Kinds: one or several.
	if got := kinds(w.list(t, Filter{Kinds: []string{Run}})); len(got) != 2 || got[0] != Run || got[1] != Run {
		t.Errorf("the runs are %q", got)
	}
	got = kinds(w.list(t, Filter{Kinds: []string{OutsideChange, LogReading}}))
	slices.Sort(got)
	if !slices.Equal(got, []string{LogReading, OutsideChange}) {
		t.Errorf("the outside changes and log readings are %q", got)
	}
	// Both together.
	if got := kinds(w.list(t, Filter{Thing: Thing{Kind: ClusterThing, ID: office}, Kinds: []string{Change}})); !slices.Equal(got, []string{Change, Change}) {
		t.Errorf("office's changes are %q", got)
	}
}

func TestTheHistoryFiltersByItsText(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	all := w.list(t, Filter{})
	i := slices.IndexFunc(all, func(e Entry) bool { return e.Kind == "outside change" })
	if i < 0 || all[i].Summary == "" {
		t.Fatalf("no outside change to look for: %+v", all)
	}
	words := strings.ToUpper(all[i].Summary[:len(all[i].Summary)/2])
	got := w.list(t, Filter{Text: words})
	if len(got) == 0 || len(got) == len(all) {
		t.Fatalf("%q finds %d of %d entries", words, len(got), len(all))
	}
	for _, e := range got {
		if !strings.Contains(strings.ToLower(e.Summary), strings.ToLower(words)) {
			t.Errorf("%q finds %+v", words, e)
		}
	}
}

// A change that connects several machines, as forming a cluster connects its
// members, names the first of them, and the history still lists.
func TestAChangeConnectingSeveralMachinesNamesTheFirst(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	var form int64
	if err := w.db.Superuser.QueryRow(ctx, `INSERT INTO history.changes (requested_by, action, parameters, targets, access)
		VALUES ($1, 'form-cluster', '{}', '{address:192.168.150.41}', true) RETURNING id`, w.grace).Scan(&form); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Superuser.Exec(ctx, `INSERT INTO history.change_steps (change_id, position, name, stops, destroys, undoable)
		VALUES ($1, 1, 'Form the cluster lab of m1 and m2', '{}', '{}', false)`, form); err != nil {
		t.Fatal(err)
	}
	var members []int64
	for _, name := range []string{"m2", "m1"} {
		var id int64
		if err := w.db.Superuser.QueryRow(ctx, `INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, connected_by,
			host_name, distribution, version, kernel, started_at, time_zone)
			VALUES (gen_random_uuid(), '192.168.150.4' || $2, 'observed', now(), now(), $1, $2, 'debian', '13', '6.12', now(), 'Etc/UTC')
			RETURNING id`, form, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		members = append(members, id)
	}
	entries := w.list(t, Filter{Kinds: []string{AccessChange}})
	i := slices.IndexFunc(entries, func(e Entry) bool { return e.ChangeID == form })
	if i < 0 || entries[i].MachineID != members[0] || entries[i].MachineName != "m2" {
		t.Fatalf("the cluster's forming: %+v", entries)
	}
	if got := w.list(t, Filter{Thing: Thing{Kind: MachineThing, ID: members[0]}}); len(got) != 1 || got[0].ChangeID != form {
		t.Errorf("m2's history: %+v", got)
	}
}
