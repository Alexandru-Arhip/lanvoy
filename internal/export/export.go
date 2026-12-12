// Package export writes the documentation out of Lanvoy, as
// design/features/documentation.md describes: as an HTML bundle and as
// Markdown, on request and every day to a place the company chooses, never
// holding a secret Lanvoy keeps.
package export

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"html"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/docs"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/model"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

// MinSecret is the shortest kept secret an export is checked for: shorter
// values, such as a common word, would refuse exports for nothing.
const MinSecret = 12

// Keeper keeps secrets, which it opens for an export's check.
type Keeper interface {
	KeptSecrets(ctx context.Context) ([]secrets.Kept, error)
}

// SecretError is an export refused because a file of it holds a secret
// Lanvoy keeps; it names the file and the kind of secret, never the secret.
type SecretError struct {
	File, Kind string
}

func (e SecretError) Error() string {
	return fmt.Sprintf("the export is refused: %s holds a %s Lanvoy keeps", e.File, e.Kind)
}

// Service writes the documentation's exports.
type Service struct {
	db      *pgxpool.Pool
	box     *secrets.Box
	model   *model.Service
	flags   *flags.Service
	keepers []Keeper
	now     func() time.Time

	mu       sync.Mutex
	onChange []func()
}

// New returns a Service that writes the pages model generates, keeps its
// settings in db with their secrets sealed in box, raises its flag through
// fl, and checks every export against the secrets the keepers keep, and its
// own.
func New(db *pgxpool.Pool, box *secrets.Box, m *model.Service, fl *flags.Service, keepers ...Keeper) *Service {
	return &Service{db: db, box: box, model: m, flags: fl, keepers: keepers, now: time.Now}
}

// SetClock replaces the clock, for tests.
func (s *Service) SetClock(now func() time.Time) {
	s.now = now
}

// OnChange calls f after the export's state changes.
func (s *Service) OnChange(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onChange = append(s.onChange, f)
}

func (s *Service) changed() {
	s.mu.Lock()
	list := append([]func(){}, s.onChange...)
	s.mu.Unlock()
	for _, f := range list {
		f()
	}
}

// Archive is an export, as one ZIP archive.
type Archive struct {
	Name string
	Data []byte
}

// Archives returns the whole documentation, generated at now, as two
// archives named with the day: the HTML bundle, every page as Lanvoy shows
// it, index.html the overview and print.html every page in one document;
// and the Markdown, every page with its diagrams beside it, README.md the
// overview.
func (s *Service) Archives(ctx context.Context, now time.Time) (Archive, Archive, error) {
	pages, err := s.pages(ctx, now)
	if err != nil {
		return Archive{}, Archive{}, err
	}
	day := now.Format(time.DateOnly)
	htmlFiles := map[string][]byte{}
	markdownFiles := map[string][]byte{}
	for _, p := range pages {
		page, err := docs.HTML(p, docs.Options{Links: docs.InBundle})
		if err != nil {
			return Archive{}, Archive{}, err
		}
		htmlFiles[p.Name+".html"] = page
		md, diagrams := docs.Markdown(p)
		markdownFiles[p.Name+".md"] = md
		for name, data := range diagrams {
			markdownFiles[name] = data
		}
		if p.Name == model.OverviewPage {
			htmlFiles["index.html"], markdownFiles["README.md"] = page, md
		}
	}
	if htmlFiles["print.html"], err = docs.Print(pages); err != nil {
		return Archive{}, Archive{}, err
	}
	if err := s.check(ctx, htmlFiles); err != nil {
		return Archive{}, Archive{}, err
	}
	if err := s.check(ctx, markdownFiles); err != nil {
		return Archive{}, Archive{}, err
	}
	htmlName, markdownName := HTMLName(day), MarkdownName(day)
	bundle, err := zipped(folderOf(htmlName), htmlFiles)
	if err != nil {
		return Archive{}, Archive{}, err
	}
	markdown, err := zipped(folderOf(markdownName), markdownFiles)
	if err != nil {
		return Archive{}, Archive{}, err
	}
	return Archive{Name: htmlName, Data: bundle}, Archive{Name: markdownName, Data: markdown}, nil
}

