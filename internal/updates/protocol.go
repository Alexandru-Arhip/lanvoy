package updates

import (
	"strconv"
	"strings"
	"time"
)

// The kinds of update, as decision 3 of #62 tells them apart: a fix keeps
// Lanvoy's major and minor version and installs itself within the window; a
// feature update raises one of them and waits for an admin.
const (
	Fix     = "fix"
	Feature = "feature"
)

// KindOf tells a fix from a feature update by Lanvoy's versions.
func KindOf(installed, candidate string) string {
	i, iok := majorMinor(installed)
	c, cok := majorMinor(candidate)
	if iok && cok && i == c {
		return Fix
	}
	return Feature
}

// majorMinor reads the major and minor numbers of a Debian version, past its
// epoch and before its pre-release or revision.
func majorMinor(version string) ([2]int, bool) {
	if _, after, ok := strings.Cut(version, ":"); ok {
		version = after
	}
	version, _, _ = strings.Cut(version, "~")
	version, _, _ = strings.Cut(version, "-")
	version, _, _ = strings.Cut(version, "+")
	parts := strings.Split(version, ".")
	if len(parts) < 2 {
		return [2]int{}, false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	return [2]int{major, minor}, err1 == nil && err2 == nil
}

// Request is what the core asks the update helper: to check for updates, to
// install one, or to delete the snapshots taken before a time.
type Request struct {
	Action    string `json:"action"` // "check", "update" or "delete-snapshots".
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
	Kind      string `json:"kind,omitempty"`
	StartedBy int64  `json:"startedBy,omitempty"` // Zero within the window.
	// Before is when the snapshots to delete were taken before.
	Before time.Time `json:"before,omitzero"`
}

// Reply is one line the helper sends back.
type Reply struct {
	Installed string `json:"installed,omitempty"`
	Candidate string `json:"candidate,omitempty"`
	// Refused says why apt refused the repository, as when its signature
	// fails; Unreachable, why apt could not reach it.
	Refused     string `json:"refused,omitempty"`
	Unreachable string `json:"unreachable,omitempty"`
	Step        string `json:"step,omitempty"`
	Done        bool   `json:"done,omitempty"`
	Error       string `json:"error,omitempty"`
}

// Outcome is how an update ended, which the helper leaves for the core to
// enter in the history: in its folder when the update succeeded, and beside
// the snapshots when it was undone, since the snapshot leaves that alone.
type Outcome struct {
	At        time.Time `json:"at"`
	StartedBy int64     `json:"startedBy,omitempty"`
	From      string    `json:"from"`
	To        string    `json:"to"`
	Kind      string    `json:"kind"`
	Succeeded bool      `json:"succeeded"`
	Reason    string    `json:"reason,omitempty"`
}
