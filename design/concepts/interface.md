# Interface

How Lanvoy looks and how engineers move through it. The features say what each part shows; this document says where it goes and how it looks, the same for all of them.

## Principles

- **What needs someone comes first.** Every screen leads with what an engineer should act on, then the state of everything else.
- **The infrastructure stays in view.** Whatever page is open, the tree beside it shows every cluster and machine with its state, so nobody loses their place.
- **A change never takes someone away from what it touches.** Its preview, its approval and its progress open beside the page, and it keeps running when closed.
- **Color carries meaning, never decoration,** and is never the only signal.

## The frame

Every page after signing in sits in the same frame:

| Part       | Where                       | Holds                                                                                                     |
| ---------- | --------------------------- | --------------------------------------------------------------------------------------------------------- |
| Top bar    | Across the top              | The logo, the command bar, the counts of new flags by level, the theme button, and the person's menu      |
| Rail       | Far left                    | One icon per section, each labeled: Overview, Flags, Infrastructure, Layers, Records, History, and Lanvoy |
| Tree       | Beside the rail             | Proxmox VE clusters with their members and guests, Kubernetes clusters, machines in no cluster, subnets   |
| Page       | The rest                    | The page in view, under its section's tabs                                                                |
| Strip      | Across the bottom           | The changes running, and those waiting for approval                                                       |
| Side panel | Over the page, on the right | A change, a flag to acknowledge or an asset, opened without leaving the page                              |

- The tree has a filter, and moves with the arrow keys. Each entry shows its state as a dot, with the state in words beside it or on hover.
- A section of several pages shows them as tabs at the top of the page. A thing's own page, such as a machine's, has tabs for its parts instead: overview, guests, storage, services, containers, network, updates, users, hardware, trace, history and notes, as far as they apply.
- Lanvoy's own settings, people and accounts sit under the last entry of the rail, Lanvoy.
- In a window narrower than 900 pixels, the tree gives way to the page.

A rail beside a tree was chosen over a sidebar listing every page, which grows with each feature, and over menus across the top, which hide the infrastructure behind a click. Infrastructure tools that engineers already know, such as Proxmox VE's, keep a tree in view for the same reason.

## Visual language

- **Type:** Inter for text, JetBrains Mono for anything technical, such as addresses, identifiers, versions and log lines, both under the SIL Open Font License. The base size is 13 pixels, and tables use figures of one width, so numbers line up. Lanvoy bundles both fonts, since its machine may have no internet.
- **Color:**

  | Color | Means                                              |
  | ----- | -------------------------------------------------- |
  | Grey  | Everything else                                    |
  | Blue  | What is selected, or what can be done              |
  | Red   | Act now, and what a change stops or destroys       |
  | Amber | Attention                                          |
  | Green | Healthy, succeeded, or a step that changes nothing |

- **Never color alone:** a flag says its level in words, and a state dot states its state in words beside it or on hover, for engineers who cannot tell the colors apart and for printouts.
- **Themes:** light and dark, following the system until someone picks one with the theme button; the browser remembers the choice. Both meet WCAG 2.2 AA contrast.
- **Density:** compact, with table rows about 30 pixels high. Cards group things and add no padding beyond that.
- **Shapes:** corners of 6 to 10 pixels and thin borders. Only what floats over the page, such as the side panel and the command bar, has a shadow.
- **Icons:** Lucide's line icons, under the ISC license, bundled, each with a label or a tooltip.

A light, calm look was chosen over a dark, dense console, which engineers know from monitoring tools but which tires the eye over a working day and puts off newer engineers; the dark theme stays one click away.

## Keyboard

- Focus is always visible.
- Ctrl K opens the command bar from any page.
- Escape closes the side panel or the command bar.
- The side panel keeps the keyboard inside it while it is open, and gives focus back to what opened it once it closes.
- The arrow keys move through the tree, opening and closing clusters.
- Every action reachable with the mouse is reachable with the keyboard.

## The overview

The first page after signing in answers "what do I do now" before "how is everything":

1. A line of figures sums up the infrastructure: machines, clusters, guests, workloads and last night's backups, each with its trouble in words, such as "1 flagged".
2. **Needs someone:** new flags and the changes waiting for this person's approval, in one list: act now first, then approvals, then attention. Approvals show only to those who may give them. Acknowledged flags are counted at the end, and shown on request.
3. Capacity, with the cluster that could not absorb its largest member named, and why.
4. Changes running, succeeded and failed.
5. Outside changes.

Starting with every layer's health was rejected: an engineer would read six tiles to find the one thing to act on, and the layers view shows that picture in full.

## A thing's page

A machine, cluster, guest or workload opens with its name, its state, a line of facts such as its system, address and what it is a member of, and its tabs. Its overview tab holds its flags, its resources and what runs on it. Its actions are buttons at the top right, each opening a preview in the side panel.

## A change

A change lives in the side panel from its preview to its report, and the engineer can close the panel at any point:

| State              | The panel shows                                                                                                                                |
| ------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------- |
| Preview            | Its steps, each with what it stops or destroys in red, or that it changes nothing in green, and why it needs approval; the reason and the code |
| Waits for approval | The admins whose scopes cover it, its timeline with the reason given, and a way to withdraw it                                                 |
| Running            | Who started and approved it, each step's state and progress, and what the running step is doing now                                            |
| Succeeded          | The result in one line, and each step's duration                                                                                               |
| Failed             | The failed step in plain words, what still holds, the log lines that explain it, and a retry of what did not succeed                           |

- Someone who may approve the change approves it in the preview, with a reason and their code. Anyone else asks another admin, and the admins who may approve it see it in their "Needs someone" list, and by email once it is set up.
- A running change stays in the strip once the panel is closed.
- Each change also has its own page at an address that can be shared, with the same content at full width, its whole timeline, and its undo where it allows one.

A page of its own for every change, opened as soon as it is previewed, was rejected: the engineer would lose their place on every change, and could not watch it run while looking at what it touches. A dialog in the middle of the screen was rejected too: it hides that context, and blocks everything for as long as a change runs.

## Flags

The Flags page lists new flags first, act now above attention, newest first within each level; each with what is wrong, what to do or why it matters, the thing it is on and when it was raised. Acknowledged flags follow, apart, each with its note, who acknowledged it and when, and a button that withdraws it for whoever gave it or an admin. Acknowledging opens the side panel, which asks for the note. The counts in the top bar are of new flags only, and open this page filtered to their level.

- Filters for level, kind and thing, and a search through the messages, things and notes, are kept in the page's address, so a filtered list can be shared.
- For admins, the page links to the Email page, under Lanvoy in the rail, which sets up email for act-now flags.

## History

The history is a timeline by day, newest first. Each entry takes one or two lines: its time; its kind in a color of its own; what happened in a sentence; who did it, and why when a reason was given; and the thing it was on. An entry opens the change in the side panel, or the thing's page.

- Filters for the thing, the kind, the person and a time range, with a search, belong to the page's address, so a filtered history can be shared as a link.
- A thing's History tab is the same view filtered to it; a cluster's includes its members and guests.
- What the filters show downloads as CSV, for an auditor.

A plain table was rejected: long reasons and outside changes read poorly in cells, and a day's events lose their grouping.

## Inventory

The inventory has three tabs:

- **List:** the assets in a table with filters for kind, state, place and owner, a filter for warranties ending within 60 days, and a search by tag, name or serial number.
- **Racks:** each rack drawn from its assets' positions, a machine with its state, a flagged asset in amber.
- **Places:** the tree of places, which admins edit.

An asset opens in the side panel, to read or edit, with its machine and its live hardware, so the list stays in view. A page per asset was rejected: most inventory work checks or corrects one field across many assets.

## Notes

A thing's note sits under its name on its page and on its trace: its text, then a button to edit it. The editor is a text field with a preview, never a word processor. A save that looks like it holds a secret shows what was found, on which line, and waits for "Save anyway"; one refused because someone saved since shows their version beside the person's own text. The Notes page, under Records, lists the company's note first, then every note, the latest saved first, with a filter. A note edit in the history opens that version, with the one before.

## Documentation

The documentation, under Records, reads inside Lanvoy exactly as its export does: an index of pages on the left; each page as a document, stamped with the time it was generated, with its summary, diagram, notes, facts and recent history, shown in a frame that runs no script. Its links leave the frame, so the address and Back follow the page read, and each thing's page links to its documentation. A page is generated when it is opened, in Lanvoy's theme, and downloads as HTML or Markdown, as the whole documentation does from above the index. The daily export is set up on a page of its own under Lanvoy, beside Email: where it goes, Lanvoy's key to install there, the host key to confirm, the last export written, and Export now. Each note shows who edited it last and when; it is edited on its thing's page, a document having no editor.

Showing only the last daily export was rejected: it is up to a day old, and empty until an admin sets the export up.

## Layers, capacity, trace and search

- **Layers:** one tab per layer, from services down to the network, each a table grouped by cluster, then by machines in no cluster: Services, Containers, Guests, Operating systems, Bare metal and Network, before Capacity. Each row opens its thing's page, or its trace for a thing without a page, and states its state in words beside a dot of its color.
- **Capacity:** the last tab of the layers view: clusters with their processors, memory and whether the other members could hold the largest member's guests, with the reckoning in figures when they could not; pools and backup datastores; subnets. Each group names its thresholds, and each figure has a bar of use beside it, colored by the thresholds it passed. A cluster's page shows its own row of the same figures, with its reckoning.
- **Trace:** a tab on every thing's page, a chain from what runs on the thing at the top, through the thing itself, down to its hardware and network. Each box opens its thing; amber or red further down shows what could explain trouble above. A thing without a page of its own, such as a pod, has its trace at a page of its own. Until things' pages have their tabs, each links to its trace and its history beneath its name.
- **Search:** the command bar, which finds things, commands and history by name, address, serial number, tag or note. A command, such as restarting a machine, opens its preview in the side panel, and the arrow keys, Enter and Escape drive it. Commands come with the side panel's change view; until then, the bar finds things and history.

A trace drawn as a diagram of nodes and arrows was rejected: it stops being readable past a dozen things, where a chain stays readable and prints.
