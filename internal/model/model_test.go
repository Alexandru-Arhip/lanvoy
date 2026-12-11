package model

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/history"
	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/notes"
	"github.com/Alexandru-Arhip/lanvoy/internal/plan"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

const nodeUUID = "7a1c3f5e-2b4d-4e6f-8a0b-1c2d3e4f5a6b"

// world is a cluster, office, whose physical member lab-m1, recorded as the
// asset SRV-0012, hosts the virtual machine k3s-node, a node of the
// Kubernetes cluster lab running shop/web, with Docker's stack lab and the
// container cache, and system services, one failed; and lab-1, in no
// cluster, on the subnet 10.20.0.0/24 of VLAN 20.
type world struct {
	s                     *Service
	flags                 *flags.Service
	db                    *recordtest.DB
	office, lab           int64
	m1, node, lab1, asset int64
	subnet, vlan          int64
	site, room, rack      int64
	assets                *inventory.Service
}

func newWorld(t *testing.T) *world {
	t.Helper()
	db := recordtest.New(t)
	ctx := t.Context()
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, err := secrets.New(key)
	if err != nil {
		t.Fatal(err)
	}
	fl := flags.New(db.Core)
	pl := plan.New(db.Core)
	assets := inventory.New(db.Core)
	w := &world{s: New(db.Core, machines.New(db.Core, box, sshconn.Client{}), pl, assets, fl, notes.New(db.Core)), flags: fl, db: db}
	one := func(sql string, args ...any) int64 {
		t.Helper()
		var id int64
		if err := db.Superuser.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return id
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Superuser.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	grace := one("INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id")
	w.office = one(`INSERT INTO live.clusters (platform_id, name, authority, connected_at, read_at, status)
		VALUES ('office', 'office', 'a', now(), now(),
		        '{"standalone": false, "majority": true, "version": "9.3.1",
		          "members": [{"name": "lab-m1", "address": "10.20.0.21", "online": true, "cpus": 4, "cpuUsed": 0.2,
		                       "memory": 8589934592, "memoryUsed": 4294967296, "disk": 21474836480, "diskUsed": 6442450944}],
		          "storage": [{"name": "local-lvm", "node": "lab-m1", "type": "lvmthin", "shared": false, "size": 107374182400, "used": 64424509440}],
		          "definitions": [], "memberStorage": []}') RETURNING id`)
	machine := `INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name, distribution, version, kernel, started_at, time_zone,
		virtualization, network)
		VALUES ($1, $2, 'adopted', now(), now(), $3, 'debian', '13', '6.12', now(), 'Etc/UTC', $4, $5) RETURNING id`
	w.m1 = one(machine, "11111111-1111-1111-1111-111111111111", "10.20.0.21", "lab-m1", "none",
		`{"tool": "ifupdown2", "interfaces": [{"name": "vmbr0", "kind": "bridge", "addresses": ["10.20.0.21/24"]}], "routes": [], "neighbors": []}`)
	exec("UPDATE live.machines SET cluster_id = $1, member_name = 'lab-m1', serial_number = 'SRV0012SN' WHERE id = $2", w.office, w.m1)
	w.node = one(machine, nodeUUID, "10.20.0.31", "k3s-node", "kvm",
		`{"tool": "netplan", "interfaces": [{"name": "eth0", "kind": "ethernet", "addresses": ["10.20.0.31/24"]}], "routes": [], "neighbors": []}`)
	exec(`UPDATE live.machines SET cluster_id = $1, guest_id = 104, guest_kind = 'qemu', host_id = $2,
		guest = '{"kind": "qemu", "id": 104, "name": "k3s-node", "node": "lab-m1", "state": "running", "cpus": 2, "memory": 4294967296,
		          "disks": [{"name": "scsi0", "storage": "local-lvm", "volume": "vm-104-disk-0", "size": 34359738368}],
		          "cards": [], "snapshots": [], "interfaces": [{"name": "eth0", "mac": "bc:24:11:00:00:04", "addresses": ["10.20.0.31/24"]}],
		          "readAt": "2026-12-01T10:00:00Z"}',
		services = '{"state": "degraded", "units": [
		    {"unit": "nginx.service", "description": "A web server", "type": "notify", "active": "failed", "sub": "failed", "unitFile": "enabled", "result": "exit-code"},
		    {"unit": "ssh.service", "description": "OpenBSD Secure Shell server", "type": "notify", "active": "active", "sub": "running", "unitFile": "enabled"}]}',
		docker = '{"state": "running", "version": "26.1.5", "containers": [
		    {"name": "lab-web-1", "id": "a", "image": "web", "status": "running", "project": "lab", "service": "web", "policy": "always"},
		    {"name": "lab-db-1", "id": "b", "image": "db", "status": "running", "project": "lab", "service": "db", "policy": "always"},
		    {"name": "cache", "id": "c", "image": "redis", "status": "exited", "exitCode": 0, "policy": "no"}]}'
		WHERE id = $3`, w.office, w.m1, w.node)
	w.lab1 = one(machine, "22222222-2222-2222-2222-222222222222", "192.168.150.11", "lab-1", "kvm", nil)
	for _, m := range []int64{w.m1, w.node, w.lab1} {
		exec(`INSERT INTO live.machine_access (machine_id, username, private_key, host_key) VALUES ($1, 'lanvoy', '\x00', 'ssh-ed25519 AAAA')`, m)
	}
	w.asset = one("INSERT INTO facts.assets (name, kind, tag, serial_number, machine_id) VALUES ('SRV-0012', 'server', 'IT-0012', 'SRV0012SN', $1) RETURNING id", w.m1)
	w.lab = one(`INSERT INTO live.kubernetes_clusters (name, platform_id, server, authority, connected_at, read_at, read)
		VALUES ('lab', 'kube-system-uid', 'https://10.20.0.31:6443', 'a', now(), now(),
		        '{"version": "v1.37.3+k3s1",
		          "nodes": [{"name": "k3s-node", "systemUuid": "` + strings.ToUpper(nodeUUID) + `", "ready": "True"}],
		          "namespaces": ["shop"],
		          "workloads": [{"kind": "Deployment", "namespace": "shop", "name": "web", "desired": 2, "ready": 1, "pods": [
		              {"name": "web-7d4b9-a", "node": "k3s-node", "phase": "Running", "ready": true},
		              {"name": "web-7d4b9-b", "node": "k3s-node", "phase": "Running", "ready": false, "waiting": "CrashLoopBackOff"}]}]}')
		RETURNING id`)
	vlan, err := pl.AddVLAN(ctx, grace, 20, "servers")
	if err != nil {
		t.Fatal(err)
	}
	w.vlan = vlan
	if w.subnet, err = pl.AddSubnet(ctx, grace, plan.SubnetInput{Network: netip.MustParsePrefix("10.20.0.0/24"), VLAN: vlan, Purpose: "the servers"}); err != nil {
		t.Fatal(err)
	}
	// A site with a rack, holding a power strip.
	w.assets = assets
	if w.site, err = assets.AddPlace(ctx, grace, inventory.PlaceInput{Name: "Bucharest"}); err != nil {
		t.Fatal(err)
	}
	if w.room, err = assets.AddPlace(ctx, grace, inventory.PlaceInput{Parent: w.site, Name: "Room 2"}); err != nil {
		t.Fatal(err)
	}
	if w.rack, err = assets.AddPlace(ctx, grace, inventory.PlaceInput{Parent: w.room, Name: "Rack A3", Rack: true, Height: 42}); err != nil {
		t.Fatal(err)
	}
	if _, err := assets.AddAsset(ctx, grace, inventory.AssetInput{Name: "PDU-1", Kind: "other", Place: w.rack, RackUnit: 1, RackUnits: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := pl.Assign(ctx, grace, plan.AssignmentInput{Address: netip.MustParseAddr("10.20.0.2"), Device: "core switch"}); err != nil {
		t.Fatal(err)
	}
	// The flags the machines would raise: nginx failed, and lab-1 is
	// flagged for attention.
	_ = fl.Raise(ctx, "service:"+itoa(w.node)+":nginx.service", flags.ActNow, "nginx.service on k3s-node failed.")
	_ = fl.Raise(ctx, "security updates:"+itoa(w.lab1), flags.Attention, "9 security updates wait on lab-1.")
	return w
}

func itoa(i int64) string { return Thing{Kind: "x", ID: i}.String()[2:] }

// names lists a tier's or a group's names, with their levels.
func boxes(t Tier) []string {
	var out []string
	for _, b := range t.Boxes {
		out = append(out, b.Name+" "+string(b.Level))
	}
	return out
}

func tierNamed(tr Trace, name string) Tier {
	for _, t := range tr.Tiers {
		if t.Name == name {
			return t
		}
	}
	return Tier{}
}

func TestAThingsNameIsReadBack(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"machine:6", "cluster:2", "kubernetes:1", "workload:1:shop:Deployment:web", "pod:1:shop:web-1",
		"stack:6:lab", "container:6:web", "service:6:systemd-networkd.service", "asset:4", "subnet:1", "vlan:2", "place:5", "company"} {
		got, err := ParseThing(name)
		if err != nil || got.String() != name {
			t.Errorf("%s reads as %+v, %v", name, got, err)
		}
	}
	for _, name := range []string{"", "machine", "machine:x", "machine:0", "pod:1:shop", "pod:1::web", "volume:1", "company:1"} {
		if _, err := ParseThing(name); err == nil {
			t.Errorf("%q reads as a thing", name)
		}
	}
}

func TestEachLayerGroupsItsThingsByClusterWithWhatNeedsAttentionFirst(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	rows := func(layer string) map[string][]string {
		t.Helper()
		groups, err := w.s.Layer(ctx, layer)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string][]string{}
		for _, g := range groups {
			for _, r := range g.Rows {
				out[g.Name] = append(out[g.Name], r.Name+", "+r.Kind+", "+r.State+", "+string(r.Level))
			}
		}
		return out
	}
	got := rows(ServicesLayer)
	if want := []string{"shop/web, deployment, 1 of 2 ready, attention"}; !slices.Equal(got["Kubernetes cluster lab"], want) {
		t.Errorf("the Kubernetes cluster's services: %q", got["Kubernetes cluster lab"])
	}
	if want := []string{
		"nginx.service, system service, failed, act now",
		"cache, Docker container, exited, off",
		"lab, Compose stack, 2 of 2 running, ok",
		"ssh.service, system service, running, ok",
	}; !slices.Equal(got["Proxmox VE cluster office"], want) {
		t.Errorf("office's services: %q", got["Proxmox VE cluster office"])
	}
	got = rows(ContainersLayer)
	if want := []string{"shop/web-7d4b9-b, pod, running, CrashLoopBackOff, attention", "shop/web-7d4b9-a, pod, ready, ok"}; !slices.Equal(got["Kubernetes cluster lab"], want) {
		t.Errorf("the pods: %q", got["Kubernetes cluster lab"])
	}
	if len(got["Proxmox VE cluster office"]) != 3 {
		t.Errorf("office's Docker containers: %q", got["Proxmox VE cluster office"])
	}
	if got := rows(GuestsLayer); !slices.Equal(got["Proxmox VE cluster office"], []string{"k3s-node, virtual machine, running, ok"}) {
		t.Errorf("the guests: %q", got)
	}
	got = rows(SystemsLayer)
	if !slices.Equal(got["Machines in no cluster"], []string{"lab-1, virtual machine, answering, attention"}) ||
		!slices.Equal(got["Proxmox VE cluster office"], []string{"lab-m1, member, answering, ok", "k3s-node, virtual machine, answering, ok"}) {
		t.Errorf("the systems: %q", got)
	}
	if got := rows(MetalLayer); !slices.Equal(got["Proxmox VE cluster office"], []string{"lab-m1, physical machine, answering, ok"}) || len(got) != 1 {
		t.Errorf("the bare metal: %q", got)
	}
	if got := rows(NetworkLayer); !slices.Equal(got["VLAN 20, servers"], []string{
		"10.20.0.0/24, subnet, 1 of 254 used: 1 assigned; 253 left to hand out, ok", "10.20.0.2, address, assigned, ok"}) {
		t.Errorf("the network: %q", got)
	}
	// Each row names where it runs.
	groups, _ := w.s.Layer(ctx, ContainersLayer)
	if on := groups[0].Rows[0].On; on == nil || on.Thing != "machine:"+itoa(w.node) || on.Name != "k3s-node" {
		t.Errorf("a pod runs on %+v", on)
	}
	if _, err := w.s.Layer(ctx, "storage"); err == nil {
		t.Error("an unknown layer is listed")
	}
}

func TestAPodOnAGuestTracesDownToItsMembersAsset(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	tr, err := w.s.Trace(t.Context(), "pod:"+itoa(w.lab)+":shop:web-7d4b9-b")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tier := range tr.Tiers {
		names = append(names, tier.Name)
	}
	if !slices.Equal(names, []string{"Services", "This", "Nodes", "Members", "Hardware", "Storage", "Network"}) {
		t.Fatalf("the tiers are %q", names)
	}
	for tier, want := range map[string][]string{
		"Services": {"shop/web attention"},
		"This":     {"web-7d4b9-b attention"},
		"Nodes":    {"k3s-node ok"},
		"Members":  {"lab-m1 ok"},
		"Hardware": {"SRV-0012 ok"},
		"Storage":  {"local-lvm ok"},
		"Network":  {"10.20.0.0/24 ok"},
	} {
		if got := boxes(tierNamed(tr, tier)); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", tier, got, want)
		}
	}
	if node := tierNamed(tr, "Nodes").Boxes[0]; node.Thing != "machine:"+itoa(w.node) || !strings.HasPrefix(node.Kind, "node k3s-node") {
		t.Errorf("the node: %+v", node)
	}
	if hw := tierNamed(tr, "Hardware").Boxes[0]; hw.Thing != "asset:"+itoa(w.asset) || hw.Kind != "asset of lab-m1" {
		t.Errorf("the hardware: %+v", hw)
	}
	if st := tierNamed(tr, "Storage").Boxes[0]; st.State != "60% used" || st.Kind != "storage on lab-m1" {
		t.Errorf("the storage: %+v", st)
	}
}

