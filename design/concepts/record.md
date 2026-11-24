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
- An outside change is flagged for review when something stopped or data was destroyed, the same test as for risky changes. One that contradicts an entered fact is flagged as a disagreement.
- An engineer can add a note to explain an outside change.

## History

- History is kept for as long as Lanvoy is installed; nothing deletes it automatically.
- No one edits or deletes it, admins included. The one exception is a person's name, which an admin can replace with a neutral label where the law requires it, as the [security concept](security.md) describes.
- Secrets never enter it: a changed password or key is recorded as changed, never with its value.
- An account that leaves is disabled, never deleted, so the history keeps naming who did what.
- Measurements, such as usage over time, are live state, not history.

## Flags

A flag shows something an engineer should act on. Flags come from every part of Lanvoy, so they follow one set of rules:

- Every flag has one of two levels, fixed by Lanvoy for each kind of flag:
  - **Act now:** something has stopped or data is at risk, such as a degraded pool, a failed backup or an unreachable member.
  - **Attention:** something will become a problem, such as a warranty ending or security updates waiting.
- A flag clears itself when its condition ends.
- An engineer can acknowledge a flag with a note. It stays visible until it clears, but no longer counts as new.
- Act-now flags can also be sent by email through the company's own mail server, once an admin sets it up.

