package access

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// addMachine records a machine as connecting one would, and returns its id.
func (p *people) addMachine(t *testing.T, hostName string) int64 {
	t.Helper()
	var id int64
	if err := p.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name, distribution, version, kernel, started_at, time_zone)
		VALUES (gen_random_uuid(), '192.168.150.' || (10 + (SELECT count(*) FROM live.machines)), 'adopted', now(), now(), $1, 'debian', '13', '6.12', now(), 'Etc/UTC')
		RETURNING id`, hostName).Scan(&id); err != nil {
		t.Fatalf("add %s: %v", hostName, err)
	}
	return id
}

// give gives person a scope directly, as a migration or a test would.
func (p *people) give(t *testing.T, person, machine int64, level ScopeLevel) {
	t.Helper()
	if _, err := p.db.Superuser.Exec(t.Context(),
		"INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, $3, $4)", person, machine, level, time.Now()); err != nil {
		t.Fatalf("give a scope: %v", err)
	}
}

func TestAChangeOutsideTheRequestersScopesOrOnAMarkedMachineNeedsApproval(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	lab1, lab2 := p.addMachine(t, "lab-1"), p.addMachine(t, "lab-2")
	ada := p.create(t, "Ada Example", "ada", Engineer)
	targets := []string{fmt.Sprintf("machine:%d", lab1), fmt.Sprintf("machine:%d", lab2), "Lanvoy's backups"}

	reasons, err := p.svc.ScopeReasons(ctx, ada.ID, targets)
	if err != nil || !slices.Equal(reasons, []string{"it reaches outside its requester's scopes: lab-1, lab-2"}) {
		t.Errorf("Ada without scopes: %q, %v", reasons, err)
	}
	// Only a whole scope covers a machine itself.
	p.give(t, ada.ID, lab1, Whole)
	p.give(t, ada.ID, lab2, Guests)
	if reasons, _ := p.svc.ScopeReasons(ctx, ada.ID, targets); !slices.Equal(reasons, []string{"it reaches outside its requester's scopes: lab-2"}) {
		t.Errorf("Ada with the whole of lab-1 and the guests of lab-2: %q", reasons)
	}
	if reasons, _ := p.svc.ScopeReasons(ctx, ada.ID, []string{"Lanvoy's backups"}); reasons != nil {
		t.Errorf("a change on Lanvoy's own settings: %q, want none from scopes", reasons)
	}

	// A marked machine asks approval for every change, whoever asks.
	p.give(t, p.grace, lab1, Whole)
	p.run(t, SetEveryChangeKind, SetEveryChangeParameters{Machine: lab1, Required: true})
	if reasons, _ := p.svc.ScopeReasons(ctx, p.grace, targets[:1]); !slices.Equal(reasons, []string{"lab-1 needs approval for every change"}) {
		t.Errorf("Grace on marked lab-1: %q", reasons)
	}
}

func TestAScopeAtAnyLevelCoversAMachinesWorkloads(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	lab1, lab2 := p.addMachine(t, "lab-1"), p.addMachine(t, "lab-2")
	ada := p.create(t, "Ada Example", "ada", Engineer)
	p.give(t, ada.ID, lab1, Workloads)
	workloads := []string{fmt.Sprintf("workloads:%d", lab1)}
	if reasons, err := p.svc.ScopeReasons(ctx, ada.ID, workloads); err != nil || len(reasons) != 0 {
		t.Errorf("Ada's workloads scope on lab-1, restarting a service there: %q, %v", reasons, err)
	}
	if reasons, _ := p.svc.ScopeReasons(ctx, ada.ID, []string{fmt.Sprintf("machine:%d", lab1)}); !slices.Equal(reasons, []string{"it reaches outside its requester's scopes: lab-1"}) {
		t.Errorf("Ada's workloads scope on lab-1, changing lab-1 itself: %q", reasons)
	}
	if reasons, _ := p.svc.ScopeReasons(ctx, ada.ID, []string{fmt.Sprintf("workloads:%d", lab2)}); !slices.Equal(reasons, []string{"it reaches outside its requester's scopes: lab-2"}) {
		t.Errorf("Ada without a scope on lab-2: %q", reasons)
	}

	// An admin whose scope covers the workloads alone approves a change on
	// them, and no other.
	bob := p.create(t, "Bob Example", "bob", Admin)
	p.setUp(t, bob, "a password long enough")
	p.give(t, bob.ID, lab1, Workloads)
	if may, err := p.svc.MayApprove(ctx, bob.ID, workloads); err != nil || !may {
		t.Errorf("Bob approves a restart on lab-1: %v, %v", may, err)
	}
	p.give(t, p.grace, lab1, Whole)
	if may, _ := p.svc.MayApprove(ctx, bob.ID, []string{fmt.Sprintf("machine:%d", lab1)}); may {
		t.Error("Bob, with the workloads of lab-1, approves a change on lab-1 itself")
	}
}

func TestOnlyAnAdminWhoseScopesCoverAChangeApprovesIt(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	lab1, orphan := p.addMachine(t, "lab-1"), p.addMachine(t, "lab-9")
	p.give(t, p.grace, lab1, Whole)
	bob := p.create(t, "Bob Example", "bob", Admin)
	p.setUp(t, bob, "a password long enough")
	ada := p.create(t, "Ada Example", "ada", Engineer)
	p.setUp(t, ada, "a password long enough")
	p.give(t, ada.ID, lab1, Whole)
	onLab1 := []string{fmt.Sprintf("machine:%d", lab1)}

	for _, c := range []struct {
		who     string
		person  int64
		targets []string
		may     bool
	}{
		{"Grace, who covers lab-1", p.grace, onLab1, true},
		{"Bob, an admin who does not", bob.ID, onLab1, false},
		{"Ada, an engineer who does", ada.ID, onLab1, false},
		{"Bob, on a machine no admin covers", bob.ID, []string{fmt.Sprintf("machine:%d", orphan)}, true},
		{"Bob, on Lanvoy's own settings", bob.ID, []string{"Lanvoy's backups"}, true},
	} {
		if may, err := p.svc.MayApprove(ctx, c.person, c.targets); err != nil || may != c.may {
			t.Errorf("%s may approve: %t, %v; want %t", c.who, may, err, c.may)
		}
	}
}

func TestAnAdminGivesAndRemovesScopes(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	lab1 := p.addMachine(t, "lab-1")
	p.give(t, p.grace, lab1, Whole)
	ada := p.create(t, "Ada Example", "ada", Engineer)

	params, err := p.svc.GiveScopeParametersFor(ctx, ada.ID, lab1, Guests)
	if err != nil {
		t.Fatalf("parameters: %v", err)
	}
	given := p.run(t, GiveScopeKind, params)
	if given.Steps[0].Name != "Give Ada Example (ada) the guests scope on lab-1" {
		t.Errorf("the step reads %q", given.Steps[0].Name)
	}
	params, _ = p.svc.GiveScopeParametersFor(ctx, ada.ID, lab1, Whole)
	widened := p.run(t, GiveScopeKind, params)
	if scopes, _ := p.svc.Scopes(ctx, ada.ID); len(scopes) != 1 || scopes[0].Level != Whole || scopes[0].HostName != "lab-1" {
		t.Errorf("Ada's scopes are %+v, want the whole of lab-1", scopes)
	}

	// Undoing the widening gives back the guests scope; removing it leaves
	// none, and undoing that gives it back.
	preview, err := p.engine.Undo(ctx, widened.ChangeID, p.grace)
	if err != nil {
		t.Fatalf("undo: %v", err)
	}
	p.finish(t, preview, p.grace, p.secret)
	if scopes, _ := p.svc.Scopes(ctx, ada.ID); len(scopes) != 1 || scopes[0].Level != Guests {
		t.Errorf("after the undo Ada holds %+v, want the guests scope", scopes)
	}
	remove, err := p.svc.RemoveScopeParametersFor(ctx, ada.ID, lab1)
	if err != nil {
		t.Fatalf("parameters: %v", err)
	}
	removed := p.run(t, RemoveScopeKind, remove)
	if scopes, _ := p.svc.Scopes(ctx, ada.ID); len(scopes) != 0 {
		t.Errorf("after the removal Ada holds %+v", scopes)
	}
	preview, err = p.engine.Undo(ctx, removed.ChangeID, p.grace)
	if err != nil {
		t.Fatalf("undo the removal: %v", err)
	}
	p.finish(t, preview, p.grace, p.secret)
	if scopes, _ := p.svc.Scopes(ctx, ada.ID); len(scopes) != 1 || scopes[0].Level != Guests {
		t.Errorf("after undoing the removal Ada holds %+v, want the guests scope", scopes)
	}
}

// addCluster records a cluster with a member and a guest, as connecting and
// reading it would, and returns the cluster, its member and its guest.
func (p *people) addCluster(t *testing.T, name string) (int64, int64, int64) {
	t.Helper()
	ctx := t.Context()
	var cluster int64
	if err := p.db.Superuser.QueryRow(ctx, `
		INSERT INTO live.clusters (platform_id, name, authority, connected_at) VALUES ($1, $1, 'authority', now()) RETURNING id`,
		name).Scan(&cluster); err != nil {
		t.Fatalf("add the cluster %s: %v", name, err)
	}
	member := p.addMachine(t, name+"-pve")
	if _, err := p.db.Superuser.Exec(ctx, "UPDATE live.machines SET cluster_id = $1, member_name = $2 WHERE id = $3", cluster, name+"-pve", member); err != nil {
		t.Fatal(err)
	}
	guest := p.addMachine(t, name+"-db")
	if _, err := p.db.Superuser.Exec(ctx, "UPDATE live.machines SET cluster_id = $1, guest_id = 100, guest_kind = 'qemu' WHERE id = $2", cluster, guest); err != nil {
		t.Fatal(err)
	}
	return cluster, member, guest
}

// giveCluster gives person a scope on a cluster directly.
func (p *people) giveCluster(t *testing.T, person, cluster int64, level ScopeLevel) {
	t.Helper()
	if _, err := p.db.Superuser.Exec(t.Context(),
		"INSERT INTO accounts.scopes (person_id, cluster_id, level, given_at) VALUES ($1, $2, $3, $4)", person, cluster, level, time.Now()); err != nil {
		t.Fatalf("give a scope: %v", err)
	}
}

func TestAClustersScopeCoversItsMembersAndGuestsByLevel(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	cluster, member, guest := p.addCluster(t, "office")
	ada := p.create(t, "Ada Example", "ada", Engineer)
	onMember, onGuest := []string{fmt.Sprintf("machine:%d", member)}, []string{fmt.Sprintf("machine:%d", guest)}
	outside := func(targets []string) []string {
		t.Helper()
		reasons, err := p.svc.ScopeReasons(ctx, ada.ID, targets)
		if err != nil {
			t.Fatal(err)
		}
		return reasons
	}
	// A member's own scope covers that member alone.
	p.give(t, ada.ID, member, Whole)
	if outside(onMember) != nil || !slices.Equal(outside(onGuest), []string{"it reaches outside its requester's scopes: office-db"}) {
		t.Errorf("the member's scope: %q %q", outside(onMember), outside(onGuest))
	}
	if _, err := p.db.Superuser.Exec(ctx, "DELETE FROM accounts.scopes WHERE person_id = $1", ada.ID); err != nil {
		t.Fatal(err)
	}
	// The cluster's guests scope covers its guests, not its members.
	p.giveCluster(t, ada.ID, cluster, Guests)
	if outside(onGuest) != nil || !slices.Equal(outside(onMember), []string{"it reaches outside its requester's scopes: office-pve"}) {
		t.Errorf("the cluster's guests scope: %q %q", outside(onGuest), outside(onMember))
	}
	if covered, _ := p.svc.coveredMachines(ctx, ada.ID); !slices.Equal(covered, []int64{guest}) {
		t.Errorf("Ada's accounts with the guests scope go on %v", covered)
	}
	if _, err := p.db.Superuser.Exec(ctx, "UPDATE accounts.scopes SET level = 'whole' WHERE person_id = $1", ada.ID); err != nil {
		t.Fatal(err)
	}
	if outside(onGuest) != nil || outside(onMember) != nil || outside([]string{fmt.Sprintf("cluster:%d", cluster)}) != nil {
		t.Errorf("the cluster's whole scope: %q %q", outside(onGuest), outside(onMember))
	}
	if covered, _ := p.svc.coveredMachines(ctx, ada.ID); !slices.Equal(covered, []int64{member, guest}) {
		t.Errorf("Ada's accounts with the whole scope go on %v", covered)
	}
	// An admin whose whole scope covers the cluster approves changes on it.
	bob := p.create(t, "Bob Example", "bob", Admin)
	p.setUp(t, bob, "a password long enough")
	p.giveCluster(t, p.grace, cluster, Whole)
	for _, target := range [][]string{onMember, onGuest, {fmt.Sprintf("cluster:%d", cluster)}} {
		if may, _ := p.svc.MayApprove(ctx, p.grace, target); !may {
			t.Errorf("Grace may not approve on %v", target)
		}
		if may, _ := p.svc.MayApprove(ctx, bob.ID, target); may {
			t.Errorf("Bob may approve on %v", target)
		}
	}
}

func TestAnAdminGivesAndRemovesAClustersScope(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	cluster, _, _ := p.addCluster(t, "office")
	p.giveCluster(t, p.grace, cluster, Whole)
	ada := p.create(t, "Ada Example", "ada", Engineer)
	params, err := p.svc.GiveClusterScopeParametersFor(ctx, ada.ID, cluster, Guests)
	if err != nil {
		t.Fatal(err)
	}
	given := p.run(t, GiveScopeKind, params)
	if given.Steps[0].Name != "Give Ada Example (ada) the guests scope on the cluster office" {
		t.Errorf("the step reads %q", given.Steps[0].Name)
	}
	if scopes, _ := p.svc.Scopes(ctx, ada.ID); len(scopes) != 1 || scopes[0].Cluster != cluster || scopes[0].ClusterName != "office" || scopes[0].Level != Guests {
		t.Errorf("Ada's scopes are %+v", scopes)
	}
	remove, err := p.svc.RemoveClusterScopeParametersFor(ctx, ada.ID, cluster)
	if err != nil {
		t.Fatal(err)
	}
	removed := p.run(t, RemoveScopeKind, remove)
	if scopes, _ := p.svc.Scopes(ctx, ada.ID); len(scopes) != 0 {
		t.Errorf("after the removal Ada holds %+v", scopes)
	}
	preview, err := p.engine.Undo(ctx, removed.ChangeID, p.grace)
	if err != nil {
		t.Fatalf("undo the removal: %v", err)
	}
	p.finish(t, preview, p.grace, p.secret)
	if scopes, _ := p.svc.Scopes(ctx, ada.ID); len(scopes) != 1 || scopes[0].Cluster != cluster || scopes[0].Level != Guests {
		t.Errorf("after undoing the removal Ada holds %+v", scopes)
	}
	if _, err := p.svc.RemoveClusterScopeParametersFor(ctx, p.create(t, "Cy Example", "cy", Engineer).ID, cluster); err == nil {
		t.Error("removing a scope no one holds")
	}
}

func TestAClustersScopeGivesAndTakesAccountsOnlyWhereNoOtherScopeCovers(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	cluster, member, guest := p.addCluster(t, "office")
	ada := p.create(t, "Ada Example", "ada", Engineer)
	p.give(t, ada.ID, member, Whole)
	changesOf := func(level, previous ScopeLevel) ([]int64, []int64) {
		t.Helper()
		a, err := p.svc.newScopeChange(ada.ID, scopeOn{cluster: cluster}, level, previous)
		if err != nil {
			t.Fatal(err)
		}
		gained, lost, err := a.(*scopeChange).accountChanges(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return gained, lost
	}
	if gained, lost := changesOf(Whole, ""); !slices.Equal(gained, []int64{guest}) || lost != nil {
		t.Errorf("giving the whole scope: gained %v, lost %v; the member's own scope gives its account", gained, lost)
	}
	if gained, lost := changesOf(Guests, Whole); gained != nil || lost != nil {
		t.Errorf("narrowing to the guests: gained %v, lost %v", gained, lost)
	}
	if gained, lost := changesOf("", Guests); gained != nil || !slices.Equal(lost, []int64{guest}) {
		t.Errorf("removing the guests scope: gained %v, lost %v", gained, lost)
	}
	if gained, lost := changesOf(Workloads, ""); gained != nil || lost != nil {
		t.Errorf("giving the workloads scope: gained %v, lost %v", gained, lost)
	}
}

// addKubernetes records a Kubernetes cluster as connecting one would, and
// returns its id.
func (p *people) addKubernetes(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := p.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.kubernetes_clusters (name, platform_id, server, authority, connected_at)
		VALUES ($1, $1 || '-uid', 'https://192.0.2.1:6443', '', now()) RETURNING id`, name).Scan(&id); err != nil {
		t.Fatalf("add %s: %v", name, err)
	}
	return id
}

