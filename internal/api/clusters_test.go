package api

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// addCluster records a cluster of one, lab-pve, holding a virtual machine,
// as connecting and reading it would, and returns the cluster, its member
// and its guest.
func (f *fixture) addCluster(t *testing.T) (int64, int64, int64) {
	t.Helper()
	ctx := t.Context()
	var cluster, member, guest int64
	if err := f.db.Superuser.QueryRow(ctx, `
		INSERT INTO live.clusters (platform_id, name, authority, connected_at, read_at, status)
		VALUES ('mhnvtcwukmwyjjsbshvv', 'lab-pve', 'authority', now(), now(),
		        '{"standalone": true, "majority": true, "version": "9.3.1",
		          "members": [{"name": "lab-pve", "address": "192.168.150.14", "online": true, "cpus": 2, "cpuUsed": 0.25,
		                       "memory": 4294967296, "memoryUsed": 1073741824, "disk": 21474836480, "diskUsed": 6442450944}],
		          "storage": [{"name": "local", "node": "lab-pve", "type": "dir", "shared": false, "size": 21474836480, "used": 6442450944}],
		          "definitions": [{"Name": "local", "Type": "dir", "Path": "/var/lib/vz"},
		                          {"Name": "tank", "Type": "zfspool", "Pool": "tank/guests"}],
		          "memberStorage": [{"member": "lab-pve", "readAt": "2026-12-01T10:00:00Z",
		             "states": [{"Name": "local", "Type": "dir", "Enabled": true, "Active": true, "Size": 21474836480, "Used": 6442450944},
		                        {"Name": "tank", "Type": "zfspool", "Enabled": true, "Active": true, "Size": 2147483648, "Used": 0}],
		             "pools": [{"Name": "tank", "Health": "DEGRADED", "Size": 2147483648, "Alloc": 1073741824, "Free": 1073741824,
		                        "Errors": "No known data errors", "Scan": "scrub repaired 0B in 00:00:01 with 0 errors on Sat Dec  5 10:49:40 2026",
		                        "Devices": [{"Name": "tank", "State": "DEGRADED", "Devices": [{"Name": "mirror-0", "State": "DEGRADED", "Devices": [
		                          {"Name": "/dev/vdb", "State": "ONLINE", "Checksum": 3, "Disk": true},
		                          {"Name": "/dev/vdc", "State": "REMOVED", "Disk": true}]}]}],
		                        "lastScan": {"Kind": "scrub", "At": "2026-12-05T10:49:40Z", "Repaired": "0B"}}],
		             "volumeGroups": [], "thinPools": []}],
		          "ceph": {"Health": "HEALTH_WARN", "Checks": ["1 osds down"], "readAt": "2026-12-01T10:00:00Z"}}')
		RETURNING id`).Scan(&cluster); err != nil {
		t.Fatalf("add the cluster: %v", err)
	}
	if err := f.db.Superuser.QueryRow(ctx, `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name, distribution, version, kernel, started_at, time_zone,
		                           cluster_id, member_name)
		VALUES (gen_random_uuid(), '192.168.150.14', 'adopted', now(), now(), 'lab-pve', 'debian', '13', '7.0', now(), 'Etc/UTC', $1, 'lab-pve')
		RETURNING id`, cluster).Scan(&member); err != nil {
		t.Fatalf("add the member: %v", err)
	}
	if err := f.db.Superuser.QueryRow(ctx, `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, host_name, distribution, version, kernel, time_zone,
		                           cluster_id, guest_id, guest_kind, host_id, guest)
		VALUES (gen_random_uuid(), '', 'observed', now(), 'db', '', '', '', '', $1, 100, 'qemu', $2,
		        '{"kind": "qemu", "id": 100, "name": "db", "node": "lab-pve", "state": "running", "cpus": 1, "memory": 536870912,
		          "disks": [{"name": "scsi0", "storage": "local", "volume": "100/vm-100-disk-0.qcow2", "size": 3221225472}],
		          "cards": [{"name": "net0", "mac": "bc:24:11:00:00:01", "bridge": "vmbr0", "vlan": 20}],
		          "snapshots": [], "interfaces": [{"name": "eth0", "mac": "bc:24:11:00:00:01", "addresses": ["192.168.150.50/24"]}],
		          "readAt": "2026-12-01T10:00:00Z"}')
		RETURNING id`, cluster, member).Scan(&guest); err != nil {
		t.Fatalf("add the guest: %v", err)
	}
	return cluster, member, guest
}

func TestClustersAndTheirGuestsShowThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	cluster, member, guestID := f.addCluster(t)
	_, body := f.do(t, http.MethodGet, "/clusters", "")
	list := decode[[]Cluster](t, body)
	if len(list) != 1 || list[0].Id != cluster || list[0].PlatformId != "mhnvtcwukmwyjjsbshvv" || list[0].Status == nil ||
		!list[0].Status.Standalone || len(list[0].Status.Members) != 1 || value(list[0].Status.Members[0].Machine) != member ||
		list[0].Status.Members[0].CpuUsed != 0.25 || len(list[0].Status.Storage) != 2 {
		t.Fatalf("the clusters: %s", body)
	}
	// Its storage, with what backs each, its state, space and guests; its
	// pools, with their disks and last scrub; and its Ceph.
	st := list[0].Status
	local := st.Storage[0]
	if local.Name != "local" || local.Backing != "/var/lib/vz" || len(local.Members) != 1 ||
		local.Members[0] != (StorageOnMember{Member: "lab-pve", State: StorageAvailable, Size: 20 << 30, Used: 6 << 30}) ||
		len(local.Guests) != 1 || local.Guests[0] != (StorageGuest{Machine: guestID, Name: "db", Node: "lab-pve"}) {
		t.Errorf("the storage local: %+v", local)
	}
	if len(st.Pools) != 1 {
		t.Fatalf("the pools: %s", body)
	}
	p := st.Pools[0]
	wantDisks := []PoolDisk{
		{Name: "/dev/vdb", Group: optionalText("mirror-0"), State: "ONLINE", Checksum: 3},
		{Name: "/dev/vdc", Group: optionalText("mirror-0"), State: "REMOVED"},
	}
	if p.Member != "lab-pve" || p.Health != "DEGRADED" || p.Used != 1<<30 || !reflect.DeepEqual(p.Disks, wantDisks) ||
		!slices.Equal(p.Storage, []string{"tank"}) || len(p.Guests) != 0 || p.LastCheck == nil || p.LastCheck.Kind != Scrub ||
		!value(p.LastCheck.At).Equal(time.Date(2026, 12, 5, 10, 49, 40, 0, time.UTC)) || p.ReadError != nil {
		t.Errorf("the pool: %+v", p)
	}
	if len(st.StorageReads) != 1 || st.StorageReads[0].Error != nil || st.Ceph == nil || st.Ceph.Health != "HEALTH_WARN" ||
		!slices.Equal(st.Ceph.Checks, []string{"1 osds down"}) {
		t.Errorf("the reads and Ceph: %+v %+v", st.StorageReads, st.Ceph)
	}
	if resp, _ := f.do(t, http.MethodGet, fmt.Sprintf("/clusters/%d", cluster+1), ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a cluster that is not: %d", resp.StatusCode)
	}
	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d", guestID), "")
	g := decode[Machine](t, body)
	if g.Cluster == nil || g.Cluster.Id != cluster || g.Cluster.Member != nil || value(g.Cluster.Host) != member || !g.Cluster.Majority {
		t.Fatalf("the guest's cluster: %s", body)
	}
	if gg := g.Cluster.Guest; gg == nil || gg.Kind != GuestKindQemu || gg.Id != 100 || gg.State != "running" || value(gg.Cards[0].Vlan) != 20 ||
		!slices.Equal(gg.Interfaces[0].Addresses, []string{"192.168.150.50/24"}) || gg.Disks[0].Size != 3<<30 {
		t.Errorf("the guest: %s", body)
	}
	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d", member), "")
	if m := decode[Machine](t, body); m.Cluster == nil || value(m.Cluster.Member) != "lab-pve" || m.Cluster.Guest != nil {
		t.Errorf("the member's cluster: %s", body)
	}
	// Connecting a cluster through a member Lanvoy does not reach needs
	// credentials.
	resp, body := f.do(t, http.MethodPost, "/clusters/connect", `{"address": "192.168.150.99"}`)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "give credentials that work on it") {
		t.Errorf("connecting without credentials: %d %s", resp.StatusCode, body)
	}
}

