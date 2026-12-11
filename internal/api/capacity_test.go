package api

import (
	"net/http"
	"net/netip"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/plan"
)

func TestCapacityGivesEachClusterPoolStorageAndSubnet(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	ctx := t.Context()
	cluster, member, _ := f.addCluster(t)
	vlan, err := f.server.Plan.AddVLAN(ctx, f.grace, 150, "Lab")
	if err != nil {
		t.Fatal(err)
	}
	subnet, err := f.server.Plan.AddSubnet(ctx, f.grace, plan.SubnetInput{
		Network: netip.MustParsePrefix("192.168.150.0/24"), VLAN: vlan, Gateway: netip.MustParseAddr("192.168.150.1"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.server.Plan.Reserve(ctx, f.grace, subnet, plan.Range{First: netip.MustParseAddr("192.168.150.100"), Last: netip.MustParseAddr("192.168.150.199")}); err != nil {
		t.Fatal(err)
	}

	resp, body := f.do(t, http.MethodGet, "/capacity", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("capacity: %d %s", resp.StatusCode, body)
	}
	c := decode[Capacity](t, body)
	if len(c.Clusters) != 1 || c.Clusters[0].Id != cluster || c.Clusters[0].Name != "lab-pve" || c.Clusters[0].Reckoning != nil ||
		len(c.Clusters[0].Members) != 1 {
		t.Fatalf("the clusters: %s", body)
	}
	m := c.Clusters[0].Members[0]
	if m.Name != "lab-pve" || m.Machine == nil || *m.Machine != member || m.Cores != 2 || m.CpusGiven != 1 || m.Load != 0.25 ||
		m.Memory != 4<<30 || m.MemoryGiven != 512<<20 || m.MemoryUsed != 1<<30 || !m.Online || m.InMaintenance {
		t.Errorf("the member: %+v", m)
	}
	if len(c.Pools) != 1 || c.Pools[0].Name != "tank" || c.Pools[0].Kind != "zfs" || c.Pools[0].Member == nil || *c.Pools[0].Member != "lab-pve" ||
		c.Pools[0].Size != 2<<30 || c.Pools[0].Used != 1<<30 || c.Pools[0].MetadataSize != nil {
		t.Errorf("the pools: %+v", c.Pools)
	}
	if len(c.Storage) != 1 || c.Storage[0].Name != "local" || c.Storage[0].Kind != "dir" || c.Storage[0].Used != 6<<30 {
		t.Errorf("the other storage: %+v", c.Storage)
	}
	if len(c.Datastores) != 0 {
		t.Errorf("the datastores: %+v", c.Datastores)
	}
	if len(c.Subnets) != 1 {
		t.Fatalf("the subnets: %s", body)
	}
	if s := c.Subnets[0]; s.Id != subnet || s.Network != "192.168.150.0/24" || s.Vlan == nil || *s.Vlan != 150 || s.Hosts != 254 ||
		s.Assigned != 0 || s.Reserved != 100 || !s.Gateway || s.Used != 101 || s.Left != 153 {
		t.Errorf("the subnet: %+v", s)
	}
}
