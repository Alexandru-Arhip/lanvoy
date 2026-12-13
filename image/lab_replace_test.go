//go:build lab

package image

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/labtest"
)

// testReplacement has Grace create Ada, disable her and replace her name on
// the Lanvoy machine itself: the change names the oldest backup, which keeps
// the name, takes a fresh backup, and has the update helper delete the
// snapshots taken before it, which the disk shows once the machine stops.
func testReplacement(t *testing.T, grace *labtest.Admin, oldest backup) {
	t.Helper()
	create, _ := json.Marshal(map[string]string{"name": "Ada Example", "username": "ada", "role": "engineer"})
	grace.RunChange(t, http.MethodPost, "/people", create)
	type person struct {
		Person         int64
		Username       string
		SuggestedLabel *string
	}
	find := func(username string) person {
		var people []person
		grace.Get(t, "/people", &people)
		i := slices.IndexFunc(people, func(p person) bool { return p.Username == username })
		if i < 0 {
			t.Fatalf("no one has the user name %s: %+v", username, people)
		}
		return people[i]
	}
	ada := find("ada")
	grace.RunChange(t, http.MethodPost, fmt.Sprintf("/people/%d/disable", ada.Person), nil)
	ada = find("ada")
	if ada.SuggestedLabel == nil {
		t.Fatal("no label is offered for Ada, disabled")
	}
	label, _ := json.Marshal(map[string]string{"label": *ada.SuggestedLabel})
	change := grace.RunChange(t, http.MethodPost, fmt.Sprintf("/people/%d/replace-name", ada.Person), label)
	find(fmt.Sprintf("former%d", ada.Person))

	var report struct {
		Steps []struct{ Name, State string }
	}
	grace.Get(t, fmt.Sprintf("/changes/%d", change), &report)
	var names []string
	for _, s := range report.Steps {
		names = append(names, s.Name)
	}
	text := strings.Join(names, "\n")
	for _, want := range []string{
		"the oldest is " + oldest.Object + " in ",
		"Delete the update snapshots of the Lanvoy machine taken before the replacement",
		"Take a fresh backup to ",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the replacement's steps do not say %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Ada") {
		t.Errorf("the replacement's steps still name Ada:\n%s", text)
	}

	var listing struct{ Backups []backup }
	grace.Get(t, "/backups", &listing)
	if len(listing.Backups) < 2 || !listing.Backups[0].Succeeded || listing.Backups[0].Object == oldest.Object {
		t.Errorf("the backups after the replacement are %+v, want a fresh one", listing.Backups)
	}
}
