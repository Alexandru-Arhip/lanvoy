package docs

import (
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/history"
	"github.com/Alexandru-Arhip/lanvoy/internal/model"
)

var generated = time.Date(2026, 12, 12, 10, 42, 0, 0, time.UTC)

// The cases web/src/views/notes.test.tsx renders, rendered the same here.
func TestANoteRendersItsSubsetAndEscapesTheRest(t *testing.T) {
	t.Parallel()
	got := NoteHTML(strings.Join([]string{
		"# Restarting",
		"## Before",
		"Ask **Grace**, or *Ada*, then run `systemctl restart web`.",
		"Second line, same paragraph: see https://wiki.lab/web.",
		"",
		"- one",
		"- [the runbook](https://wiki.lab/runbook)",
		"",
		"3. three",
		"4. four",
		"",
		"```",
		"sudo systemctl restart web <now>",
		"```",
		"[a trap](javascript:alert(1)) <b>not bold</b> & more",
	}, "\n"))
	for _, want := range []string{
		"<h3>Restarting</h3>",
		"<h4>Before</h4>",
		"<p>Ask <strong>Grace</strong>, or <em>Ada</em>, then run <code>systemctl restart web</code>.<br>Second line, same paragraph: see " +
			`<a href="https://wiki.lab/web" rel="noreferrer">https://wiki.lab/web</a>.</p>`,
		`<ul><li>one</li><li><a href="https://wiki.lab/runbook" rel="noreferrer">the runbook</a></li></ul>`,
		`<ol start="3"><li>three</li><li>four</li></ol>`,
		"<pre><code>sudo systemctl restart web &lt;now&gt;</code></pre>",
		"<p>[a trap](javascript:alert(1)) &lt;b&gt;not bold&lt;/b&gt; &amp; more</p>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the note lacks %s:\n%s", want, got)
		}
	}
}

func samplePage() model.Page {
	return model.Page{
		Name: "machine-3", Title: "lab-1 <script>", Kind: "virtual machine", State: "answering", Level: model.OK, Thing: "machine:3",
		GeneratedAt: generated,
		Flags:       []model.PageFlag{{Level: model.Attention, Message: "9 security updates wait on lab-1."}},
		Sections: []model.Section{{Title: "What Lanvoy read", Facts: []model.Fact{{Name: "Asset", Value: "SRV-0012", Link: "asset-4"}},
			Tables: []model.Table{{Title: "Disks", Columns: []string{"Disk"}, Empty: "None."}}}},
		Below: []model.Tier{{Name: "Members", Boxes: []model.Box{{Thing: "machine:1", Name: "lab-m1", Kind: "member", State: "answering", Level: model.OK},
			{Thing: "pod:1:shop:web", Name: "web", Kind: "pod", Level: model.OK}}}},
		Note:    &model.PageNote{Text: "**Ask Grace.**", Version: 2, By: "Ada Example", At: generated},
		History: []history.Entry{{At: generated, Kind: "note edit", PersonName: "Ada Example", Summary: "Edited the note on lab-1: 1 line, was 1"}},
	}
}

