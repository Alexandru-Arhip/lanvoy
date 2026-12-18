package installer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/requirements"
)

// Stopped shows why the installer stopped and keeps it on the console until
// Enter is pressed there, or the installer is stopped; the installer then
// starts again, clearing it. A console that gives no input keeps it for
// pause.
func Stopped(ctx context.Context, in io.Reader, out io.Writer, why error, pause time.Duration) {
	_, _ = fmt.Fprintf(out, "\nThe installer stopped: %v.\nPress Enter to start it again.\n", why)
	line := make(chan error, 1)
	go func() {
		_, err := bufio.NewReader(in).ReadString('\n')
		line <- err
	}()
	select {
	case <-ctx.Done():
	case err := <-line:
		if err != nil {
			select {
			case <-ctx.Done():
			case <-time.After(pause):
			}
		}
	}
}

// FirmwareSettings are the requirements no installer or Lanvoy can read
// from the machine, as design/architecture.md lists them.
const FirmwareSettings = "In this machine's firmware, before it holds anything:\n" +
	"- a setup password;\n" +
	"- booting from the internal disk alone, every other medium turned off;\n" +
	"- Secure Boot off, until Lanvoy's releases boot through it.\n"

// Config is what a run reads and does on the machine; tests stand in for
// each part.
type Config struct {
	Root    string // The machine's /, under which /sys and /dev are read.
	In      io.Reader
	Out     io.Writer
	Version string
	// Open opens the image the installer's medium carries, uncompressed,
	// with its description.
	Open func() (io.ReadCloser, Image, error)
	// Claim takes the right to write, waiting while the installer on the
	// other console writes, and returns the disk that one installed onto,
	// if it did; release gives the right back.
	Claim func() (installed string, release func(), err error)
	// Done records, for the other console, that disk holds Lanvoy now.
	Done func(disk string) error
	// BootEntry has the firmware start disk first.
	BootEntry func(disk string) error
	// Restart restarts the machine.
	Restart func() error
}

// Run checks the machine, has the person choose a disk by typing its name,
// writes the image onto it and verifies it, then says what the firmware must
// be set to and restarts. It returns when the machine restarts, or with an
// error to start over from.
func Run(ctx context.Context, c Config) error {
	lines := bufio.NewScanner(c.In)
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(c.Out, format, args...) }
	ask := func(question string) (string, error) {
		say("%s", question)
		if !lines.Scan() {
			if err := lines.Err(); err != nil {
				return "", err
			}
			return "", io.EOF
		}
		return strings.TrimSpace(lines.Text()), nil
	}
	restart := func(why string) error {
		say("%s\n\nPress Enter to restart.\n", why)
		if _, err := ask(""); err != nil {
			return err
		}
		return c.Restart()
	}

	say("Lanvoy's installer, version %s.\n\nIt writes the Lanvoy machine onto one of this machine's disks, erasing it.\n\n", c.Version)
	if !HasTPM2(c.Root) {
		return restart("This machine has no TPM 2.0, which Lanvoy needs: it keeps its secrets sealed\n" +
			"to it. Turn the TPM on in the firmware, often named fTPM, Intel PTT or\n" +
			"Security Device, then start the installer again.")
	}
	base, err := requirements.Base(c.Root)
	if err != nil {
		return err
	}
	if short := requirements.BaseShortfalls(base); len(short) > 0 {
		say("This machine falls short of production, which is enough for an evaluation:\n")
		for _, s := range short {
			say("- %s.\n", s)
		}
		say("\n")
	}

	image, img, err := c.Open()
	if err != nil {
		return fmt.Errorf("open the image on the installer's medium: %w", err)
	}
	defer func() { _ = image.Close() }()
	medium, err := MediumDisk(c.Root)
	if err != nil {
		return err
	}
	disks, err := Disks(c.Root, medium, img.Size)
	if err != nil {
		return err
	}
	if len(disks) == 0 {
		return restart(fmt.Sprintf("No disk here can hold Lanvoy, which needs at least %d GB.", gigabytes(img.Size)))
	}
	say("The disks Lanvoy can be installed onto:\n\n")
	for _, d := range disks {
		// Each row fits in 80 columns, the longest model cut short.
		say("  %-8s %6d GB  %-18s %s\n", d.Name, gigabytes(d.Size), cut(d.Model, 18), describe(d))
	}
	say("\n")
	var disk Disk
	for {
		name, err := ask("Type the name of the disk to erase and install Lanvoy onto: ")
		if err != nil {
			return err
		}
		i := slices.IndexFunc(disks, func(d Disk) bool { return d.Name == name })
		if i >= 0 {
			disk = disks[i]
			break
		}
		say("No disk here is named %q. Type one of the names above.\n", name)
	}
	if short := requirements.DiskShortfalls(disk.Size, disk.SSD); len(short) > 0 {
		say("\n%s falls short of production, which is enough for an evaluation:\n", disk.Name)
		for _, s := range short {
			say("- %s.\n", s)
		}
	}

	installed, release, err := c.Claim()
	if err != nil {
		return err
	}
	defer release()
	if installed != "" {
		say("\nThe installer on the other console installed Lanvoy onto %s.\n", installed)
		disk.Name = installed
	} else {
		say("\nWriting Lanvoy onto %s.\n", disk.Name)
		next := 10
		progress := func(done int64) {
			for next <= 100 && done*100 >= int64(next)*img.Size {
				say("  %d%%\n", next)
				next += 10
			}
		}
		if err := Write(ctx, image, img, filepath.Join(c.Root, "dev", disk.Name), progress); err != nil {
			return restart(fmt.Sprintf("Writing Lanvoy failed: %v.", err))
		}
		say("The disk holds the image, checked against its SHA-256.\n")
		if err := c.Done(disk.Name); err != nil {
			return err
		}
		if err := c.BootEntry(disk.Name); err != nil {
			say("The firmware could not be told to start %s first: %v. Choose it in its\nboot menu.\n", disk.Name, err)
		} else {
			say("The firmware starts %s first now.\n", disk.Name)
		}
	}
	say("\nLanvoy is installed on %s.\n\n", disk.Name)
	if SecureBoot(c.Root) {
		say("Secure Boot is on. Turn it off in the firmware before this machine starts\nfrom %s: Lanvoy's releases do not boot through it yet.\n\n", disk.Name)
	}
	say("%s\n", FirmwareSettings)
	if _, err := ask("Remove the installer's USB stick or disc, then press Enter to restart. "); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return c.Restart()
}

// describe says what kind of disk d is, and whether writing erases
// anything on it.
func describe(d Disk) string {
	var what []string
	if d.SSD {
		what = append(what, "SSD")
	} else {
		what = append(what, "not an SSD")
	}
	if d.Removable {
		what = append(what, "removable")
	}
	if d.Partitioned {
		what = append(what, "holds partitions")
	} else {
		what = append(what, "no partitions")
	}
	return strings.Join(what, ", ")
}

// cut shortens text to at most n characters.
func cut(text string, n int) string {
	if runes := []rune(text); len(runes) > n {
		return string(runes[:n])
	}
	return text
}

// gigabytes rounds bytes to whole gigabytes, as disks are sold.
func gigabytes(bytes int64) int64 {
	return int64(math.Round(float64(bytes) / (1 << 30)))
}
