# Changes

How an engineer's intent becomes a finished change, or one stopped with a report. What a change acts on is described in the [model](model.md).

## The life of a change

1. **Ask:** the engineer chooses an action.
2. **Preview:** Lanvoy shows its effect across layers, following the model's relations.
3. **Approve:** a risky change waits for an admin's approval.
4. **Run:** Lanvoy carries out the steps, checking each before the next.
5. **Result:** done, or stopped at the failed step with a report.

## One action per change

A change is one action the engineer asks for, such as creating a virtual machine or turning off a machine. Lanvoy expands the action into its steps.

A task that needs several actions is either an action of its own, such as putting a member into maintenance, or several changes in a row.

## Previews

Every preview shows:

- the steps, in order;
- what the change affects, following **runs on** and **uses**: what stops and what degrades;
- data destroyed, and steps that cannot be undone;
- whether the change needs approval, and why.

## Approval

A change is risky when its preview shows something other than its target stopping, data being destroyed, or a step that cannot be undone. Risk comes from the effect, not from the kind of action: turning off an empty machine needs no approval, while turning off one that hosts virtual machines does.

- Any other admin whose scope covers a risky change can approve it.
- An admin may approve their own risky change only by giving a reason and confirming with their second factor. Every self-approval is marked in the record and shown to the other admins.
- An approval covers exactly the change previewed.

## Steps

Every step:

- checks the state before acting, so running it again does no harm;
- checks the result after acting, before the next step starts.

## When a step fails

Lanvoy stops at the failed step and reports what was done. Nothing is undone automatically. The engineer then chooses:

- **Retry** from the failed step, once the cause is fixed, by hand if needed. A step whose work is already done finds it so and moves on.
- **Undo** the completed steps that can be undone, as a new change previewed like any other.

The one exception is a step that changes a machine's network. If Lanvoy cannot reach the machine on its new settings within a set time, the machine restores its previous settings on its own, because an unreachable machine leaves the engineer nothing to decide. Every preview marks such a step.

## Reports

Every change ends with a report: each step with its result and, for a stopped change, the step that failed, why, and the steps not run. The change, its approval and its report enter the record.

## Alongside other changes

- A running change locks what it acts on. Another change on the same target is refused, and the engineer sees which change holds it and who started it. What only appears in the preview is not locked.
- Shared resources, such as addresses from the address plan, are reserved when a run starts. A preview that is never run reserves nothing.
- The preview is checked again when the run starts. If anything it showed has changed, the run does not start, and the engineer gets a new preview; a risky change also needs a new approval.
- A change made outside Lanvoy during a run is caught by the checks of the next step.

## Interruptions

Every step is stored as it runs. If Lanvoy stops in the middle of a change, the change is shown as interrupted at the step that was running, and the engineer retries or undoes it, as after a failure. It never resumes on its own, because the infrastructure may have changed while Lanvoy was down.
