// Package redfishtest is a pretend management interface for tests: a
// Redfish service over HTTPS, with a certificate of its own, that manages
// one system with the hardware a test gives it, keeps accounts, switches the
// power as asked, and starts the system from a virtual CD.
package redfishtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish"
)

// System is what the pretend interface's system is now.
type System struct {
	Hardware management.Hardware
	Power    string
	Health   management.Health
	// Listens: the operating system answers the power button, so a
	// graceful shutdown or restart happens.
	Listens bool
	// NoInventory: the interface keeps no firmware inventory, and gives the
	// BIOS's version on the system and its own on its manager.
	NoInventory bool
	// Slots: accounts live in fixed slots, which only PATCH fills.
	Slots bool
	// SerialOverIPMI: the manager's serial console is reached over IPMI,
	// which listens on IPMIPort; zero for IPMI over the network off.
	SerialOverIPMI bool
	IPMIPort       int
	// NoVirtualMedia: the interface offers no CD; MediaUnderManager lists
	// it under the manager, as older interfaces do; MediaAsProperty takes
	// an image as a property, without the InsertMedia action.
	NoVirtualMedia, MediaUnderManager, MediaAsProperty bool
	// CD is the address of the image in the virtual CD; empty for none.
	CD string
	// BootOnceFromCD: the next start is from the CD. KeepsCDFirst starts
	// the system from its CD each time once asked, as sushy-tools does.
	BootOnceFromCD, KeepsCDFirst bool
	// SwitchesOff, where set, is given the address of each image the system
	// starts from, and reports whether what the image runs switches the
	// system off as it ends, as an installer does.
	SwitchesOff func(image string) bool
	// Fail answers the paths it holds with their status.
	Fail map[string]int
}

type account struct {
	user, password, role string
	enabled              bool
}

// Interface is a pretend management interface.
type Interface struct {
	srv *httptest.Server

	mu       sync.Mutex
	cert     tls.Certificate
	system   System
	accounts []*account
	requests []string
	resets   []string
	starts   []string
}

// New starts a pretend interface whose system has hw, powered off and
// healthy, with one account, username with password, and four empty slots.
// It stops when the test ends.
func New(t testing.TB, username, password string, hw management.Hardware) *Interface {
	t.Helper()
	f := &Interface{
		cert:     certificate(t),
		system:   System{Hardware: hw, Power: management.PowerOff, Health: management.OK, Listens: true},
		accounts: []*account{{user: username, password: password, role: redfish.Administrator, enabled: true}, {}, {}, {}, {}},
	}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	// A client refusing a changed certificate is what tests look for.
	f.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{f.cert},
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return &tls.Config{Certificates: []tls.Certificate{f.cert}, MinVersion: tls.VersionTLS12}, nil
		},
		MinVersion: tls.VersionTLS12,
	}
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

// certificate makes a self-signed certificate, as management interfaces
// carry.
func certificate(t testing.TB) tls.Certificate {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	template := x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "pretend management interface"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// Address returns where the interface listens.
func (f *Interface) Address() string {
	return strings.TrimPrefix(f.srv.URL, "https://")
}

// Fingerprint returns the fingerprint of the certificate it shows now.
func (f *Interface) Fingerprint() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return redfish.Fingerprint(f.cert.Certificate[0])
}

// NewCertificate has it show another certificate from now on.
func (f *Interface) NewCertificate(t testing.TB) {
	c := certificate(t)
	f.mu.Lock()
	f.cert = c
	f.mu.Unlock()
	f.srv.CloseClientConnections()
}

// Update changes its system.
func (f *Interface) Update(change func(*System)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.system)
}

// System returns its system as it is now.
func (f *Interface) System() System {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.system
}

// Password returns the password and role of an account, if it exists.
func (f *Interface) Password(user string) (password, role string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.accounts {
		if a.user == user && user != "" {
			return a.password, a.role, true
		}
	}
	return "", "", false
}

// Requests returns the requests it answered, as "METHOD path".
func (f *Interface) Requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// Resets returns the resets it was asked for, in order.
func (f *Interface) Resets() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.resets)
}

// Starts returns what the system started from, each time it started: the
// address of the CD's image, or nothing for its disk.
func (f *Interface) Starts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.starts)
}

// start starts the system: from its CD once, if asked, and otherwise from
// its disk. It leaves the system on, unless what the CD's image runs
// switches it off at once.
func (f *Interface) start() {
	from := ""
	if f.system.BootOnceFromCD && f.system.CD != "" {
		from = f.system.CD
	}
	if !f.system.KeepsCDFirst {
		f.system.BootOnceFromCD = false
	}
	f.starts = append(f.starts, from)
	f.system.Power = management.PowerOn
	if from != "" && f.system.SwitchesOff != nil && f.system.SwitchesOff(from) {
		f.system.Power = management.PowerOff
	}
}

