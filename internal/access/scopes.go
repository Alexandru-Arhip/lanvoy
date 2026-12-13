package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/names"
)

// The access changes on scopes, and on the machines that ask approval for
// every change, as design/concepts/access.md describes.
const (
	GiveScopeKind      = "give-scope"
	RemoveScopeKind    = "remove-scope"
	SetEveryChangeKind = "set-approval-for-every-change"
)

// ScopeLevel says how far a scope reaches, read downward along runs on.
type ScopeLevel string

const (
	// Whole: the machine itself, and everything that runs on it.
	Whole ScopeLevel = "whole"
	// Guests: its virtual machines and system containers, and their
	// workloads.
	Guests ScopeLevel = "guests"
	// Workloads: only the workloads on it.
	Workloads ScopeLevel = "workloads"
)

func (l ScopeLevel) valid() bool {
	return l == Whole || l == Guests || l == Workloads
}

// Scope is a machine or a cluster a person may change, at a level: Machine
// and HostName name a machine, Cluster and ClusterName a cluster, Kubernetes
// and KubernetesName a Kubernetes cluster.
type Scope struct {
	Machine        int64
	HostName       string
	Cluster        int64
	ClusterName    string
	Kubernetes     int64
	KubernetesName string
	Level          ScopeLevel
	GivenAt        time.Time
}

// Scopes lists the scopes of person: on clusters, then on machines.
func (s *Service) Scopes(ctx context.Context, person int64) ([]Scope, error) {
	all, err := s.allScopes(ctx)
	return all[person], err
}