func TestAnAdminGivesAndRemovesAClustersScopeThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	cluster, _, _ := f.addCluster(t)
	if _, err := f.db.Superuser.Exec(t.Context(),
		"INSERT INTO accounts.scopes (person_id, cluster_id, level, given_at) VALUES ($1, $2, 'whole', now())", f.grace, cluster); err != nil {
		t.Fatal(err)
	}
	_, bobID := f.newPerson(t, "Bob Example", "bob", "engineer")
	if resp, _ := f.do(t, http.MethodPost, fmt.Sprintf("/people/%d/scopes", bobID), `{"machine": 1, "cluster": 1, "level": "whole"}`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a scope on both a machine and a cluster: %d", resp.StatusCode)
	}
	f.runChange(t, fmt.Sprintf("/people/%d/scopes", bobID), fmt.Sprintf(`{"cluster": %d, "level": "guests"}`, cluster))
	_, body := f.do(t, http.MethodGet, "/people", "")
	people := decode[[]Account](t, body)
	i := slices.IndexFunc(people, func(a Account) bool { return a.Person == bobID })
	if i < 0 || len(people[i].Scopes) != 1 || value(people[i].Scopes[0].Cluster) != cluster || value(people[i].Scopes[0].ClusterName) != "lab-pve" ||
		people[i].Scopes[0].Machine != nil || people[i].Scopes[0].Level != ScopeLevelGuests {
		t.Errorf("the people are %s, want Bob with the guests of lab-pve", body)
	}
	f.runChange(t, fmt.Sprintf("/people/%d/cluster-scopes/%d/remove", bobID, cluster), "")
	_, body = f.do(t, http.MethodGet, "/people", "")
	people = decode[[]Account](t, body)
	if i := slices.IndexFunc(people, func(a Account) bool { return a.Person == bobID }); i < 0 || len(people[i].Scopes) != 0 {
		t.Errorf("after the removal: %s", body)
	}
}

func TestFormingAndChangingMembersArePreviewedThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	cluster, member, _ := f.addCluster(t)
	resp, body := f.do(t, http.MethodPost, "/clusters/form", fmt.Sprintf(
		`{"name": "office", "subnet": 1, "repository": "no-subscription", "members": [{"machine": %d, "disk": "vda", "name": "pve-1"}]}`, member))
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("forming of a machine not inspected: %d %s", resp.StatusCode, body)
	}
	if resp, _ := f.do(t, http.MethodPost, fmt.Sprintf("/clusters/%d/members", cluster+1),
		`{"machine": 1, "disk": "vda", "name": "pve-2", "subnet": 1, "repository": "no-subscription"}`); resp.StatusCode != http.StatusNotFound {
		t.Errorf("adding to a cluster that is not: %d", resp.StatusCode)
	}
	resp, body = f.do(t, http.MethodPost, fmt.Sprintf("/clusters/%d/members/%d/remove", cluster, member), "")
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "the cluster's only member") {
		t.Errorf("removing the only member: %d %s", resp.StatusCode, body)
	}
	if resp, _ := f.do(t, http.MethodPost, fmt.Sprintf("/clusters/%d/members/%d/remove", cluster+1, member), ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("removing from a cluster that is not: %d", resp.StatusCode)
	}
}

func TestGuestsAreCreatedChangedAndDeletedThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	cluster, member, guest := f.addCluster(t)
	create := `{"kind": "qemu", "release": "debian-13", "name": "app", "cpus": 1, "memory": 512, "disk": 4, "storage": "local", "bridge": "vmbr0", "subnet": 1}`
	if resp, _ := f.do(t, http.MethodPost, fmt.Sprintf("/clusters/%d/guests", cluster+1), create); resp.StatusCode != http.StatusNotFound {
		t.Errorf("creating on a cluster that is not: %d", resp.StatusCode)
	}
	// The recorded cluster keeps no API token, which placing a guest needs.
	resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/clusters/%d/guests", cluster), create)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "keeps no API token for the cluster") {
		t.Errorf("creating on a cluster Lanvoy cannot reach: %d %s", resp.StatusCode, body)
	}
	resp, body = f.do(t, http.MethodPost, fmt.Sprintf("/clusters/%d/guests", cluster), strings.Replace(create, `"name": "app"`, `"name": "App"`, 1))
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), `\"App\" is no host name`) {
		t.Errorf("a guest's name that is no host name: %d %s", resp.StatusCode, body)
	}
	if resp, _ := f.do(t, http.MethodGet, fmt.Sprintf("/clusters/%d/room?kind=qemu&memory=512&disk=4&storage=local&bridge=vmbr0", cluster+1), ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("the room on a cluster that is not: %d", resp.StatusCode)
	}

	resp, body = f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/resources", guest), `{"cpus": 2, "memory": 1024, "disk": 2}`)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "disks only grow") {
		t.Errorf("shrinking a disk: %d %s", resp.StatusCode, body)
	}
	resp, body = f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/resources", guest), `{"cpus": 2, "memory": 1024, "disk": 8}`)
	if resp.StatusCode != http.StatusCreated || !strings.Contains(string(body), "Give db 2 processors and 1 GiB of memory, in place of 1 and 512 MiB") ||
		!strings.Contains(string(body), "Grow db's disk scsi0 on local from 3 GiB to 8 GiB, without stopping it") ||
		!strings.Contains(string(body), "so it takes its new processors and memory") {
		t.Errorf("growing a guest: %d %s", resp.StatusCode, body)
	}
	resp, body = f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/resources", member), `{"cpus": 2, "memory": 1024}`)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "lab-pve is no guest of a cluster") {
		t.Errorf("changing a member as a guest: %d %s", resp.StatusCode, body)
	}
	resp, body = f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/delete", guest), "")
	if resp.StatusCode != http.StatusCreated || !strings.Contains(string(body), "Delete the virtual machine db, ID 100, from its cluster with its disks: scsi0, 3 GiB on local") {
		t.Errorf("deleting a guest: %d %s", resp.StatusCode, body)
	}
	if resp, _ := f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/delete", member), ""); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("deleting a member as a guest: %d", resp.StatusCode)
	}
}

