package machines

import (
	"fmt"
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
		return r, nil
	}
	return release{}, fmt.Errorf("%s %s is not in the catalog, which offers Debian 13 and Ubuntu 22.04, 24.04 and 26.04 LTS",
		f.Distribution, f.Version)
}
