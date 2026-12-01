//go:build lab

package access

import (
	"crypto/rand"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

// TestLabAClustersGuestsScopeLeavesItsMember connects and adopts lab-pve,
// connects it as a cluster of one, and gives Ada, an engineer, the guests
// scope on the cluster: a change on lab-pve's own system then needs approval
// when she asks for it, and none once she holds the cluster's whole scope.
func TestLabAClustersGuestsScopeLeavesItsMember(t *testing.T) {
	ctx := t.Context()
	labKey, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_ed25519"))
	if err != nil {
		t.Fatalf("read the lab's key; run make lab-up first: %v", err)
	}
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, _ := secrets.New(key)
	c := &clock{now: time.Now()}
	acc := New(db.Core, box)
	acc.now = c.Now
	mach := machines.New(db.Core, box, sshconn.Client{})
	mach.UseFlags(flags.New(db.Core))
	acc.UseMachines(mach)
	kinds := mach.Kinds()
	maps.Copy(kinds, acc.Kinds())
	engine := changes.New(db.Core, acc, kinds)
	admin, err := acc.StartFirstAdmin(ctx, testName, testUsername, testPassword)
	if err != nil {
		t.Fatalf("start the first admin: %v", err)
	}
	if err := acc.FinishFirstAdmin(ctx, admin, totp.Code(admin.secret, totp.Step(c.Now()))); err != nil {
		t.Fatalf("finish the first admin: %v", err)
	}
	p := &people{fixture: &fixture{db: db, svc: acc, clock: c, dataKey: key}, engine: engine, secret: admin.secret}
	if err := db.Core.QueryRow(ctx, "SELECT person_id FROM accounts.accounts WHERE username = $1", testUsername).Scan(&p.grace); err != nil {
		t.Fatalf("find Grace: %v", err)
	}

	emergency, _ := newKey(t, "lab-emergency")
	p.run(t, machines.EmergencyKeysKind, machines.EmergencyKeysParameters{Keys: []string{emergency}})
	handle, err := mach.GiveCredentials(ctx, machines.Credentials{Username: "debian", PrivateKey: labKey})
	if err != nil {
		t.Fatal(err)
	}
	const address = "192.168.150.14"
	p.run(t, machines.ConnectKind, machines.ConnectParameters{Address: address, Credentials: handle, RequestedBy: p.grace})
	var pve machines.Machine
	all, _ := mach.Machines(ctx)
	for _, m := range all {
		if m.Address == address {
			pve = m
		}
	}
	p.run(t, machines.AdoptKind, machines.MachineParameters{Machine: pve.ID})
	p.run(t, machines.ConnectClusterKind, machines.ConnectClusterParameters{Address: address, RequestedBy: p.grace})
	clusters, err := mach.Clusters(ctx)
	if err != nil || len(clusters) != 1 {
		t.Fatalf("clusters: %+v %v", clusters, err)
	}
	cluster := clusters[0].ID

	ada := p.create(t, "Ada Example", "ada", Engineer)
	params, err := acc.GiveClusterScopeParametersFor(ctx, ada.ID, cluster, Guests)
	if err != nil {
		t.Fatal(err)
	}
	p.run(t, GiveScopeKind, params)
	timeZone := machines.TimeZoneParameters{Machine: pve.ID, From: pve.TimeZone, To: "Europe/Bucharest"}
	preview, err := engine.Preview(ctx, ada.ID, machines.TimeZoneKind, timeZone)
	if err != nil {
		t.Fatalf("preview a time zone on lab-pve as Ada: %v", err)
	}
	t.Logf("with the cluster's guests scope: %q", preview.ApprovalReasons)
	if !slices.Contains(preview.ApprovalReasons, "it reaches outside its requester's scopes: lab-pve") {
		t.Errorf("Ada's change on lab-pve, with the cluster's guests scope: %q", preview.ApprovalReasons)
	}
	params, err = acc.GiveClusterScopeParametersFor(ctx, ada.ID, cluster, Whole)
	if err != nil {
		t.Fatal(err)
	}
	p.run(t, GiveScopeKind, params)
	preview, err = engine.Preview(ctx, ada.ID, machines.TimeZoneKind, timeZone)
	if err != nil {
		t.Fatalf("preview again: %v", err)
	}
	t.Logf("with the cluster's whole scope: %q", preview.ApprovalReasons)
	if len(preview.ApprovalReasons) != 0 {
		t.Errorf("Ada's change on lab-pve, with the cluster's whole scope: %q", preview.ApprovalReasons)
	}
}