// allScopes lists everyone's scopes, by person.
func (s *Service) allScopes(ctx context.Context) (map[int64][]Scope, error) {
	rows, err := s.db.Query(ctx, `
		SELECT s.person_id, coalesce(s.machine_id, 0), coalesce(m.host_name, ''), coalesce(s.cluster_id, 0), coalesce(c.name, ''),
		       coalesce(s.kubernetes_cluster_id, 0), coalesce(k.name, ''), s.level, s.given_at
		FROM accounts.scopes s
		LEFT JOIN live.machines m ON m.id = s.machine_id
		LEFT JOIN live.clusters c ON c.id = s.cluster_id
		LEFT JOIN live.kubernetes_clusters k ON k.id = s.kubernetes_cluster_id
		ORDER BY s.machine_id IS NOT NULL, s.cluster_id IS NULL, c.name, k.name, c.id, k.id, m.host_name, m.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := map[int64][]Scope{}
	for rows.Next() {
		var person int64
		var sc Scope
		if err := rows.Scan(&person, &sc.Machine, &sc.HostName, &sc.Cluster, &sc.ClusterName, &sc.Kubernetes, &sc.KubernetesName, &sc.Level, &sc.GivenAt); err != nil {
			return nil, err
		}
		all[person] = append(all[person], sc)
	}
	return all, rows.Err()
}

// machineTarget names a machine for the engine's locks, as the machines
// package does.
func machineTarget(id int64) string {
	return fmt.Sprintf("machine:%d", id)
}

// clusterTarget names a cluster for the engine's locks, as the machines
// package does.
func clusterTarget(id int64) string {
	return fmt.Sprintf("cluster:%d", id)
}

// kubernetesTarget names a Kubernetes cluster for the engine's locks, as
// the machines package does.
func kubernetesTarget(id int64) string {
	return fmt.Sprintf("kubernetes:%d", id)
}

// targetKubernetes returns the Kubernetes clusters among a change's
// targets, which a whole scope on them covers.
func targetKubernetes(targets []string) []int64 {
	return targetIDs(targets, "kubernetes:")
}

// targetKubernetesWorkloads returns the Kubernetes clusters among a
// change's targets whose workloads alone it acts on, as restarting one
// does: a scope on the cluster at any level covers them.
func targetKubernetesWorkloads(targets []string) []int64 {
	return targetIDs(targets, "kubernetes-workloads:")
}

// targetMachines returns the machines among a change's targets.
func targetMachines(targets []string) []int64 {
	return targetIDs(targets, "machine:")
}

// targetClusters returns the clusters among a change's targets.
func targetClusters(targets []string) []int64 {
	return targetIDs(targets, "cluster:")
}

// targetWorkloads returns the machines among a change's targets whose
// workloads alone it acts on, as restarting a system service does: a scope
// on the machine at any level covers them.
func targetWorkloads(targets []string) []int64 {
	return targetIDs(targets, "workloads:")
}

func targetIDs(targets []string, prefix string) []int64 {
	var ids []int64
	for _, t := range targets {
		if rest, ok := strings.CutPrefix(t, prefix); ok {
			if id, err := strconv.ParseInt(rest, 10, 64); err == nil {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// reach is what scopes say about one machine or cluster a change reaches.
type reach struct {
	id          int64
	hostName    string
	covered     bool // By the person asked about: a whole scope covers it.
	everyChange bool // The machine asks approval for every change.
	orphan      bool // No active admin's scopes cover it.
}

// reaches reads what scopes say about the machines and clusters among
// targets, for person. A machine is covered by a whole scope on it, or on
// the cluster it is a member or a guest of, or by its cluster's guests scope
// for a guest, as accounts.coverage reads them; its workloads, by any of its
// scopes, whatever the level.
func (s *Service) reaches(ctx context.Context, person int64, targets []string) ([]reach, error) {
	ids, clusters, workloads := targetMachines(targets), targetClusters(targets), targetWorkloads(targets)
	kubernetes, kubernetesWorkloads := targetKubernetes(targets), targetKubernetesWorkloads(targets)
	if len(ids) == 0 && len(clusters) == 0 && len(workloads) == 0 && len(kubernetes) == 0 && len(kubernetesWorkloads) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT m.id, m.host_name, m.approval_for_every_change,
		       EXISTS (SELECT FROM accounts.coverage v WHERE v.machine_id = m.id AND v.person_id = $2 AND v.level = 'whole'),
		       NOT EXISTS (SELECT FROM accounts.coverage v JOIN accounts.accounts a ON a.person_id = v.person_id
		                   WHERE v.machine_id = m.id AND v.level = 'whole' AND a.role = 'admin'
		                     AND a.disabled_at IS NULL AND a.password_hash IS NOT NULL)
		FROM live.machines m WHERE m.id = ANY($1)
		UNION ALL
		SELECT m.id, m.host_name, m.approval_for_every_change,
		       EXISTS (SELECT FROM accounts.coverage v WHERE v.machine_id = m.id AND v.person_id = $2),
		       NOT EXISTS (SELECT FROM accounts.coverage v JOIN accounts.accounts a ON a.person_id = v.person_id
		                   WHERE v.machine_id = m.id AND a.role = 'admin'
		                     AND a.disabled_at IS NULL AND a.password_hash IS NOT NULL)
		FROM live.machines m WHERE m.id = ANY($4)
		UNION ALL
		SELECT c.id, 'the cluster ' || c.name, false,
		       EXISTS (SELECT FROM accounts.scopes s WHERE s.cluster_id = c.id AND s.person_id = $2 AND s.level = 'whole'),
		       NOT EXISTS (SELECT FROM accounts.scopes s JOIN accounts.accounts a ON a.person_id = s.person_id
		                   WHERE s.cluster_id = c.id AND s.level = 'whole' AND a.role = 'admin'
		                     AND a.disabled_at IS NULL AND a.password_hash IS NOT NULL)
		FROM live.clusters c WHERE c.id = ANY($3)
		UNION ALL
		SELECT k.id, 'the Kubernetes cluster ' || k.name, false,
		       EXISTS (SELECT FROM accounts.scopes s WHERE s.kubernetes_cluster_id = k.id AND s.person_id = $2
		                 AND (s.level = 'whole' OR k.id = ANY($6))),
		       NOT EXISTS (SELECT FROM accounts.scopes s JOIN accounts.accounts a ON a.person_id = s.person_id
		                   WHERE s.kubernetes_cluster_id = k.id AND (s.level = 'whole' OR k.id = ANY($6)) AND a.role = 'admin'
		                     AND a.disabled_at IS NULL AND a.password_hash IS NOT NULL)
		FROM live.kubernetes_clusters k WHERE k.id = ANY($5) OR k.id = ANY($6)
		ORDER BY 2, 1`, ids, person, clusters, workloads, kubernetes, kubernetesWorkloads)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (reach, error) {
		var r reach
		err := row.Scan(&r.id, &r.hostName, &r.everyChange, &r.covered, &r.orphan)
		return r, err
	})
}

