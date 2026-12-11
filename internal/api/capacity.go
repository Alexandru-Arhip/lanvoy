package api

import (
	"context"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/plan"
)

// GetCapacity gives what each cluster, member, pool and subnet holds, and
// what of it is in use.
func (s *Server) GetCapacity(ctx context.Context, _ GetCapacityRequestObject) (GetCapacityResponseObject, error) {
	c, err := s.Machines.Capacity(ctx)
	if err != nil {
		return nil, err
	}
	p, err := s.Plan.Plan(ctx)
	if err != nil {
		return nil, err
	}
	out := GetCapacity200JSONResponse{
		Clusters:   make([]ClusterCapacity, len(c.Clusters)),
		Pools:      storageCapacity(c.Pools),
		Storage:    storageCapacity(c.Storage),
		Datastores: make([]DatastoreCapacity, len(c.Datastores)),
		Subnets:    make([]SubnetCapacity, len(p.Subnets)),
	}
	for i, cc := range c.Clusters {
		out.Clusters[i] = ClusterCapacity{Id: cc.ID, Name: cc.Name, Members: make([]MemberCapacity, len(cc.Members))}
		for j, m := range cc.Members {
			out.Clusters[i].Members[j] = MemberCapacity{
				Name: m.Name, Online: m.Online, InMaintenance: m.InMaintenance,
				Cores: m.Cores, CpusGiven: m.CPUsGiven, Load: float32(m.Load),
				Memory: m.Memory, MemoryGiven: m.MemoryGiven, MemoryUsed: m.MemoryUsed,
			}
			if m.Machine != 0 {
				out.Clusters[i].Members[j].Machine = &m.Machine
			}
		}
		if r := cc.Reckoning; r != nil {
			out.Clusters[i].Reckoning = &Reckoning{Member: r.Member, Holds: r.Holds, At: r.At}
			if r.Why != "" {
				out.Clusters[i].Reckoning.Why = &r.Why
			}
		}
	}
	for i, d := range c.Datastores {
		out.Datastores[i] = DatastoreCapacity{Server: d.Server, ServerName: d.ServerName, Name: d.Name, Size: d.Size, Used: d.Used}
	}
	for i, sn := range p.Subnets {
		u := plan.UsageOf(sn)
		out.Subnets[i] = SubnetCapacity{
			Id: sn.ID, Network: sn.Network.String(), Hosts: u.Hosts, Assigned: u.Assigned, Reserved: u.Reserved,
			Gateway: u.Gateway, Used: u.Used(), Left: u.Left(),
		}
		if sn.VLAN != nil {
			out.Subnets[i].Vlan = &sn.VLAN.VLANID
		}
	}
	return out, nil
}

func storageCapacity(list []machines.StorageCapacity) []StorageCapacity {
	out := make([]StorageCapacity, len(list))
	for i, st := range list {
		out[i] = StorageCapacity{Cluster: st.Cluster, ClusterName: st.ClusterName, Name: st.Name, Kind: st.Kind, Size: st.Size, Used: st.Used}
		if st.Member != "" {
			out[i].Member = &st.Member
		}
		if st.Kind == machines.ThinPool {
			out[i].MetadataSize, out[i].MetadataUsed = &st.MetadataSize, &st.MetadataUsed
		}
	}
	return out
}
