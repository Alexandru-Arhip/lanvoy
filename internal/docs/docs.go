// Package docs writes the documentation's pages, as
// design/features/documentation.md describes: each page of the model as a
// document of its own, HTML with its stylesheet, its diagrams drawn in SVG,
// stamped with when it was generated, read in Lanvoy exactly as an export
// holds it.
package docs

import (
	"bytes"
	_ "embed"
	"html/template"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/history"
	"github.com/Alexandru-Arhip/lanvoy/internal/model"
)

// Links is how a page links to the others.
type Links int

const (
	// InLanvoy links to the documentation's pages in Lanvoy, leaving the
	// frame a page is shown in, so the address follows the page read.
	InLanvoy Links = iota
	// InBundle links to the pages' files beside it, as an export holds
	// them.
	InBundle
	// InMarkdown links to the pages' Markdown files beside it.
	InMarkdown
	// InPrint links to the pages within one document, for printing.
	InPrint
)

func (l Links) href(page string) string {
	switch l {
	case InBundle:
		return page + ".html"
	case InMarkdown:
		return page + ".md"
	case InPrint:
		return "#" + page
	case InLanvoy:
	}
	return "/documentation/" + page
}

func (l Links) target() string {
	if l == InLanvoy {
		return ` target="_top"`
	}
	return ""
}

// Options are how a page is written.
type Options struct {
	Links Links
	// Theme is light or dark; empty follows the reader's system.
	Theme string
}

// Stamp says when a page or a diagram was generated.
func Stamp(t time.Time) string {
	return "Generated on " + t.Format("2 January 2006 at 15:04 MST")
}

//go:embed style.css
var style string

var page = template.Must(template.New("page").Funcs(template.FuncMap{
	"level": levelClass,
}).Parse(pageTemplate))

// view is what the template reads.
type view struct {
	model.Page
	Theme   string
	Style   template.CSS
	Stamp   string
	links   Links
	Edit    string
	Note    template.HTML
	Network template.HTML
	Diagram []template.HTML
}

// Href links to a page.
func (v view) Href(page string) string { return v.links.href(page) }

// Target is a link's target, for links leaving Lanvoy's frame.
func (v view) Target() template.HTMLAttr {
	return template.HTMLAttr(v.links.target()) //nolint:gosec // One of two fixed attributes.
}

// PageOf names a thing's page, empty for a thing without one.
func (v view) PageOf(thing string) string { return model.PageOf(thing) }

// When says a moment in the time zone the page was generated in.
func (v view) When(t time.Time) string {
	return t.In(v.GeneratedAt.Location()).Format("2 January 2006 at 15:04 MST")
}

// Who names who made a history entry.
func (v view) Who(e history.Entry) string { return e.Who() }

// lanvoyPage is where Lanvoy shows a thing and edits its note.
func lanvoyPage(thing string) string {
	kind, id, _ := strings.Cut(thing, ":")
	switch kind {
	case model.MachineKind:
		return "/machines/" + id
	case model.ClusterKind:
		return "/clusters/" + id
	case model.KubernetesKind:
		return "/kubernetes/" + id
	case model.AssetKind:
		return "/inventory/" + id
	}
	return "/trace?thing=" + thing
}

