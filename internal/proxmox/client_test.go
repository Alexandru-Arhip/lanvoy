package proxmox_test

import (
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

const tokenID = "lanvoy@pam!lanvoy" //nolint:gosec // A token's name, not its secret.

func twoMembers() proxmoxtest.State {
	return proxmoxtest.State{
		ID: "mhnvtcwukmwyjjsbshvv", Name: "office", Quorate: true,
		Members: []proxmoxtest.Member{
			{Name: "pve-2", Address: "192.168.150.22", Online: false, CPUs: 4, Memory: 8 << 30},
			{Name: "pve-1", Address: "192.168.150.21", Online: true, CPUs: 8, Memory: 16 << 30, Used: 4 << 30, Disk: 100 << 30},
		},
		Guests: []proxmoxtest.Guest{
			{ID: 101, Kind: proxmox.Container, Name: "web", Node: "pve-1", State: "running", CPUs: 1, Memory: 512 << 20,
				Cards:      []proxmox.Card{{Name: "net0", MAC: "bc:24:11:00:00:02", Bridge: "vmbr0", VLAN: 20}},
				Disks:      []proxmox.Disk{{Name: "rootfs", Storage: "local-lvm", Volume: "vm-101-disk-0", Size: 8 << 30}},
				Interfaces: []proxmox.Interface{{Name: "eth0", MAC: "bc:24:11:00:00:02", Addresses: []string{"192.168.20.5/24"}}}},
			{ID: 100, UID: "akqrgcd56vohpafjqfk4", Kind: proxmox.VirtualMachine, Name: "db", Node: "pve-1", State: "running", CPUs: 2, Memory: 2 << 30,
				UUID: "6f1c2a9e-0000-4000-8000-000000000100", Agent: true,
				Cards: []proxmox.Card{{Name: "net0", MAC: "bc:24:11:00:00:01", Bridge: "vmbr0"}},
				Disks: []proxmox.Disk{{Name: "scsi0", Storage: "local-lvm", Volume: "vm-100-disk-0", Size: 32 << 30}},
				Interfaces: []proxmox.Interface{{Name: "eth0", MAC: "bc:24:11:00:00:01",
					Addresses: []string{"192.168.150.50/24", "fe80::be24:11ff:fe00:1/64"}}},
				Snapshots: []proxmox.Snapshot{{Name: "before-upgrade", Taken: time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC), Description: "the old kernel"}}},
		},
	}
}

func client(t *testing.T, c *proxmoxtest.Cluster, addresses ...string) *proxmox.Client {
	t.Helper()
	if len(addresses) == 0 {
		addresses = []string{c.Address()}
	}
	cl, err := proxmox.New(addresses, tokenID, c.AddToken(tokenID), c.Authority())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	return cl
}

func TestAClusterReadsItsStatusAndResources(t *testing.T) {
	c := proxmoxtest.New(t, twoMembers())
	cl := client(t, c)
	status, err := cl.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := proxmox.Status{ID: "mhnvtcwukmwyjjsbshvv", Name: "office", Quorate: true, Members: []proxmox.Member{
		{Name: "pve-1", Address: "192.168.150.21", Online: true},
		{Name: "pve-2", Address: "192.168.150.22", Online: false},
	}}
	if !reflect.DeepEqual(status, want) {
		t.Errorf("status:\n got %+v\nwant %+v", status, want)
	}
	r, err := cl.Resources(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Members) != 2 || r.Members[0].Name != "pve-1" || r.Members[0].Memory != 16<<30 || r.Members[0].MemoryUsed != 4<<30 || !r.Members[0].Online || r.Members[1].Online {
		t.Errorf("members: %+v", r.Members)
	}
	wantGuests := []proxmox.GuestResources{
		{ID: 100, UID: "akqrgcd56vohpafjqfk4", Kind: proxmox.VirtualMachine, Name: "db", Node: "pve-1", State: "running", CPUs: 2, Memory: 2 << 30, Disk: 32 << 30},
		{ID: 101, Kind: proxmox.Container, Name: "web", Node: "pve-1", State: "running", CPUs: 1, Memory: 512 << 20, Disk: 8 << 30},
	}
	if !reflect.DeepEqual(r.Guests, wantGuests) {
		t.Errorf("guests:\n got %+v\nwant %+v", r.Guests, wantGuests)
	}
}

func TestAStandaloneMemberIsAClusterOfOne(t *testing.T) {
	c := proxmoxtest.New(t, proxmoxtest.State{ID: "aaaabbbbccccddddeeee", Members: []proxmoxtest.Member{{Name: "lab-pve", Address: "192.168.150.14", Online: true}}})
	status, err := client(t, c).Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !status.Standalone || !status.Quorate || status.ID != "aaaabbbbccccddddeeee" || status.Name != "" || len(status.Members) != 1 {
		t.Errorf("status: %+v", status)
	}
}

