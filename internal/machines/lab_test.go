//go:build lab

// The lab tests prove the done condition on the real lab machines, through
// real SSH. They need make lab-up first; CI has no KVM, so it never runs them.

package machines

import (
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/history"
	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

const labAddress = "192.168.150.11"

// labFixture connects to the real lab-1 with the lab's own key.
func labFixture(t *testing.T) (*Service, *changes.Engine, int64, Credentials) {
	t.Helper()
	return labFixtureAt(t, labAddress)
}

// labFixtureAt connects to the real lab machine at address with the lab's
// own key.
func labFixtureAt(t *testing.T, address string) (*Service, *changes.Engine, int64, Credentials) {
	t.Helper()
	labKey, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_ed25519"))
	if err != nil {
		t.Fatalf("read the lab's key; run make lab-up first: %v", err)
	}
	given := Credentials{Username: "debian", PrivateKey: labKey}
	probe, err := (sshconn.Client{}).Dial(t.Context(), address, "debian", given.auth(), nil)
	if err != nil {
		t.Fatalf("reach the lab machine at %s; run make lab-up first: %v", address, err)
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
	labUseAssets(svc, db)
	return svc, changes.New(db.Core, fakeApprovers{admin: grace}, svc.Kinds()), grace, given
}

// labUseAssets has svc keep machines' assets in the inventory, which tells
// it when a machine's asset is out of use, as Lanvoy wires them.
func labUseAssets(svc *Service, db *recordtest.DB) *inventory.Service {
	inv := inventory.New(db.Core)
	inv.UseFlags(flags.New(db.Core))
	inv.OnOutOfUse(func(ctx context.Context, machine, person int64) { _ = svc.LeaveIfDone(ctx, machine, person) })
	svc.UseAssets(inv)
	return inv
}

// labFlag returns a flag's message, or "" while it is not raised.
func labFlag(t *testing.T, svc *Service, subject string) string {
	t.Helper()
	list, err := flags.New(svc.db).List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range list {
		if f.Subject == subject {
			return f.Message
		}
	}
	return ""
}

// labAsset returns the asset of a machine; its ID is zero for none.
func labAsset(t *testing.T, svc *Service, machine int64) inventory.Asset {
	t.Helper()
	inv := svc.assets.(*inventory.Service)
	id, err := inv.AssetOf(t.Context(), machine)
	if err != nil || id == 0 {
		return inventory.Asset{}
	}
	a, err := inv.Asset(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// labGuest checks a KVM guest reached over SSH: its system says it runs on
// kvm, so it has no asset, and reads its hardware: processors, memory, its
// disk and its first card.
func labGuest(t *testing.T, svc *Service, m Machine) {
	t.Helper()
	if m.Virtualization != "kvm" || m.Physical() {
		t.Errorf("%s runs on %q, physical %v", m.HostName, m.Virtualization, m.Physical())
	}
	if a := labAsset(t, svc, m.ID); a.ID != 0 {
		t.Errorf("%s, a guest, has an asset: %+v", m.HostName, a)
	}
	hw := m.Hardware
	if hw == nil {
		t.Fatalf("%s's hardware is not read", m.HostName)
	}
	t.Logf("%s's hardware, as its system reads it: %+v", m.HostName, *hw)
	vda := slices.IndexFunc(hw.Disks, func(d management.Disk) bool { return d.Name == "vda" && d.CapacityBytes > 0 })
	card := slices.IndexFunc(hw.NetworkCards, func(c management.NetworkCard) bool { return c.Name == "enp1s0" && c.MAC != "" && c.Link == "LinkUp" })
	if len(hw.Processors) == 0 || hw.Processors[0].Cores < 1 || hw.Processors[0].Model == "" || hw.MemoryGiB < 0.9 || vda < 0 || card < 0 {
		t.Errorf("%s's hardware: %+v", m.HostName, *hw)
	}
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

	// lab-1 and lab-2 are KVM guests: they get no asset.
	labGuest(t, svc, m)
	other, err := (sshconn.Client{}).Dial(ctx, "192.168.150.12", "debian", given.auth(), nil)
	if err != nil {
		t.Fatalf("sign in to lab-2: %v", err)
	}
	defer func() { _ = other.Close() }()
	facts, err := read(ctx, other)
	if err != nil {
		t.Fatalf("read lab-2: %v", err)
	}
	if lab2 := (Machine{Facts: facts}); lab2.Virtualization != "kvm" || lab2.Physical() {
		t.Errorf("lab-2 runs on %q, physical %v", lab2.Virtualization, lab2.Physical())
	}
}

// labConnect connects the real lab-1 and returns it.
func labConnect(t *testing.T) (*Service, Machine) {
	t.Helper()
	svc, _, _, m := labConnectWithEngine(t)
	return svc, m
}

// labConnectWithEngine connects the real lab-1 and returns it, with the
// engine and the admin who approves.
func labConnectWithEngine(t *testing.T) (*Service, *changes.Engine, int64, Machine) {
	t.Helper()
	return labConnectAt(t, labAddress)
}

// labConnectAt connects the real lab machine at address and returns it,
// with the engine and the admin who approves.
func labConnectAt(t *testing.T, address string) (*Service, *changes.Engine, int64, Machine) {
	t.Helper()
	svc, engine, grace, given := labFixtureAt(t, address)
	ctx := t.Context()
	handle, err := svc.GiveCredentials(ctx, given)
	if err != nil {
		t.Fatalf("give credentials: %v", err)
	}
	p, err := engine.Preview(ctx, grace, ConnectKind, ConnectParameters{Address: address, Credentials: handle})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if err := engine.Approve(ctx, p.ChangeID, grace, "123456", "connecting the lab"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if report, err := engine.Start(ctx, p.ChangeID, grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("connect: %s, %v", report.State, err)
	}
	m, err := svc.machineAt(ctx, address)
	if err != nil {
		t.Fatalf("find the machine: %v", err)
	}
	return svc, engine, grace, m
}

// virsh runs a libvirt command on the lab.
func virsh(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(context.WithoutCancel(t.Context()), "virsh", append([]string{"--connect", "qemu:///system"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("virsh %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

// waitFor reads the machine every few seconds until it is as wanted.
func waitFor(t *testing.T, svc *Service, id int64, reachable bool, within time.Duration) time.Duration {
	t.Helper()
	began := time.Now()
	for time.Since(began) < within {
		m, err := svc.Machine(t.Context(), id)
		if err != nil {
			t.Fatalf("machine: %v", err)
		}
		if m.Reachable == reachable {
			return time.Since(began)
		}
		time.Sleep(5 * time.Second)
	}
	m, _ := svc.Machine(t.Context(), id)
	t.Fatalf("the machine did not become reachable=%t within %s: read at %s, %d missed, error %q",
		reachable, within, m.ReadAt, m.MissedReads, m.ReadError)
	return 0
}

func TestLabObserveAMachineStopAndStartAgain(t *testing.T) {
	svc, m := labConnect(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go svc.Observe(ctx)

	// The first round reads the machine right away.
	time.Sleep(5 * time.Second)
	if got, err := svc.Machine(ctx, m.ID); err != nil || !got.ReadAt.After(m.ReadAt) || !got.Reachable {
		t.Fatalf("the first read: %+v, %v", got, err)
	}

	stopped := time.Now()
	virsh(t, "destroy", "lanvoy-lab-1")
	t.Cleanup(func() {
		// The test's own context has ended by now.
		cmd := exec.CommandContext(context.Background(), "virsh", "--connect", "qemu:///system", "start", "lanvoy-lab-1")
		_ = cmd.Run() // Already running when the test got that far.
	})
	waitFor(t, svc, m.ID, false, 3*time.Minute)
	got, _ := svc.Machine(ctx, m.ID)
	t.Logf("unreachable %s after the machine stopped, after %d missed reads: %s",
		time.Since(stopped).Round(time.Second), got.MissedReads, got.ReadError)

	started := time.Now()
	virsh(t, "start", "lanvoy-lab-1")
	waitFor(t, svc, m.ID, true, 4*time.Minute)
	t.Logf("reachable again %s after the machine started", time.Since(started).Round(time.Second))

	rows, err := svc.db.Query(ctx, "SELECT event FROM history.machine_reachability WHERE machine_id = $1 ORDER BY id", m.ID)
	if err != nil {
		t.Fatalf("read the history: %v", err)
	}
	var events []string
	for rows.Next() {
		var e string
		_ = rows.Scan(&e)
		events = append(events, e)
	}
	rows.Close()
	if strings.Join(events, ",") != "lost,regained" {
		t.Errorf("the history holds %v, want the machine lost, then regained", events)
	}
}

// labRun previews a change, approves it when it needs approval, starts it,
// and logs its report.
func labRun(t *testing.T, engine *changes.Engine, grace int64, preview func() (changes.Preview, error)) changes.Report {
	t.Helper()
	ctx := t.Context()
	p, err := preview()
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(p.ApprovalReasons) > 0 {
		if err := engine.Approve(ctx, p.ChangeID, grace, "123456", "the lab"); err != nil {
			t.Fatalf("approve: %v", err)
		}
	}
	report, err := engine.Start(ctx, p.ChangeID, grace)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	for _, s := range report.Steps {
		t.Logf("report: %s: %s %s", s.Name, s.Result, s.Reason)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the change %s", report.State)
	}
	return report
}

func TestLabAdoptChangeTheTimeZoneAndUndo(t *testing.T) {
	svc, engine, grace, m := labConnectWithEngine(t)
	ctx := t.Context()

	emergency, emergencyKey := newSSHKey(t)
	keyLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(emergency.PublicKey()))) + " lab-emergency"
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{keyLine}})
	})
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, AdoptKind, MachineParameters{Machine: m.ID})
	})
	if adopted, _ := svc.Machine(ctx, m.ID); adopted.State != Adopted {
		t.Fatalf("the machine is %s, want it adopted", adopted.State)
	}

	// The company signs in with its emergency key, with administrator rights.
	session, err := (sshconn.Client{}).Dial(ctx, labAddress, EmergencyAccount, sshconn.Auth{PrivateKey: emergencyKey}, nil)
	if err != nil {
		t.Fatalf("sign in as emergency: %v", err)
	}
	if out, err := session.Run(ctx, "id -un && sudo -n true && echo sudo", nil); err != nil || string(out) != "emergency\nsudo\n" {
		t.Errorf("as emergency: %q, %v; want emergency with sudo", out, err)
	}
	_ = session.Close()

	zoneOnMachine := func() string {
		out, err := svc.runAsLanvoy(ctx, m, "timedatectl show --property=Timezone --value", nil)
		if err != nil {
			t.Fatalf("read the time zone: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	params, err := svc.TimeZoneParameters(ctx, m.ID, "Europe/Bucharest")
	if err != nil {
		t.Fatalf("parameters: %v", err)
	}
	changed := labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, TimeZoneKind, params)
	})
	if zone := zoneOnMachine(); zone != "Europe/Bucharest" {
		t.Errorf("the machine's time zone is %s, want Europe/Bucharest", zone)
	}

	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Undo(ctx, changed.ChangeID, grace)
	})
	if zone := zoneOnMachine(); zone != params.From {
		t.Errorf("after the undo the machine's time zone is %s, want %s back", zone, params.From)
	}
}

