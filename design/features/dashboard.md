# Dashboard

Shows the live state of every layer, what needs an engineer, and the history, in one place.

## Scope

**First version:** the live state of every layer; health, usage and capacity; flags; outside changes; history.

**Later:** notifications to chat tools and webhooks.

## Flags

Flags follow the rules of the [record concept](../concepts/record.md). The dashboard lists them with act-now flags first, and acknowledged ones apart from new ones.

Anyone signed in may acknowledge any flag, whatever their scopes: acknowledging changes nothing in the infrastructure, and everyone sees every flag already.

## Email

Admins set up email for act-now flags, through the company's own mail server. Lanvoy's accounts have no email addresses, so emails go to a list of up to 20 addresses an admin sets, such as the on-call team's shared mailbox.

- **What sends an email:** a flag that becomes act now, raised at that level or risen from attention, that no one has acknowledged. Attention flags, acknowledged flags and flags that clear send none.
- **Batching:** Lanvoy waits a minute after the first such flag, then sends one email listing every flag that became act now meanwhile, so a failing switch that flags ten machines sends one email, not ten. The next attempt waits at least 5 minutes after the last. A flag is emailed once, and again only after it falls to attention and rises, or loses its acknowledgment.
- **What an email says:** each flag's message, what it is on and when it was raised, with a link to the Flags page at the address the admin opened Lanvoy at when setting up email. It never holds a secret.
- **A test email:** an admin sends one at once from the Email page, with the settings in use.

An admin sets the mail server on the Email page, as an access change approved with a fresh code: email is where news of the infrastructure leaves the Lanvoy machine, so a stolen session cannot quietly send act-now flags elsewhere. Lanvoy connects to the server, secured and signed in as the settings say, before previewing the change, and again before setting it. The settings are:

- **The server:** its host and port, and how the connection is secured: STARTTLS, on port 587 by default; TLS from the start, on 465; or no encryption, chosen explicitly, for a relay on a trusted network, where emails cross the network readable.
- **The certificate:** checked against the system's certificate authorities, or against one the admin pastes, for a company's internal mail server. Skipping the check is not offered, and a server without STARTTLS, when it is chosen, is refused rather than used in plain text.
- **Signing in:** none, or a user name and a password, which crosses an encrypted connection only. The password is kept as a secret, encrypted with the data key, and never shown again.
- **The sender:** the address emails come from.

The settings are Lanvoy's own, so they enter its backups with the rest of its record, and come back with a restore.

## Capacity

Lanvoy shows the processors, memory and storage in use against what each cluster, member and pool holds, and flags capacity at fixed thresholds:

| What                         | Attention                                                          | Act now  |
| ---------------------------- | ------------------------------------------------------------------ | -------- |
| A pool or backup datastore   | 80% full, where ZFS starts to slow down                            | 90% full |
| A subnet in the address plan | 90% of its addresses used                                          | None     |
| A cluster                    | Its other members could not hold every guest of its largest member | None     |

The cluster flag uses the same calculation that lets maintenance refuse to start, as a warning before anyone needs it.

- **Processors and memory:** each member shows its cores, the virtual processors given to its running guests, with their ratio to the cores, and its load now; its memory, that given to its running guests, and that used now; the cluster shows its members' sum. Room is judged by what running guests are given, as maintenance judges it: ZFS's cache counts as memory in use, and an idle guest uses little of what it is given. Stopped guests hold no processor or memory, so they count nowhere. Processors have no threshold: sharing cores is normal.
- **The cluster's reckoning:** the largest member is the online member, not in maintenance, whose running guests are given the most memory, the first by name among equals. Its maintenance's plan reckons whether the other members could hold its guests: the cluster is flagged when that maintenance would refuse to start, naming each guest they could not hold and why, with the figures. Lanvoy reckons each cluster every 5 minutes, and sooner once its guests or members change. A cluster of one is not reckoned: it has no other member by design.
- **Pools:** ZFS pools count what they have allocated against their size, as `zpool list` does; LVM thin pools, their data or their metadata, whichever is fuller, since a thin pool whose metadata fills corrupts its volumes. Every other storage shows its use without a flag: Ceph warns on its own when it is nearly full, and a share belongs to the server that exports it.
- **Subnets:** used means every host address Lanvoy can no longer hand out: the gateway, the assigned addresses and the reserved ranges, whole, out of the subnet's addresses but its network and broadcast addresses. Addresses in use outside the plan do not count: they are flagged as disagreements already.
- **No flapping:** a capacity flag falls back to attention, or clears, only once its figure is 5 points under the threshold it passed, so a pool hovering at a threshold raises no new flag, or email, each time it crosses.