func (f *Interface) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	path := strings.TrimSuffix(r.URL.Path, "/")
	if path != "/redfish/v1" && !f.signedIn(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if status, ok := f.system.Fail[path]; ok {
		fail(w, status, "pretend failure")
		return
	}
	switch r.Method {
	case http.MethodGet:
		body, ok := f.resource(path)
		if !ok {
			fail(w, http.StatusNotFound, "no such resource")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	case http.MethodPost:
		f.post(w, r, path)
	case http.MethodPatch:
		f.patch(w, r, path)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *Interface) signedIn(r *http.Request) bool {
	user, password, ok := r.BasicAuth()
	if !ok {
		return false
	}
	return slices.ContainsFunc(f.accounts, func(a *account) bool {
		return a.user != "" && a.user == user && a.password == password && a.enabled
	})
}

func fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
		"code": "Base.1.0.GeneralError", "message": message,
		"@Message.ExtendedInfo": []map[string]string{{"Message": message}},
	}})
}

func link(path string) map[string]string { return map[string]string{"@odata.id": path} }

func links(prefix string, n int) map[string]any {
	members := make([]map[string]string, n)
	for i := range members {
		members[i] = link(fmt.Sprintf("%s/%d", prefix, i))
	}
	return map[string]any{"@odata.id": prefix, "Members": members, "Members@odata.count": n}
}

func status(h management.Health) map[string]any {
	return map[string]any{"State": "Enabled", "Health": string(h)}
}

const (
	systems = "/redfish/v1/Systems"
	system  = systems + "/1"
	chassis = "/redfish/v1/Chassis/1"
	manager = "/redfish/v1/Managers/1"
	cd      = "/VirtualMedia/Cd"
	accts   = "/redfish/v1/AccountService/Accounts"
	firmw   = "/redfish/v1/UpdateService/FirmwareInventory"
)

// index returns the number after prefix in path.
func index(path, prefix string) (int, bool) {
	rest, ok := strings.CutPrefix(path, prefix+"/")
	if !ok {
		return 0, false
	}
	i, err := strconv.Atoi(rest)
	return i, err == nil && i >= 0
}