func TestAMemberTracesUpThroughItsGuestsToWhatRunsOnThem(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	tr, err := w.s.Trace(t.Context(), "machine:"+itoa(w.m1))
	if err != nil {
		t.Fatal(err)
	}
	if got := boxes(tierNamed(tr, "Guests")); !slices.Equal(got, []string{"k3s-node ok"}) {
		t.Errorf("the guests: %q", got)
	}
	if got := boxes(tierNamed(tr, "Pods")); !slices.Equal(got, []string{"web-7d4b9-a ok", "web-7d4b9-b attention"}) {
		t.Errorf("the pods: %q", got)
	}
	services := boxes(tierNamed(tr, "Services"))
	for _, want := range []string{"shop/web attention", "lab ok", "cache off", "System services act now"} {
		if !slices.Contains(services, want) {
			t.Errorf("the services %q lack %q", services, want)
		}
	}
	if s := tierNamed(tr, "Services"); !slices.ContainsFunc(s.Boxes, func(b Box) bool { return b.State == "2 system services, 1 flagged" }) {
		t.Errorf("the system services' count: %+v", s.Boxes)
	}
	// Below the member, its own asset; not itself.
	if got := boxes(tierNamed(tr, "Hardware")); !slices.Equal(got, []string{"SRV-0012 ok"}) {
		t.Errorf("the member's hardware: %q", got)
	}
	if this := tierNamed(tr, "This"); !this.This || this.Boxes[0].Name != "lab-m1" {
		t.Errorf("the member itself: %+v", this)
	}
}