// HTML writes a page.
func HTML(p model.Page, o Options) ([]byte, error) {
	stamp := Stamp(p.GeneratedAt)
	v := view{Page: p, Theme: o.Theme, Style: template.CSS(style), Stamp: stamp, links: o.Links} //nolint:gosec // The stylesheet is Lanvoy's own, embedded.
	if p.Thing != "" && o.Links == InLanvoy {
		v.Edit = lanvoyPage(p.Thing)
	}
	if p.Note != nil {
		v.Note = template.HTML(NoteHTML(p.Note.Text)) //nolint:gosec // NoteHTML escapes all but its own elements.
	}
	if p.Network != nil {
		v.Network = template.HTML(NetworkSVG(*p.Network, stamp, o.Links)) //nolint:gosec // The drawing escapes its text.
	}
	for _, c := range p.Clusters {
		v.Diagram = append(v.Diagram, template.HTML(ClusterSVG(c, stamp, o.Links))) //nolint:gosec // The drawing escapes its text.
	}
	for _, r := range p.Racks {
		v.Diagram = append(v.Diagram, template.HTML(RackSVG(r, stamp, o.Links))) //nolint:gosec // The drawing escapes its text.
	}
	var b bytes.Buffer
	if err := page.Execute(&b, v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

const pageTemplate = `<!doctype html>
<html lang="en"{{if .Theme}} data-theme="{{.Theme}}"{{end}}>
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · Lanvoy's documentation</title>
<style>{{.Style}}</style>
</head>
<body>
<p class="stamp" data-testid="stamp">{{.Stamp}} from Lanvoy's live model; not live.</p>
<main>
<p class="kind">{{.Kind}}</p>
<h1>{{.Title}}</h1>
<p class="state {{level .Level}}"><span class="dot"></span>{{.State}}</p>
{{if .Edit}}<p class="edit">Its note is edited on <a href="{{.Edit}}"{{.Target}}>its page in Lanvoy</a>.</p>{{end}}
{{if .Flags}}<section aria-label="Flags"><h2>Flags</h2><ul class="flags">{{range .Flags}}<li class="{{level .Level}}"><strong>{{.Level}}</strong>: {{.Message}}</li>{{end}}</ul></section>{{end}}
{{range .Sections}}<section aria-label="{{.Title}}"><h2>{{.Title}}</h2>
{{if .Facts}}<dl>{{range .Facts}}<dt>{{.Name}}</dt><dd>{{if .Link}}<a href="{{$.Href .Link}}"{{$.Target}}>{{.Value}}</a>{{else}}{{.Value}}{{end}}</dd>{{end}}</dl>{{end}}
{{range .Tables}}{{if .Title}}<h3>{{.Title}}</h3>{{end}}{{if .Rows}}<table><thead><tr>{{range .Columns}}<th>{{.}}</th>{{end}}</tr></thead><tbody>
{{range .Rows}}<tr>{{range .}}<td>{{if .Level}}<span class="dot {{level .Level}}"></span>{{end}}{{if .Link}}<a href="{{$.Href .Link}}"{{$.Target}}>{{.Text}}</a>{{else}}{{.Text}}{{end}}</td>{{end}}</tr>
{{end}}</tbody></table>{{else}}<p class="muted">{{.Empty}}</p>{{end}}
{{end}}</section>
{{end}}
{{if .Network}}<section aria-label="The network diagram"><h2>The network</h2><figure>{{.Network}}</figure></section>{{end}}
{{if .Diagram}}<section aria-label="Diagrams"><h2>{{if .Racks}}Racks{{else}}Diagram{{end}}</h2>{{range .Diagram}}<figure>{{.}}</figure>{{end}}</section>{{end}}
{{if .Above}}<section aria-label="What runs on it"><h2>What runs on it</h2>{{range .Above}}<h3>{{.Name}}</h3><ul>{{range .Boxes}}<li>{{$p := $.PageOf .Thing}}<span class="dot {{level .Level}}"></span>{{if $p}}<a href="{{$.Href $p}}"{{$.Target}}>{{.Name}}</a>{{else}}{{.Name}}{{end}}: {{.Kind}}{{if .State}}, {{.State}}{{end}}</li>{{end}}</ul>{{end}}</section>{{end}}
{{if .Below}}<section aria-label="What it runs on"><h2>What it runs on</h2>{{range .Below}}<h3>{{.Name}}</h3><ul>{{range .Boxes}}<li>{{$p := $.PageOf .Thing}}<span class="dot {{level .Level}}"></span>{{if $p}}<a href="{{$.Href $p}}"{{$.Target}}>{{.Name}}</a>{{else}}{{.Name}}{{end}}: {{.Kind}}{{if .State}}, {{.State}}{{end}}</li>{{end}}</ul>{{end}}</section>{{end}}
{{if .Thing}}<section aria-label="Note"><h2>Note</h2>{{if .Page.Note}}<div class="note">{{.Note}}</div><p class="muted">Version {{.Page.Note.Version}}, saved by {{.Page.Note.By}} on {{$.When .Page.Note.At}}.</p>{{else}}<p class="muted">No note.</p>{{end}}</section>
<section aria-label="Recent history"><h2>Recent history</h2>{{if .NoHistory}}<p class="muted">{{.NoHistory}}</p>{{else if .History}}<table><thead><tr><th>When</th><th>What</th><th>Who</th><th>Details</th></tr></thead><tbody>
{{range .History}}<tr><td>{{$.When .At}}</td><td>{{.Kind}}</td><td>{{$.Who .}}</td><td>{{.Summary}}</td></tr>
{{end}}</tbody></table>{{else}}<p class="muted">Nothing yet.</p>{{end}}</section>{{end}}
{{if .Page.Note}}{{if not .Thing}}<section aria-label="The company's note"><h2>The company's note</h2><div class="note">{{.Note}}</div><p class="muted">Version {{.Page.Note.Version}}, saved by {{.Page.Note.By}} on {{$.When .Page.Note.At}}.</p></section>{{end}}{{end}}
{{if .Index}}<section aria-label="Pages"><h2>Pages</h2>{{range .Index}}<h3>{{.Name}}</h3><ul>{{range .Pages}}<li><a href="{{$.Href .Page}}"{{$.Target}}>{{.Title}}</a>{{if .Kind}}, {{.Kind}}{{end}}</li>{{end}}</ul>{{end}}</section>{{end}}
</main>
<p class="stamp">{{.Stamp}} from Lanvoy's live model; not live.</p>
</body>
</html>
`