func (f *Interface) resource(path string) (any, bool) {
	hw := f.system.Hardware
	switch path {
	case "/redfish/v1":
		return map[string]any{
			"Systems": link(systems), "AccountService": link("/redfish/v1/AccountService"),
			"UpdateService": link("/redfish/v1/UpdateService"),
		}, true
	case systems:
		return map[string]any{"@odata.id": systems, "Members": []map[string]string{link(system)}}, true
	case system:
		return f.systemResource(), true
	case system + "/Processors":
		return links(path, len(hw.Processors)), true
	case system + "/Memory":
		return links(path, len(hw.Memory)), true
	case system + "/Storage":
		return links(path, 1), true
	case system + "/Storage/0":
		drives := make([]map[string]string, len(hw.Disks))
		for i := range drives {
			drives[i] = link(fmt.Sprintf("%s/Drives/%d", path, i))
		}
		return map[string]any{"Drives": drives}, true
	case system + "/EthernetInterfaces":
		return links(path, len(hw.NetworkCards)), true
	case chassis:
		return map[string]any{"Thermal": link(chassis + "/Thermal"), "Power": link(chassis + "/Power")}, true
	case chassis + "/Thermal":
		var temps, fans []map[string]any
		for _, s := range hw.Sensors {
			reading, _ := strconv.ParseFloat(strings.Fields(s.Reading + " 0")[0], 64)
			switch s.Kind {
			case management.Temperature:
				temps = append(temps, map[string]any{"Name": s.Name, "ReadingCelsius": reading, "Status": status(s.Health)})
			case management.Fan:
				fans = append(fans, map[string]any{"Name": s.Name, "Reading": reading, "ReadingUnits": "RPM", "Status": status(s.Health)})
			}
		}
		return map[string]any{"Temperatures": temps, "Fans": fans}, true
	case chassis + "/Power":
		var supplies []map[string]any
		for _, s := range hw.Sensors {
			if s.Kind == management.PowerSupply {
				supplies = append(supplies, map[string]any{"Name": s.Name, "Status": status(s.Health)})
			}
		}
		return map[string]any{"PowerSupplies": supplies}, true
	case system + "/VirtualMedia", manager + "/VirtualMedia":
		if f.mediaAt() != strings.TrimSuffix(path, "/VirtualMedia") {
			return nil, false
		}
		return map[string]any{"@odata.id": path, "Members": []map[string]string{link(path + "/Floppy"), link(path + "/Cd")}}, true
	case system + "/VirtualMedia/Floppy", manager + "/VirtualMedia/Floppy":
		return map[string]any{"@odata.id": path, "MediaTypes": []string{"Floppy", "USBStick"}, "Inserted": false}, true
	case system + cd, manager + cd:
		if f.mediaAt()+cd != path {
			return nil, false
		}
		m := map[string]any{"@odata.id": path, "MediaTypes": []string{"CD", "DVD"}, "Image": f.system.CD,
			"Inserted": f.system.CD != "", "WriteProtected": true}
		if !f.system.MediaAsProperty {
			m["Actions"] = map[string]any{
				"#VirtualMedia.InsertMedia": map[string]string{"target": path + "/Actions/VirtualMedia.InsertMedia"},
				"#VirtualMedia.EjectMedia":  map[string]string{"target": path + "/Actions/VirtualMedia.EjectMedia"},
			}
		}
		return m, true
	case manager:
		types := []string{"SSH"}
		if f.system.SerialOverIPMI {
			types = append(types, "IPMI")
		}
		m := map[string]any{"ManagerType": "BMC", "NetworkProtocol": link(manager + "/NetworkProtocol"),
			"SerialConsole": map[string]any{"ServiceEnabled": true, "ConnectTypesSupported": types}}
		if f.system.NoInventory {
			m["FirmwareVersion"] = f.firmware("Management interface")
		}
		if f.mediaAt() == manager {
			m["VirtualMedia"] = link(manager + "/VirtualMedia")
		}
		return m, true
	case manager + "/NetworkProtocol":
		return map[string]any{"IPMI": map[string]any{"ProtocolEnabled": f.system.IPMIPort != 0, "Port": f.system.IPMIPort}}, true
	case "/redfish/v1/UpdateService":
		return map[string]any{"FirmwareInventory": link(firmw)}, true
	case firmw:
		if f.system.NoInventory {
			return links(firmw, 0), true
		}
		return links(firmw, len(hw.Firmware)), true
	case "/redfish/v1/AccountService":
		return map[string]any{"Accounts": link(accts)}, true
	case accts:
		return links(accts, len(f.accounts)), true
	}
	if i, ok := index(path, system+"/Processors"); ok && i < len(hw.Processors) {
		p := hw.Processors[i]
		return map[string]any{"Id": strconv.Itoa(i), "Socket": p.Name, "ProcessorType": "CPU", "Model": p.Model,
			"TotalCores": p.Cores, "TotalThreads": p.Threads, "Status": status(p.Health)}, true
	}
	if i, ok := index(path, system+"/Memory"); ok && i < len(hw.Memory) {
		m := hw.Memory[i]
		return map[string]any{"Id": strconv.Itoa(i), "DeviceLocator": m.Name, "CapacityMiB": m.CapacityMiB,
			"MemoryDeviceType": m.Type, "Status": status(m.Health)}, true
	}
	if i, ok := index(path, system+"/Storage/0/Drives"); ok && i < len(hw.Disks) {
		d := hw.Disks[i]
		return map[string]any{"Id": strconv.Itoa(i), "Name": d.Name, "Model": d.Model, "SerialNumber": d.SerialNumber,
			"CapacityBytes": d.CapacityBytes, "MediaType": d.Media, "Status": status(d.Health)}, true
	}
	if i, ok := index(path, system+"/EthernetInterfaces"); ok && i < len(hw.NetworkCards) {
		n := hw.NetworkCards[i]
		return map[string]any{"Id": n.Name, "MACAddress": n.MAC, "SpeedMbps": n.SpeedMbps, "LinkStatus": n.Link, "Status": status(n.Health)}, true
	}
	if i, ok := index(path, firmw); ok && i < len(hw.Firmware) && !f.system.NoInventory {
		return map[string]any{"Id": strconv.Itoa(i), "Name": hw.Firmware[i].Name, "Version": hw.Firmware[i].Version}, true
	}
	if i, ok := index(path, accts); ok && i < len(f.accounts) {
		a := f.accounts[i]
		return map[string]any{"@odata.id": path, "UserName": a.user, "RoleId": a.role, "Enabled": a.enabled}, true
	}
	return nil, false
}

// mediaAt returns where the interface lists virtual media, or nothing.
func (f *Interface) mediaAt() string {
	switch {
	case f.system.NoVirtualMedia:
		return ""
	case f.system.MediaUnderManager:
		return manager
	}
	return system
}

func (f *Interface) firmware(name string) string {
	for _, fw := range f.system.Hardware.Firmware {
		if fw.Name == name {
			return fw.Version
		}
	}
	return ""
}

