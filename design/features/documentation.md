# Documentation

Writes the infrastructure's documentation from the live model, so it can be read without Lanvoy.

## Scope

**First version:** pages generated from the live model, diagrams, engineers' notes, export.

**Later:** free-form pages written from scratch; the daily export to Windows shares over SMB, whose Go clients are unmaintained, and which mounting would need privileges the Lanvoy machine does not hold.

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
- Notes must not hold secrets. Lanvoy cannot enforce this, so it checks every save, through the interface or the API: a note that looks like it holds a private key, a password, secret, token or key given a value, a password inside an address, or a token whose format announces it is refused, with what was found and on which line, until the engineer saves it anyway. The warning says the history keeps every version. The check does not guess by how random a word looks: fingerprints, hashes and UUIDs belong in notes.
- A version saved past the warning is marked in the note's history. An admin can redact an earlier version that holds a secret, approved like an access change. Its text gives way to a line naming the change, its author and time stay, and it can no longer be read or restored. A secret in the current version goes first, through an ordinary edit. The preview says the secret must still be changed wherever it is used, since everyone could read it. The redaction reaches every copy Lanvoy wrote, as the [record](../concepts/record.md#removing-what-lanvoy-wrote) describes.
- A note shows under its thing's name on the thing's page, on its documentation page, and on its trace, where every other thing's note shows too; the traces and the layers mark the things that have notes. The command bar finds notes by their words.

## Export

- **Formats:** an export is two ZIP archives, named with their day, such as `lanvoy-documentation-2026-12-13.zip`:
  - **an HTML bundle** that opens in any browser with nothing installed, from the folder it unzips to: every page as Lanvoy shows it, with relative links, its stylesheet and its diagrams inline; `index.html` the overview; and `print.html` every page in one document, so the whole documentation prints as one PDF;
  - **Markdown,** for a wiki or a repository: every page with GitHub-flavored tables and notes as written, its diagrams as SVG files beside it, linked as images, and `README.md` the overview.
- **On request:** any engineer downloads both archives from the documentation, and each page alone, as its HTML file or as an archive of its Markdown with its diagrams.
- **Every day,** optionally, at a time an admin sets, 02:30 by default, in the Lanvoy machine's time zone, so the documentation is there during an outage. It goes to one of two places:
  - **a file server over SFTP,** such as a Linux server, a NAS or Windows Server with its OpenSSH, signed in to with a key Lanvoy makes, whose public half the admin installs there, its host key read, confirmed by the admin and pinned;
  - **S3-compatible storage,** set as Lanvoy's own backups' destination is.
- **Writing:** each archive is written under a temporary name, then renamed, so no reader finds half of one. Lanvoy keeps the last 14 days' exports there, and removes nothing else.
- **Setting it up** is an access change, previewed and approved as access is, since it sends a description of the network out of Lanvoy; only admins make it, and "Export now" writes one at once. Turned off, the export keeps its place.
- **Exports never contain a secret Lanvoy keeps.** Pages are built without them, and every export, on request or daily, is checked against each one, opened for the check alone: the keys Lanvoy signs in with, tokens, passwords, backup and encryption keys, its certificates' keys, and the export's own key. An export holding any value of 12 characters or more, as it is or as a page shows it, is refused, naming the page and the kind of secret, never the secret. A password typed into a note is not a secret Lanvoy keeps; the note warned about it when saved.
- Exports do describe the network and the machines, so where they are kept is the company's choice, and the export settings say so.

## Actions

Generating documentation changes nothing in the infrastructure. Engineers write notes and download exports; admins set up the daily export.

## What Lanvoy reads

Everything the other features read, with the entered facts and the history.

## What it needs

For the daily export, a location the Lanvoy machine can write to.

## Failures

A daily export that cannot be written is flagged for attention, so documentation does not silently go stale: the flag names the place, the reason and the last export written. Lanvoy tries again every hour, and the flag clears once an export is written, or once the daily export is turned off. It stays at attention, since the documentation is only missing during an outage, not causing one.