// ScopeReasons says why a change on targets needs approval beyond its
// effects: it reaches outside its requester's scopes, or onto a machine that
// asks approval for every change.
func (s *Service) ScopeReasons(ctx context.Context, requester int64, targets []string) ([]string, error) {
	reached, err := s.reaches(ctx, requester, targets)
	if err != nil {
		return nil, err
	}
	var outside, every []string
	for _, r := range reached {
		if !r.covered {
			outside = append(outside, r.hostName)
		}
		if r.everyChange {
			every = append(every, r.hostName)
		}
	}
	var reasons []string
	if len(outside) > 0 {
		reasons = append(reasons, "it reaches outside its requester's scopes: "+strings.Join(outside, ", "))
	}
	for _, name := range every {
		reasons = append(reasons, name+" needs approval for every change")
	}
	return reasons, nil
}

// MayApprove reports whether person may approve a change on targets: an
// active admin whose scopes cover every machine it reaches. A machine no
// active admin covers may be approved by any, so it never becomes one no
// one can change.
func (s *Service) MayApprove(ctx context.Context, person int64, targets []string) (bool, error) {
	admin, err := s.IsActiveAdmin(ctx, person)
	if err != nil || !admin {
		return false, err
	}
	reached, err := s.reaches(ctx, person, targets)
	if err != nil {
		return false, err
	}
	for _, r := range reached {
		if !r.covered && !r.orphan {
			return false, nil
		}
	}
	return true, nil
}

// MayDecide reports whether person may decide about a machine without a
// change, as confirming its identity: they hold the whole scope on it, or
// may approve changes reaching it.
func (s *Service) MayDecide(ctx context.Context, person, machine int64) (bool, error) {
	targets := []string{fmt.Sprintf("machine:%d", machine)}
	reached, err := s.reaches(ctx, person, targets)
	if err != nil {
		return false, err
	}
	if len(reached) == 1 && reached[0].covered {
		return true, nil
	}
	return s.MayApprove(ctx, person, targets)
}

// GiveScopeParameters give a person a scope on a machine, a cluster or a
// Kubernetes cluster, and name the level they had there, if any, which
// undoing gives back.
type GiveScopeParameters struct {
	Person     int64      `json:"person"`
	Machine    int64      `json:"machine,omitempty"`
	Cluster    int64      `json:"cluster,omitempty"`
	Kubernetes int64      `json:"kubernetes,omitempty"`
	Level      ScopeLevel `json:"level"`
	Previous   ScopeLevel `json:"previous,omitempty"`
}

// RemoveScopeParameters remove a person's scope on a machine, a cluster or a
// Kubernetes cluster, and name its level, which undoing gives back.
type RemoveScopeParameters struct {
	Person     int64      `json:"person"`
	Machine    int64      `json:"machine,omitempty"`
	Cluster    int64      `json:"cluster,omitempty"`
	Kubernetes int64      `json:"kubernetes,omitempty"`
	Previous   ScopeLevel `json:"previous"`
}

// scopeOn names what a scope is on: a machine, a cluster or a Kubernetes
// cluster.
type scopeOn struct {
	machine, cluster, kubernetes int64
}

