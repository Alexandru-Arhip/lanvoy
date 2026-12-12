package model

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/notes"
)

var generated = time.Date(2026, 12, 12, 10, 42, 0, 0, time.UTC)

func (w *world) page(t *testing.T, name string) Page {
	t.Helper()
	p, err := w.s.Page(t.Context(), name, generated)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if p.Name != name || !p.GeneratedAt.Equal(generated) {
		t.Errorf("%s is named %s, generated %v", name, p.Name, p.GeneratedAt)
	}
	return p
}

func fact(p Page, name string) Fact {
	for _, s := range p.Sections {
		for _, f := range s.Facts {
			if f.Name == name {
				return f
			}
		}
	}
	return Fact{}
}

func table(p Page, title string) Table {
	for _, s := range p.Sections {
		for _, tb := range s.Tables {
			// A table without a title of its own takes its section's.
			if tb.Title == title || tb.Title == "" && s.Title == title {
				return tb
			}
		}
	}
	return Table{}
}

func column(tb Table, n int) []string {
	var out []string
	for _, r := range tb.Rows {
		out = append(out, r[n].Text)
	}
	return out
}

func TestTheIndexListsEveryPageByGroup(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	groups, err := w.s.Index(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, g := range groups {
		var titles []string
		for _, p := range g.Pages {
			titles = append(titles, p.Title+" "+p.Page)
		}
		got = append(got, g.Name+": "+strings.Join(titles, ", "))
	}
	want := []string{
		"Company: Overview overview, Address plan plan, Clusters clusters, Locations locations, Flags flags",
		"Clusters: lab kubernetes-" + itoa(w.lab) + ", office cluster-" + itoa(w.office),
		"Machines in the cluster office: k3s-node machine-" + itoa(w.node) + ", lab-m1 machine-" + itoa(w.m1),
		"Machines in no cluster: lab-1 machine-" + itoa(w.lab1),
		"Subnets: 10.20.0.0/24 subnet-" + itoa(w.subnet),
		"Assets: PDU-1 asset-" + itoa(w.asset+1) + ", SRV-0012 asset-" + itoa(w.asset),
	}
	if !slices.Equal(got, want) {
		t.Errorf("the index:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestAMachinesPageHoldsWhatLanvoyReadItsTraceItsNoteAndItsHistory(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	thing := "machine:" + itoa(w.node)
	if _, err := w.s.notes.Save(ctx, notes.Save{Thing: thing, Name: "k3s-node", Text: "The shop's node."}); err != nil {
		t.Fatal(err)
	}
	p := w.page(t, "machine-"+itoa(w.node))
	if p.Title != "k3s-node" || p.Kind != "virtual machine" || p.State != "answering" || p.Thing != thing {
		t.Errorf("the page's head: %q %q %q %q", p.Title, p.Kind, p.State, p.Thing)
	}
	for name, want := range map[string]string{
		"Address": "10.20.0.31", "System": "debian 13", "Member": "lab-m1", "Guest": "virtual machine 104, running",
		"Processors": "2", "Memory": "4 GiB", "System services": "2 system services, failed: nginx.service",
	} {
		if got := fact(p, name).Value; got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if got := column(table(p, "Disks"), 1); !slices.Equal(got, []string{"local-lvm"}) {
		t.Errorf("the disks' storage: %q", got)
	}
	if got := column(table(p, "Network interfaces"), 0); !slices.Equal(got, []string{"eth0"}) {
		t.Errorf("the interfaces: %q", got)
	}
	var tiers []string
	for _, tier := range append(slices.Clone(p.Above), p.Below...) {
		tiers = append(tiers, tier.Name)
	}
	if !slices.Contains(tiers, "Members") || !slices.Contains(tiers, "Pods") {
		t.Errorf("the trace's tiers: %q", tiers)
	}
	if len(p.Flags) != 1 || p.Flags[0].Level != ActNow || !strings.Contains(p.Flags[0].Message, "nginx.service") {
		t.Errorf("the flags: %+v", p.Flags)
	}
	if p.Note == nil || p.Note.Text != "The shop's node." || p.Note.By != "Lanvoy" {
		t.Errorf("the note: %+v", p.Note)
	}
	if len(p.History) != 1 || p.History[0].Kind != "note edit" || p.NoHistory != "" {
		t.Errorf("the history: %+v %q", p.History, p.NoHistory)
	}
}

func TestEveryKindOfPageHoldsItsOwnFacts(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	cluster := w.page(t, "cluster-"+itoa(w.office))
	if got := column(table(cluster, "Members"), 0); !slices.Equal(got, []string{"lab-m1"}) {
		t.Errorf("the cluster's members: %q", got)
	}
	if got := column(table(cluster, "Guests"), 0); !slices.Equal(got, []string{"k3s-node"}) {
		t.Errorf("the cluster's guests: %q", got)
	}
	if fact(cluster, "Majority").Value != "yes" || len(cluster.Clusters) != 1 {
		t.Errorf("the cluster: %+v", cluster)
	}
	d := cluster.Clusters[0]
	if len(d.Members) != 1 || d.Members[0].Name != "lab-m1" || len(d.Members[0].Guests) != 1 ||
		d.Members[0].Guests[0].Name != "k3s-node" || !slices.Equal(d.Members[0].Guests[0].Workloads, []string{"shop/web"}) {
		t.Errorf("the cluster's diagram: %+v", d)
	}

	kube := w.page(t, "kubernetes-"+itoa(w.lab))
	nodes := table(kube, "Nodes")
	if len(nodes.Rows) != 1 || nodes.Rows[0][2].Text != "k3s-node" || nodes.Rows[0][2].Link != "machine-"+itoa(w.node) {
		t.Errorf("the nodes: %+v", nodes.Rows)
	}
	if got := column(table(kube, "Workloads"), 2); !slices.Equal(got, []string{"1 of 2 ready"}) {
		t.Errorf("the workloads: %q", got)
	}

	subnet := w.page(t, "subnet-"+itoa(w.subnet))
	if fact(subnet, "VLAN").Value != "20, servers" || fact(subnet, "Purpose").Value != "the servers" ||
		!slices.Equal(column(table(subnet, "Assignments"), 1), []string{"core switch"}) || subnet.NoHistory == "" {
		t.Errorf("the subnet: %+v", subnet)
	}

	asset := w.page(t, "asset-"+itoa(w.asset))
	if fact(asset, "Asset tag").Value != "IT-0012" || fact(asset, "Machine").Link != "machine-"+itoa(w.m1) {
		t.Errorf("the asset: %+v", asset.Sections)
	}

	plan := w.page(t, PlanPage)
	if plan.Network == nil || len(plan.Network.Columns) != 1 || plan.Network.Columns[0].Name != "VLAN 20, servers" {
		t.Fatalf("the network diagram: %+v", plan.Network)
	}
	var on []string
	for _, m := range plan.Network.Columns[0].Subnets[0].Machines {
		on = append(on, m.Name+" "+m.Detail)
	}
	if !slices.Equal(on, []string{"lab-m1 10.20.0.21", "k3s-node 10.20.0.31"}) {
		t.Errorf("the subnet's machines: %q", on)
	}

	locations := w.page(t, LocationsPage)
	if len(locations.Racks) != 1 || locations.Racks[0].Name != "Bucharest / Room 2 / Rack A3" || locations.Racks[0].Height != 42 ||
		len(locations.Racks[0].Assets) != 1 || locations.Racks[0].Assets[0].Name != "PDU-1" || locations.Racks[0].Assets[0].Unit != 1 {
		t.Errorf("the racks: %+v", locations.Racks)
	}
	if got := column(table(locations, "Assets in no place"), 0); !slices.Equal(got, []string{"SRV-0012"}) {
		t.Errorf("the assets in no place: %q", got)
	}

	flagged := w.page(t, FlagsPage)
	if got := column(table(flagged, "Flags when generated"), 0); !slices.Equal(got, []string{"act now", "attention"}) || flagged.Level != ActNow {
		t.Errorf("the flags: %q, %s", got, flagged.Level)
	}

	overview := w.page(t, OverviewPage)
	if fact(overview, "Machines").Value != "3: 1 physical, 1 virtual, 1 guests" || len(overview.Index) == 0 {
		t.Errorf("the overview: %+v", overview.Sections)
	}

	for _, name := range []string{"machine-999", "machine-x", "pod-1", "machine-03", "nonsense"} {
		if _, err := w.s.Page(t.Context(), name, generated); !errors.Is(err, ErrNoPage) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
