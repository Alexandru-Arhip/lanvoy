//go:build lab

package image

import (
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/installer"
	"github.com/Alexandru-Arhip/lanvoy/internal/labtest"
)

// testInstaller drives the installer the lab machine starts from, its disk
// empty: the installer checks the machine, lists the one disk it can write,
// never its own CD, writes Lanvoy onto the disk typed, checks the copy and
// has the firmware start the disk; with the CD taken out, the machine
// restarts into Lanvoy.
func testInstaller(t *testing.T, d *labtest.Domain, console *labtest.Console) {
	t.Helper()
	console.WaitForWithin("Type the name of the disk to erase and install Lanvoy onto:", 3*time.Minute)
	shown := console.Shown()
	for _, want := range []string{
		"Lanvoy's installer, version",
		"This machine falls short of production, which is enough for an evaluation:",
		"- 2 processors; production needs 4.",
		"  vda ",
		"not an SSD, no partitions",
	} {
		if !strings.Contains(shown, want) {
			t.Errorf("before the choice the installer does not say %q:\n%s", want, shown)
		}
	}
	if strings.Contains(shown, "  sr0 ") || strings.Contains(shown, "  sda ") {
		t.Errorf("the installer offers its own CD:\n%s", shown)
	}
	console.TypeIn("vda")
	console.WaitForWithin("Remove the installer's USB stick or disc, then press Enter to restart.", 10*time.Minute)
	shown = console.Shown()
	for _, want := range []string{
		"vda falls short of production, which is enough for an evaluation:\n- A disk of 8 GB; production needs 128 GB.",
		"Writing Lanvoy onto vda.",
		"  100%",
		"The disk holds the image, checked against its SHA-256.",
		"The firmware starts vda first now.",
		"Lanvoy is installed on vda.",
		installer.FirmwareSettings,
	} {
		if !strings.Contains(shown, want) {
			t.Errorf("the installer does not say %q:\n%s", want, shown)
		}
	}
	if strings.Contains(shown, "Secure Boot is on") {
		t.Error("the installer says Secure Boot is on, on a machine without it")
	}
	// It ran through once, never stopping to start again.
	if strings.Contains(shown, "The installer stopped") {
		t.Errorf("the installer stopped on its way:\n%s", shown)
	}
	d.Virsh("change-media", d.Name, "sda", "--eject", "--live")
	console.TypeIn("")
}