func (f *Interface) systemResource() map[string]any {
	hw := f.system.Hardware
	s := map[string]any{
		"@odata.id": system, "UUID": hw.UUID, "SerialNumber": hw.SerialNumber,
		"Manufacturer": hw.Manufacturer, "Model": hw.Model, "HostName": hw.HostName, "Name": hw.Name,
		"PowerState":    f.system.Power,
		"Status":        map[string]any{"State": "Enabled", "Health": string(f.system.Health), "HealthRollup": string(f.system.Health)},
		"MemorySummary": map[string]any{"TotalSystemMemoryGiB": hw.MemoryGiB},
		"Processors":    link(system + "/Processors"), "Memory": link(system + "/Memory"),
		"Storage": link(system + "/Storage"), "EthernetInterfaces": link(system + "/EthernetInterfaces"),
		"Links": map[string]any{"Chassis": []map[string]string{link(chassis)}, "ManagedBy": []map[string]string{link(manager)}},
		"Actions": map[string]any{"#ComputerSystem.Reset": map[string]any{
			"target":                            system + "/Actions/ComputerSystem.Reset",
			"ResetType@Redfish.AllowableValues": []string{"On", "ForceOff", "GracefulShutdown", "GracefulRestart", "ForceRestart"},
		}},
	}
	if f.system.NoInventory {
		s["BiosVersion"] = f.firmware("BIOS")
	}
	if f.mediaAt() == system {
		s["VirtualMedia"] = link(system + "/VirtualMedia")
	}
	target, enabled := "None", "Disabled"
	if f.system.BootOnceFromCD {
		target, enabled = "Cd", "Once"
	}
	s["Boot"] = map[string]any{"BootSourceOverrideTarget": target, "BootSourceOverrideEnabled": enabled,
		"BootSourceOverrideTarget@Redfish.AllowableValues": []string{"None", "Pxe", "Cd", "Hdd"}}
	return s
}

func (f *Interface) post(w http.ResponseWriter, r *http.Request, path string) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		fail(w, http.StatusBadRequest, "no JSON body")
		return
	}
	switch path {
	case system + "/Actions/ComputerSystem.Reset":
		kind, _ := body["ResetType"].(string)
		f.resets = append(f.resets, kind)
		switch kind {
		case redfish.On:
			if f.system.Power != management.PowerOn {
				f.start()
			}
		case redfish.ForceOff:
			f.system.Power = management.PowerOff
		case redfish.GracefulShutdown:
			if f.system.Listens {
				f.system.Power = management.PowerOff
			}
		case redfish.GracefulRestart:
			if f.system.Power == management.PowerOn && f.system.Listens {
				f.start()
			}
		default:
			fail(w, http.StatusBadRequest, "unknown reset "+kind)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case accts:
		if f.system.Slots {
			fail(w, http.StatusMethodNotAllowed, "accounts live in fixed slots")
			return
		}
		user, _ := body["UserName"].(string)
		password, _ := body["Password"].(string)
		role, _ := body["RoleId"].(string)
		if user == "" || password == "" {
			fail(w, http.StatusBadRequest, "UserName and Password are required")
			return
		}
		f.accounts = append(f.accounts, &account{user: user, password: password, role: role, enabled: true})
		w.Header().Set("Location", fmt.Sprintf("%s/%d", accts, len(f.accounts)-1))
		w.WriteHeader(http.StatusCreated)
	case f.mediaAt() + cd + "/Actions/VirtualMedia.InsertMedia":
		image, _ := body["Image"].(string)
		if image == "" {
			fail(w, http.StatusBadRequest, "Image is required")
			return
		}
		f.system.CD = image
		w.WriteHeader(http.StatusNoContent)
	case f.mediaAt() + cd + "/Actions/VirtualMedia.EjectMedia":
		f.system.CD = ""
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *Interface) patch(w http.ResponseWriter, r *http.Request, path string) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		fail(w, http.StatusBadRequest, "no JSON body")
		return
	}
	switch {
	case path == system:
		boot, _ := body["Boot"].(map[string]any)
		if boot["BootSourceOverrideTarget"] != "Cd" || boot["BootSourceOverrideEnabled"] != "Once" {
			fail(w, http.StatusBadRequest, "the pretend interface starts once from its CD alone")
			return
		}
		f.system.BootOnceFromCD = true
		w.WriteHeader(http.StatusNoContent)
		return
	case f.system.MediaAsProperty && path == f.mediaAt()+cd:
		image, _ := body["Image"].(string)
		f.system.CD = image
		if inserted, ok := body["Inserted"].(bool); ok && !inserted {
			f.system.CD = ""
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	i, ok := index(path, accts)
	if !ok || i >= len(f.accounts) {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	a := f.accounts[i]
	if user, ok := body["UserName"].(string); ok {
		a.user = user
	}
	if password, ok := body["Password"].(string); ok {
		a.password = password
	}
	if role, ok := body["RoleId"].(string); ok {
		a.role = role
	}
	if enabled, ok := body["Enabled"].(bool); ok {
		a.enabled = enabled
	}
	w.WriteHeader(http.StatusNoContent)
}
