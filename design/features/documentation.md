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

- An engineer can attach a note to anything in the model, or to the company as a whole. Notes are plain text with simple formatting.
- Notes are entered facts: any engineer can edit them, and every edit enters the history.
- A note stays with its thing as the thing changes, and stays in the history once the thing is gone.
- Notes must not hold secrets. Lanvoy cannot enforce this, so the editor warns when a note looks like it contains a password or a key.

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