func (o scopeOn) where() (string, int64) {
	switch {
	case o.cluster != 0:
		return "cluster_id", o.cluster
	case o.kubernetes != 0:
		return "kubernetes_cluster_id", o.kubernetes
	}
	return "machine_id", o.machine
}

// currentLevel returns person's level on a machine or a cluster, or
// nothing.
func (s *Service) currentLevel(ctx context.Context, person int64, on scopeOn) (ScopeLevel, error) {
	column, id := on.where()
	var level ScopeLevel
	err := s.db.QueryRow(ctx, "SELECT level FROM accounts.scopes WHERE person_id = $1 AND "+column+" = $2", person, id).Scan(&level)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return level, err
}

// GiveScopeParametersFor gives person a scope at level on machine.
func (s *Service) GiveScopeParametersFor(ctx context.Context, person, machine int64, level ScopeLevel) (GiveScopeParameters, error) {
	previous, err := s.currentLevel(ctx, person, scopeOn{machine: machine})
	return GiveScopeParameters{Person: person, Machine: machine, Level: level, Previous: previous}, err
}

// RemoveScopeParametersFor removes person's scope on machine.
func (s *Service) RemoveScopeParametersFor(ctx context.Context, person, machine int64) (RemoveScopeParameters, error) {
	previous, err := s.currentLevel(ctx, person, scopeOn{machine: machine})
	if err == nil && previous == "" {
		err = errors.New("the person holds no scope on that machine")
	}
	return RemoveScopeParameters{Person: person, Machine: machine, Previous: previous}, err
}

// GiveClusterScopeParametersFor gives person a scope at level on cluster.
func (s *Service) GiveClusterScopeParametersFor(ctx context.Context, person, cluster int64, level ScopeLevel) (GiveScopeParameters, error) {
	previous, err := s.currentLevel(ctx, person, scopeOn{cluster: cluster})
	return GiveScopeParameters{Person: person, Cluster: cluster, Level: level, Previous: previous}, err
}

// GiveKubernetesScopeParametersFor gives person a scope at level on a
// Kubernetes cluster.
func (s *Service) GiveKubernetesScopeParametersFor(ctx context.Context, person, cluster int64, level ScopeLevel) (GiveScopeParameters, error) {
	previous, err := s.currentLevel(ctx, person, scopeOn{kubernetes: cluster})
	return GiveScopeParameters{Person: person, Kubernetes: cluster, Level: level, Previous: previous}, err
}

// RemoveKubernetesScopeParametersFor removes person's scope on a Kubernetes
// cluster.
func (s *Service) RemoveKubernetesScopeParametersFor(ctx context.Context, person, cluster int64) (RemoveScopeParameters, error) {
	previous, err := s.currentLevel(ctx, person, scopeOn{kubernetes: cluster})
	if err == nil && previous == "" {
		err = errors.New("the person holds no scope on that Kubernetes cluster")
	}
	return RemoveScopeParameters{Person: person, Kubernetes: cluster, Previous: previous}, err
}

// RemoveClusterScopeParametersFor removes person's scope on cluster.
func (s *Service) RemoveClusterScopeParametersFor(ctx context.Context, person, cluster int64) (RemoveScopeParameters, error) {
	previous, err := s.currentLevel(ctx, person, scopeOn{cluster: cluster})
	if err == nil && previous == "" {
		err = errors.New("the person holds no scope on that cluster")
	}
	return RemoveScopeParameters{Person: person, Cluster: cluster, Previous: previous}, err
}

func (s *Service) machineName(ctx context.Context, id int64) (string, error) {
	var name string
	err := s.db.QueryRow(ctx, "SELECT host_name FROM live.machines WHERE id = $1", id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("no machine %d", id)
	}
	return name, err
}

