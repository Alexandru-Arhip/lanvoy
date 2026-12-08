package machines

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// ErrNoContainer means a machine's last read found no such container.
var ErrNoContainer = errors.New("no such container")

// The workloads whose logs a person reads: a system service, or a container.
const (
	WorkloadService   = "service"
	WorkloadContainer = "container"
)

// Workload names what a reading of logs follows: a system service by its
// unit, or a container by its name.
type Workload struct {
	Kind string
	Name string
}

// String names the workload as people do.
func (w Workload) String() string {
	if w.Kind == WorkloadContainer {
		return "the container " + w.Name
	}
	return w.Name
}

// Find returns an error unless the machine's last read found the workload.
func (w Workload) Find(m Machine) error {
	switch w.Kind {
	case WorkloadService:
		if _, ok := m.Services.Unit(w.Name); !ok || !unitName.MatchString(w.Name) {
			return fmt.Errorf("%w: %s has no service %s among those Lanvoy read last", ErrNoService, m.HostName, w.Name)
		}
	case WorkloadContainer:
		if _, ok := m.Docker.Container(w.Name); !ok || !containerName.MatchString(w.Name) {
			return fmt.Errorf("%w: %s has no container %s among those Lanvoy read last", ErrNoContainer, m.HostName, w.Name)
		}
	default:
		return fmt.Errorf("no workload of the kind %q", w.Kind)
	}
	return nil
}

// containerLogsLine closes a container's logs once the container stopped,
// since docker logs ends with it.
const containerLogsLine = "--- The container stopped; its logs end here."

// containerLogsScript follows a container's logs, as root: its latest lines,
// then each new one, with when Docker received each, until the container
// stops or Lanvoy closes the script's input, which stops it. The name holds
// none of the characters a shell treats specially, as containerName keeps
// it.
func containerLogsScript(name string, lines int) string {
	return fmt.Sprintf(`exec 3<&0
if [ "$(id -u)" -eq 0 ]; then as_root=; else as_root="sudo -n"; fi
$as_root docker logs -n %d -f --timestamps '%s' </dev/null 2>&1 &
reader=$!
(cat <&3 >/dev/null; kill "$reader" 2>/dev/null) >/dev/null 2>&1 &
exec 3<&-
wait "$reader"
echo '%s'`, lines, name, containerLogsLine)
}

// Logs follows the logs of a workload the machine's last read found,
// through Lanvoy's own account: its latest LogLines lines, then each new one,
// until the stream is closed.
func (s *Service) Logs(ctx context.Context, machine int64, w Workload) (io.ReadCloser, error) {
	if w.Kind == WorkloadService {
		return s.ServiceLogs(ctx, machine, w.Name)
	}
	m, err := s.Machine(ctx, machine)
	if err != nil {
		return nil, err
	}
	if err := w.Find(m); err != nil {
		return nil, err
	}
	session, err := s.dialAsLanvoy(ctx, m)
	if err != nil {
		return nil, err
	}
	stream, err := session.Follow(ctx, containerLogsScript(w.Name, LogLines))
	if err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("follow the logs of %s: %w", w, err)
	}
	return &logStream{ReadCloser: stream, session: session}, nil
}
