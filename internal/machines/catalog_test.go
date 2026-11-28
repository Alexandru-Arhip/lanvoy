package machines

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// at moves the clock to t.
func (c *clock) at(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func (f *fixture) supportFlag(t *testing.T, id int64) (flags.Level, string) {
	t.Helper()
	for _, fl := range f.flagged(t) {
		if fl.Subject == supportFlag(id) {
			return fl.Level, fl.Message
		}
	}
	return "", ""
}

func TestAMachineIsFlaggedAsItsVersionsSupportEnds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	m, _ := f.adopted(t)

	f.clock.at(date(2028, 5, 11)) // 90 days before Debian 13's support ends.
	f.observeOnce(t)
	if level, message := f.supportFlag(t, m.ID); level != flags.Attention ||
		message != "Debian 13's support ends on 9 August 2028; before then, reinstall lab-1 on a newer version, or upgrade it by hand." {
		t.Errorf("90 days before: %s %q", level, message)
	}
	f.clock.at(date(2028, 8, 9))
	f.observeOnce(t)
	if level, message := f.supportFlag(t, m.ID); level != flags.ActNow || !strings.Contains(message, "Debian 13's support ended on 9 August 2028: lab-1 gets no more security updates") {
		t.Errorf("once ended: %s %q", level, message)
	}
	// Still operated.
	if got := f.machine(t, m.ID); got.State != Adopted {
		t.Errorf("the machine is %s, want it still adopted", got.State)
	}
	f.clock.at(date(2028, 5, 10))
	f.observeOnce(t)
	if level, _ := f.supportFlag(t, m.ID); level != "" {
		t.Errorf("91 days before, the flag is %s", level)
	}
}

func TestAProductWhoseSupportEndsFirstFlagsItsMachine(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	f.lab1.facts.Products = []Product{{Name: "Proxmox VE", Version: "9.0.11"}}
	releases := slices.Clone(catalog.Releases)
	for k := range releases {
		if releases[k].ID == "proxmox-ve-9" {
			releases[k].Until = date(2027, 1, 31)
		}
	}
	f.machines.releases = releases
	m, _ := f.adopted(t)
	f.clock.at(date(2027, 1, 1))
	f.observeOnce(t)
	if level, message := f.supportFlag(t, m.ID); level != flags.Attention || !strings.HasPrefix(message, "Proxmox VE 9's support ends on 31 January 2027") {
		t.Errorf("a product ending first: %s %q", level, message)
	}
}

func TestAMachineWhoseVersionLeftTheCatalogIsObserved(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	m, _ := f.adopted(t)
	// An update of Lanvoy's drops Debian 13.
	var releases []catalog.Release
	for _, r := range catalog.Releases {
		if r.ID != "debian-13" {
			releases = append(releases, r)
		}
	}
	f.machines.releases = releases
	f.observeOnce(t)
	if got := f.machine(t, m.ID); got.State != Observed {
		t.Errorf("the machine is %s, want it observed", got.State)
	}
	if got := f.reachability(t, m.ID); len(got) != 1 || !strings.HasPrefix(got[0], "observed: debian 13 left Lanvoy's catalog with an update of Lanvoy's") {
		t.Errorf("the machine's history is %q", got)
	}
	// It stays observed, recorded once.
	f.observeOnce(t)
	if got := f.reachability(t, m.ID); len(got) != 1 {
		t.Errorf("observed again, the history is %q", got)
	}
}
