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

## Views

These are what the dashboard shows; the [interface](../concepts/interface.md) gives their layout.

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

An email that cannot be sent is itself flagged for attention, with the mail server's answer, so a silent mail server does not hide act-now flags. The flags it held wait for the next attempt, 5 minutes on, and the flag clears once an email goes through, a test email included.
