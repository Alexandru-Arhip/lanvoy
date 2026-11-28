package machines

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// AdoptKind is the change that brings a connected machine to Lanvoy's
// baseline, as design/concepts/model.md describes: it checks the requirement,
// adds the company's emergency keys, and rewrites nothing else.
const AdoptKind = "adopt-machine"

// MachineParameters name the machine a change acts on.
type MachineParameters struct {
	Machine int64 `json:"machine"`
}

// emergencyStateScript prints whether the emergency account may use sudo,
// then its keys; nothing when the account does not exist.
const emergencyStateScript = `home=$(getent passwd emergency | cut -d: -f6) || exit 0
if sudo -n test -s /etc/sudoers.d/emergency; then echo sudo; else echo nosudo; fi
sudo -n cat "$home/.ssh/authorized_keys" 2>/dev/null || true
`

func (s *Service) adoptAction(raw json.RawMessage) (changes.Action, error) {
	var p MachineParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Machine == 0 {
		return nil, errors.New("adopting needs a machine")
	}
	return &adopt{s: s, p: p}, nil
}

type adopt struct {
	s *Service
	p MachineParameters
}

func (a *adopt) Targets() []string {
	return []string{machineTarget(a.p.Machine)}
}

func (a *adopt) Access() bool {
	return false
}

func (a *adopt) Steps(ctx context.Context) ([]changes.Step, error) {
	m, err := a.s.operable(ctx, a.p.Machine, false)
	if err != nil {
		return nil, err
	}
	keys, err := a.s.EmergencyKeys(ctx)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, errors.New("the company's emergency keys must be registered before a machine is adopted")
	}
	facts, err := a.s.readNow(ctx, m)
	if err != nil {
		return nil, err
	}
	r, err := offeredIn(a.s.releases, facts, a.s.now())
	if err != nil {
		return nil, fmt.Errorf("%s cannot be adopted: %w", m.HostName, err)
	}
	steps := []changes.Step{&emergencyStep{s: a.s, m: m, keys: keys}}
	trust, err := a.s.trustSteps(ctx, m)
	if err != nil {
		return nil, err
	}
	steps = append(append(steps, trust...), &adoptedStep{s: a.s, m: m, release: r})
	// The people whose scopes cover the machine get their accounts on it,
	// now that Lanvoy operates its system.
	accounts, err := a.s.coveringAccounts(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	for _, account := range accounts {
		step, err := a.s.accountStep(ctx, account, m)
		if err != nil {
			return nil, err
		}
		if step != nil {
			steps = append(steps, step)
		}
	}
	return steps, nil
}

// emergencyStep puts the company's emergency keys in the emergency account,
// with administrator rights.
type emergencyStep struct {
	s    *Service
	m    Machine
	keys []string
}

func (s *emergencyStep) Name() string {
	keys := "emergency keys"
	if len(s.keys) == 1 {
		keys = "emergency key"
	}
	return fmt.Sprintf("Add the company's %d %s to the account %s, with administrator rights, on %s",
		len(s.keys), keys, EmergencyAccount, s.m.HostName)
}

func (s *emergencyStep) Effects() changes.Effects {
	return changes.Effects{}
}

// Done reports whether the account exists with sudo and exactly these keys.
func (s *emergencyStep) Done(ctx context.Context) (bool, error) {
	out, err := s.s.runAsLanvoy(ctx, s.m, emergencyStateScript, nil)
	if err != nil {
		return false, err
	}
	lines := bufio.NewScanner(bytes.NewReader(out))
	if !lines.Scan() || lines.Text() != "sudo" {
		return false, nil
	}
	var keys []string
	for lines.Scan() {
		if line := strings.TrimSpace(lines.Text()); line != "" {
			keys = append(keys, line)
		}
	}
	return sameKeys(keys, s.keys), nil
}

func (s *emergencyStep) Do(ctx context.Context) error {
	_, err := s.s.runAsLanvoy(ctx, s.m, asRoot(AccountName, emergencyAccountScript), []byte(strings.Join(s.keys, "\n")))
	if err != nil {
		return fmt.Errorf("create the emergency account: %w", err)
	}
	return nil
}

func (s *emergencyStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("the emergency account does not hold the company's keys with sudo")
	}
	return err
}

// adoptedStep records the machine as adopted.
type adoptedStep struct {
	s       *Service
	m       Machine
	release release
}

func (s *adoptedStep) Name() string {
	return fmt.Sprintf("Mark %s as adopted: it runs %s, which the catalog offers", s.m.HostName, s.release.name)
}

func (s *adoptedStep) Effects() changes.Effects {
	return changes.Effects{}
}

func (s *adoptedStep) Done(ctx context.Context) (bool, error) {
	m, err := s.s.Machine(ctx, s.m.ID)
	return err == nil && m.State != Observed, err
}

func (s *adoptedStep) Do(ctx context.Context) error {
	_, err := s.s.db.Exec(ctx, "UPDATE live.machines SET state = $2 WHERE id = $1 AND state = $3", s.m.ID, Adopted, Observed)
	s.s.notify(s.m.ID)
	return err
}

func (s *adoptedStep) Check(ctx context.Context) error {
	done, err := s.Done(ctx)
	if err == nil && !done {
		err = errors.New("the machine is still only observed")
	}
	return err
}