// scopeName is what a scope's steps call what it is on.
func (s *Service) scopeName(ctx context.Context, on scopeOn) (string, error) {
	if on.kubernetes != 0 {
		var name string
		err := s.db.QueryRow(ctx, "SELECT name FROM live.kubernetes_clusters WHERE id = $1", on.kubernetes).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("no Kubernetes cluster %d", on.kubernetes)
		}
		return "the Kubernetes cluster " + name, err
	}
	if on.cluster == 0 {
		return s.machineName(ctx, on.machine)
	}
	var name string
	err := s.db.QueryRow(ctx, "SELECT name FROM live.clusters WHERE id = $1", on.cluster).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("no cluster %d", on.cluster)
	}
	return "the cluster " + name, err
}

// scopeTarget returns what a scope is on from parameters, which name a
// machine, a cluster or a Kubernetes cluster.
func scopeTarget(machine, cluster, kubernetes int64) (scopeOn, error) {
	named := 0
	for _, id := range []int64{machine, cluster, kubernetes} {
		if id != 0 {
			named++
		}
	}
	if named != 1 {
		return scopeOn{}, errors.New("a scope is on a machine, a cluster or a Kubernetes cluster")
	}
	return scopeOn{machine: machine, cluster: cluster, kubernetes: kubernetes}, nil
}

func (s *Service) giveScopeAction(raw json.RawMessage) (changes.Action, error) {
	var p GiveScopeParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if !p.Level.valid() {
		return nil, fmt.Errorf("the level is %s, %s or %s", Whole, Guests, Workloads)
	}
	on, err := scopeTarget(p.Machine, p.Cluster, p.Kubernetes)
	if err != nil {
		return nil, err
	}
	return s.newScopeChange(p.Person, on, p.Level, p.Previous)
}

func (s *Service) removeScopeAction(raw json.RawMessage) (changes.Action, error) {
	var p RemoveScopeParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	on, err := scopeTarget(p.Machine, p.Cluster, p.Kubernetes)
	if err != nil {
		return nil, err
	}
	return s.newScopeChange(p.Person, on, "", p.Previous)
}

// scopeChange gives a scope, or removes one when level is empty.
type scopeChange struct {
	s        *Service
	person   Person
	on       scopeOn
	hostName string // What the scope is on, as its steps call it.
	level    ScopeLevel
	previous ScopeLevel
}

func (s *Service) newScopeChange(person int64, on scopeOn, level, previous ScopeLevel) (changes.Action, error) {
	p, err := s.Person(context.Background(), person)
	if err != nil {
		return nil, err
	}
	name, err := s.scopeName(context.Background(), on)
	if err != nil {
		return nil, err
	}
	return &scopeChange{s: s, person: p, on: on, hostName: name, level: level, previous: previous}, nil
}

func (a *scopeChange) Targets() []string {
	if a.on.kubernetes != 0 {
		return []string{accountTarget(a.person.ID), kubernetesTarget(a.on.kubernetes)}
	}
	if a.on.cluster != 0 {
		return []string{accountTarget(a.person.ID), clusterTarget(a.on.cluster)}
	}
	return []string{accountTarget(a.person.ID), machineTarget(a.on.machine)}
}

// Access: a change to scopes.
func (a *scopeChange) Access() bool { return true }

func (a *scopeChange) Steps(ctx context.Context) ([]changes.Step, error) {
	if a.level == a.previous {
		return nil, fmt.Errorf("%s holds that scope on %s already", a.person.Name, a.hostName)
	}
	steps := []changes.Step{&scopeStep{a: a}}
	// A person has an account on the machines their whole or guests scopes
	// cover: one comes with the scope, and goes, locked, with it, unless
	// another of their scopes covers the machine.
	gained, lost, err := a.accountChanges(ctx)
	if err != nil {
		return nil, err
	}
	more, err := a.s.accountSteps(ctx, a.person, true, nil, gained)
	if err != nil {
		return nil, err
	}
	steps = append(steps, more...)
	more, err = a.s.accountSteps(ctx, a.person, false, nil, lost)
	return append(steps, more...), err
}

