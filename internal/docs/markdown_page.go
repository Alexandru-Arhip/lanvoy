package docs

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/model"
)

// Markdown writes a page as Markdown, for a wiki or a repository: its
// tables as GitHub-flavored tables, its note as written, and each of its
// diagrams as an SVG file beside it, linked as an image. It returns the page
// and the diagrams' files, by name.
func Markdown(p model.Page) ([]byte, map[string][]byte) {
	var b bytes.Buffer
	stamp := Stamp(p.GeneratedAt)
	link := func(text, page string) string {
		if page == "" {
			return mdText(text)
		}
		return "[" + mdText(text) + "](" + InMarkdown.href(page) + ")"
	}
	fmt.Fprintf(&b, "# %s\n\n", mdText(p.Title))
	fmt.Fprintf(&b, "_%s_. %s: %s.\n\n", mdText(p.Kind), mdText(levelWords(p.Level)), mdText(p.State))
	fmt.Fprintf(&b, "> %s from Lanvoy's live model; not live.\n\n", stamp)
	if len(p.Flags) > 0 {
		b.WriteString("## Flags\n\n")
		for _, f := range p.Flags {
			fmt.Fprintf(&b, "- **%s**: %s\n", f.Level, mdText(f.Message))
		}
		b.WriteString("\n")
	}
	for _, s := range p.Sections {
		fmt.Fprintf(&b, "## %s\n\n", mdText(s.Title))
		for _, f := range s.Facts {
			fmt.Fprintf(&b, "- **%s:** %s\n", mdText(f.Name), link(f.Value, f.Link))
		}
		if len(s.Facts) > 0 {
			b.WriteString("\n")
		}
		for _, tb := range s.Tables {
			if tb.Title != "" {
				fmt.Fprintf(&b, "### %s\n\n", mdText(tb.Title))
			}
			if len(tb.Rows) == 0 {
				fmt.Fprintf(&b, "%s\n\n", mdText(tb.Empty))
				continue
			}
			b.WriteString("| " + strings.Join(cells(tb.Columns), " | ") + " |\n")
			b.WriteString("|" + strings.Repeat(" --- |", len(tb.Columns)) + "\n")
			for _, row := range tb.Rows {
				var out []string
				for _, c := range row {
					text := link(c.Text, c.Link)
					if c.Level != "" {
						text = levelWords(c.Level) + ": " + text
					}
					out = append(out, cell(text))
				}
				b.WriteString("| " + strings.Join(out, " | ") + " |\n")
			}
			b.WriteString("\n")
		}
	}
	files := map[string][]byte{}
	diagram := func(title, name, svg string) {
		files[name] = []byte(svg)
		fmt.Fprintf(&b, "![%s](%s)\n\n", mdText(title), name)
	}
	if p.Network != nil {
		b.WriteString("## The network\n\n")
		diagram("The network", p.Name+"-network.svg", NetworkSVG(*p.Network, stamp, InMarkdown))
	}
	if len(p.Clusters) > 0 {
		b.WriteString("## Diagram\n\n")
		for i, c := range p.Clusters {
			diagram("The cluster "+c.Name, fmt.Sprintf("%s-cluster-%d.svg", p.Name, i+1), ClusterSVG(c, stamp, InMarkdown))
		}
	}
	if len(p.Racks) > 0 {
		b.WriteString("## Racks\n\n")
		for i, r := range p.Racks {
			diagram("The rack "+r.Name, fmt.Sprintf("%s-rack-%d.svg", p.Name, i+1), RackSVG(r, stamp, InMarkdown))
		}
	}
	tiers := func(title string, list []model.Tier) {
		if len(list) == 0 {
			return
		}
		fmt.Fprintf(&b, "## %s\n\n", title)
		for _, tier := range list {
			fmt.Fprintf(&b, "### %s\n\n", mdText(tier.Name))
			for _, box := range tier.Boxes {
				line := link(box.Name, model.PageOf(box.Thing)) + ": " + mdText(box.Kind)
				if box.State != "" {
					line += ", " + mdText(box.State)
				}
				fmt.Fprintf(&b, "- %s\n", line)
			}
			b.WriteString("\n")
		}
	}
	tiers("What runs on it", p.Above)
	tiers("What it runs on", p.Below)
	note := func(title string) {
		fmt.Fprintf(&b, "## %s\n\n", title)
		if p.Note == nil {
			b.WriteString("No note.\n\n")
			return
		}
		b.WriteString(p.Note.Text + "\n\n")
		fmt.Fprintf(&b, "_Version %d, saved by %s on %s._\n\n", p.Note.Version, mdText(p.Note.By),
			p.Note.At.In(p.GeneratedAt.Location()).Format("2 January 2006 at 15:04 MST"))
	}
	if p.Thing != "" {
		note("Note")
		b.WriteString("## Recent history\n\n")
		switch {
		case p.NoHistory != "":
			b.WriteString(mdText(p.NoHistory) + "\n\n")
		case len(p.History) == 0:
			b.WriteString("Nothing yet.\n\n")
		default:
			b.WriteString("| When | What | Who | Details |\n| --- | --- | --- | --- |\n")
			for _, e := range p.History {
				fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", e.At.In(p.GeneratedAt.Location()).Format("2 January 2006 at 15:04 MST"),
					cell(mdText(e.Kind)), cell(mdText(e.Who())), cell(mdText(e.Summary)))
			}
			b.WriteString("\n")
		}
	} else if p.Note != nil {
		note("The company's note")
	}
	if len(p.Index) > 0 {
		b.WriteString("## Pages\n\n")
		for _, g := range p.Index {
			fmt.Fprintf(&b, "### %s\n\n", mdText(g.Name))
			for _, ref := range g.Pages {
				line := link(ref.Title, ref.Page)
				if ref.Kind != "" {
					line += ", " + mdText(ref.Kind)
				}
				fmt.Fprintf(&b, "- %s\n", line)
			}
			b.WriteString("\n")
		}
	}
	fmt.Fprintf(&b, "---\n\n%s from Lanvoy's live model; not live.\n", stamp)
	return b.Bytes(), files
}

