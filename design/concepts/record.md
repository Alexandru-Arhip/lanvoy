# Record

What Lanvoy keeps, where each fact comes from, and how it stays truthful. What the facts describe is in the [model](model.md); how changes run is in [changes](changes.md).

## Three parts

| Part          | Holds                                                                                                             | Authority                                                  |
| ------------- | ----------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------- |
| Live state    | What Lanvoy reads from the infrastructure, continuously                                                           | The infrastructure; Lanvoy changes it only through changes |
| Entered facts | What the infrastructure cannot tell: purchases, warranties, locations, owners, the address plan, engineers' notes | Lanvoy; engineers enter and edit them                      |
| History       | Every change, approval and report, every outside change, every edit of an entered fact                            | None; it is only added to, never edited or deleted         |

An asset holds both kinds of fact: its hardware is live state read from its machine, while its purchase, warranty and location are entered. Likewise, the address plan is intent, and the addresses in use are observed.

## Disagreements

When live state and an entered fact disagree, Lanvoy flags the conflict and changes neither; an engineer resolves it. For example:

- an address in use outside the address plan;
- a machine whose serial number differs from its asset's.

## Live state

- Lanvoy observes continuously: platforms that send events are followed as things happen, and the rest are read at a regular interval.
- When a source cannot be reached, Lanvoy shows the last known state, marked with when it was read, and the machine or cluster as unreachable. Old data is never shown as current.
- A change whose target cannot be reached does not start, because its preview would rest on old data.
- Losing and regaining a source enters the history.

## Outside changes

A difference between two observations that no Lanvoy change explains is an outside change.

- Every outside change enters the history. When the platform reports who made it, the record keeps that name; otherwise it says "outside Lanvoy".
- An outside change is flagged when something stopped or data was destroyed. One that contradicts an entered fact is flagged as a disagreement.
- An engineer can add a note to explain an outside change.

## History

- History is kept for as long as Lanvoy is installed; nothing deletes it automatically.
- No one edits or deletes it, admins included, with two exceptions, each made by an admin through a change approved like an access change:
  - a person's name, replaced with a neutral label where the law requires it, as the [security concept](security.md#personal-data) describes;
  - a note's earlier version that holds a secret, redacted, as the [documentation feature](../features/documentation.md#notes) describes.
- Each exception goes through one path in the database, which changes nothing else; every other edit of the history is refused.
- Secrets never enter it: a changed password or key is recorded as changed, never with its value.
- An account that leaves is disabled, never deleted, so the history keeps naming who did what.
- Measurements, such as usage over time, are live state, not history.

## Removing what Lanvoy wrote

Replacing a name or redacting a note's version reaches every copy Lanvoy wrote of what it removes:

- The tables that held it are rewritten, so the old version leaves the database's files. A switch of the write-ahead log and a checkpoint follow, so it leaves the log once its files are recycled.
- The Lanvoy machine's update snapshots taken before are deleted, except the one it runs from.
- A fresh backup is taken. When the daily export is set, Lanvoy writes a fresh one and removes the earlier archives it wrote there.

What still holds it is said plainly. Backups taken before keep it until the company's own retention removes them, since Lanvoy never deletes a backup; the change's preview and its history entry say so, naming the oldest backup Lanvoy wrote. Documentation people downloaded, emails already sent, and blocks the file system freed earlier are out of Lanvoy's reach.

Letting Lanvoy delete the backups taken before was rejected: its access key would then need to delete, so whoever takes over the machine could erase every backup.

## Flags

A flag shows something an engineer should act on. Flags come from every part of Lanvoy, so they follow one set of rules:

Every flag has one of two levels, fixed by Lanvoy for each kind of flag:

| Level     | Meaning                                   | Kinds                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| --------- | ----------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Act now   | Something has stopped, or data is at risk | A source that cannot be reached; a Kubernetes cluster that refuses Lanvoy's token; a system service that failed, or stopped though it starts at boot; a container that restarts in a loop, fails its health check, is dead, was killed for want of memory or used up its tries; Docker's daemon stopped; a cluster without a majority; a degraded pool, or one that lost data; storage an online member cannot use; Ceph reporting an error; failing hardware; a failed backup run, a backup job that did not run, a backup that fails verification or its checksum, a guest whose backup is stale; a pool or backup datastore 90% full; an outside change that stopped something or destroyed data; an image whose signature does not match |
| Attention | Something will become a problem           | A disagreement; an address that answers its probe; a job of a machine's that runs once and failed; a container without a policy that restarts it, exited with an error; a two-member cluster; Ceph reporting a warning; a backup server running on the cluster it backs up, as a guest or a member; the printable copy of a backup key not opened yet; hardware in a warning state; a warranty ending or ended; security updates waiting; a version at the end of its support; capacity, at the thresholds the dashboard sets; an email or a documentation export that could not be sent; the Lanvoy machine short of its production requirements                                                                                            |

- A flag clears itself when its condition ends.
- An engineer can acknowledge a flag with a note, which says why it can wait. It stays visible until it clears, but no longer counts as new, and is not emailed.
- An acknowledgment holds while its flag keeps its level, or falls. A flag that rises from attention to act now counts as new again, and one that clears and is raised later is new.
- Whoever acknowledged a flag, or an admin, can withdraw the acknowledgment. The history keeps every acknowledgment, with its note, and every withdrawal.
- Act-now flags can also be sent by email through the company's own mail server, once an admin sets it up, as the [dashboard](../features/dashboard.md) describes.