func TestAClusterWithoutAnIDIsRefused(t *testing.T) {
	state := twoMembers()
	state.ID = ""
	c := proxmoxtest.New(t, state)
	_, err := client(t, c).Status(t.Context())
	if err == nil || !strings.Contains(err.Error(), "pve-cluster 9.1.13") {
		t.Errorf("a cluster without an ID: %v", err)
	}
}

func TestAGuestReadsItsConfigurationSnapshotsAndAddresses(t *testing.T) {
	c := proxmoxtest.New(t, twoMembers())
	cl := client(t, c)
	vm, err := cl.Config(t.Context(), "pve-1", proxmox.VirtualMachine, 100)
	if err != nil {
		t.Fatal(err)
	}
	wantVM := proxmox.Config{
		UUID:  "6f1c2a9e-0000-4000-8000-000000000100",
		Cards: []proxmox.Card{{Name: "net0", MAC: "bc:24:11:00:00:01", Bridge: "vmbr0"}},
		Disks: []proxmox.Disk{{Name: "scsi0", Storage: "local-lvm", Volume: "vm-100-disk-0", Size: 32 << 30}},
		CPUs:  2, Memory: 2 << 30, Agent: true,
	}
	if !reflect.DeepEqual(vm, wantVM) {
		t.Errorf("virtual machine:\n got %+v\nwant %+v", vm, wantVM)
	}
	ct, err := cl.Config(t.Context(), "pve-1", proxmox.Container, 101)
	if err != nil {
		t.Fatal(err)
	}
	wantCT := proxmox.Config{
		Cards: []proxmox.Card{{Name: "net0", MAC: "bc:24:11:00:00:02", Bridge: "vmbr0", VLAN: 20}},
		Disks: []proxmox.Disk{{Name: "rootfs", Storage: "local-lvm", Volume: "vm-101-disk-0", Size: 8 << 30}},
		CPUs:  1, Memory: 512 << 20,
	}
	if !reflect.DeepEqual(ct, wantCT) {
		t.Errorf("container:\n got %+v\nwant %+v", ct, wantCT)
	}
	if state, err := cl.State(t.Context(), "pve-1", proxmox.Container, 101); err != nil || state != "running" {
		t.Errorf("the container's state: %q %v", state, err)
	}
	snaps, err := cl.Snapshots(t.Context(), "pve-1", proxmox.VirtualMachine, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 1 || snaps[0].Name != "before-upgrade" || snaps[0].Description != "the old kernel" || !snaps[0].Taken.Equal(time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("snapshots: %+v", snaps)
	}
	addrs, err := cl.Interfaces(t.Context(), "pve-1", proxmox.VirtualMachine, 100)
	if err != nil {
		t.Fatal(err)
	}
	wantAddrs := []proxmox.Interface{{Name: "eth0", MAC: "bc:24:11:00:00:01", Addresses: []string{"192.168.150.50/24", "fe80::be24:11ff:fe00:1/64"}}}
	if !reflect.DeepEqual(addrs, wantAddrs) {
		t.Errorf("virtual machine's interfaces:\n got %+v\nwant %+v", addrs, wantAddrs)
	}
	addrs, err = cl.Interfaces(t.Context(), "pve-1", proxmox.Container, 101)
	if err != nil {
		t.Fatal(err)
	}
	if len(addrs) != 1 || addrs[0].MAC != "bc:24:11:00:00:02" || !reflect.DeepEqual(addrs[0].Addresses, []string{"192.168.20.5/24"}) {
		t.Errorf("container's interfaces: %+v", addrs)
	}
	c.Update(func(s *proxmoxtest.State) { s.Guests[1].Agent = false })
	if _, err := cl.Interfaces(t.Context(), "pve-1", proxmox.VirtualMachine, 100); !errors.Is(err, proxmox.ErrNoAgent) {
		t.Errorf("without the guest agent: %v", err)
	}
}

func TestConfigurationsAreReadAsProxmoxWritesThem(t *testing.T) {
	// As lab-pve's qm and pct write them.
	for _, tc := range []struct {
		name, kind string
		values     map[string]string
		want       proxmox.Config
	}{
		{"a virtual machine", proxmox.VirtualMachine, map[string]string{
			"smbios1": "uuid=0B8E2C3A-1D2E-4F5A-9B8C-7D6E5F4A3B2C", "net0": "virtio=BC:24:11:AA:BB:CC,bridge=vmbr0,firewall=1,tag=20",
			"net1": "e1000=BC:24:11:AA:BB:CD,bridge=vmbr1", "scsi0": "local-lvm:vm-100-disk-0,iothread=1,size=8G",
			"efidisk0": "local-lvm:vm-100-disk-1,efitype=4m,size=4M", "ide2": "local:iso/debian.iso,media=cdrom,size=663M",
			"cores": "2", "sockets": "2", "memory": "current=2048", "agent": "enabled=1,fstrim_cloned_disks=1",
		}, proxmox.Config{
			UUID: "0b8e2c3a-1d2e-4f5a-9b8c-7d6e5f4a3b2c",
			Cards: []proxmox.Card{{Name: "net0", MAC: "bc:24:11:aa:bb:cc", Bridge: "vmbr0", VLAN: 20},
				{Name: "net1", MAC: "bc:24:11:aa:bb:cd", Bridge: "vmbr1"}},
			Disks: []proxmox.Disk{{Name: "efidisk0", Storage: "local-lvm", Volume: "vm-100-disk-1", Size: 4 << 20},
				{Name: "scsi0", Storage: "local-lvm", Volume: "vm-100-disk-0", Size: 8 << 30}},
			CPUs: 4, Memory: 2 << 30, Agent: true,
		}},
		{"a virtual machine left at its defaults", proxmox.VirtualMachine, map[string]string{"smbios1": "uuid=0b8e2c3a-1d2e-4f5a-9b8c-7d6e5f4a3b2c"},
			proxmox.Config{UUID: "0b8e2c3a-1d2e-4f5a-9b8c-7d6e5f4a3b2c", CPUs: 1, Memory: 512 << 20}},
		{"a container", proxmox.Container, map[string]string{
			"net0": "name=eth0,bridge=vmbr0,hwaddr=BC:24:11:12:34:56,ip=dhcp,type=veth", "rootfs": "local:101/vm-101-disk-0.raw,size=4G",
			"mp0": "local-lvm:vm-101-disk-1,mp=/srv,size=512M", "memory": "256",
		}, proxmox.Config{
			Cards: []proxmox.Card{{Name: "net0", MAC: "bc:24:11:12:34:56", Bridge: "vmbr0"}},
			Disks: []proxmox.Disk{{Name: "mp0", Storage: "local-lvm", Volume: "vm-101-disk-1", Size: 512 << 20},
				{Name: "rootfs", Storage: "local", Volume: "101/vm-101-disk-0.raw", Size: 4 << 30}},
			Memory: 256 << 20,
		}},
	} {
		if got := proxmox.ParseConfigForTest(tc.kind, tc.values); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.name, got, tc.want)
		}
	}
}

