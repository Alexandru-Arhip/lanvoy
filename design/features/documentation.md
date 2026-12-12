# Documentation

Writes the infrastructure's documentation from the live model, so it can be read without Lanvoy.

## Scope

**First version:** pages generated from the live model, diagrams, engineers' notes, export.

**Later:** free-form pages written from scratch.

## Purpose

The dashboard already shows the model live. Documentation exists to be read without Lanvoy: by an auditor or a new engineer, in the company's own wiki, and above all during an outage, when Lanvoy or its network may be down.

## Pages

- **A page for every thing in the model:** each Proxmox VE and Kubernetes cluster, machine, guest, subnet, backup server and asset. A guest's page is its machine's, with its guest facts; a backup server's is its machine's, with its datastores and the clusters attached to it. Workloads, pods, containers, system services, VLANs and places have no page of their own: they show on the pages that hold them.
- **What a thing's page holds,** in order: its name, kind and state, with its flags; what Lanvoy read of it, such as a machine's addresses, system, processors, memory, disks, cards, and its system services and updates as counts, with the failed services named; its entered facts, such as an asset's, from its tag to its warranty; what it runs on and what runs on it, as its trace's tiers; its note, with who saved it and when; and its latest 20 history entries, or why it has none, as for a subnet, which the history does not filter by.
- **Company pages:** an overview, with the company's note, what the model holds and the whole index; the address plan; the clusters; the locations; and the flags when written.
- **The index** groups the pages: the company's, the clusters, the machines by cluster, then those in no cluster, the backup servers, the subnets and the assets, each by name. A page's address is its thing's number, such as `machine-3`, so links survive a rename.
- **Every page states when it was generated**, at its top and its foot, so a copy never passes for live data. A thing gone from the model has no page; its history stays.
- **Pages are written once,** as HTML with their own stylesheet and their diagrams in SVG, and run no script. Lanvoy shows those same pages, and an export holds them, so the documentation reads in Lanvoy exactly as an export does.

## Diagrams

Diagrams are boxes in boxes, drawn by fixed rules without arrows; each thing states its state in words beside its color, so a black-and-white print reads, and each diagram carries its own "Generated on" caption.

- **Network,** on the address plan's page: a column per VLAN, and one for the subnets on none, four to a row, each with its subnets and the machines with addresses in each.
- **Cluster,** on each Proxmox VE cluster's page: a column per member with its guests, under each guest the Kubernetes workloads with pods on it, and the shared storage along the bottom.
- **Rack,** on the locations' page: every rack, its units numbered from the bottom, each asset across the units it takes, and the assets in it without a position beside it.

A layout engine drawing nodes and arrows was rejected: it brings a dependency, and arrows stop being readable past a dozen things.

## Notes

- An engineer can attach a note to anything in the model that keeps its identity, or to the company as a whole: a machine or guest, a Proxmox VE or Kubernetes cluster, a workload, a Docker stack or container, a system service, an asset, a subnet, a VLAN or a place. A pod has none: a restart replaces it under a new name, and its workload's note covers it.
- Each thing has one note, which any engineer edits in place. Every save enters the history with who saved it, when, and its whole text, so any earlier version can be read, and restored by saving it again. Emptying a note removes it, which enters the history too.
- Notes are plain text with simple formatting, a subset of Markdown: paragraphs and line breaks, headings at two levels, bold, italic, inline code, code blocks, bulleted and numbered lists, and links to `http` and `https` addresses. Lanvoy renders it as page elements, never as HTML, so a note cannot carry a script; the Markdown export takes it as written. A note holds at most 20,000 characters.
- Notes are entered facts: a note stays with its thing as the thing changes, such as a machine renamed or a guest moved, and stays in the history once the thing is gone.
- Each save names the version it starts from. A save from a version someone else has since replaced is refused, with the newer text and who saved it; the editor keeps the person's own text, to combine by hand.
- Notes must not hold secrets. Lanvoy cannot enforce this, so it checks every save, through the interface or the API: a note that looks like it holds a private key, a password, secret, token or key given a value, a password inside an address, or a token whose format announces it is refused, with what was found and on which line, until the engineer saves it anyway. The warning says the history keeps every version for good, so a secret saved anyway can never be removed ([#176](https://github.com/Alexandru-Arhip/lanvoy/issues/176)). The check does not guess by how random a word looks: fingerprints, hashes and UUIDs belong in notes.
- A note shows under its thing's name on the thing's page, on its documentation page, and on its trace, where every other thing's note shows too; the traces and the layers mark the things that have notes. The command bar finds notes by their words.

## Export

- **Formats:** a self-contained HTML bundle that opens in any browser with nothing installed, diagrams included, and prints to PDF; and Markdown, for a wiki or a repository.
- **When:** on request, and optionally every day to a location the company chooses, such as a file share, so the documentation is there during an outage.
- Exports never contain secrets. They do describe the network and the machines, so where they are kept is the company's choice, and the export settings say so.

## Actions

Generating documentation changes nothing in the infrastructure. Engineers write notes and download exports; admins set up the daily export.

## What Lanvoy reads

Everything the other features read, with the entered facts and the history.

## What it needs

For the daily export, a location the Lanvoy machine can write to.

## Failures

A daily export that cannot be written is flagged for attention, so documentation does not silently go stale.
