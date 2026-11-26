package machines

import (
	"context"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// trustScript makes sshd trust Lanvoy's terminal certificates for the
// accounts it keeps, as root: the authority's public key, read from the
// input, and a drop-in naming it with one principals file per account,
// which the account script writes. Users without such a file sign in with
// their keys alone. It holds no single quote, since asRoot wraps it in them.
const trustScript = `set -eu
key=$(cat)
printf "%s\n" "$key" > /etc/ssh/lanvoy-user-ca.pub.new
chmod 644 /etc/ssh/lanvoy-user-ca.pub.new
mv /etc/ssh/lanvoy-user-ca.pub.new /etc/ssh/lanvoy-user-ca.pub
install -d -m 755 /etc/ssh/lanvoy-principals
printf "# Lanvoy terminal certificates, for the accounts Lanvoy keeps.\nTrustedUserCAKeys /etc/ssh/lanvoy-user-ca.pub\nAuthorizedPrincipalsFile /etc/ssh/lanvoy-principals/%%u\n" > /etc/ssh/sshd_config.d/50-lanvoy-terminal.conf.new
mv /etc/ssh/sshd_config.d/50-lanvoy-terminal.conf.new /etc/ssh/sshd_config.d/50-lanvoy-terminal.conf
/usr/sbin/sshd -t
systemctl try-reload-or-restart ssh.service 2>/dev/null || systemctl try-reload-or-restart sshd.service
sync`

// trustedScript prints the authority sshd trusts, if any.
const trustedScript = `cat /etc/ssh/lanvoy-user-ca.pub 2>/dev/null; grep -c TrustedUserCAKeys /etc/ssh/sshd_config.d/50-lanvoy-terminal.conf 2>/dev/null || true`

// UseTerminalAuthority has adopting a machine make it trust the terminal
// authority whose public key authority returns. Set it before the service is
// used; without it, adopting skips the step.
func (s *Service) UseTerminalAuthority(authority func(context.Context) (string, error)) {
	s.terminalAuthority = authority
}

// trustStep makes the machine trust Lanvoy's terminal certificates.
type trustStep struct {
	s   *Service
	m   Machine
	key string // The authority's public key, as authorized_keys holds it.
}

func (st *trustStep) Name() string {
	return fmt.Sprintf("Let %s trust Lanvoy's terminal certificates for the accounts it keeps", st.m.HostName)
}

func (st *trustStep) Effects() changes.Effects { return changes.Effects{} }

func (st *trustStep) Done(ctx context.Context) (bool, error) {
	out, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, trustedScript), nil)
	if err != nil {
		return false, nil
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return len(lines) == 2 && lines[0] == st.key && lines[1] == "1", nil
}

func (st *trustStep) Do(ctx context.Context) error {
	if _, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, trustScript), []byte(st.key)); err != nil {
		return fmt.Errorf("make %s trust the terminal certificates: %w", st.m.HostName, err)
	}
	return nil
}

func (st *trustStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s does not trust Lanvoy's terminal certificates", st.m.HostName)
	}
	return err
}

// trustSteps returns the step that makes m trust the terminal authority, or
// none without one.
func (s *Service) trustSteps(ctx context.Context, m Machine) ([]changes.Step, error) {
	if s.terminalAuthority == nil {
		return nil, nil
	}
	key, err := s.terminalAuthority(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the terminal authority: %w", err)
	}
	return []changes.Step{&trustStep{s: s, m: m, key: key}}, nil
}

// DialPerson signs in to machine as a person's account with auth, and
// refuses a machine whose host key changed since it was connected.
func (s *Service) DialPerson(ctx context.Context, machine int64, username string, auth sshconn.Auth) (sshconn.Machine, error) {
	m, err := s.Machine(ctx, machine)
	if err != nil {
		return nil, err
	}
	var hostKeyText string
	if err := s.db.QueryRow(ctx, "SELECT host_key FROM live.machine_access WHERE machine_id = $1", m.ID).Scan(&hostKeyText); err != nil {
		return nil, fmt.Errorf("read the host key of %s: %w", m.HostName, err)
	}
	hostKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(hostKeyText))
	if err != nil {
		return nil, fmt.Errorf("read the host key of %s: %w", m.HostName, err)
	}
	return s.dialer.Dial(ctx, m.Address, username, auth, hostKey)
}