func TestEveryKindOfThingTraces(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for name, wantTiers := range map[string][]string{
		"cluster:" + itoa(w.office):                        {"Services", "Pods", "Guests", "This", "Members", "Hardware", "Network"},
		"kubernetes:" + itoa(w.lab):                        {"Services", "This", "Nodes", "Members", "Hardware", "Storage", "Network"},
		"workload:" + itoa(w.lab) + ":shop:Deployment:web": {"This", "Pods", "Nodes", "Members", "Hardware", "Storage", "Network"},
		"stack:" + itoa(w.node) + ":lab":                   {"This", "Containers", "Machines", "Members", "Hardware", "Storage", "Network"},
		"container:" + itoa(w.node) + ":lab-web-1":         {"Services", "This", "Machines", "Members", "Hardware", "Storage", "Network"},
		"service:" + itoa(w.node) + ":nginx.service":       {"This", "Machines", "Members", "Hardware", "Storage", "Network"},
		"asset:" + itoa(w.asset):                           {"Services", "Pods", "Guests", "Machines", "This", "Network"},
		"subnet:" + itoa(w.subnet):                         {"Machines", "This", "VLAN"},
		"vlan:" + itoa(w.vlan):                             {"Subnets", "This"},
		"place:" + itoa(w.rack):                            {"Assets", "This", "Within"},
		"place:" + itoa(w.site):                            {"Places", "This"},
		"place:" + itoa(w.room):                            {"Places", "This", "Within"},
		"machine:" + itoa(w.lab1):                          {"This"},
	} {
		tr, err := w.s.Trace(t.Context(), name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var got []string
		for _, tier := range tr.Tiers {
			got = append(got, tier.Name)
		}
		if !slices.Equal(got, wantTiers) {
			t.Errorf("%s traces through %q, want %q", name, got, wantTiers)
		}
	}
	if tr, err := w.s.Trace(t.Context(), "place:"+itoa(w.rack)); err != nil ||
		!slices.Equal(boxes(tierNamed(tr, "Within")), []string{"Bucharest / Room 2 ok", "Bucharest ok"}) ||
		!slices.Equal(boxes(tierNamed(tr, "Assets")), []string{"PDU-1 ok"}) {
		t.Errorf("the rack's trace: %+v %v", tr.Tiers, err)
	}
	for _, name := range []string{"machine:999", "pod:" + itoa(w.lab) + ":shop:gone", "service:" + itoa(w.node) + ":gone.service", "nonsense"} {
		if _, err := w.s.Trace(t.Context(), name); err == nil {
			t.Errorf("%s traces", name)
		}
	}
}

func TestSearchFindsThingsByNameAddressSerialNumberAndTheHistory(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	find := func(q string) map[string][]string {
		t.Helper()
		found, err := w.s.Search(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string][]string{}
		for _, g := range found.Groups {
			for _, r := range g.Results {
				out[g.Name] = append(out[g.Name], r.Name)
			}
		}
		for _, e := range found.History {
			out["History"] = append(out["History"], e.Kind)
		}
		return out
	}
	for q, want := range map[string]map[string][]string{
		"K3S-NODE":    {"Machines": {"k3s-node"}},
		"10.20.0.3":   {"Machines": {"k3s-node"}},
		"srv0012":     {"Machines": {"lab-m1"}, "Assets": {"SRV-0012"}},
		"it-0012":     {"Assets": {"SRV-0012"}},
		"web-7d4b9":   {"Pods": {"shop/web-7d4b9-a", "shop/web-7d4b9-b"}},
		"shop/web":    {"Workloads": {"shop/web"}, "Pods": {"shop/web-7d4b9-a", "shop/web-7d4b9-b"}},
		"nginx":       {"System services": {"nginx.service"}},
		"redis":       {"Containers": {"cache"}},
		"core switch": {"Network": {"10.20.0.2"}},
		"servers":     {"Network": {"10.20.0.0/24"}},
		"x":           {},
	} {
		got := find(q)
		delete(got, "History")
		if len(got) != len(want) {
			t.Errorf("%q finds %q, want %q", q, got, want)
			continue
		}
		for group, names := range want {
			if !slices.Equal(got[group], names) {
				t.Errorf("%q finds %q in %s, want %q", q, got[group], group, names)
			}
		}
	}

	// The history, by its text, whatever the case: an outside change of
	// k3s-node's time zone.
	ctx := t.Context()
	if _, err := w.db.Superuser.Exec(ctx, `INSERT INTO history.outside_changes (machine_id, fact, before, after)
		VALUES ($1, 'time zone', 'Etc/UTC', 'Europe/Lisbon')`, w.node); err != nil {
		t.Fatal(err)
	}
	if got := find("LISBON"); len(got) != 1 || !slices.Equal(got["History"], []string{"outside change"}) {
		t.Errorf("LISBON finds %q", got)
	}
	// 8 of each kind at most: ten machines more named shelf-.
	for i := range 10 {
		if _, err := w.db.Superuser.Exec(ctx, `INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name, distribution, version, kernel,
			started_at, time_zone, virtualization, network)
			VALUES (gen_random_uuid(), $1, 'adopted', now(), now(), $2, 'debian', '13', '6.12', now(), 'Etc/UTC', 'kvm',
			'{"tool": "netplan", "interfaces": [], "routes": [], "neighbors": []}')`, fmt.Sprintf("10.30.0.%d", i+1), fmt.Sprintf("shelf-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if got := find("shelf-"); len(got["Machines"]) != SearchLimit {
		t.Errorf("shelf- finds %d machines, want %d: %q", len(got["Machines"]), SearchLimit, got["Machines"])
	}
}

// A note shows on its thing wherever the thing shows: its trace's box, its
// row of the layers, the notes, the search. It stays with a renamed machine,
// and leaves with a machine gone, whose history keeps it.
func TestANoteShowsWithItsThing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	n := notes.New(w.db.Core)
	var grace int64
	if err := w.db.Superuser.QueryRow(ctx, "SELECT id FROM accounts.people LIMIT 1").Scan(&grace); err != nil {
		t.Fatal(err)
	}
	save := func(thing, text string) {
		t.Helper()
		on, err := w.s.Describe(ctx, thing)
		if err != nil {
			t.Fatalf("%s: %v", thing, err)
		}
		if _, err := n.Save(ctx, notes.Save{Thing: thing, Name: on.Name, Text: text, Person: grace}); err != nil {
			t.Fatal(err)
		}
	}
	web := "workload:" + itoa(w.lab) + ":shop:Deployment:web"
	// The company's note first, so it is the oldest.
	save("company", "Escalate to Grace, then Ada.")
	save("machine:"+itoa(w.lab1), "Runs the shop's cron jobs.\nAsk Grace before restarting it.")
	save(web, "Two replicas; the second one crashes on Mondays.")
	save("vlan:"+itoa(w.vlan), "Trunked to the core switch.")
	for thing, want := range map[string]string{
		"machine:" + itoa(w.lab1): "lab-1 virtual machine",
		web:                       "shop/web deployment on lab",
		"vlan:" + itoa(w.vlan):    "VLAN 20, servers VLAN",
		"place:" + itoa(w.rack):   "Bucharest / Room 2 / Rack A3 rack of 42 units",
		"company":                 "the company company",
	} {
		b, err := w.s.Describe(ctx, thing)
		if err != nil || b.Name+" "+b.Kind != want {
			t.Errorf("%s is %q, want %q: %v", thing, b.Name+" "+b.Kind, want, err)
		}
	}
	list, err := w.s.Notes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range list {
		got = append(got, l.On.Name)
	}
	if want := []string{"the company", "VLAN 20, servers", "shop/web", "lab-1"}; !slices.Equal(got, want) {
		t.Errorf("the notes are on %q, want %q", got, want)
	}
	// The markers.
	tr, err := w.s.Trace(ctx, "pod:"+itoa(w.lab)+":shop:web-7d4b9-a")
	if err != nil {
		t.Fatal(err)
	}
	if s := tierNamed(tr, "Services"); len(s.Boxes) != 1 || !s.Boxes[0].Noted || tierNamed(tr, "This").Boxes[0].Noted {
		t.Errorf("the pod's trace marks %+v", tr.Tiers)
	}
	groups, err := w.s.Layer(ctx, SystemsLayer)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		for _, r := range g.Rows {
			if r.Noted != (r.Name == "lab-1") {
				t.Errorf("%s is marked %v", r.Name, r.Noted)
			}
		}
	}
	// The search, by the note's words, with the line that holds them.
	found, err := w.s.Search(ctx, "MONDAYS")
	if err != nil {
		t.Fatal(err)
	}
	if len(found.Groups) != 1 || found.Groups[0].Name != "Notes" || len(found.Groups[0].Results) != 1 ||
		found.Groups[0].Results[0] != (Result{Thing: web, Name: "shop/web", Kind: "note on deployment on lab", Detail: "Two replicas; the second one crashes on Mondays."}) {
		t.Errorf("MONDAYS finds %+v", found.Groups)
	}
	// Renamed, lab-1 keeps its note; gone, it leaves the notes and the
	// search, and its history keeps the note.
	if _, err := w.db.Superuser.Exec(ctx, "UPDATE live.machines SET host_name = 'lab-one' WHERE id = $1", w.lab1); err != nil {
		t.Fatal(err)
	}
	if b, err := w.s.Describe(ctx, "machine:"+itoa(w.lab1)); err != nil || b.Name != "lab-one" || !b.Noted {
		t.Errorf("lab-1 renamed: %+v %v", b, err)
	}
	if _, err := w.db.Superuser.Exec(ctx, "UPDATE live.machines SET gone_at = now() WHERE id = $1", w.lab1); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Describe(ctx, "machine:"+itoa(w.lab1)); !errors.Is(err, ErrNoThing) {
		t.Errorf("lab-1 gone: %v", err)
	}
	if list, _ := w.s.Notes(ctx); len(list) != 3 {
		t.Errorf("with lab-1 gone, the notes: %+v", list)
	}
	if found, _ := w.s.Search(ctx, "cron jobs"); len(found.Groups) != 0 {
		t.Errorf("with lab-1 gone, the search finds %+v", found.Groups)
	}
	entries, err := history.List(ctx, w.db.Core, history.Filter{Thing: history.Thing{Kind: history.MachineThing, ID: w.lab1}, Kinds: []string{history.NoteEdit}})
	if err != nil || len(entries) != 1 || entries[0].Summary != "Wrote a note on lab-1: 2 lines" {
		t.Errorf("lab-1's history: %+v %v", entries, err)
	}
}