func TestAClientTrustsTheClustersAuthorityAlone(t *testing.T) {
	c := proxmoxtest.New(t, twoMembers())
	other := proxmoxtest.New(t, twoMembers())
	cl, err := proxmox.New([]string{c.Address()}, tokenID, c.AddToken(tokenID), other.Authority())
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if _, err := cl.Version(t.Context()); err == nil || !strings.Contains(err.Error(), "not signed by its cluster's authority") {
		t.Errorf("another authority: %v", err)
	}
}

func TestATokenTheClusterDoesNotKeepIsRefused(t *testing.T) {
	c := proxmoxtest.New(t, twoMembers())
	cl, err := proxmox.New([]string{c.Address()}, tokenID, "00000000-0000-0000-0000-000000000000", c.Authority())
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if _, err := cl.Version(t.Context()); !errors.Is(err, proxmox.ErrUnauthorized) {
		t.Errorf("an unknown token: %v", err)
	}
}

func TestAClientTriesTheNextMemberWhenOneDoesNotAnswer(t *testing.T) {
	c := proxmoxtest.New(t, twoMembers())
	// A port nothing listens on.
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	silent := l.Addr().String()
	_ = l.Close()
	cl := client(t, c, silent, c.Address())
	if _, err := cl.Version(t.Context()); err != nil {
		t.Fatalf("with one member down: %v", err)
	}
	c.Update(func(s *proxmoxtest.State) { s.Down = true })
	if _, err := cl.Version(t.Context()); err == nil {
		t.Error("with every member down, the client read the cluster")
	}
}

func TestARefusalSaysWhy(t *testing.T) {
	c := proxmoxtest.New(t, twoMembers())
	c.Update(func(s *proxmoxtest.State) { s.Fail = map[string]int{"/cluster/resources": 595} })
	_, err := client(t, c).Resources(t.Context())
	var refused *proxmox.Error
	if !errors.As(err, &refused) || refused.Status != 595 || !strings.Contains(refused.Message, "pretend failure") {
		t.Errorf("a refusal: %v", err)
	}
}

func TestFingerprintsAreWrittenAsOpenSSLPrintsThem(t *testing.T) {
	c := proxmoxtest.New(t, twoMembers())
	fp, err := proxmox.Fingerprint(c.Authority())
	if err != nil {
		t.Fatal(err)
	}
	if len(fp) != 95 || strings.ToUpper(fp) != fp || strings.Count(fp, ":") != 31 {
		t.Errorf("fingerprint %q", fp)
	}
	if _, err := proxmox.Fingerprint([]byte("not a certificate")); err == nil {
		t.Error("a fingerprint of no certificate")
	}
}

func TestSizesAreReadAsProxmoxWritesThem(t *testing.T) {
	for text, want := range map[string]int64{"8G": 8 << 30, "512M": 512 << 20, "4K": 4 << 10, "1T": 1 << 40, "1.5G": 3 << 29, "": 0, "big": 0} {
		if got := proxmox.ParseSize(text); got != want {
			t.Errorf("ParseSize(%q) = %d, want %d", text, got, want)
		}
	}
}
