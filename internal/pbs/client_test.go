package pbs_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/pbs"
	"github.com/Alexandru-Arhip/lanvoy/internal/pbs/pbstest"
)

const lanvoyToken = "lanvoy@pam!lanvoy" //nolint:gosec // A token's ID, which names it; its secret is made at each run.

// newServer starts a pretend backup server where Lanvoy's own token is an
// administrator, and returns a client signed in with it.
func newServer(t *testing.T, state pbstest.State) (*pbstest.Server, *pbs.Client) {
	t.Helper()
	srv := pbstest.New(t, state)
	secret := srv.AddToken(lanvoyToken)
	srv.Grant("/", pbs.AdminRole, "lanvoy@pam")
	srv.Grant("/", pbs.AdminRole, lanvoyToken)
	c, err := pbs.New(srv.Address(), lanvoyToken, secret, strings.ToUpper(srv.Fingerprint()))
	if err != nil {
		t.Fatal(err)
	}
	c.SetTaskPoll(time.Millisecond)
	t.Cleanup(c.Close)
	return srv, c
}

func TestAClientTrustsOnlyTheCertificateItWasGiven(t *testing.T) {
	t.Parallel()
	srv, c := newServer(t, pbstest.State{})
	if v, err := c.Version(t.Context()); err != nil || v.Version != "4.2" {
		t.Fatalf("version: %+v, %v", v, err)
	}
	other := strings.Repeat("ab:", 31) + "ab"
	wrong, err := pbs.New(srv.Address(), lanvoyToken, "secret", other)
	if err != nil {
		t.Fatal(err)
	}
	defer wrong.Close()
	_, err = wrong.Version(t.Context())
	var cert *pbs.CertificateError
	if !errors.As(err, &cert) || cert.Shown != srv.Fingerprint() {
		t.Fatalf("a server showing another certificate: %v", err)
	}
	if _, err := pbs.New(srv.Address(), lanvoyToken, "secret", "not a fingerprint"); err == nil {
		t.Fatal("a fingerprint that is none was taken")
	}
}

