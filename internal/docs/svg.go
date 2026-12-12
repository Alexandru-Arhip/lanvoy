package docs

import (
	"fmt"
	"html"
	"strings"
	"unicode/utf8"

	"github.com/Alexandru-Arhip/lanvoy/internal/model"
)

// The diagrams, as design/features/documentation.md sets them: boxes in
// boxes, laid out by fixed rules, each with its state in words and its own
// caption saying when it was generated.

const (
	columnWidth = 260
	columnGap   = 20
	perRow      = 4
	line        = 18
	pad         = 10
	unitHeight  = 16
)

// svg writes a diagram as it builds it.
type svg struct {
	b     strings.Builder
	links Links
}

func esc(s string) string { return html.EscapeString(s) }

// clip shortens text to fit a box, the page's text holding it whole.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

func levelClass(l model.Level) string {
	switch l {
	case model.ActNow:
		return "now"
	case model.Attention:
		return "attn"
	case model.Off:
		return "off"
	case model.OK:
		return "ok"
	}
	return "ok"
}

func (s *svg) text(x, y int, class, text string) {
	fmt.Fprintf(&s.b, `<text x="%d" y="%d" class="%s">%s</text>`, x, y, class, esc(text))
}

// linked writes body inside a link to page, when it names one.
func (s *svg) linked(page string, body func()) {
	if page == "" {
		body()
		return
	}
	fmt.Fprintf(&s.b, `<a href="%s"%s>`, esc(s.links.href(page)), s.links.target())
	body()
	s.b.WriteString("</a>")
}

func (s *svg) box(x, y, w, h int, level model.Level, class string) {
	fmt.Fprintf(&s.b, `<rect x="%d" y="%d" width="%d" height="%d" rx="6" class="%s %s"/>`, x, y, w, h, class, levelClass(level))
}

// item writes a thing's two lines: its name, then its detail and state.
func (s *svg) item(x, y, w int, it model.DiagramItem) {
	s.linked(it.Link, func() { s.text(x, y, "name", clip(it.Name, w/8)) })
	detail := it.State
	if it.Detail != "" {
		detail = it.Detail + " · " + it.State
	}
	s.text(x, y+line-4, "detail", clip(detail, w/6))
}

func (s *svg) open(width, height int, id, title string) {
	fmt.Fprintf(&s.b, `<svg xmlns="http://www.w3.org/2000/svg" class="diagram" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-labelledby="%s">`,
		width, height, width, height, id)
	fmt.Fprintf(&s.b, `<title id="%s">%s</title>`, id, esc(title))
	s.b.WriteString(diagramStyle)
}

func (s *svg) close(width, height int, stamp string) string {
	s.text(pad, height-pad, "caption", stamp)
	s.b.WriteString("</svg>")
	_ = width
	return s.b.String()
}

// diagramStyle colors a diagram by level, as the interface does, inside the
// drawing itself, so it reads opened alone.
const diagramStyle = `<style>
text{font:12px system-ui,sans-serif;fill:#1b1f24}
.name{font-weight:600}.detail,.caption{fill:#5a6372;font-size:11px}.head{font-weight:700;font-size:13px}
rect{fill:#ffffff;stroke:#cfd4dc;stroke-width:1.2}rect.column{fill:#f6f7f9}
rect.ok{stroke:#17803f}rect.attn{stroke:#8f5e05;stroke-width:2}rect.now{stroke:#c62f25;stroke-width:2.4}rect.off{stroke:#8a93a1;stroke-dasharray:4 3}
a .name{fill:#2563d4}
@media (prefers-color-scheme:dark){text{fill:#e6e9ee}.detail,.caption{fill:#a3abb7}rect{fill:#181c22;stroke:#39414c}rect.column{fill:#12151a}a .name{fill:#6a9ef2}}
</style>`

// NetworkSVG draws the VLANs, each with its subnets and the machines that
// have addresses in each, four columns to a row.
func NetworkSVG(d model.NetworkDiagram, stamp string, links Links) string {
	s := &svg{links: links}
	heights := make([]int, len(d.Columns))
	for i, c := range d.Columns {
		h := 2*pad + line + 6
		for _, sub := range c.Subnets {
			h += 2*line + pad + len(sub.Machines)*2*line + pad
		}
		if len(c.Subnets) == 0 {
			h += line
		}
		heights[i] = h
	}
	rows := (len(d.Columns) + perRow - 1) / perRow
	rowHeights := make([]int, rows)
	for i, h := range heights {
		rowHeights[i/perRow] = max(rowHeights[i/perRow], h)
	}
	width := min(len(d.Columns), perRow)*(columnWidth+columnGap) + columnGap
	height := columnGap + 2*line
	for _, h := range rowHeights {
		height += h + columnGap
	}
	if len(d.Columns) == 0 {
		width, height = 400, 3*line+2*pad
	}
	s.open(width, height, "network", "The network: each VLAN with its subnets, and the machines with addresses in each")
	if len(d.Columns) == 0 {
		s.text(pad, pad+line, "detail", "The address plan holds no subnet.")
	}
	y0 := columnGap
	for i, c := range d.Columns {
		if i > 0 && i%perRow == 0 {
			y0 += rowHeights[i/perRow-1] + columnGap
		}
		x := columnGap + (i%perRow)*(columnWidth+columnGap)
		s.box(x, y0, columnWidth, heights[i], model.OK, "column")
		s.text(x+pad, y0+pad+12, "head", clip(c.Name, 34))
		y := y0 + pad + line + 6
		if len(c.Subnets) == 0 {
			s.text(x+pad, y+12, "detail", "No subnet")
		}
		for _, sub := range c.Subnets {
			h := 2*line + pad + len(sub.Machines)*2*line
			s.box(x+pad/2, y, columnWidth-pad, h, sub.Level, "")
			s.item(x+pad, y+line-2, columnWidth-2*pad, sub.DiagramItem)
			my := y + 2*line + 8
			for _, m := range sub.Machines {
				s.item(x+2*pad, my+line-4, columnWidth-3*pad, model.DiagramItem{Name: m.Name, Detail: m.Detail, State: m.State, Link: m.Link})
				my += 2 * line
			}
			y += h + pad
		}
	}
	return s.close(width, height, stamp)
}

