//go:build lab && install

package machines

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/install"
	"github.com/Alexandru-Arhip/lanvoy/internal/pbs"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// labBackups installs Proxmox Backup Server on lab-metal over Redfish,
// connects it as a backup server and attaches it to the cluster: a
// datastore on its system pool, verified daily, added as encrypted storage
// that every member uses. A member then backs up through the cluster's own
// account, encrypted with the cluster's key, and cannot forget what it
// backed up. The key's printable copy opens once. lab-metal is blank
// before and after.
func labBackups(t *testing.T, svc *Service, engine *changes.Engine, grace int64, c Cluster) {
	ctx := t.Context()
	if state := domain(t, "domstate", "lanvoy-lab-metal"); state != "shut off" {
		t.Fatalf("lab-metal is %s; make lab-up leaves it shut off", state)
	}
	// lab-metal runs with 2 GiB here, which a backup server holding no
	// backups needs, beside the three members; it gets its own definition
	// back after.
	original := domain(t, "dumpxml", "lanvoy-lab-metal")
	definition, smaller := filepath.Join(t.TempDir(), "lab-metal.xml"), filepath.Join(t.TempDir(), "lab-metal-2g.xml")
	if strings.Count(original, ">4194304<") != 2 {
		t.Fatalf("lab-metal does not have 4 GiB: %s", original)
	}
	if err := os.WriteFile(definition, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(smaller, []byte(strings.ReplaceAll(original, ">4194304<", ">2097152<")), 0o600); err != nil {
		t.Fatal(err)
	}
	labMetalBlank(t, smaller)
	t.Cleanup(func() { labMetalBlank(t, definition) })

	labConnectInterface(t, svc, engine, grace, labMetalInterface)
	mi, err := svc.interfaceAt(ctx, labMetalInterface, Redfish)
	if err != nil || mi == nil {
		t.Fatalf("lab-metal's interface: %v", err)
	}
	if err := svc.readHardware(ctx, mi.MachineID); err != nil {
		t.Fatal(err)
	}
	inspect, err := svc.InspectParametersFor(ctx, mi.MachineID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, report := labStep(t, svc, engine, grace, InspectKind, inspect); report.State != changes.Succeeded {
		t.Fatalf("inspecting lab-metal: %+v", report.Steps)
	}
	installing, err := svc.InstallParametersFor(ctx, mi.MachineID, grace, "proxmox-backup-server-4", "vda", "", "metal-pbs", 2, install.NoSubscription)
	if err != nil {
		t.Fatal(err)
	}
	if _, report := labStep(t, svc, engine, grace, InstallKind, installing); report.State != changes.Succeeded {
		t.Fatalf("installing Proxmox Backup Server: %+v", report.Steps)
	}
	server := mi.MachineID

	p, report := labStep(t, svc, engine, grace, ConnectBackupServerKind, ConnectBackupServerParameters{Machine: server, RequestedBy: grace})
	if !p.Access || report.State != changes.Succeeded {
		t.Fatalf("connecting the backup server: access %v, %+v", p.Access, report.Steps)
	}
	attach, err := svc.AttachBackupServerParametersFor(ctx, server, c.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if attach.Pool != "rpool" || attach.Datastore != "lab" || attach.Storage != "metal-pbs" || attach.Placement != "" {
		t.Fatalf("attaching: %+v", attach)
	}
	attach.RequestedBy = grace
	if _, report := labStep(t, svc, engine, grace, AttachBackupServerKind, attach); report.State != changes.Succeeded {
		t.Fatalf("attaching the backup server: %+v", report.Steps)
	}

	// On the backup server: the datastore on its dataset, collected and
	// verified daily, and the cluster's account, whose one token may back
	// up there alone.
	client, err := svc.backupClient(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	stores, err := client.Datastores(ctx)
	if err != nil || !slices.Contains(stores, pbs.Datastore{Name: "lab", Path: "/mnt/datastore/lab", GCSchedule: "daily", Comment: "Lanvoy: backups of the cluster lab"}) {
		t.Errorf("datastores: %+v %v", stores, err)
	}
	jobs, err := client.VerifyJobs(ctx)
	if err != nil || !slices.ContainsFunc(jobs, func(j pbs.VerifyJob) bool {
		return j.ID == "lab" && j.Store == "lab" && j.Schedule == "daily" && j.IgnoreVerified != nil && *j.IgnoreVerified &&
			j.OutdatedAfter != nil && *j.OutdatedAfter == 30
	}) {
		t.Errorf("verification jobs: %+v %v", jobs, err)
	}
	if tokens, err := client.Tokens(ctx, "lanvoy-lab@pbs"); err != nil || !slices.Equal(tokens, []string{"backup"}) {
		t.Errorf("the cluster's tokens: %v %v", tokens, err)
	}
	acls, err := client.ACLs(ctx, "/datastore/lab")
	if err != nil {
		t.Fatal(err)
	}
	var granted []string
	for _, a := range acls {
		granted = append(granted, a.AuthID+" "+a.Role)
	}
	slices.Sort(granted)
	if !slices.Equal(granted, []string{"lanvoy-lab@pbs DatastoreBackup", "lanvoy-lab@pbs!backup DatastoreBackup"}) {
		t.Errorf("permissions on the datastore: %q", granted)
	}
	b, err := svc.BackupServer(ctx, server)
	if err != nil || len(b.Attachments) != 1 || b.Attachments[0].AttachedAt.IsZero() {
		t.Fatalf("the attachment: %+v %v", b, err)
	}
	a := b.Attachments[0]

	// On the cluster: the storage every member uses, encrypted with the
	// key Lanvoy keeps.
	cluster, err := svc.clusterClient(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer cluster.Close()
	c, err = svc.Cluster(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range c.Status.Members {
		states, err := cluster.StorageStates(ctx, member.Name)
		if err != nil || !slices.ContainsFunc(states, func(s proxmox.StorageState) bool { return s.Name == "metal-pbs" && s.Active && s.Size > 0 }) {
			t.Errorf("%s's storage: %+v %v", member.Name, states, err)
		}
	}
	first, err := svc.Machine(ctx, c.Status.Members[0].Machine)
	if err != nil {
		t.Fatal(err)
	}
	keyFile, err := svc.runAsLanvoy(ctx, first, "sudo -n cat /etc/pve/priv/storage/metal-pbs.enc", nil)
	if err != nil {
		t.Fatalf("the storage's key: %v", err)
	}
	if k, err := pbs.ReadKey(keyFile); err != nil || k.Fingerprint != a.KeyFingerprint {
		t.Errorf("the storage's key is %+v, %v; Lanvoy keeps %s", k, err, a.KeyFingerprint)
	}
	labMemberBacksUp(t, svc, first, b.Fingerprint, svc.backupHost(t, server))

	// The datastore's space shows.
	if err := svc.observeBackupServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	if b, err = svc.BackupServer(ctx, server); err != nil || len(b.Datastores) != 1 || b.Datastores[0].Total == 0 || b.ReadError != "" {
		t.Errorf("the datastore's space: %+v %v", b, err)
	}
	t.Logf("datastores: %+v", b.Datastores)

	// The key's printable copy opens once, holding the cluster's key.
	if message := labFlag(t, svc, backupKeyFlag(a.ID)); !strings.Contains(message, "has not been opened") {
		t.Errorf("the key's flag: %q", message)
	}
	k, err := svc.OpenBackupKey(ctx, server, c.ID, grace)
	if err != nil {
		t.Fatal(err)
	}
	if read, err := pbs.ReadKey([]byte(k.Text)); err != nil || read.Fingerprint != a.KeyFingerprint || len(k.QR) == 0 {
		t.Errorf("the copy: %+v %v", read, err)
	}
	if _, err := svc.OpenBackupKey(ctx, server, c.ID, grace); !errors.Is(err, ErrKeyShown) {
		t.Errorf("the copy a second time: %v", err)
	}
	if message := labFlag(t, svc, backupKeyFlag(a.ID)); message != "" {
		t.Errorf("the key's flag once the copy is open: %q", message)
	}
}

// backupHost is where the members reach the backup server.
func (s *Service) backupHost(t *testing.T, server int64) string {
	t.Helper()
	m, err := s.Machine(t.Context(), server)
	if err != nil {
		t.Fatal(err)
	}
	host, _ := s.backupEndpoint(m)
	return host
}

// labMemberBacksUp backs up a folder of member to the cluster's datastore,
// as the member's own backups do: through the cluster's token, encrypted
// with the cluster's key, both as Proxmox VE keeps them for the storage.
// The backup is encrypted, and the token cannot forget it.
func labMemberBacksUp(t *testing.T, svc *Service, member Machine, fingerprint, host string) {
	t.Helper()
	ctx := t.Context()
	env := fmt.Sprintf(`set -eu
export PBS_PASSWORD="$(cat /etc/pve/priv/storage/metal-pbs.pw)"
export PBS_FINGERPRINT=%s
export PBS_REPOSITORY="lanvoy-lab@pbs!backup@%s:lab"
`, fingerprint, host)
	if out, err := svc.runAsLanvoy(ctx, member, "sudo -n sh -s", []byte(env+
		"proxmox-backup-client backup apt.pxar:/etc/apt --keyfile /etc/pve/priv/storage/metal-pbs.enc --backup-id lanvoy-lab-check 2>&1\n")); err != nil {
		t.Fatalf("back up from %s: %v: %s", member.HostName, err, out)
	}
	out, err := svc.runAsLanvoy(ctx, member, "sudo -n sh -s", []byte(env+"proxmox-backup-client snapshot list --output-format json\n"))
	if err != nil {
		t.Fatalf("list the backups: %v: %s", err, out)
	}
	var snapshots []struct {
		Type  string `json:"backup-type"`
		ID    string `json:"backup-id"`
		Time  int64  `json:"backup-time"`
		Files []struct {
			Name      string `json:"filename"`
			CryptMode string `json:"crypt-mode"`
		} `json:"files"`
	}
	if err := json.Unmarshal(out, &snapshots); err != nil || len(snapshots) != 1 {
		t.Fatalf("the backups: %v: %s", err, out)
	}
	s := snapshots[0]
	if !slices.ContainsFunc(s.Files, func(f struct {
		Name      string `json:"filename"`
		CryptMode string `json:"crypt-mode"`
	}) bool {
		return f.Name == "apt.pxar.didx" && f.CryptMode == "encrypt"
	}) {
		t.Errorf("the backup is not encrypted: %+v", s)
	}
	snapshot := fmt.Sprintf("%s/%s/%s", s.Type, s.ID, time.Unix(s.Time, 0).UTC().Format("2006-01-02T15:04:05Z"))
	out, err = svc.runAsLanvoy(ctx, member, "sudo -n sh -s", []byte(env+"proxmox-backup-client snapshot forget "+snapshot+" 2>&1\n"))
	if err == nil {
		t.Errorf("the cluster's token forgot %s: %s", snapshot, out)
	}
	t.Logf("forgetting %s through the cluster's token: %v: %s", snapshot, err, strings.TrimSpace(string(out)))
}
