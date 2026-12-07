//go:build lab && install

package machines

import (
	"context"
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
// datastore on its system pool, verified daily and pruned daily, added as
// encrypted storage that every member uses. A member then backs up through
// the cluster's own account, encrypted with the cluster's key, and cannot
// forget what it backed up. The key's printable copy opens once. Then a
// job backs up guests, and they are restored. lab-metal is blank before and
// after.
func labBackups(t *testing.T, svc *Service, engine *changes.Engine, grace int64, plan *fakeAddresses, c Cluster) {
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
	attach, err := svc.AttachBackupServerParametersFor(ctx, server, c.ID, "", 7, 4, 6)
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
	prunes, err := client.PruneJobs(ctx)
	if err != nil || len(prunes) != 1 || prunes[0].Store != "lab" || prunes[0].KeepDaily != 7 || prunes[0].KeepWeekly != 4 || prunes[0].KeepMonthly != 6 {
		t.Errorf("prune jobs: %+v %v", prunes, err)
	}
	labBackupJobs(t, svc, engine, grace, plan, c, server)
}

// labBackupJobs creates lab-vm and lab-ct again and sets up a job that
// backs both up to lab-metal, a couple of minutes on: it runs on its
// schedule, encrypted, then at once; a verification reads each backup.
// With Lanvoy's clock a day and 7 hours on, both are stale. lab-vm is
// restored as a new guest, lab-vm-new, in no job, which answers at its own
// address with its own host key; then over itself, with approval, losing a
// file written after its backup. Every guest is deleted at the end, which
// takes the job along.
func labBackupJobs(t *testing.T, svc *Service, engine *changes.Engine, grace int64, plan *fakeAddresses, c Cluster, server int64) {
	ctx := t.Context()
	storage := "local"
	for _, st := range c.Status.Storage {
		if st.Name != "local" && slices.Contains(st.Content, "images") {
			storage = st.Name
		}
	}
	guest := func(name string) Machine {
		t.Helper()
		if err := svc.observeCluster(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
		id, err := svc.guestNamed(ctx, c.ID, name)
		if err != nil || id == 0 {
			t.Fatalf("%s is not recorded: %v", name, err)
		}
		m, err := svc.Machine(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	for _, g := range []struct {
		kind, name   string
		memory, disk int64
	}{{proxmox.VirtualMachine, "lab-vm", 512 << 20, 4 << 30}, {proxmox.Container, "lab-ct", 256 << 20, 2 << 30}} {
		p, err := svc.CreateGuestParametersFor(ctx, grace, c.ID, GuestChoice{Kind: g.kind, Release: "debian-13", Name: g.name, CPUs: 1,
			Memory: g.memory, Disk: g.disk, Storage: storage, Bridge: "vmbr0", Subnet: 2})
		if err != nil {
			t.Fatal(err)
		}
		if _, report := labStep(t, svc, engine, grace, CreateGuestKind, p); report.State != changes.Succeeded {
			t.Fatalf("creating %s: %+v", g.name, report.Steps)
		}
	}
	vm, ct := guest("lab-vm"), guest("lab-ct")
	defer func() {
		for _, name := range []string{"lab-vm-new", "lab-vm", "lab-ct"} {
			if id, _ := svc.guestNamed(context.WithoutCancel(ctx), c.ID, name); id != 0 {
				if _, report := labStep(t, svc, engine, grace, DeleteGuestKind, DeleteGuestParameters{Machine: id, RequestedBy: grace}); report.State != changes.Succeeded {
					t.Errorf("deleting %s: %+v", name, report.Steps)
				}
			}
		}
		if jobs, _ := svc.backupJobs(context.WithoutCancel(ctx), "j.cluster_id = $1", c.ID); len(jobs) != 0 {
			t.Errorf("jobs left once every guest is deleted: %+v", jobs)
		}
	}()

	// The job runs every day, a couple of minutes from now in the members'
	// time zone.
	zone, err := svc.membersZone(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().In(loc).Add(2 * time.Minute)
	params, err := svc.BackupJobParametersFor(ctx, c.ID, 0, BackupJobInput{Name: "nightly", At: at.Format("15:04"), Covers: CoversGuests, Guests: []int64{vm.ID, ct.ID}})
	if err != nil {
		t.Fatal(err)
	}
	params.RequestedBy = grace
	if _, report := labStep(t, svc, engine, grace, SetBackupJobKind, params); report.State != changes.Succeeded {
		t.Fatalf("setting up the job: %+v", report.Steps)
	}
	job, err := svc.backupJobs(ctx, "j.cluster_id = $1 AND j.name = 'nightly'", c.ID)
	if err != nil || len(job) != 1 {
		t.Fatalf("the job: %+v %v", job, err)
	}
	backedUp := func(byLanvoy bool) map[string]bool {
		t.Helper()
		v, err := svc.ClusterBackups(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		done := map[string]bool{}
		for _, r := range v.Runs {
			for _, g := range r.Guests {
				if r.ByLanvoy == byLanvoy && g.OK && !r.EndedAt.IsZero() {
					done[g.Name] = true
				}
			}
		}
		return done
	}
	waitBackedUp := func(byLanvoy bool, within time.Duration) {
		t.Helper()
		deadline := time.Now().Add(within)
		for {
			if err := svc.observeCluster(ctx, c.ID); err != nil {
				t.Fatal(err)
			}
			if done := backedUp(byLanvoy); done["lab-vm"] && done["lab-ct"] {
				return
			}
			if time.Now().After(deadline) {
				v, _ := svc.ClusterBackups(ctx, c.ID)
				t.Fatalf("lab-vm and lab-ct were not both backed up within %s: %+v", within, v.Runs)
			}
			time.Sleep(10 * time.Second)
		}
	}
	waitBackedUp(false, 12*time.Minute)
	t.Logf("the scheduled run backed up lab-vm and lab-ct")

	// At once, then the verification job reads every backup.
	choice, err := svc.BackupJobChoiceFor(ctx, c.ID, job[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	choice.RequestedBy = grace
	if _, report := labStep(t, svc, engine, grace, BackUpNowKind, choice); report.State != changes.Succeeded {
		t.Fatalf("backing up at once: %+v", report.Steps)
	}
	waitBackedUp(true, time.Minute)
	client, err := svc.backupClient(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.RunVerifyJob(ctx, "lab"); err != nil {
		t.Fatalf("the verification: %v", err)
	}
	if err := svc.observeBackupServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	for _, m := range []Machine{vm, ct} {
		backups, err := svc.GuestBackups(ctx, c.ID, m.ID)
		if err != nil || len(backups) != 2 {
			t.Fatalf("%s's backups: %+v %v", m.HostName, backups, err)
		}
		for _, b := range backups {
			if !b.Encrypted || b.Verified != "ok" || b.VerifiedAt.IsZero() || b.JobName != "nightly" || !b.Built {
				t.Errorf("%s's backup of %s: %+v", m.HostName, b.TakenText(), b)
			}
		}
		t.Logf("%s's backups: %+v", m.HostName, backups)
	}

	// A day and 7 hours on, both are stale.
	svc.now = func() time.Time { return time.Now().Add(31 * time.Hour) }
	svc.flagBackups(ctx, c.ID)
	for _, m := range []Machine{vm, ct} {
		if message := labFlag(t, svc, backupStaleFlag(c.ID, m.ID)); !strings.HasPrefix(message, "The last backup of "+m.HostName+" is from ") {
			t.Errorf("%s's stale flag: %q", m.HostName, message)
		}
	}
	svc.now = time.Now
	svc.flagBackups(ctx, c.ID)

	// lab-vm, restored as a new guest, answers at its own address with its
	// own host key, in no job.
	backups, err := svc.GuestBackups(ctx, c.ID, vm.ID)
	if err != nil || len(backups) == 0 {
		t.Fatalf("lab-vm's backups: %+v %v", backups, err)
	}
	latest := backups[0]
	asNew, err := svc.RestoreAsNewParametersFor(ctx, grace, c.ID, vm.ID, latest.Attachment, latest.TakenAt, "lab-vm-new", 2, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, report := labStep(t, svc, engine, grace, RestoreAsNewKind, asNew); report.State != changes.Succeeded {
		t.Fatalf("restoring lab-vm as new: %+v", report.Steps)
	}
	restored := guest("lab-vm-new")
	if restored.State != Built || restored.Address == vm.Address || restored.Address != asNew.Address.String() {
		t.Errorf("lab-vm-new: %+v", restored)
	}
	if out, err := svc.runAsLanvoy(ctx, restored, "hostname; cat /etc/machine-id", nil); err != nil || !strings.HasPrefix(string(out), "lab-vm-new\n") {
		t.Errorf("lab-vm-new answers %q, %v", out, err)
	}
	v, err := svc.ClusterBackups(ctx, c.ID)
	if err != nil || !slices.ContainsFunc(v.Unprotected, func(u UnprotectedGuest) bool { return u.Name == "lab-vm-new" }) {
		t.Errorf("the guests in no job: %+v %v", v.Unprotected, err)
	}

	// lab-vm, restored over itself from a backup taken before a file was
	// written, loses the file.
	const marker = "/var/tmp/lanvoy-after-backup"
	if _, err := svc.runAsLanvoy(ctx, vm, "sudo -n touch "+marker, nil); err != nil {
		t.Fatal(err)
	}
	over, err := svc.RestoreParametersFor(ctx, c.ID, vm.ID, latest.Attachment, latest.TakenAt)
	if err != nil {
		t.Fatal(err)
	}
	over.RequestedBy = grace
	p, report := labStep(t, svc, engine, grace, RestoreGuestKind, over)
	if len(p.ApprovalReasons) == 0 || report.State != changes.Succeeded {
		t.Fatalf("restoring lab-vm over itself: approval %q, %+v", p.ApprovalReasons, report.Steps)
	}
	vm = guest("lab-vm")
	if out, err := svc.runAsLanvoy(ctx, vm, "test -e "+marker+" && echo kept || echo gone", nil); err != nil || strings.TrimSpace(string(out)) != "gone" {
		t.Errorf("the file written after the backup: %q %v", out, err)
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