func TestLabATimeZoneChangedByHandIsAnOutsideChange(t *testing.T) {
	svc, m := labConnect(t)
	ctx := t.Context()
	labKey, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_ed25519"))
	if err != nil {
		t.Fatalf("read the lab's key: %v", err)
	}
	byHand := func(zone string) {
		session, err := (sshconn.Client{}).Dial(context.WithoutCancel(ctx), labAddress, "debian", sshconn.Auth{PrivateKey: labKey}, nil)
		if err != nil {
			t.Fatalf("sign in as debian: %v", err)
		}
		defer func() { _ = session.Close() }()
		if _, err := session.Run(context.WithoutCancel(ctx), "sudo timedatectl set-timezone "+zone, nil); err != nil {
			t.Fatalf("change the time zone by hand: %v", err)
		}
	}

	// Someone signs in as debian and changes the time zone by hand.
	byHand("America/New_York")
	t.Cleanup(func() { byHand(m.TimeZone) })
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatalf("observe: %v", err)
	}

	entries, err := history.List(ctx, svc.db, history.Filter{Thing: history.Thing{Kind: history.MachineThing, ID: m.ID}})
	if err != nil {
		t.Fatalf("list the history: %v", err)
	}
	want := "time zone: " + m.TimeZone + " → America/New_York"
	for _, e := range entries {
		t.Logf("history: %s %s by %s: %s", e.At.Format(time.TimeOnly), e.Kind, e.Who(), e.Summary)
	}
	if e := entries[0]; e.Kind != history.OutsideChange || e.Summary != want || e.Who() != "outside Lanvoy" {
		t.Errorf("the latest entry is a %s by %s: %q, want an outside change from outside Lanvoy: %q", e.Kind, e.Who(), e.Summary, want)
	}
}

