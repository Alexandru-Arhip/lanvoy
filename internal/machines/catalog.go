package machines

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// release is a system version the catalog offers, with the products a
// machine runs on it, as adopting names it.
type release struct {
	name string
}

// offered returns the catalog's release for a machine's system, or why the
// catalog does not offer it now.
func offered(f Facts, now time.Time) (release, error) {
	return offeredIn(catalog.Releases, f, now)
}

func offeredIn(releases []catalog.Release, f Facts, now time.Time) (release, error) {
	r, ok := catalog.System(releases, f.Distribution, f.Version)
	if !ok {
		var systems []string
		for _, s := range releases {
			if s.Distribution != "" {
				systems = append(systems, s.Name)
			}
		}
		return release{}, fmt.Errorf("%s %s is not in the catalog, which offers %s", f.Distribution, f.Version, joinAnd(systems))
	}
	if !r.Offered(now) {
		return release{}, fmt.Errorf("%s left the catalog when its support ended on %s", r.Name, r.Until.Format(time.DateOnly))
	}
	name := r.Name
	var products []string
	for _, p := range f.Products {
		pr, err := offeredProductIn(releases, p, now)
		if err != nil {
			return release{}, err
		}
		products = append(products, pr.Name)
	}
	if len(products) > 0 {
		name += " with " + strings.Join(products, " and ")
	}
	return release{name: name}, nil
}

// offeredProduct returns the catalog's release for a product a machine runs,
// or why the catalog does not offer it now.
func offeredProduct(p Product, now time.Time) (catalog.Release, error) {
	return offeredProductIn(catalog.Releases, p, now)
}

func offeredProductIn(releases []catalog.Release, p Product, now time.Time) (catalog.Release, error) {
	r, ok := catalog.ProductOf(releases, p.Name, p.Version)
	if !ok {
		var products []string
		for _, s := range releases {
			if s.Product != "" {
				products = append(products, s.Name)
			}
		}
		return catalog.Release{}, fmt.Errorf("%s %s is not in the catalog, which offers %s", p.Name, p.Version, joinAnd(products))
	}
	if !r.Offered(now) {
		return catalog.Release{}, fmt.Errorf("%s left the catalog when its support ended on %s", r.Name, r.Until.Format(time.DateOnly))
	}
	return r, nil
}

func date(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

// supportFlag names the flag a machine raises as its version's support
// ends.
func supportFlag(machine int64) string { return fmt.Sprintf("support:%d", machine) }

// checkSupport raises or clears m's flag as the support of its system, or
// of a product it runs, ends, as design/features/catalog.md describes; a
// machine whose version an update of Lanvoy's dropped from the catalog is
// observed from then on.
func (s *Service) checkSupport(ctx context.Context, m Machine, f Facts) error {
	if s.flags == nil || m.State == Observed {
		return nil
	}
	sys, ok := catalog.System(s.releases, f.Distribution, f.Version)
	if !ok {
		return s.leftCatalog(ctx, m, fmt.Sprintf("%s %s", f.Distribution, f.Version))
	}
	ending := sys
	for _, p := range f.Products {
		pr, ok := catalog.ProductOf(s.releases, p.Name, p.Version)
		if !ok {
			return s.leftCatalog(ctx, m, p.Name+" "+p.Version)
		}
		if pr.Until.Before(ending.Until) {
			ending = pr
		}
	}
	now, until := s.now(), ending.Until.Format("2 January 2006")
	switch {
	case !now.Before(ending.Until):
		return s.flags.Raise(ctx, supportFlag(m.ID), flags.ActNow, fmt.Sprintf(
			"%s's support ended on %s: %s gets no more security updates from its publisher. Reinstall it on a newer version, or upgrade it by hand.",
			ending.Name, until, m.HostName))
	case !now.Before(ending.Until.Add(-catalog.Warning)):
		return s.flags.Raise(ctx, supportFlag(m.ID), flags.Attention, fmt.Sprintf(
			"%s's support ends on %s; before then, reinstall %s on a newer version, or upgrade it by hand.", ending.Name, until, m.HostName))
	}
	return s.flags.Clear(ctx, supportFlag(m.ID))
}

// leftCatalog observes m from now on, since what it runs left the catalog
// with an update of Lanvoy's, and records why.
func (s *Service) leftCatalog(ctx context.Context, m Machine, what string) error {
	tag, err := s.db.Exec(ctx, "UPDATE live.machines SET state = $2 WHERE id = $1 AND state <> $2", m.ID, Observed)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if _, err := s.db.Exec(ctx, "INSERT INTO history.machine_reachability (machine_id, event, reason) VALUES ($1, 'observed', $2)",
		m.ID, what+" left Lanvoy's catalog with an update of Lanvoy's; Lanvoy observes the machine from now on, and changes it no more"); err != nil {
		return err
	}
	s.notify(m.ID)
	return s.flags.Clear(ctx, supportFlag(m.ID))
}
