package machines

import (
	"fmt"
	"strings"
	"time"
)

// release is a system version the catalog offers, until its publisher's
// support ends, as design/features/catalog.md sets the rule. The full catalog
// arrives in step 5; adopting needs only this list.
type release struct {
	distribution string // As /etc/os-release names it.
	version      string
	name         string
	until        time.Time
}

// catalog lists what Lanvoy adopts: Debian while its regular security
// support lasts, Ubuntu LTS while its standard support lasts. Debian 13's date
// is an estimate, one year after Debian 14, which is not yet released.
var catalog = []release{
	{"debian", "13", "Debian 13", date(2028, 8, 9)},
	{"ubuntu", "22.04", "Ubuntu 22.04 LTS", date(2027, 6, 1)},
	{"ubuntu", "24.04", "Ubuntu 24.04 LTS", date(2029, 5, 31)},
	{"ubuntu", "26.04", "Ubuntu 26.04 LTS", date(2031, 5, 29)},
}

// productRelease is a version of a product the catalog offers, by its major
// number, until its publisher's support ends.
type productRelease struct {
	product string // As Product names it.
	major   string
	name    string
	until   time.Time
}

// productCatalog lists the products Lanvoy adopts with their distribution.
// Proxmox has ended each earlier version's support with its Debian
// release's; until it publishes dates for these, they take Debian 13's.
var productCatalog = []productRelease{
	{"Proxmox VE", "9", "Proxmox VE 9", date(2028, 8, 9)},
	{"Proxmox Backup Server", "4", "Proxmox Backup Server 4", date(2028, 8, 9)},
}

func date(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

// offered returns the catalog's release for a machine's system, or why the
// catalog does not offer it now.
func offered(f Facts, now time.Time) (release, error) {
	for _, r := range catalog {
		if r.distribution != f.Distribution || r.version != f.Version {
			continue
		}
		if !now.Before(r.until) {
			return release{}, fmt.Errorf("%s left the catalog when its support ended on %s", r.name, r.until.Format(time.DateOnly))
		}
		var names []string
		for _, p := range f.Products {
			pr, err := offeredProduct(p, now)
			if err != nil {
				return release{}, err
			}
			names = append(names, pr.name)
		}
		if len(names) > 0 {
			r.name += " with " + strings.Join(names, " and ")
		}
		return r, nil
	}
	return release{}, fmt.Errorf("%s %s is not in the catalog, which offers Debian 13 and Ubuntu 22.04, 24.04 and 26.04 LTS",
		f.Distribution, f.Version)
}

// offeredProduct returns the catalog's release for a product a machine runs,
// or why the catalog does not offer it now.
func offeredProduct(p Product, now time.Time) (productRelease, error) {
	major, _, _ := strings.Cut(p.Version, ".")
	for _, r := range productCatalog {
		if r.product != p.Name || r.major != major {
			continue
		}
		if !now.Before(r.until) {
			return productRelease{}, fmt.Errorf("%s left the catalog when its support ended on %s", r.name, r.until.Format(time.DateOnly))
		}
		return r, nil
	}
	return productRelease{}, fmt.Errorf("%s %s is not in the catalog, which offers Proxmox VE 9 and Proxmox Backup Server 4", p.Name, p.Version)
}
