# Documentation

Writes the infrastructure's documentation from the live model, so it can be read without Lanvoy.

## Scope

**First version:** pages generated from the live model, diagrams, engineers' notes, export.

**Later:** free-form pages written from scratch.

## Purpose

The dashboard already shows the model live. Documentation exists to be read without Lanvoy: by an auditor or a new engineer, in the company's own wiki, and above all during an outage, when Lanvoy or its network may be down.

## Pages

- **A page for every thing in the model:** each cluster, machine, guest, subnet, backup server and asset. A page holds its live state when written, its entered facts, what it runs on and what runs on it, its recent history and its notes.
- **Company pages:** the address plan, the clusters, the locations, and the flags when written.
- **Every page states when it was generated**, so a copy never passes for live data.

## Diagrams

- **Network:** VLANs and subnets, with the machines on each.
- **Cluster:** members, guests and workloads.
- **Rack:** every rack, drawn from the inventory's rack positions.

## Notes

- An engineer can attach a note to anything in the model that keeps its identity, or to the company as a whole: a machine or guest, a Proxmox VE or Kubernetes cluster, a workload, a Docker stack or container, a system service, an asset, a subnet, a VLAN or a place. A pod has none: a restart replaces it under a new name, and its workload's note covers it.
- Each thing has one note, which any engineer edits in place. Every save enters the history with who saved it, when, and its whole text, so any earlier version can be read, and restored by saving it again. Emptying a note removes it, which enters the history too.
- Notes are plain text with simple formatting, a subset of Markdown: paragraphs and line breaks, headings at two levels, bold, italic, inline code, code blocks, bulleted and numbered lists, and links to `http` and `https` addresses. Lanvoy renders it as page elements, never as HTML, so a note cannot carry a script; the Markdown export takes it as written. A note holds at most 20,000 characters.
- Notes are entered facts: a note stays with its thing as the thing changes, such as a machine renamed or a guest moved, and stays in the history once the thing is gone.
- Each save names the version it starts from. A save from a version someone else has since replaced is refused, with the newer text and who saved it; the editor keeps the person's own text, to combine by hand.
- Notes must not hold secrets. Lanvoy cannot enforce this, so it checks every save, through the interface or the API: a note that looks like it holds a private key, a password, secret, token or key given a value, a password inside an address, or a token whose format announces it is refused, with what was found and on which line, until the engineer saves it anyway. The warning says the history keeps every version for good, so a secret saved anyway can never be removed ([#176](https://github.com/Alexandru-Arhip/lanvoy/issues/176)). The check does not guess by how random a word looks: fingerprints, hashes and UUIDs belong in notes.
- A note shows under its thing's name on the thing's page, and on its trace, where every other thing's note shows too; the traces and the layers mark the things that have notes. The command bar finds notes by their words.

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
