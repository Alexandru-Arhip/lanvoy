package changes

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

// world is a pretend infrastructure: how each step behaves, and a log of
// the steps that acted.
type world struct {
	mu        sync.Mutex
	behaviors map[string]behavior
	extra     []string // Steps the action gains after its preview.
	log       []string
	acting    chan string // Receives each step's name as it acts.
}

// behavior is how a fake step behaves.
type behavior struct {
	alreadyDone bool
	doErr       error
	checkErr    error
	blocks      bool // Do waits until Lanvoy stops.
	panics      bool
	stops       []string
	undoable    bool
}

func newWorld() *world {
	return &world{behaviors: map[string]behavior{}, acting: make(chan string, 64)}
}

func (w *world) set(name string, b behavior) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.behaviors[name] = b
}

func (w *world) behavior(name string) behavior {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.behaviors[name]
}

func (w *world) addStep(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.extra = append(w.extra, name)
}

// acted returns the steps that acted, in order.
func (w *world) acted() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.log)
}

// fakeParameters name a fake action's targets and steps.
type fakeParameters struct {
	Targets []string `json:"targets"`
	Steps   []string `json:"steps"`
}

func (w *world) kind(raw json.RawMessage) (Action, error) {
	var p fakeParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &fakeAction{world: w, parameters: p}, nil
}

type fakeAction struct {
	world      *world
	parameters fakeParameters
}

func (a *fakeAction) Targets() []string {
	return a.parameters.Targets
}

func (a *fakeAction) Steps(context.Context) ([]Step, error) {
	a.world.mu.Lock()
	names := append(slices.Clone(a.parameters.Steps), a.world.extra...)
	a.world.mu.Unlock()
	steps := make([]Step, len(names))
	for i, name := range names {
		steps[i] = &fakeStep{world: a.world, name: name}
	}
	return steps, nil
}

type fakeStep struct {
	world *world
	name  string
}

func (s *fakeStep) Name() string {
	return s.name
}

func (s *fakeStep) Effects() Effects {
	b := s.world.behavior(s.name)
	return Effects{Stops: b.stops, Undoable: b.undoable}
}

func (s *fakeStep) Done(context.Context) (bool, error) {
	return s.world.behavior(s.name).alreadyDone, nil
}

func (s *fakeStep) Do(ctx context.Context) error {
	b := s.world.behavior(s.name)
	if b.panics {
		panic("the fake step broke")
	}
	s.world.mu.Lock()
	s.world.log = append(s.world.log, s.name)
	s.world.mu.Unlock()
	s.world.acting <- s.name
	if b.blocks {
		<-ctx.Done()
		return ctx.Err()
	}
	return b.doErr
}

func (s *fakeStep) Check(context.Context) error {
	return s.world.behavior(s.name).checkErr
}

type fixture struct {
	db     *recordtest.DB
	world  *world
	engine *Engine
	grace  int64
	ada    int64
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := recordtest.New(t)
	w := newWorld()
	f := &fixture{db: db, world: w, engine: New(db.Core, map[string]Kind{"fake": w.kind})}
	f.grace = f.addPerson(t, "Grace Example")
	f.ada = f.addPerson(t, "Ada Example")
	return f
}

func (f *fixture) addPerson(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := f.db.Core.QueryRow(t.Context(),
		"INSERT INTO accounts.people (name) VALUES ($1) RETURNING id", name).Scan(&id); err != nil {
		t.Fatalf("add %s: %v", name, err)
	}
	return id
}

// preview records a fake change that Grace asks for.
func (f *fixture) preview(t *testing.T, targets []string, steps ...string) Preview {
	t.Helper()
	p, err := f.engine.Preview(t.Context(), f.grace, "fake", fakeParameters{Targets: targets, Steps: steps})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	return p
}

// start runs a change that Grace starts, which must not fail to begin.
func (f *fixture) start(t *testing.T, ctx context.Context, changeID int64) Report {
	t.Helper()
	report, err := f.engine.Start(ctx, changeID, f.grace)
	if err != nil {
		t.Fatalf("start change %d: %v", changeID, err)
	}
	return report
}

func (f *fixture) locks(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.db.Superuser.QueryRow(t.Context(), "SELECT count(*) FROM engine.locks").Scan(&n); err != nil {
		t.Fatalf("count locks: %v", err)
	}
	return n
}

// stepResults lists each step's result, in order.
func stepResults(r Report) []Result {
	list := make([]Result, len(r.Steps))
	for i, s := range r.Steps {
		list[i] = s.Result
	}
	return list
}
