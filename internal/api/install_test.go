package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestInspectingAndInstallingNeedTheirRequestAndAMachineThatStarts(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	var id int64
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name, distribution, version, kernel, started_at, time_zone)
		VALUES (gen_random_uuid(), '192.168.150.12', 'adopted', now(), now(), 'lab-2', 'debian', '13', '6.12', now(), 'Etc/UTC') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"inspect", "install", "wipe"} {
		if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/%s", id, path), ``); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s without a request: %d %s", path, resp.StatusCode, body)
		}
	}
	var subnet int64
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO facts.subnets (network, gateway, dns_servers, domain, purpose) VALUES ('127.0.0.0/8', NULL, '{}', '', 'tests') RETURNING id`).Scan(&subnet); err != nil {
		t.Fatal(err)
	}
	resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/inspect", id), fmt.Sprintf(`{"subnet": %d}`, subnet))
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "lab-2 has no management interface; connect one first") {
		t.Errorf("inspecting a machine without an interface: %d %s", resp.StatusCode, body)
	}
	resp, body = f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/install", id),
		fmt.Sprintf(`{"release": "debian-13", "disk": "sda", "name": "web-1", "subnet": %d}`, subnet))
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "connect one first") {
		t.Errorf("installing on a machine without an interface: %d %s", resp.StatusCode, body)
	}
	resp, body = f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/wipe", id), fmt.Sprintf(`{"subnet": %d}`, subnet))
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "connect one first") {
		t.Errorf("wiping a machine without an interface: %d %s", resp.StatusCode, body)
	}
}

func TestAMachineShowsItsLastInspection(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	var id int64
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.machines (system_uuid, serial_number, address, state, connected_at, host_name, distribution, version, kernel, time_zone)
		VALUES ('4c4c4544-0042-3510-8051-b4c04f4e3132', 'B51QN12', '', 'observed', now(), 'B51QN12', '', '', '', '') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Superuser.Exec(t.Context(), "UPDATE live.machines SET wiped_at = '2026-11-30T09:00:00Z' WHERE id = $1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Superuser.Exec(t.Context(), `
		INSERT INTO live.inspections (machine_id, inspected_at, report) VALUES ($1, '2026-11-29T10:00:00Z', $2)`, id,
		`{"UUID": "4c4c4544-0042-3510-8051-b4c04f4e3132", "SerialNumber": "B51QN12", "Manufacturer": "Dell Inc.", "Model": "PowerEdge R650",
		  "Reached": "eno1", "NetworkCards": [{"Name": "eno1", "MAC": "b4:96:91:aa:bb:01"}],
		  "Disks": [{"Name": "nvme0n1", "Model": "Dell Ent NVMe", "SerialNumber": "PN0001", "SizeBytes": 960197124096, "Kind": "NVMe", "Transport": "nvme", "Empty": true}]}`); err != nil {
		t.Fatal(err)
	}
	resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d", id), "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	var m Machine
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	i := m.Inspection
	if i == nil || i.Reached != "eno1" || len(i.NetworkCards) != 1 || i.NetworkCards[0].Mac != "b4:96:91:aa:bb:01" ||
		len(i.Disks) != 1 || i.Disks[0].Kind != NVMe || !i.Disks[0].Empty || i.Disks[0].SizeBytes != 960197124096 {
		t.Errorf("the inspection: %+v", i)
	}
	if m.WipedAt == nil || m.WipedAt.UTC().Format(time.RFC3339) != "2026-11-30T09:00:00Z" || m.WipedBy != nil {
		t.Errorf("wiped at %v by %v", m.WipedAt, m.WipedBy)
	}
}

func TestAWipeIsPreviewedThroughAStickWaitingOnTheMachine(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	var machine, subnet, stick int64
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.machines (system_uuid, serial_number, address, state, connected_at, host_name, distribution, version, kernel, time_zone)
		VALUES (gen_random_uuid(), 'MX2041', '', 'observed', now(), 'MX2041', '', '', '', '') RETURNING id`).Scan(&machine); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO facts.subnets (network, gateway, dns_servers, domain, purpose) VALUES ('127.0.0.0/8', NULL, '{}', '', 'tests') RETURNING id`).Scan(&subnet); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.sticks (made_by, made_at, expires_at, subnet_id, address, token_hash, machine_id, started_at)
		VALUES ($1, now(), now() + interval '1 day', $2, '127.0.0.41', '\x01', $3, now()) RETURNING id`, f.grace, subnet, machine).Scan(&stick); err != nil {
		t.Fatal(err)
	}
	resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/wipe", machine), fmt.Sprintf(`{"subnet": %d}`, subnet))
	if resp.StatusCode != http.StatusCreated || !strings.Contains(body, fmt.Sprintf("Wipe every disk of MX2041 through Lanvoy's boot image, running from USB stick %d at 127.0.0.41,", stick)) {
		t.Errorf("previewing the wipe: %d %s", resp.StatusCode, body)
	}
}