func TestAPageLinksAsLanvoyShowsItOrAsABundleHoldsIt(t *testing.T) {
	t.Parallel()
	in, err := HTML(samplePage(), Options{Links: InLanvoy, Theme: "dark"})
	if err != nil {
		t.Fatal(err)
	}
	text := string(in)
	for _, want := range []string{
		`<html lang="en" data-theme="dark">`,
		"<title>lab-1 &lt;script&gt; · Lanvoy's documentation</title>",
		"Generated on 12 December 2026 at 10:42 UTC from Lanvoy's live model; not live.",
		`<a href="/documentation/asset-4" target="_top">SRV-0012</a>`,
		`<a href="/documentation/machine-1" target="_top">lab-m1</a>: member, answering`,
		"web: pod",
		`Its note is edited on <a href="/machines/3" target="_top">its page in Lanvoy</a>.`,
		"<strong>Ask Grace.</strong>",
		"Version 2, saved by Ada Example on 12 December 2026 at 10:42 UTC.",
		"<td>Ada Example</td><td>Edited the note on lab-1: 1 line, was 1</td>",
		"<strong>attention</strong>: 9 security updates wait on lab-1.",
		`<p class="muted">None.</p>`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the page in Lanvoy lacks %s", want)
		}
	}
	if strings.Count(text, "Generated on 12 December 2026 at 10:42 UTC") != 2 || strings.Contains(text, "<script>") {
		t.Errorf("the page's stamps or escaping:\n%s", text)
	}
	bundle, err := HTML(samplePage(), Options{Links: InBundle})
	if err != nil {
		t.Fatal(err)
	}
	text = string(bundle)
	if !strings.Contains(text, `<a href="asset-4.html">SRV-0012</a>`) || strings.Contains(text, "_top") ||
		strings.Contains(text, "its page in Lanvoy") || !strings.Contains(text, `<html lang="en">`) {
		t.Errorf("the page in a bundle:\n%s", text)
	}
}

func TestTheDiagramsDrawTheirThingsWithTheirStatesAndTheirStamp(t *testing.T) {
	t.Parallel()
	stamp := Stamp(generated)
	network := NetworkSVG(model.NetworkDiagram{Columns: []model.NetworkColumn{{Name: "VLAN 20, servers", Subnets: []model.NetworkSubnet{{
		DiagramItem: model.DiagramItem{Name: "10.20.0.0/24", State: "3 of 254 used", Link: "subnet-1", Level: model.OK},
		Machines:    []model.DiagramItem{{Name: "lab-1 & co", Detail: "10.20.0.11", State: "answering", Link: "machine-3"}},
	}}}}}, stamp, InBundle)
	for _, want := range []string{
		`<svg xmlns="http://www.w3.org/2000/svg"`, "<title id=\"network\">", "VLAN 20, servers", `<a href="subnet-1.html">`,
		"10.20.0.0/24", "lab-1 &amp; co", "10.20.0.11 · answering", "Generated on 12 December 2026 at 10:42 UTC",
	} {
		if !strings.Contains(network, want) {
			t.Errorf("the network diagram lacks %s:\n%s", want, network)
		}
	}
	cluster := ClusterSVG(model.ClusterDiagram{Name: "office", Members: []model.ClusterMember{{
		DiagramItem: model.DiagramItem{Name: "lab-m1", State: "answering", Level: model.OK},
		Guests: []model.ClusterGuest{{DiagramItem: model.DiagramItem{Name: "k3s-node", Detail: "virtual machine", State: "stopped", Level: model.Off},
			Workloads: []string{"shop/web"}}},
	}}}, stamp, InLanvoy)
	for _, want := range []string{"lab-m1", "k3s-node", "virtual machine · stopped", "runs shop/web", "No shared storage", `class=" off"`, "Generated on"} {
		if !strings.Contains(cluster, want) {
			t.Errorf("the cluster diagram lacks %s:\n%s", want, cluster)
		}
	}
	rack := RackSVG(model.RackDiagram{Name: "Bucharest / Rack A3", Height: 42, Assets: []model.RackAsset{{
		DiagramItem: model.DiagramItem{Name: "Core switch", State: "in use", Level: model.Attention}, Unit: 40, Units: 1,
	}}, Unplaced: []model.DiagramItem{{Name: "Spare disk", State: "spare"}}}, stamp, InLanvoy)
	// Unit 40 of 42 sits two units below the top, which starts at 56.
	for _, want := range []string{`y="89" width="296" height="14" rx="6" class=" attn"`, "Core switch · in use", "In it, without a position", "Spare disk",
		">42</text>", ">1</text>"} {
		if !strings.Contains(rack, want) {
			t.Errorf("the rack diagram lacks %s:\n%s", want, rack)
		}
	}
}
