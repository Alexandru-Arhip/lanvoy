package machines

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// LogLines is how many of a service's latest log lines a reading starts
// with, before the new ones, live.
const LogLines = 200

// ErrNoService means a machine's last read found no such service.
var ErrNoService = errors.New("no such service")

// logsScript follows a unit's log, as root: its latest lines, then each new
// one, until Lanvoy closes the script's input, which stops it. The unit's
// name holds none of the characters a shell treats specially, as unitName
// keeps it.
func logsScript(unit string, lines int) string {
	return fmt.Sprintf(`exec 3<&0
if [ "$(id -u)" -eq 0 ]; then as_root=; else as_root="sudo -n"; fi
$as_root journalctl -u '%s' -n %d -f -o short-iso --no-pager </dev/null 2>&1 &
reader=$!
(cat <&3 >/dev/null; kill "$reader" 2>/dev/null) >/dev/null 2>&1 &
exec 3<&-
wait "$reader"`, unit, lines)
}

// ServiceLogs follows the log of a service the machine's last read found,
// through Lanvoy's own account: its latest LogLines lines, then each new
// one, until the stream is closed.
func (s *Service) ServiceLogs(ctx context.Context, machine int64, unit string) (io.ReadCloser, error) {
	m, err := s.Machine(ctx, machine)
	if err != nil {
		return nil, err
	}
	if _, ok := m.Services.Unit(unit); !ok || !unitName.MatchString(unit) {
		return nil, fmt.Errorf("%w: %s has no service %s among those Lanvoy read last", ErrNoService, m.HostName, unit)
	}
	session, err := s.dialAsLanvoy(ctx, m)
	if err != nil {
		return nil, err
	}
	stream, err := session.Follow(ctx, logsScript(unit, LogLines))
	if err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("follow the log of %s: %w", unit, err)
	}
	return &logStream{ReadCloser: stream, session: session}, nil
}

// logStream is a log being followed, over a connection of its own.
type logStream struct {
	io.ReadCloser
	session sshconn.Machine
}

func (l *logStream) Close() error {
	err := l.ReadCloser.Close()
	_ = l.session.Close()
	return err
}