func TestATokenTheServerDoesNotKeepIsRefused(t *testing.T) {
	t.Parallel()
	srv, _ := newServer(t, pbstest.State{})
	c, err := pbs.New(srv.Address(), lanvoyToken, "wrong", srv.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Version(t.Context()); !errors.Is(err, pbs.ErrUnauthorized) {
		t.Fatalf("a wrong secret: %v", err)
	}
}

func TestADatastoreItsVerificationAndABackupOnlyTokenAreCreated(t *testing.T) {
	t.Parallel()
	srv, c := newServer(t, pbstest.State{Folders: map[string]int64{"/mnt/datastore/office": 100 << 30}})
	ctx := t.Context()
	if err := c.CreateDatastore(ctx, "office", "/mnt/datastore/missing", "daily", ""); err == nil {
		t.Fatal("a datastore was created in a folder that does not exist")
	}
	if err := c.CreateDatastore(ctx, "office", "/mnt/datastore/office", "daily", "Lanvoy"); err != nil {
		t.Fatalf("create the datastore: %v", err)
	}
	stores, err := c.Datastores(ctx)
	if err != nil || len(stores) != 1 || stores[0] != (pbs.Datastore{Name: "office", Path: "/mnt/datastore/office", GCSchedule: "daily", Comment: "Lanvoy"}) {
		t.Fatalf("datastores: %+v, %v", stores, err)
	}
	usage, err := c.Usage(ctx)
	if err != nil || len(usage) != 1 || usage[0].Total != 100<<30 || usage[0].Available != 100<<30 {
		t.Fatalf("usage: %+v, %v", usage, err)
	}
	yes, days := true, 30
	if err := c.CreateVerifyJob(ctx, pbs.VerifyJob{ID: "office", Store: "office", Schedule: "daily", IgnoreVerified: &yes, OutdatedAfter: &days}); err != nil {
		t.Fatalf("create the verification job: %v", err)
	}
	jobs, err := c.VerifyJobs(ctx)
	if err != nil || len(jobs) != 1 || jobs[0].Schedule != "daily" || !*jobs[0].IgnoreVerified || *jobs[0].OutdatedAfter != 30 {
		t.Fatalf("verification jobs: %+v, %v", jobs, err)
	}

	if err := c.CreateUser(ctx, "lanvoy-office@pbs", "Lanvoy: backups of office"); err != nil {
		t.Fatal(err)
	}
	id, first, err := c.GenerateToken(ctx, "lanvoy-office@pbs", "backup", "Lanvoy")
	if err != nil || id != "lanvoy-office@pbs!backup" {
		t.Fatalf("generate the token: %s, %v", id, err)
	}
	for _, who := range []string{"lanvoy-office@pbs", id} {
		if err := c.Grant(ctx, "/datastore/office", pbs.BackupRole, who); err != nil {
			t.Fatal(err)
		}
	}
	if found, err := srv.Scan(id, first, srv.Fingerprint()); err != nil || len(found) != 1 || found[0] != "office" {
		t.Fatalf("the token's scan: %v, %v", found, err)
	}
	// A new token of the same name replaces the first, whose secret the
	// server no longer takes.
	_, second, err := c.GenerateToken(ctx, "lanvoy-office@pbs", "backup", "Lanvoy")
	if err != nil || second == first {
		t.Fatalf("replace the token: %v", err)
	}
	if _, err := srv.Scan(id, first, srv.Fingerprint()); err == nil {
		t.Fatal("the replaced token's secret still works")
	}
	if err := c.Grant(ctx, "/datastore/office", pbs.BackupRole, id); err != nil {
		t.Fatal(err)
	}
	acls, err := c.ACLs(ctx, "/datastore/office")
	if err != nil || len(acls) != 2 || acls[1] != (pbs.ACL{Path: "/datastore/office", AuthID: id, Role: pbs.BackupRole, Propagate: true}) {
		t.Fatalf("permissions: %+v, %v", acls, err)
	}
	backup, err := pbs.New(srv.Address(), id, second, srv.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(backup.Close)
	if seen, err := backup.Visible(ctx); err != nil || !slices.Equal(seen, []string{"office"}) {
		t.Fatalf("the datastores the token sees: %v, %v", seen, err)
	}
}

func TestATokenSeesADatastoreOnceTheServerAppliesItsPermission(t *testing.T) {
	t.Parallel()
	srv, c := newServer(t, pbstest.State{Datastores: []pbstest.Datastore{{Name: "office", Path: "/mnt/datastore/office"}}, ACLLag: 2})
	ctx := t.Context()
	srv.Grant("/datastore/office", pbs.BackupRole, "lanvoy-office@pbs")
	id := "lanvoy-office@pbs!check"
	backup, err := pbs.New(srv.Address(), id, srv.AddToken(id), srv.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(backup.Close)
	if err := c.Grant(ctx, "/datastore/office", pbs.BackupRole, id); err != nil {
		t.Fatal(err)
	}
	var seen [][]string
	for range 3 {
		stores, err := backup.Visible(ctx)
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, stores)
	}
	if !slices.EqualFunc(seen, [][]string{{}, {}, {"office"}}, slices.Equal) {
		t.Fatalf("the datastores the token saw, check by check: %q", seen)
	}
}

func TestAKeyIsNamedAsProxmoxBackupServerNamesIt(t *testing.T) {
	t.Parallel()
	// A key Lanvoy made, which proxmox-backup-client 4.2 loaded, naming it
	// so, and refused once its file named another fingerprint.
	raw, err := base64.StdEncoding.DecodeString("87mCfEhMHZYOdo3dzBo3801AuMlD/hfsNfjykSQx5lU=")
	if err != nil {
		t.Fatal(err)
	}
	got, err := pbs.KeyFingerprint(raw)
	if want := "09:1e:cf:ae:0f:0e:f9:84:70:03:22:7f:58:17:aa:61:19:0c:60:b5:44:79:bd:09:6b:2f:e8:1a:52:fe:74:72"; err != nil || got != want {
		t.Fatalf("fingerprint %s, %v; want %s", got, err, want)
	}
}

func TestANewKeyIsAKeyFileWithoutPassphraseThatNamesItself(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 10, 30, 0, 0, time.UTC)
	k, err := pbs.NewKey(now)
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal(k.JSON, &file); err != nil {
		t.Fatal(err)
	}
	if file["kdf"] != nil || file["created"] != "2026-12-06T10:30:00+00:00" || file["fingerprint"] != k.Fingerprint {
		t.Fatalf("the key file: %s", k.JSON)
	}
	read, err := pbs.ReadKey(k.JSON)
	if err != nil || read.Fingerprint != k.Fingerprint || !read.Created.Equal(now) {
		t.Fatalf("read back: %+v, %v", read, err)
	}
	other, _ := pbs.NewKey(now)
	if other.Fingerprint == k.Fingerprint {
		t.Fatal("two keys share a fingerprint")
	}
	forged := strings.Replace(string(k.JSON), k.Fingerprint, other.Fingerprint, 1)
	if _, err := pbs.ReadKey([]byte(forged)); err == nil {
		t.Fatal("a key file naming another key was read")
	}
}