// HTMLName and MarkdownName name a day's archives.
func HTMLName(day string) string     { return "lanvoy-documentation-" + day + ".zip" }
func MarkdownName(day string) string { return "lanvoy-documentation-" + day + "-markdown.zip" }

// folderOf is the folder an archive unzips into, named as it is.
func folderOf(archive string) string {
	return archive[:len(archive)-len(".zip")] + "/"
}

// pages generates every page the index names, the overview first.
func (s *Service) pages(ctx context.Context, now time.Time) ([]model.Page, error) {
	groups, err := s.model.Index(ctx)
	if err != nil {
		return nil, err
	}
	var out []model.Page
	for _, g := range groups {
		for _, ref := range g.Pages {
			if containsPage(out, ref.Page) {
				continue
			}
			p, err := s.model.Page(ctx, ref.Page, now)
			if err != nil {
				return nil, fmt.Errorf("the page %s: %w", ref.Page, err)
			}
			out = append(out, p)
		}
	}
	return out, nil
}

func containsPage(list []model.Page, name string) bool {
	for _, p := range list {
		if p.Name == name {
			return true
		}
	}
	return false
}

// PageHTML returns one page, generated at now, as its HTML file.
func (s *Service) PageHTML(ctx context.Context, name string, now time.Time) ([]byte, error) {
	p, err := s.model.Page(ctx, name, now)
	if err != nil {
		return nil, err
	}
	page, err := docs.HTML(p, docs.Options{Links: docs.InBundle})
	if err != nil {
		return nil, err
	}
	return page, s.check(ctx, map[string][]byte{name + ".html": page})
}

// PageMarkdown returns one page, generated at now, as an archive of its
// Markdown with its diagrams.
func (s *Service) PageMarkdown(ctx context.Context, name string, now time.Time) ([]byte, error) {
	p, err := s.model.Page(ctx, name, now)
	if err != nil {
		return nil, err
	}
	md, files := docs.Markdown(p)
	files[name+".md"] = md
	if err := s.check(ctx, files); err != nil {
		return nil, err
	}
	return zipped(name+"/", files)
}

// check refuses files that hold a secret Lanvoy keeps, as it is or as HTML
// writes it.
func (s *Service) check(ctx context.Context, files map[string][]byte) error {
	var kept []secrets.Kept
	for _, k := range append([]Keeper{s}, s.keepers...) {
		list, err := k.KeptSecrets(ctx)
		if err != nil {
			return fmt.Errorf("open the secrets Lanvoy keeps, to check the export: %w", err)
		}
		kept = append(kept, list...)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		text := textOf(name, files[name])
		for _, k := range kept {
			if len(k.Value) < MinSecret {
				continue
			}
			if bytes.Contains(files[name], k.Value) || bytes.Contains(text, squeezed(k.Value)) {
				return SecretError{File: name, Kind: k.Kind}
			}
		}
	}
	return nil
}

var (
	tag        = regexp.MustCompile(`<[^>]*>`)
	mdEscape   = regexp.MustCompile("\\\\([\\\\*_`\\[\\]#|])")
	whitespace = regexp.MustCompile(`\s+`)
)

// textOf is a file's text as a reader sees it, without whitespace: an HTML
// page or a drawing without its tags and its characters unescaped, Markdown
// without its escapes, so a secret split over lines or escaped is found.
func textOf(name string, data []byte) []byte {
	switch {
	case strings.HasSuffix(name, ".html"), strings.HasSuffix(name, ".svg"):
		data = []byte(html.UnescapeString(string(tag.ReplaceAll(data, nil))))
	case strings.HasSuffix(name, ".md"):
		data = []byte(html.UnescapeString(string(mdEscape.ReplaceAll(data, []byte("$1")))))
	}
	return squeezed(data)
}

// squeezed is text without its whitespace.
func squeezed(data []byte) []byte {
	return whitespace.ReplaceAll(data, nil)
}

// zipped writes files into an archive, under folder, by name.
func zipped(folder string, files map[string][]byte) ([]byte, error) {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, name := range names {
		f, err := w.CreateHeader(&zip.FileHeader{Name: folder + name, Method: zip.Deflate, Modified: time.Now()})
		if err != nil {
			return nil, err
		}
		if _, err := f.Write(files[name]); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
