package updates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// WindowLength is how long the window stays open.
const WindowLength = 2 * time.Hour

// SetWindowKind is the change that sets the window: a plain change, since it
// changes no access and sends no data anywhere.
const SetWindowKind = "set-update-window"

// Window is when fixes install themselves: from StartHour, in UTC, for
// WindowLength, on the days Days names, Monday as bit 0.
type Window struct {
	Days      int `json:"days"`
	StartHour int `json:"startHour"`
}

var dayNames = []string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}

// Validate refuses a window that never opens.
func (w Window) Validate() error {
	switch {
	case w.Days < 1 || w.Days > 127:
		return errors.New("the window opens at least one day a week, so updates can be delayed but never stopped")
	case w.StartHour < 0 || w.StartHour > 23:
		return errors.New("the window opens at an hour from 0 to 23, in UTC")
	}
	return nil
}

// OpensOn reports whether the window opens on a weekday.
func (w Window) OpensOn(day time.Weekday) bool {
	// time.Weekday counts from Sunday; the window, from Monday.
	return w.Days&(1<<((int(day)+6)%7)) != 0
}

// Contains reports whether t falls within the window, which may run past
// midnight into the next day.
func (w Window) Contains(t time.Time) bool {
	t = t.UTC()
	for _, day := range []time.Time{t, t.Add(-24 * time.Hour)} {
		opens := time.Date(day.Year(), day.Month(), day.Day(), w.StartHour, 0, 0, 0, time.UTC)
		if w.OpensOn(day.Weekday()) && !t.Before(opens) && t.Before(opens.Add(WindowLength)) {
			return true
		}
	}
	return false
}

func (w Window) String() string {
	var days []string
	for i, name := range dayNames {
		if w.Days&(1<<i) != 0 {
			days = append(days, name)
		}
	}
	on := strings.Join(days, ", ")
	if w.Days == 127 {
		on = "every day"
	}
	return fmt.Sprintf("%s, from %02d:00 to %02d:00 UTC", on, w.StartHour, (w.StartHour+2)%24)
}

// Window returns the window.
func (s *Service) Window(ctx context.Context) (Window, error) {
	var w Window
	err := s.db.QueryRow(ctx, "SELECT days, start_hour FROM facts.update_window").Scan(&w.Days, &w.StartHour)
	return w, err
}

// SetWindowParameters name the window to set, and the one set when the
// change was asked for, which undoing it sets again.
type SetWindowParameters struct {
	Window   Window `json:"window"`
	Previous Window `json:"previous"`
}

// SetWindowParametersFor names w, in place of the window set now.
func (s *Service) SetWindowParametersFor(ctx context.Context, w Window) (SetWindowParameters, error) {
	if err := w.Validate(); err != nil {
		return SetWindowParameters{}, err
	}
	current, err := s.Window(ctx)
	return SetWindowParameters{Window: w, Previous: current}, err
}

// Kinds returns the actions this package adds to the change engine.
func (s *Service) Kinds() map[string]changes.Kind {
	return map[string]changes.Kind{SetWindowKind: s.setWindowAction}
}

func (s *Service) setWindowAction(raw json.RawMessage) (changes.Action, error) {
	var p SetWindowParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if err := p.Window.Validate(); err != nil {
		return nil, err
	}
	return &setWindow{s: s, p: p}, nil
}

type setWindow struct {
	s *Service
	p SetWindowParameters
}

func (a *setWindow) Targets() []string { return []string{"Lanvoy's update window"} }

// Access: the window changes no access.
func (a *setWindow) Access() bool { return false }

func (a *setWindow) Steps(context.Context) ([]changes.Step, error) {
	return []changes.Step{&setWindowStep{a: a}}, nil
}

// Undo sets the previous window again.
func (a *setWindow) Undo() (string, any) {
	return SetWindowKind, SetWindowParameters{Window: a.p.Previous, Previous: a.p.Window}
}

type setWindowStep struct{ a *setWindow }

func (s *setWindowStep) Name() string {
	return fmt.Sprintf("Install fixes %s, in place of %s", s.a.p.Window, s.a.p.Previous)
}

func (s *setWindowStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (s *setWindowStep) Done(ctx context.Context) (bool, error) {
	w, err := s.a.s.Window(ctx)
	return err == nil && w == s.a.p.Window, err
}

func (s *setWindowStep) Do(ctx context.Context) error {
	_, err := s.a.s.db.Exec(ctx, "UPDATE facts.update_window SET days = $1, start_hour = $2", s.a.p.Window.Days, s.a.p.Window.StartHour)
	return err
}

func (s *setWindowStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("the window set differs from the one given")
	}
	return err
}
