//go:build lab

package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

// TestLabTheCurrentImagesComeFromTheirPublishersChecked downloads the
// current images of Debian, Ubuntu LTS, Proxmox VE and Proxmox Backup Server
// from their publishers, with Debian's and Ubuntu's cloud images and their
// templates, and checks them against the keys Lanvoy ships, or Debian's cloud
// image against the checksums its server lists, as
// design/features/catalog.md describes. The images stay in .dev/images
// between runs, so a later run checks their signatures again and downloads
// only a new point release or build. Each Ubuntu LTS shares its keys, so
// 24.04 stands for the others.
func TestLabTheCurrentImagesComeFromTheirPublishersChecked(t *testing.T) {
	db := recordtest.New(t)
	fl := flags.New(db.Core)
	dir, err := filepath.Abs(filepath.Join("..", "..", ".dev", "images"))
	if err != nil {
		t.Fatal(err)
	}
	s := New(db.Core, dir)
	s.UseFlags(fl)
	ctx := t.Context()
	for _, id := range []string{"debian-13", "ubuntu-24.04", "proxmox-ve-9", "proxmox-backup-server-4",
		"debian-13-cloud", "ubuntu-24.04-cloud", "debian-13-template", "ubuntu-24.04-template"} {
		started := time.Now()
		if err := s.Download(ctx, id); err != nil {
			t.Errorf("download %s: %v", id, err)
			continue
		}
		path, err := s.Path(ctx, id)
		if err != nil {
			t.Errorf("check %s again: %v", id, err)
			continue
		}
		info, _ := os.Stat(path)
		t.Logf("%s: %s, %s, checked in %s", id, filepath.Base(path), size(info.Size()), time.Since(started).Round(time.Second))
	}

	// An image altered after its download is refused and flagged: Debian's,
	// cut short, beside the checksums and signature its publisher signed.
	altered := New(db.Core, t.TempDir())
	altered.UseFlags(fl)
	folder := filepath.Join(altered.dir, "debian-13")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	e, _ := s.entry("debian-13")
	name, _, ok := s.held(e)
	if !ok {
		t.Fatal("no image of Debian 13 to alter")
	}
	for _, file := range []string{e.src.Sums, e.src.Signature} {
		data, err := os.ReadFile(filepath.Join(dir, "debian-13", file))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, file), data, 0o600); err != nil { //nolint:gosec // The names are the catalog's own, in the test's folder.
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(folder, name), []byte("not "+name), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := altered.Path(ctx, "debian-13"); err == nil || !strings.Contains(err.Error(), "its checksum is") {
		t.Errorf("an altered image of Debian 13: %v", err)
	}
	list, _ := fl.List(ctx)
	if len(list) != 1 || !strings.Contains(list[0].Message, "Lanvoy refused the image of Debian 13") {
		t.Errorf("the flags are %+v", list)
	}
}
