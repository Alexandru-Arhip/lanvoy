package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/ipmi/ipmitest"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish/redfishtest"
)

func TestConnectingAManagementInterfaceIsPreviewedWithItsCertificate(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	i := redfishtest.New(t, "admin", "secret", management.Hardware{
		Identity: management.Identity{UUID: "4c4c4544-0042-3510-8051-b4c04f4e3132", SerialNumber: "B51QN12"},
	})
	resp, body := f.do(t, http.MethodPost, "/credentials", `{"username": "admin", "password": "secret"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("credentials: %d %s", resp.StatusCode, body)
	}
	handle := decode[CredentialsHandle](t, body).Handle

	resp, body = f.do(t, http.MethodPost, "/machines/connect-interface", fmt.Sprintf(`{"protocol": "redfish", "address": %q, "credentials": %q}`, i.Address(), handle))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("preview: %d %s", resp.StatusCode, body)
	}
	change := decode[Previewed](t, body).Change
	resp, body = f.do(t, http.MethodGet, fmt.Sprintf("/changes/%d", change), "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Record the machine B51QN12") || !strings.Contains(body, i.Fingerprint()) {
		t.Errorf("the preview: %d %s", resp.StatusCode, body)
	}

	if resp, body := f.do(t, http.MethodPost, "/machines/connect-interface", fmt.Sprintf(`{"protocol": "redfish", "address": "https://%s", "credentials": %q}`, i.Address(), handle)); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("an address with a scheme: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, "/machines/connect-interface", fmt.Sprintf(`{"protocol": "snmp", "address": %q, "credentials": %q}`, i.Address(), handle)); resp.StatusCode != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "over Redfish or IPMI") {
		t.Errorf("another protocol: %d %s", resp.StatusCode, body)
	}
}

func TestConnectingAnIPMIInterfaceIsPreviewedWithItsCipherSuite(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	i := ipmitest.New(t, "admin", "secret")
	resp, body := f.do(t, http.MethodPost, "/credentials", `{"username": "admin", "password": "secret"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("credentials: %d %s", resp.StatusCode, body)
	}
	handle := decode[CredentialsHandle](t, body).Handle
	resp, body = f.do(t, http.MethodPost, "/machines/connect-interface", fmt.Sprintf(`{"protocol": "ipmi", "address": %q, "credentials": %q}`, i.Address(), handle))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("preview: %d %s", resp.StatusCode, body)
	}
	change := decode[Previewed](t, body).Change
	resp, body = f.do(t, http.MethodGet, fmt.Sprintf("/changes/%d", change), "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Record the machine PS-0001") ||
		!strings.Contains(body, "which signs and encrypts with cipher suite 17") {
		t.Errorf("the preview: %d %s", resp.StatusCode, body)
	}
}

func TestPowerActionsNeedAMachineWithAManagementInterface(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	if resp, body := f.do(t, http.MethodPost, "/power-on", `{"machines": [999]}`); resp.StatusCode != http.StatusNotFound {
		t.Errorf("an unknown machine: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, "/force-off", `{"machines": []}`); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("no machine: %d %s", resp.StatusCode, body)
	}
	var id int64
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name, distribution, version, kernel, started_at, time_zone)
		VALUES (gen_random_uuid(), '192.168.150.12', 'adopted', now(), now(), 'lab-2', 'debian', '13', '6.12', now(), 'Etc/UTC') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if resp, body := f.do(t, http.MethodPost, "/shut-down", fmt.Sprintf(`{"machines": [%d]}`, id)); resp.StatusCode != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "lab-2 has no management interface; connect one first") {
		t.Errorf("a machine without an interface: %d %s", resp.StatusCode, body)
	}
}

func TestAMachineKnownThroughItsInterfaceShowsItsHardwareAndNoSystem(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	var id int64
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.machines (system_uuid, serial_number, address, state, connected_at, host_name, distribution, version, kernel, time_zone)
		VALUES ('4c4c4544-0042-3510-8051-b4c04f4e3132', 'B51QN12', '', 'observed', now(), 'B51QN12', '', '', '', '') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Superuser.Exec(t.Context(), `
		INSERT INTO live.machine_interfaces (machine_id, protocol, address, certificate, username, password, system_path, uuid, serial_number,
		                                     connected_at, read_at, power, health, hardware, hardware_read_at)
		VALUES ($1, 'redfish', '10.0.10.21', 'AB:CD', 'lanvoy', '\x00', '/redfish/v1/Systems/1', '4c4c4544-0042-3510-8051-b4c04f4e3132', 'B51QN12',
		        now(), now(), 'On', 'OK', $2, now())`, id,
		management.Hardware{Identity: management.Identity{Manufacturer: "Dell Inc."}, Firmware: []management.Firmware{{Name: "BIOS", Version: "1.10.2"}}}); err != nil {
		t.Fatal(err)
	}
	resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d", id), "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the machine: %d %s", resp.StatusCode, body)
	}
	m := decode[Machine](t, body)
	mi := m.ManagementInterface
	if m.OsReached || m.ReadAt != nil || m.StartedAt != nil || m.SerialNumber != "B51QN12" || mi == nil {
		t.Fatalf("machine: %+v", m)
	}
	if mi.Power != "On" || mi.Address != "10.0.10.21" || mi.Hardware == nil || mi.Hardware.Manufacturer != "Dell Inc." ||
		len(mi.Hardware.Firmware) != 1 || mi.Hardware.Disks == nil {
		t.Errorf("interface: %+v, hardware %+v", mi, mi.Hardware)
	}
	if strings.Contains(body, "password") {
		t.Error("the machine's API form names a password")
	}
	if mi.CipherSuite != nil || mi.Protocol != ManagementInterfaceProtocolRedfish {
		t.Errorf("a Redfish interface: protocol %s, cipher suite %v", mi.Protocol, mi.CipherSuite)
	}

	if _, err := f.db.Superuser.Exec(t.Context(), `
		UPDATE live.machine_interfaces SET protocol = 'ipmi', certificate = '', system_path = '', cipher_suite = 3 WHERE machine_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d", id), "")
	if mi := decode[Machine](t, body).ManagementInterface; mi.Protocol != ManagementInterfaceProtocolIpmi || mi.CipherSuite == nil || *mi.CipherSuite != 3 || mi.Certificate != "" {
		t.Errorf("an IPMI interface: %+v", mi)
	}
}
