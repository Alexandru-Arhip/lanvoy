package docs

import (
	"html"
	"regexp"
	"strconv"
	"strings"
)

// The Markdown subset notes take, as design/features/documentation.md sets
// it, read as web/src/markdown.ts reads it: paragraphs and line breaks,
// headings at two levels, bold, italic, inline code, code blocks, bulleted
// and numbered lists, and links to http and https addresses. Anything else
// stays as written, escaped.

var (
	fence    = regexp.MustCompile("^\\s*```")
	heading  = regexp.MustCompile(`^(#{1,2})\s+(.+)$`)
	bullet   = regexp.MustCompile(`^\s*[-*]\s+(.*)$`)
	numbered = regexp.MustCompile(`^\s*(\d{1,9})[.)]\s+(.*)$`)
)

// NoteHTML renders a note's text as HTML, every character of it escaped
// but for the subset's own elements.
func NoteHTML(text string) string {
	lines := strings.Split(text, "\n")
	var b strings.Builder
	at := func(i int) string {
		if i < len(lines) {
			return lines[i]
		}
		return ""
	}
	for i := 0; i < len(lines); {
		line := lines[i]
		switch {
		case fence.MatchString(line):
			var body []string
			for i++; i < len(lines) && !fence.MatchString(at(i)); i++ {
				body = append(body, at(i))
			}
			i++
			b.WriteString("<pre><code>" + html.EscapeString(strings.Join(body, "\n")) + "</code></pre>\n")
		case strings.TrimSpace(line) == "":
			i++
		case heading.MatchString(line):
			m := heading.FindStringSubmatch(line)
			tag := "h3"
			if m[1] == "##" {
				tag = "h4"
			}
			b.WriteString("<" + tag + ">" + spans(m[2]) + "</" + tag + ">\n")
			i++
		case bullet.MatchString(line):
			b.WriteString("<ul>")
			for ; i < len(lines) && bullet.MatchString(at(i)); i++ {
				b.WriteString("<li>" + spans(bullet.FindStringSubmatch(at(i))[1]) + "</li>")
			}
			b.WriteString("</ul>\n")
		case numbered.MatchString(line):
			start := numbered.FindStringSubmatch(line)[1]
			b.WriteString(`<ol start="` + start + `">`)
			for ; i < len(lines) && numbered.MatchString(at(i)); i++ {
				b.WriteString("<li>" + spans(numbered.FindStringSubmatch(at(i))[2]) + "</li>")
			}
			b.WriteString("</ol>\n")
		default:
			var paragraph []string
			for ; i < len(lines); i++ {
				l := at(i)
				if strings.TrimSpace(l) == "" || fence.MatchString(l) || heading.MatchString(l) || bullet.MatchString(l) || numbered.MatchString(l) {
					break
				}
				paragraph = append(paragraph, spans(l))
			}
			b.WriteString("<p>" + strings.Join(paragraph, "<br>") + "</p>\n")
		}
	}
	return b.String()
}

var inlinePatterns = []struct {
	kind    string
	pattern *regexp.Regexp
}{
	{"code", regexp.MustCompile("`([^`\\n]+)`")},
	{"link", regexp.MustCompile(`\[([^\]\n]+)\]\(([^)\s]+)\)`)},
	{"url", regexp.MustCompile(`\bhttps?://[^\s<>()]+`)},
	{"bold", regexp.MustCompile(`\*\*([^*\n]+)\*\*`)},
	{"italic", regexp.MustCompile(`\*([^*\s][^*\n]*)\*|\b_([^_\s][^_\n]*)_\b`)},
}

var linkable = regexp.MustCompile(`(?i)^https?://\S+$`)

// spans renders the formatting within a line.
func spans(text string) string {
	var b strings.Builder
	rest := text
	for rest != "" {
		kind, match := "", []int(nil)
		for _, p := range inlinePatterns {
			if m := p.pattern.FindStringSubmatchIndex(rest); m != nil && (match == nil || m[0] < match[0]) {
				kind, match = p.kind, m
			}
		}
		if match == nil {
			b.WriteString(html.EscapeString(rest))
			break
		}
		b.WriteString(html.EscapeString(rest[:match[0]]))
		whole := rest[match[0]:match[1]]
		group := func(n int) string {
			if match[2*n] < 0 {
				return ""
			}
			return rest[match[2*n]:match[2*n+1]]
		}
		switch kind {
		case "code":
			b.WriteString("<code>" + html.EscapeString(group(1)) + "</code>")
		case "link":
			if href := group(2); linkable.MatchString(href) {
				b.WriteString(`<a href="` + html.EscapeString(href) + `" rel="noreferrer">` + spans(group(1)) + "</a>")
			} else {
				b.WriteString(html.EscapeString(whole))
			}
		case "url":
			// A sentence's punctuation after an address is not part of it.
			whole = strings.TrimRight(whole, ".,;:!?")
			b.WriteString(`<a href="` + html.EscapeString(whole) + `" rel="noreferrer">` + html.EscapeString(whole) + "</a>")
		case "bold":
			b.WriteString("<strong>" + spans(group(1)) + "</strong>")
		default:
			inner := group(1)
			if inner == "" {
				inner = group(2)
			}
			b.WriteString("<em>" + spans(inner) + "</em>")
		}
		rest = rest[match[0]+len(whole):]
	}
	return b.String()
}

// itoa writes n in decimal.
func itoa(n int) string { return strconv.Itoa(n) }