// ClusterSVG draws a cluster: a column per member with its guests, under
// each guest the workloads with pods on it, and the shared storage along
// the bottom.
func ClusterSVG(d model.ClusterDiagram, stamp string, links Links) string {
	s := &svg{links: links}
	heights := make([]int, len(d.Members))
	tallest := 0
	for i, m := range d.Members {
		h := 2*pad + 2*line + 4
		for _, g := range m.Guests {
			h += 2*line + pad + len(g.Workloads)*line + pad/2
		}
		if len(m.Guests) == 0 {
			h += line
		}
		heights[i] = h
		tallest = max(tallest, h)
	}
	columns := max(len(d.Members), 1)
	width := columns*(columnWidth+columnGap) + columnGap
	height := columnGap + tallest + columnGap + 2*line + columnGap + 2*line
	s.open(width, height, "cluster-"+d.Name, "The cluster "+d.Name+": its members, their guests, and the workloads on each")
	for i, m := range d.Members {
		x := columnGap + i*(columnWidth+columnGap)
		y := columnGap
		s.box(x, y, columnWidth, tallest, m.Level, "column")
		s.item(x+pad, y+pad+12, columnWidth-2*pad, m.DiagramItem)
		y += pad + 2*line + 4
		if len(m.Guests) == 0 {
			s.text(x+pad, y+12, "detail", "No guests")
		}
		for _, g := range m.Guests {
			h := 2*line + len(g.Workloads)*line + pad/2
			s.box(x+pad/2, y, columnWidth-pad, h, g.Level, "")
			s.item(x+pad, y+line-2, columnWidth-2*pad, g.DiagramItem)
			wy := y + 2*line + 10
			for _, w := range g.Workloads {
				s.text(x+2*pad, wy, "detail", clip("runs "+w, 40))
				wy += line
			}
			y += h + pad
		}
	}
	storage := "No shared storage"
	if len(d.Storage) > 0 {
		storage = "Shared storage: " + strings.Join(d.Storage, ", ")
	}
	sy := columnGap + tallest + columnGap
	s.box(columnGap, sy, width-2*columnGap, 2*line, model.OK, "column")
	s.text(columnGap+pad, sy+line+4, "detail", clip(storage, (width-2*columnGap)/6))
	return s.close(width, height, stamp)
}

// RackSVG draws a rack, its units numbered from 1 at the bottom, with each
// asset across its units and those without a position beside it.
func RackSVG(d model.RackDiagram, stamp string, links Links) string {
	s := &svg{links: links}
	rackWidth := 300
	left := columnGap + 28
	width := left + rackWidth + columnGap + columnWidth
	height := columnGap + 2*line + d.Height*unitHeight + columnGap + 2*line
	s.open(width, height, "rack-"+d.Name, "The rack "+d.Name+", unit by unit")
	s.text(left, columnGap+12, "head", clip(d.Name, 40))
	top := columnGap + 2*line
	fmt.Fprintf(&s.b, `<rect x="%d" y="%d" width="%d" height="%d" rx="2" class="column ok"/>`, left, top, rackWidth, d.Height*unitHeight)
	for u := 1; u <= d.Height; u++ {
		y := top + (d.Height-u)*unitHeight
		s.text(columnGap, y+12, "detail", itoa(u))
	}
	for _, a := range d.Assets {
		units := max(a.Units, 1)
		y := top + (d.Height-(a.Unit+units-1))*unitHeight
		s.box(left+2, y+1, rackWidth-4, units*unitHeight-2, a.Level, "")
		label := a.Name + " · " + a.State
		s.linked(a.Link, func() { s.text(left+pad, y+12, "name", clip(label, 40)) })
	}
	if len(d.Unplaced) > 0 {
		x := left + rackWidth + columnGap
		s.text(x, top+12, "head", "In it, without a position")
		for i, it := range d.Unplaced {
			s.item(x, top+12+(i+1)*2*line, columnWidth, it)
		}
	}
	return s.close(width, height, stamp)
}