func levelWords(l model.Level) string {
	if l == "" {
		return "ok"
	}
	return string(l)
}

// mdText escapes what Markdown would read as formatting in a value.
func mdText(s string) string {
	r := strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "`", "\\`", "[", `\[`, "]", `\]`, "<", "&lt;", ">", "&gt;", "#", `\#`)
	return r.Replace(s)
}

// cell keeps a value on one line of a table, its pipes escaped.
func cell(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "|", `\|`), "\n", " ")
}

func cells(list []string) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = cell(mdText(s))
	}
	return out
}

// Print writes every page as one document, for printing the whole
// documentation at once: each page's body after the other, its links
// within the document, stamped once at its top and its foot.
func Print(pages []model.Page) ([]byte, error) {
	var bodies []string
	for _, p := range pages {
		page, err := HTML(p, Options{Links: InPrint})
		if err != nil {
			return nil, err
		}
		text := string(page)
		start, end := strings.Index(text, "<main>"), strings.LastIndex(text, "</main>")
		if start < 0 || end < start {
			return nil, fmt.Errorf("the page %s has no body", p.Name)
		}
		bodies = append(bodies, `<article id="`+p.Name+`" class="printed">`+text[start+len("<main>"):end]+"</article>")
	}
	if len(pages) == 0 {
		return nil, fmt.Errorf("no page to print")
	}
	stamp := Stamp(pages[0].GeneratedAt) + " from Lanvoy's live model; not live."
	var b bytes.Buffer
	b.WriteString(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Lanvoy's documentation</title>
<style>` + style + `
.printed { break-before: page; }
.printed:first-of-type { break-before: auto; }
</style>
</head>
<body>
<p class="stamp">` + escText(stamp) + `</p>
<main>
`)
	b.WriteString(strings.Join(bodies, "\n"))
	b.WriteString("\n</main>\n<p class=\"stamp\">" + escText(stamp) + "</p>\n</body>\n</html>\n")
	return b.Bytes(), nil
}

func escText(s string) string { return esc(s) }
