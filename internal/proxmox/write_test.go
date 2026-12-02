package proxmox_test

import (
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"net"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

// oneMember is a lone host whose local storage holds cloud images and
// templates, with LVM for guests' disks.
func oneMember() proxmoxtest.State {
	return proxmoxtest.State{
		ID: "mhnvtcwukmwyjjsbshvv", Quorate: true,
		Members:        []proxmoxtest.Member{{Name: "pve-1", Address: "192.168.150.21", Online: true, CPUs: 8, Memory: 16 << 30, Bridges: []string{"vmbr0", "vmbr1"}}},
		StorageContent: map[string][]string{"local": {"iso", "vztmpl", "backup"}, "local-lvm": {"images", "rootdir"}},
	}
}

func sha512Hex(data []byte) string {
	sum := sha512.Sum512(data)
	return hex.EncodeToString(sum[:])
}

func TestAVirtualMachineIsCreatedFromAnImageTheMemberDownloadsChecked(t *testing.T) {
	c := proxmoxtest.New(t, oneMember())
	image := []byte("Debian's cloud image")
	c.OnDownload(func(node, address string) ([]byte, error) {
		if node != "pve-1" || address != "https://192.168.150.2:8443/media/token/debian.qcow2" {
			t.Errorf("pve-1 fetched %s on %s", address, node)
		}
		return image, nil
	})
	cl := client(t, c)
	cl.SetTaskPoll(time.Millisecond)
	ctx := t.Context()
	download := proxmox.Download{URL: "https://192.168.150.2:8443/media/token/debian.qcow2", Content: "import", Filename: "debian.qcow2",
		Algorithm: "sha512", Checksum: sha512Hex(image)}

	// The storage holds no images to import until it is told to.
	if err := cl.DownloadURL(ctx, "pve-1", "local", download); err == nil || !strings.Contains(err.Error(), "does not support 'import' content") {
		t.Errorf("a download the storage cannot hold: %v", err)
	}
	content, err := cl.StorageContent(ctx, "local")
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.SetStorageContent(ctx, "local", append(content, "import")); err != nil {
		t.Fatal(err)
	}
	if err := cl.DownloadURL(ctx, "pve-1", "local", download); err != nil {
		t.Fatalf("download: %v", err)
	}
	volumes, err := cl.Volumes(ctx, "pve-1", "local", "import")
	if err != nil || len(volumes) != 1 || volumes[0].ID != "local:import/debian.qcow2" {
		t.Errorf("the storage holds %+v, %v", volumes, err)
	}
	// A download whose checksum differs fails, with the task's last lines.
	download.Checksum = sha512Hex([]byte("another image"))
	err = cl.DownloadURL(ctx, "pve-1", "local", download)
	var failed *proxmox.TaskError
	if !errors.As(err, &failed) || failed.Status != "checksum mismatch" || !strings.Contains(err.Error(), "its log ends with:\nchecksum mismatch: got") {
		t.Errorf("a download whose checksum differs: %v", err)
	}

	id, err := cl.NextID(ctx)
	if err != nil || id != 100 {
		t.Fatalf("the next ID: %d, %v", id, err)
	}
	settings := url.Values{"vmid": {"100"}, "name": {"web"}, "cores": {"2"}, "memory": {"1024"},
		"scsi0": {"local-lvm:0,import-from=local:import/debian.qcow2"}, "net0": {"virtio,bridge=vmbr0,tag=20"}, "serial0": {"socket"}}
	if err := cl.Create(ctx, "pve-1", proxmox.VirtualMachine, settings); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := cl.Create(ctx, "pve-1", proxmox.VirtualMachine, settings); err == nil || !strings.Contains(err.Error(), "config file already exists") {
		t.Errorf("creating the same ID again: %v", err)
	}
	cfg, err := cl.Config(ctx, "pve-1", proxmox.VirtualMachine, 100)
	if err != nil || cfg.CPUs != 2 || cfg.Memory != 1<<30 || len(cfg.Cards) != 1 || cfg.Cards[0].VLAN != 20 || cfg.UUID == "" ||
		len(cfg.Disks) != 1 || cfg.Disks[0].Size != proxmoxtest.ImportedSize {
		t.Errorf("the configuration is %+v, %v", cfg, err)
	}
	if err := cl.Upload(ctx, "pve-1", "local", "iso", "seed.iso", []byte("the seed")); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if data, ok := c.Volume("pve-1", "local:iso/seed.iso"); !ok || string(data) != "the seed" {
		t.Errorf("the uploaded seed: %q, %v", data, ok)
	}
	if err := cl.DeleteVolume(ctx, "pve-1", "local", "local:iso/seed.iso"); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Volume("pve-1", "local:iso/seed.iso"); ok {
		t.Error("the seed stays after it was deleted")
	}
	if bridges, err := cl.Bridges(ctx, "pve-1"); err != nil || !slices.Equal(bridges, []string{"vmbr0", "vmbr1"}) {
		t.Errorf("the bridges: %q, %v", bridges, err)
	}
}

func TestAGuestIsStartedChangedGrownAndDestroyed(t *testing.T) {
	state := oneMember()
	state.Guests = []proxmoxtest.Guest{{ID: 100, Kind: proxmox.VirtualMachine, Name: "web", Node: "pve-1", State: "stopped", CPUs: 1, Memory: 512 << 20,
		Disks: []proxmox.Disk{{Name: "scsi0", Storage: "local-lvm", Volume: "vm-100-disk-0", Size: 3 << 30}}}}
	c := proxmoxtest.New(t, state)
	started := make(chan int, 4)
	c.OnStart(func(g proxmoxtest.Guest) { started <- g.ID })
	cl := client(t, c)
	cl.SetTaskPoll(time.Millisecond)
	ctx := t.Context()
	if err := cl.Power(ctx, "pve-1", proxmox.VirtualMachine, 100, proxmox.Start, nil); err != nil {
		t.Fatal(err)
	}
	if id := <-started; id != 100 {
		t.Errorf("started %d", id)
	}
	// Memory changed while it runs waits for its restart.
	if err := cl.SetConfig(ctx, "pve-1", proxmox.VirtualMachine, 100, url.Values{"memory": {"1024"}}); err != nil {
		t.Fatal(err)
	}
	if pending, err := cl.Pending(ctx, "pve-1", proxmox.VirtualMachine, 100); err != nil || !slices.Equal(pending, []string{"memory"}) {
		t.Errorf("pending: %q, %v", pending, err)
	}
	if err := cl.Power(ctx, "pve-1", proxmox.VirtualMachine, 100, proxmox.Reboot, nil); err != nil {
		t.Fatal(err)
	}
	if pending, _ := cl.Pending(ctx, "pve-1", proxmox.VirtualMachine, 100); len(pending) != 0 {
		t.Errorf("after a restart, %q is still pending", pending)
	}
	if cfg, _ := cl.Config(ctx, "pve-1", proxmox.VirtualMachine, 100); cfg.Memory != 1<<30 {
		t.Errorf("after a restart, the memory is %d", cfg.Memory)
	}
	if err := cl.Resize(ctx, "pve-1", proxmox.VirtualMachine, 100, "scsi0", "8G"); err != nil {
		t.Fatal(err)
	}
	if err := cl.Resize(ctx, "pve-1", proxmox.VirtualMachine, 100, "scsi0", "4G"); err == nil || !strings.Contains(err.Error(), "shrinking disks is not supported") {
		t.Errorf("shrinking a disk: %v", err)
	}
	if err := cl.Destroy(ctx, "pve-1", proxmox.VirtualMachine, 100); err == nil || !strings.Contains(err.Error(), "VM is running - destroy failed") {
		t.Errorf("destroying a running guest: %v", err)
	}
	if err := cl.Power(ctx, "pve-1", proxmox.VirtualMachine, 100, proxmox.Stop, nil); err != nil {
		t.Fatal(err)
	}
	if err := cl.Destroy(ctx, "pve-1", proxmox.VirtualMachine, 100); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Guest(100); ok {
		t.Error("the guest stays after it was destroyed")
	}
	sent := c.Sent()
	if last := sent[len(sent)-1]; last.Path != "/nodes/pve-1/qemu/100" || last.Form.Get("purge") != "1" || last.Form.Get("destroy-unreferenced-disks") != "1" {
		t.Errorf("destroying sent %+v", last)
	}
}

func TestAChangeGoesToTheNextMemberOnlyWhenOneCannotBeReached(t *testing.T) {
	c := proxmoxtest.New(t, oneMember())
	// Nothing listens on the first address.
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	_ = l.Close()
	cl := client(t, c, closed, c.Address())
	cl.SetTaskPoll(time.Millisecond)
	if err := cl.SetStorageContent(t.Context(), "local", []string{"iso", "import"}); err != nil {
		t.Fatalf("through the member that answers: %v", err)
	}
	// A member that refuses is not passed over, though another answers.
	c.Update(func(s *proxmoxtest.State) { s.Fail = map[string]int{"/storage/local": 500} })
	both := client(t, c, c.Address(), c.Address())
	before := len(c.Requests())
	if err := both.SetStorageContent(t.Context(), "local", []string{"iso"}); err == nil || !strings.Contains(err.Error(), "pretend failure") {
		t.Errorf("a refusal: %v", err)
	}
	if after := c.Requests()[before:]; !slices.Equal(after, []string{"PUT /storage/local"}) {
		t.Errorf("the refused change went on to the next member: %q", after)
	}
}
