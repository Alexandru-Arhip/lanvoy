//go:build lab

// The lab tests prove the done condition on the real lab machines, through
// real SSH. They need make lab-up first; CI has no KVM, so it never runs them.

package machines

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

const labAddress = "192.168.150.11"

// labFixture connects to the real lab-1 with the lab's own key.
func labFixture(t *testing.T) (*Service, *changes.Engine, int64, Credentials) {
	t.Helper()
	labKey, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_ed25519"))
	if err != nil {
		t.Fatalf("read the lab's key; run make lab-up first: %v", err)
	}
	given := Credentials{Username: "debian", PrivateKey: labKey}
	probe, err := (sshconn.Client{}).Dial(t.Context(), labAddress, "debian", given.auth(), nil)
	if err != nil {
		t.Fatalf("reach lab-1 at %s; run make lab-up first: %v", labAddress, err)
	}
	_ = probe.Close()

	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, err := secrets.New(key)
	if err != nil {
		t.Fatalf("new box: %v", err)
	}
	var grace int64
	if err := db.Core.QueryRow(t.Context(),
		"INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id").Scan(&grace); err != nil {
		t.Fatalf("add Grace: %v", err)
	}
	svc := New(db.Core, box, sshconn.Client{})
	return svc, changes.New(db.Core, fakeApprovers{admin: grace}, svc.Kinds()), grace, given
}

func TestLabConnectAMachine(t *testing.T) {
	svc, engine, grace, given := labFixture(t)
	ctx := t.Context()

	handle, err := svc.GiveCredentials(ctx, given)
	if err != nil {
		t.Fatalf("give credentials: %v", err)
	}
	p, err := engine.Preview(ctx, grace, ConnectKind, ConnectParameters{Address: labAddress, Credentials: handle})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	for _, s := range p.Steps {
		t.Logf("preview: %d. %s", s.Position, s.Name)
	}
	if err := engine.Approve(ctx, p.ChangeID, grace, "123456", "connecting the lab"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	report, err := engine.Start(ctx, p.ChangeID, grace)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	for _, s := range report.Steps {
		t.Logf("report: %d. %s: %s %s", s.Position, s.Name, s.Result, s.Reason)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the change %s", report.State)
	}

	// The record names the machine by the system UUID the machine reports.
	m, err := svc.machineAt(ctx, labAddress)
	if err != nil {
		t.Fatalf("find the machine: %v", err)
	}
	debian, err := (sshconn.Client{}).Dial(ctx, labAddress, "debian", given.auth(), nil)
	if err != nil {
		t.Fatalf("sign in as debian: %v", err)
	}
	defer func() { _ = debian.Close() }()
	reported, err := debian.Run(ctx, "sudo cat /sys/class/dmi/id/product_uuid", nil)
	if err != nil {
		t.Fatalf("read the system UUID: %v", err)
	}
	if got := strings.ToLower(strings.TrimSpace(string(reported))); m.SystemUUID != got {
		t.Errorf("the record holds %s, the machine reports %s", m.SystemUUID, got)
	}
	t.Logf("machine %d: %s, %s %s, kernel %s, %s", m.ID, m.HostName, m.Distribution, m.Version, m.Kernel, m.TimeZone)

	// Lanvoy signs in with its own account, checking the recorded host key,
	// and has administrator rights.
	lanvoy, err := svc.dialAsLanvoy(ctx, m)
	if err != nil {
		t.Fatalf("sign in as Lanvoy: %v", err)
	}
	defer func() { _ = lanvoy.Close() }()
	if out, err := lanvoy.Run(ctx, "id -un && sudo -n true && echo sudo", nil); err != nil || string(out) != "lanvoy\nsudo\n" {
		t.Errorf("as Lanvoy: %q, %v; want lanvoy with sudo", out, err)
	}

	if _, kept, err := svc.credentials(ctx, handle); err != nil || kept {
		t.Errorf("the given credentials are kept: %t, %v; want them forgotten", kept, err)
	}
}
