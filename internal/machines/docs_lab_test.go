//go:build lab && install

package machines_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/docs"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/model"
	"github.com/Alexandru-Arhip/lanvoy/internal/notes"
	"github.com/Alexandru-Arhip/lanvoy/internal/plan"
)

func init() {
	machines.LabDocumentCluster = labDocumentCluster
}

// labDocumentCluster generates a cluster's documentation page from what the
// lab holds, and checks its diagram: each member, the guest under its
// member, and the workload under the guest.
func labDocumentCluster(t *testing.T, db *pgxpool.Pool, svc *machines.Service, cluster int64, guest, workload string) {
	t.Helper()
	m := model.New(db, svc, plan.New(db), inventory.New(db), flags.New(db), notes.New(db))
	p, err := m.Page(t.Context(), fmt.Sprintf("cluster-%d", cluster), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Clusters) != 1 {
		t.Fatalf("the cluster's page draws %d clusters", len(p.Clusters))
	}
	d := p.Clusters[0]
	var members []string
	found := false
	for _, mem := range d.Members {
		members = append(members, mem.Name)
		for _, g := range mem.Guests {
			if g.Name == guest {
				found = true
				t.Logf("%s, on %s, %s: %q", g.Name, mem.Name, g.State, g.Workloads)
				if !slices.Contains(g.Workloads, workload) {
					t.Errorf("%s's workloads: %q, want %s", guest, g.Workloads, workload)
				}
			}
		}
	}
	t.Logf("the cluster %s's diagram draws the members %q", d.Name, members)
	if !slices.Equal(members, []string{"lab-m1", "lab-m2", "lab-m3"}) || !found {
		t.Errorf("the diagram: members %q, %s drawn %v", members, guest, found)
	}
	page, err := docs.HTML(p, docs.Options{Links: docs.InBundle})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"lab-m1", guest, "runs " + workload, "Generated on "} {
		if !strings.Contains(string(page), want) {
			t.Errorf("the cluster's page lacks %s", want)
		}
	}
}