func TestAScopeOnAKubernetesClusterCoversItsWorkloadsAtAnyLevel(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	lab, other := p.addKubernetes(t, "lab"), p.addKubernetes(t, "prod")
	ada := p.create(t, "Ada Example", "ada", Engineer)
	if _, err := p.db.Superuser.Exec(ctx, "INSERT INTO accounts.scopes (person_id, kubernetes_cluster_id, level, given_at) VALUES ($1, $2, 'workloads', now())",
		ada.ID, lab); err != nil {
		t.Fatal(err)
	}
	if reasons, err := p.svc.ScopeReasons(ctx, ada.ID, []string{fmt.Sprintf("kubernetes-workloads:%d", lab)}); err != nil || len(reasons) != 0 {
		t.Errorf("Ada's workloads scope on lab, restarting a workload there: %q, %v", reasons, err)
	}
	if reasons, _ := p.svc.ScopeReasons(ctx, ada.ID, []string{fmt.Sprintf("kubernetes:%d", lab)}); !slices.Equal(reasons,
		[]string{"it reaches outside its requester's scopes: the Kubernetes cluster lab"}) {
		t.Errorf("Ada's workloads scope on lab, changing the cluster itself: %q", reasons)
	}
	if reasons, _ := p.svc.ScopeReasons(ctx, ada.ID, []string{fmt.Sprintf("kubernetes-workloads:%d", other)}); !slices.Equal(reasons,
		[]string{"it reaches outside its requester's scopes: the Kubernetes cluster prod"}) {
		t.Errorf("Ada without a scope on prod: %q", reasons)
	}

	// Given and removed as an access change, with no account on any machine.
	params, err := p.svc.GiveKubernetesScopeParametersFor(ctx, ada.ID, other, Whole)
	if err != nil {
		t.Fatal(err)
	}
	report := p.run(t, GiveScopeKind, params)
	if report.State != changes.Succeeded || len(report.Steps) != 1 || report.Steps[0].Name != "Give Ada Example (ada) the whole scope on the Kubernetes cluster prod" {
		t.Fatalf("giving the scope: %s %+v", report.State, report.Steps)
	}
	scopes, _ := p.svc.Scopes(ctx, ada.ID)
	if len(scopes) != 2 || scopes[0].KubernetesName != "lab" || scopes[1].KubernetesName != "prod" || scopes[1].Level != Whole {
		t.Errorf("Ada's scopes: %+v", scopes)
	}
	removal, err := p.svc.RemoveKubernetesScopeParametersFor(ctx, ada.ID, other)
	if err != nil {
		t.Fatal(err)
	}
	if report := p.run(t, RemoveScopeKind, removal); report.State != changes.Succeeded {
		t.Fatalf("removing the scope: %+v", report.Steps)
	}
	if _, err := p.svc.RemoveKubernetesScopeParametersFor(ctx, ada.ID, other); err == nil {
		t.Error("a scope no longer held is removed again")
	}
}