func TestMembersGoIntoMaintenanceReturnAndUpdateThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	cluster, member, guest := f.addCluster(t)
	maintenance := fmt.Sprintf("/clusters/%d/members/%d/maintenance", cluster, member)
	back := fmt.Sprintf("/clusters/%d/members/%d/return", cluster, member)
	update := fmt.Sprintf("/clusters/%d/update", cluster)
	type call struct {
		method, path, body string
		status             int
		want               string
	}
	check := func(calls []call) {
		t.Helper()
		for _, c := range calls {
			resp, body := f.do(t, c.method, c.path, c.body)
			if resp.StatusCode != c.status || !strings.Contains(string(body), c.want) {
				t.Errorf("%s %s %s: %d %s, want %d %q", c.method, c.path, c.body, resp.StatusCode, body, c.status, c.want)
			}
		}
	}
	// In a cluster of one, db has nowhere to go.
	check([]call{
		{http.MethodPost, maintenance, `{}`, http.StatusUnprocessableEntity,
			"lab-pve holds guests that cannot move: db (the cluster has no other member); choose to shut them down, or cancel"},
		{http.MethodPost, maintenance, `{"shutDown": true}`, http.StatusCreated,
			"Shut down the virtual machine db through its cluster, since it cannot move off lab-pve (the cluster has no other member)"},
		{http.MethodPost, fmt.Sprintf("/clusters/%d/members/%d/maintenance", cluster, guest), `{}`, http.StatusUnprocessableEntity,
			"db is no member of the cluster lab-pve that Lanvoy reaches"},
		{http.MethodPost, fmt.Sprintf("/clusters/%d/members/%d/maintenance", cluster+100, member), `{}`, http.StatusNotFound, ""},
		{http.MethodPost, back, `{}`, http.StatusUnprocessableEntity, "lab-pve is not in maintenance"},
		{http.MethodPost, fmt.Sprintf("/clusters/%d/update", cluster+100), `{}`, http.StatusNotFound, ""},
	})
	// lab-pve in maintenance, which shut db down.
	for _, s := range []struct {
		sql string
		id  int64
	}{
		{"UPDATE live.machines SET maintenance_since = now() WHERE id = $1", member},
		{`UPDATE live.machines SET guest = jsonb_set(guest, '{state}', '"stopped"') WHERE id = $1`, guest},
	} {
		if _, err := f.db.Superuser.Exec(t.Context(), s.sql, s.id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.db.Superuser.Exec(t.Context(),
		"INSERT INTO live.maintenance_guests (member_id, machine_id, shut_down) VALUES ($1, $2, true)", member, guest); err != nil {
		t.Fatal(err)
	}
	check([]call{
		{http.MethodGet, fmt.Sprintf("/clusters/%d", cluster), "", http.StatusOK, `"shutDown":true`},
		{http.MethodGet, fmt.Sprintf("/machines/%d", member), "", http.StatusOK, `"maintenance":"`},
		{http.MethodPost, maintenance, `{"shutDown": true}`, http.StatusUnprocessableEntity, "lab-pve is in maintenance already"},
		{http.MethodPost, back, `{}`, http.StatusCreated,
			"Return lab-pve from maintenance, so it takes new guests again; the guests that left stay where they went"},
		{http.MethodPost, back, `{}`, http.StatusCreated,
			"Start the virtual machine db through its cluster, as lab-pve's maintenance shut it down"},
		{http.MethodPost, back, `{"moveBack": true}`, http.StatusCreated, `so it takes new guests again"`},
		{http.MethodPost, update, `{}`, http.StatusUnprocessableEntity,
			"lab-pve is in maintenance; return it before updating the cluster, so at most one member is out at a time"},
	})
}

func TestGuestsAreCopiedSnapshottedAndMovedThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	_, member, guest := f.addCluster(t)
	if _, err := f.db.Superuser.Exec(t.Context(), `
		UPDATE live.machines SET guest = jsonb_set(guest, '{snapshots}', '[{"name": "before", "taken": "2026-12-01T09:00:00Z", "description": "the first"}]')
		WHERE id = $1`, guest); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{http.MethodPost, fmt.Sprintf("/machines/%d/clone", guest), `{"name": "db2", "subnet": 1}`, http.StatusUnprocessableEntity,
			"Lanvoy copies only the guests it built, whose systems take a new identity from it; db is not one"},
		{http.MethodPost, fmt.Sprintf("/machines/%d/clone", guest), `{"name": "db2", "subnet": 0}`, http.StatusUnprocessableEntity,
			"a copy needs a subnet of the plan for its address"},
		{http.MethodPost, fmt.Sprintf("/machines/%d/clone", guest), `{"name": "Db 2", "subnet": 1}`, http.StatusUnprocessableEntity, "is no host name"},
		{http.MethodPost, fmt.Sprintf("/machines/%d/clone", guest+100), `{"name": "db2", "subnet": 1}`, http.StatusNotFound, ""},
		{http.MethodPost, fmt.Sprintf("/machines/%d/snapshots", guest), `{"name": "1st"}`, http.StatusUnprocessableEntity,
			"a snapshot's name starts with a letter"},
		{http.MethodPost, fmt.Sprintf("/machines/%d/snapshots", guest), `{"name": "before", "description": "again"}`, http.StatusUnprocessableEntity,
			"db has a snapshot called before already"},
		{http.MethodPost, fmt.Sprintf("/machines/%d/snapshots", guest), `{"name": "second", "description": "` + strings.Repeat("x", 1001) + `"}`,
			http.StatusUnprocessableEntity, "a snapshot's description holds at most 1000 characters"},
		{http.MethodPost, fmt.Sprintf("/machines/%d/snapshots", guest), `{"name": "second"}`, http.StatusUnprocessableEntity,
			"keeps no API token for the cluster"},
		{http.MethodPost, fmt.Sprintf("/machines/%d/snapshots", member), `{"name": "second"}`, http.StatusUnprocessableEntity,
			"lab-pve is no guest of a cluster"},
		{http.MethodPost, fmt.Sprintf("/machines/%d/snapshots/before/rollback", guest), "", http.StatusCreated,
			"Roll the virtual machine db back to its snapshot before, taken 2026-12-01 09:00 UTC: its disk returns to that moment; Proxmox VE stops it first"},
		{http.MethodPost, fmt.Sprintf("/machines/%d/snapshots/after/rollback", guest), "", http.StatusUnprocessableEntity,
			"db has no snapshot called after"},
		{http.MethodPost, fmt.Sprintf("/machines/%d/snapshots/before/delete", guest), "", http.StatusCreated,
			"Delete the snapshot before of the virtual machine db, taken 2026-12-01 09:00 UTC"},
		{http.MethodGet, fmt.Sprintf("/machines/%d/migration", guest), "", http.StatusUnprocessableEntity, "keeps no API token for the cluster"},
		{http.MethodGet, fmt.Sprintf("/machines/%d/migration", guest+100), "", http.StatusNotFound, ""},
		{http.MethodPost, fmt.Sprintf("/machines/%d/migrate", guest), `{"member": "lab-pve"}`, http.StatusUnprocessableEntity, "db is on lab-pve already"},
		{http.MethodPost, fmt.Sprintf("/machines/%d/migrate", guest), `{}`, http.StatusUnprocessableEntity, "keeps no API token for the cluster"},
	} {
		resp, body := f.do(t, c.method, c.path, c.body)
		if resp.StatusCode != c.status || !strings.Contains(string(body), c.want) {
			t.Errorf("%s %s %s: %d %s, want %d %q", c.method, c.path, c.body, resp.StatusCode, body, c.status, c.want)
		}
	}
}
