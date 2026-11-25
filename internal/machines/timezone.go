package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// TimeZoneKind sets a machine's time zone: the Time setting of
// design/features/operating-systems.md. It can be undone.
const TimeZoneKind = "set-time-zone"

// TimeZoneParameters name the machine, the time zone it has and the one it
// gets. Undoing swaps the two.
type TimeZoneParameters struct {
	Machine int64  `json:"machine"`
	From    string `json:"from"`
	To      string `json:"to"`
}

var zonePattern = regexp.MustCompile(`^[A-Za-z0-9_+-]+(/[A-Za-z0-9_+.-]+)*$`)

// zoneKnownScript succeeds when the machine knows the zone it reads from its
// input.
const zoneKnownScript = `read -r zone
timedatectl list-timezones | grep -qxF -- "$zone"`

// setZoneScript sets the zone it reads from its input, then writes it to disk.
const setZoneScript = `read -r zone
sudo -n timedatectl set-timezone "$zone"
sync`

// TimeZoneParameters returns the parameters that give a machine a time zone,
// from the one it has now.
func (s *Service) TimeZoneParameters(ctx context.Context, machineID int64, zone string) (TimeZoneParameters, error) {
	m, err := s.operable(ctx, machineID, true)
	if err != nil {
		return TimeZoneParameters{}, err
	}
	facts, err := s.readNow(ctx, m)
	if err != nil {
		return TimeZoneParameters{}, err
	}
	return TimeZoneParameters{Machine: machineID, From: facts.TimeZone, To: zone}, nil
}

func (s *Service) timeZoneAction(raw json.RawMessage) (changes.Action, error) {
	var p TimeZoneParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	for _, zone := range []string{p.From, p.To} {
		if !zonePattern.MatchString(zone) {
			return nil, fmt.Errorf("%q is not a time zone name", zone)
		}
	}
	if p.Machine == 0 {
		return nil, errors.New("setting a time zone needs a machine")
	}
	return &setTimeZone{s: s, p: p}, nil
}

type setTimeZone struct {
	s *Service
	p TimeZoneParameters
}

func (a *setTimeZone) Targets() []string {
	return []string{machineTarget(a.p.Machine)}
}

func (a *setTimeZone) Access() bool {
	return false
}

func (a *setTimeZone) Undo() (string, any) {
	return TimeZoneKind, TimeZoneParameters{Machine: a.p.Machine, From: a.p.To, To: a.p.From}
}

func (a *setTimeZone) Steps(ctx context.Context) ([]changes.Step, error) {
	m, err := a.s.operable(ctx, a.p.Machine, true)
	if err != nil {
		return nil, err
	}
	facts, err := a.s.readNow(ctx, m)
	if err != nil {
		return nil, err
	}
	if facts.TimeZone != a.p.From && facts.TimeZone != a.p.To {
		return nil, fmt.Errorf("the time zone of %s is now %s, not %s; preview the change again", m.HostName, facts.TimeZone, a.p.From)
	}
	if _, err := a.s.runAsLanvoy(ctx, m, zoneKnownScript, []byte(a.p.To+"\n")); err != nil {
		return nil, fmt.Errorf("%s does not know the time zone %s", m.HostName, a.p.To)
	}
	return []changes.Step{&zoneStep{s: a.s, m: m, p: a.p}}, nil
}

// zoneStep writes the time zone, applies it and reads it back.
type zoneStep struct {
	s *Service
	m Machine
	p TimeZoneParameters
}

func (s *zoneStep) Name() string {
	return fmt.Sprintf("Set the time zone of %s from %s to %s", s.m.HostName, s.p.From, s.p.To)
}

// Effects: the previous time zone can be set back, and nothing stops.
func (s *zoneStep) Effects() changes.Effects {
	return changes.Effects{Undoable: true}
}

func (s *zoneStep) Done(ctx context.Context) (bool, error) {
	facts, err := s.s.readNow(ctx, s.m)
	return err == nil && facts.TimeZone == s.p.To, err
}

func (s *zoneStep) Do(ctx context.Context) error {
	if _, err := s.s.runAsLanvoy(ctx, s.m, setZoneScript, []byte(s.p.To+"\n")); err != nil {
		return fmt.Errorf("set the time zone: %w", err)
	}
	return nil
}

// Check reads the zone back and records it, so the next observation finds
// what Lanvoy itself changed.
func (s *zoneStep) Check(ctx context.Context) error {
	facts, err := s.s.readNow(ctx, s.m)
	if err != nil {
		return err
	}
	if facts.TimeZone != s.p.To {
		return fmt.Errorf("the time zone reads %s, not %s", facts.TimeZone, s.p.To)
	}
	_, err = s.s.db.Exec(ctx, "UPDATE live.machines SET time_zone = $2, read_at = $3 WHERE id = $1",
		s.m.ID, facts.TimeZone, s.s.now())
	s.s.notify(s.m.ID)
	return err
}
