package notes

import (
	"regexp"
	"strings"
)

// Finding is a line of a note that looks like it holds a secret.
type Finding struct {
	Line int // From 1.
	What string
}

// secretPatterns are what a secret looks like in a note. Lanvoy does not
// guess by how random a word looks: fingerprints, hashes and UUIDs belong in
// notes.
var secretPatterns = []struct {
	pattern *regexp.Regexp
	what    string
}{
	{regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`), "a private key"},
	{regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(password|passwd|passphrase|secret|client[_-]?secret|token|api[_-]?key|access[_-]?key|secret[_-]?key|private[_-]?key|client-key-data)\s*[:=]\s*\S`),
		"a value given to %s"},
	{regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s/:@]+:[^\s/@]+@`), "a password in an address"},
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), "an AWS access key"},
	{regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,})\b`), "a GitHub token"},
	{regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`), "a Slack token"},
	{regexp.MustCompile(`\S+@\S+![A-Za-z0-9._-]+[=:][0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`), "a Proxmox VE API token"},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`), "a JSON Web Token"},
}

// Findings returns the lines of a note that look like they hold a secret,
// one finding for each kind of secret on a line.
func Findings(text string) []Finding {
	var out []Finding
	for i, line := range strings.Split(text, "\n") {
		for _, p := range secretPatterns {
			m := p.pattern.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			what := p.what
			if len(m) > 1 {
				what = strings.Replace(what, "%s", "“"+strings.ToLower(m[1])+"”", 1)
			}
			out = append(out, Finding{Line: i + 1, What: what})
		}
	}
	return out
}