// accountChanges returns the machines where the person gains an account
// with the change, and those where they lose it.
func (a *scopeChange) accountChanges(ctx context.Context) ([]int64, []int64, error) {
	before, err := a.s.accountCovered(ctx, a.on, a.previous)
	if err != nil {
		return nil, nil, err
	}
	after, err := a.s.accountCovered(ctx, a.on, a.level)
	if err != nil {
		return nil, nil, err
	}
	others, err := a.s.otherAccountCovered(ctx, a.person.ID, a.on)
	if err != nil {
		return nil, nil, err
	}
	var gained, lost []int64
	for _, id := range after {
		if !slices.Contains(before, id) && !slices.Contains(others, id) {
			gained = append(gained, id)
		}
	}
	for _, id := range before {
		if !slices.Contains(after, id) && !slices.Contains(others, id) {
			lost = append(lost, id)
		}
	}
	return gained, lost, nil
}

// accountCovered lists the machines where a scope at level gives an
// account: the machine itself; or a cluster's members and guests for its
// whole scope, and its guests for its guests scope.
func (s *Service) accountCovered(ctx context.Context, on scopeOn, level ScopeLevel) ([]int64, error) {
	switch {
	case !hasAccount(level) || on.kubernetes != 0:
		// A Kubernetes cluster gives no account on any machine.
		return nil, nil
	case on.cluster == 0:
		return []int64{on.machine}, nil
	}
	return s.machineIDs(ctx, `
		SELECT id FROM live.machines
		WHERE cluster_id = $1 AND gone_at IS NULL AND (guest_id IS NOT NULL OR $2 = 'whole') ORDER BY id`, on.cluster, level)
}

// otherAccountCovered lists the machines where the person's scopes other
// than the one on on give an account.
func (s *Service) otherAccountCovered(ctx context.Context, person int64, on scopeOn) ([]int64, error) {
	var machine, cluster *int64
	if on.cluster != 0 {
		cluster = &on.cluster
	} else {
		machine = &on.machine
	}
	return s.machineIDs(ctx, `
		SELECT machine_id FROM accounts.scopes
		WHERE person_id = $1 AND machine_id IS NOT NULL AND machine_id IS DISTINCT FROM $2 AND level IN ('whole', 'guests')
		UNION
		SELECT m.id FROM accounts.scopes s JOIN live.machines m ON m.cluster_id = s.cluster_id AND m.gone_at IS NULL
		WHERE s.person_id = $1 AND s.cluster_id IS DISTINCT FROM $3
		  AND (s.level = 'whole' OR s.level = 'guests' AND m.guest_id IS NOT NULL)
		ORDER BY 1`, person, machine, cluster)
}

// hasAccount reports whether a scope at level gives an account on the
// machine.
func hasAccount(level ScopeLevel) bool {
	return level == Whole || level == Guests
}

// Undo gives back the scope as it was.
func (a *scopeChange) Undo() (string, any) {
	if a.previous == "" {
		return RemoveScopeKind, RemoveScopeParameters{Person: a.person.ID, Machine: a.on.machine, Cluster: a.on.cluster, Kubernetes: a.on.kubernetes, Previous: a.level}
	}
	return GiveScopeKind, GiveScopeParameters{Person: a.person.ID, Machine: a.on.machine, Cluster: a.on.cluster, Kubernetes: a.on.kubernetes,
		Level: a.previous, Previous: a.level}
}

type scopeStep struct{ a *scopeChange }

func (s *scopeStep) Name() string {
	a := s.a
	switch {
	case a.level == "":
		return fmt.Sprintf("Remove the %s scope of %s (%s) on %s", a.previous, names.Person(a.person.ID), names.User(a.person.ID), a.hostName)
	case a.previous == "":
		return fmt.Sprintf("Give %s (%s) the %s scope on %s", names.Person(a.person.ID), names.User(a.person.ID), a.level, a.hostName)
	}
	return fmt.Sprintf("Give %s (%s) the %s scope on %s, in place of the %s scope", names.Person(a.person.ID), names.User(a.person.ID), a.level, a.hostName, a.previous)
}

