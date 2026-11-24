# Dashboard

Shows the live state of every layer, what needs an engineer, and the history, in one place.

## Scope

**First version:** the live state of every layer; health, usage and capacity; flags; outside changes; history.

**Later:** notifications to chat tools and webhooks.

## Flags

Flags follow the rules of the [record concept](../concepts/record.md). The dashboard lists them with act-now flags first, and acknowledged ones apart from new ones.

## Capacity

Lanvoy shows the processors, memory and storage in use against what each cluster, member and pool holds, and flags capacity at fixed thresholds:

| What                         | Attention                                                          | Act now  |
| ---------------------------- | ------------------------------------------------------------------ | -------- |
| A pool or backup datastore   | 80% full, where ZFS starts to slow down                            | 90% full |
| A subnet in the address plan | 90% of its addresses used                                          | Full     |
| A cluster                    | Its other members could not hold every guest of its largest member | None     |

The cluster flag uses the same calculation that lets maintenance refuse to start, as a warning before anyone needs it.

## Views

These are what the dashboard shows, not its layout, which belongs to the design of the interface.

- **Layers:** everything, grouped by layer and by cluster.
- **Trace:** for anything chosen, what it runs on down to the hardware, and what runs on it up to the services.
- **History:** filtered by thing, person, time and kind of event.
- **Search:** across the whole model.

## Actions

The dashboard changes nothing in the infrastructure. In it, engineers acknowledge flags, and admins set up email for act-now flags.

## What Lanvoy reads

Everything the other features read; the dashboard adds no reads of its own.

## What it needs

For email, the company's own mail server, reachable from the Lanvoy machine.

## Failures

An email that cannot be sent is itself flagged for attention, so a silent mail server does not hide act-now flags.