func TestLabAdoptProxmoxAndUbuntu(t *testing.T) {
	for _, c := range []struct {
		name, address, system, products, runs string
	}{
		{"lab-pve", "192.168.150.14", "debian 13", "Proxmox VE 9.*, Proxmox Backup Server 4.*",
			"Debian 13 with Proxmox VE 9 and Proxmox Backup Server 4"},
		{"lab-3", "192.168.150.15", "ubuntu 24.04", "none", "Ubuntu 24.04 LTS"},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, engine, grace, m := labConnectAt(t, c.address)
			ctx := t.Context()
			labGuest(t, svc, m)
			if got := m.Distribution + " " + m.Version; got != c.system {
				t.Errorf("%s runs %s, want %s", c.name, got, c.system)
			}
			if got := productsText(m.Products); !matches(c.products, got) {
				t.Errorf("%s runs the products %q, want %q", c.name, got, c.products)
			}
			t.Logf("%s: %s %s, %s, kernel %s", c.name, m.Distribution, m.Version, productsText(m.Products), m.Kernel)

			emergency, _ := newSSHKey(t)
			keyLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(emergency.PublicKey()))) + " lab-emergency"
			labRun(t, engine, grace, func() (changes.Preview, error) {
				return engine.Preview(ctx, grace, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{keyLine}})
			})
			report := labRun(t, engine, grace, func() (changes.Preview, error) {
				return engine.Preview(ctx, grace, AdoptKind, MachineParameters{Machine: m.ID})
			})
			if last := report.Steps[len(report.Steps)-1].Name; !strings.HasSuffix(last, "it runs "+c.runs+", which the catalog offers") {
				t.Errorf("the adopt change's last step reads %q, want it to name %s", last, c.runs)
			}
		})
	}
}

// matches reports whether text matches pattern, where * stands for any
// run of characters.
func matches(pattern, text string) bool {
	ok, err := filepath.Match(pattern, text)
	return err == nil && ok
}