// Effects: the scope as it was is kept to give back.
func (s *scopeStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (s *scopeStep) Done(ctx context.Context) (bool, error) {
	level, err := s.a.s.currentLevel(ctx, s.a.person.ID, s.a.on)
	return level == s.a.level, err
}

func (s *scopeStep) Do(ctx context.Context) error {
	_, lost, err := s.a.accountChanges(ctx)
	if err != nil {
		return err
	}
	defer func() {
		for _, m := range lost {
			s.a.s.lost(s.a.person.ID, m)
		}
	}()
	column, id := s.a.on.where()
	if s.a.level == "" {
		_, err := s.a.s.db.Exec(ctx, "DELETE FROM accounts.scopes WHERE person_id = $1 AND "+column+" = $2", s.a.person.ID, id)
		return err
	}
	_, err = s.a.s.db.Exec(ctx, `
		INSERT INTO accounts.scopes (person_id, `+column+`, level, given_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (person_id, `+column+`) DO UPDATE SET level = EXCLUDED.level, given_at = EXCLUDED.given_at`,
		s.a.person.ID, id, s.a.level, s.a.s.now())
	return err
}

func (s *scopeStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the scope of %s on %s did not change", names.Person(s.a.person.ID), s.a.hostName)
	}
	return err
}

// SetEveryChangeParameters mark a machine as needing approval for every
// change, or unmark it.
type SetEveryChangeParameters struct {
	Machine  int64 `json:"machine"`
	Required bool  `json:"required"`
}

func (s *Service) setEveryChangeAction(raw json.RawMessage) (changes.Action, error) {
	var p SetEveryChangeParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	name, err := s.machineName(context.Background(), p.Machine)
	if err != nil {
		return nil, err
	}
	return &everyChange{s: s, p: p, hostName: name}, nil
}

type everyChange struct {
	s        *Service
	p        SetEveryChangeParameters
	hostName string
}

func (a *everyChange) Targets() []string { return []string{machineTarget(a.p.Machine)} }

// Access: it changes who may change the machine without a second look.
func (a *everyChange) Access() bool { return true }

func (a *everyChange) Steps(ctx context.Context) ([]changes.Step, error) {
	var current bool
	if err := a.s.db.QueryRow(ctx, "SELECT approval_for_every_change FROM live.machines WHERE id = $1", a.p.Machine).Scan(&current); err != nil {
		return nil, err
	}
	if current == a.p.Required {
		return nil, fmt.Errorf("%s is marked so already", a.hostName)
	}
	return []changes.Step{&everyChangeStep{a: a}}, nil
}

// Undo marks the machine as it was.
func (a *everyChange) Undo() (string, any) {
	return SetEveryChangeKind, SetEveryChangeParameters{Machine: a.p.Machine, Required: !a.p.Required}
}

type everyChangeStep struct{ a *everyChange }

func (s *everyChangeStep) Name() string {
	if s.a.p.Required {
		return fmt.Sprintf("Make every change on %s need approval", s.a.hostName)
	}
	return fmt.Sprintf("Let changes on %s that are not risky run without approval", s.a.hostName)
}

// Effects: the mark as it was is given back by undoing.
func (s *everyChangeStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (s *everyChangeStep) Done(ctx context.Context) (bool, error) {
	var current bool
	err := s.a.s.db.QueryRow(ctx, "SELECT approval_for_every_change FROM live.machines WHERE id = $1", s.a.p.Machine).Scan(&current)
	return current == s.a.p.Required, err
}

func (s *everyChangeStep) Do(ctx context.Context) error {
	_, err := s.a.s.db.Exec(ctx, "UPDATE live.machines SET approval_for_every_change = $2 WHERE id = $1", s.a.p.Machine, s.a.p.Required)
	return err
}

func (s *everyChangeStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s is not marked as asked", s.a.hostName)
	}
	return err
}
