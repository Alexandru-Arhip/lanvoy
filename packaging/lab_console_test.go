//go:build lab

package packaging

import (
	"encoding/json"
	"os/exec"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/labtest"
)

// console runs Lanvoy's console on lab-2 over SSH, as systemd runs it on the
// machine's screen: as the lanvoy user, with the data key.
func (m *machine) console() *labtest.Console {
	m.t.Helper()
	cmd := exec.CommandContext(m.ctx(), "ssh", m.ssh("debian@"+lab2, "sudo systemd-run --pipe --wait --quiet --collect "+
		"--property=User=lanvoy --property=LoadCredentialEncrypted=data-key:/var/lib/lanvoy/data-key.cred lanvoy console")...)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		m.t.Fatalf("start the console: %v", err)
	}
	return labtest.NewConsole(m.t, out, in, "\n", func() error {
		_ = in.Close()
		return cmd.Wait()
	})
}

// withKey returns the body that gives a certificate with key.
func withKey(t *testing.T, c labtest.Certificate, key string) []byte {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"certificate": c.Chain, "key": key})
	return body
}