## Views

These are what the dashboard shows; the [interface](../concepts/interface.md) gives their layout.

- **Layers:** everything, grouped by layer and by cluster.
- **Trace:** for anything chosen, what it runs on down to the hardware, and what runs on it up to the services.
- **History:** filtered by thing, person, time and kind of event.
- **Search:** across the whole model.

### Layers

One tab per layer, from the top, then the capacity: each a table grouped by Kubernetes cluster, then by Proxmox VE cluster, then by the machines in no cluster, with what needs attention first in each group.

| Tab               | What it lists                                                                                                                       |
| ----------------- | ----------------------------------------------------------------------------------------------------------------------------------- |
| Services          | Kubernetes workloads, with their ready pods; Docker's Compose stacks and its containers outside any; each machine's system services |
| Containers        | Kubernetes pods, with their node and its machine; Docker containers, with their stack                                               |
| Guests            | Proxmox VE's virtual machines and system containers, with the member hosting each, their processors, memory and addresses           |
| Operating systems | Every machine whose system Lanvoy reaches, with its distribution, kernel and updates waiting                                        |
| Bare metal        | The physical machines, with their maker, model, serial number, management interface, power and asset                                |
| Network           | The address plan's subnets, by VLAN, with their use, assignments and the addresses in use outside the plan                          |

A thing's state shows in words and by the color of its flags: a failed system service's flag colors its row, not its machine's.

### Trace

Every thing traces: one with a page of its own from that page, and a workload, pod, Docker stack or container, or system service from its row of the layers. A trace follows the model's runs-on and uses relations:

- **Above the thing, what runs on it:** a member's guests; the pods on the nodes it or its guests are, and the workloads they make up; Docker's stacks and containers; and a count of system services, with how many are flagged, since a member runs dozens.
- **Below it, what it runs on:** a pod's node and the machine it is, a guest's member, the physical machine and its asset, with its place and warranty; beside them, the storage a guest's disks are on and the subnets of its addresses.

Each thing shows its state in words, colored by its flags, so trouble lower down stands out beside what it could explain above.

### History

The history filters by kind of event, one or more, grouped as changes, outside changes, machines, clusters, accounts and access, sessions and log readings, plan and inventory edits, backups and updates, flags, and notes; by person, by name; by time; and by thing, picked by searching for it:

- a machine: its entries;
- a Proxmox VE cluster: its own entries, such as the changes that act on it and its reachability, and those of its members and guests;
- a Kubernetes cluster: the changes that act on it and the readings of its pods' logs;
- an asset: its edits, and its machine's entries.

The filters stay in the page's address, and every thing's page links to its history.

### Search

The command bar finds things by name, any of their addresses, a serial number, a system UUID or an asset's tag, whatever the case, from 2 characters on: machines, clusters, Kubernetes workloads and pods, Docker stacks and containers, system services, assets, subnets and the plan's assignments, 8 of each kind at most; then the notes whose text holds the words, as many, each with the line that holds them; then the latest history entries whose text holds the words. Commands, such as restarting a machine, join it with the side panel's change view.

## Actions

The dashboard changes nothing in the infrastructure. In it, engineers acknowledge flags, and admins set up email for act-now flags.

## What Lanvoy reads

Everything the other features read; the dashboard adds no reads of its own.

## What it needs

For email, the company's own mail server, reachable from the Lanvoy machine.

## Failures

An email that cannot be sent is itself flagged for attention, with the mail server's answer, so a silent mail server does not hide act-now flags. The flags it held wait for the next attempt, 5 minutes on, and the flag clears once an email goes through, a test email included.
