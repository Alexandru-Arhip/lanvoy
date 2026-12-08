# Services

Shows the workloads that serve people, traces each to its hardware, reads their logs and restarts them.

## Scope

**First version:** the workloads of Kubernetes and Docker, and the system services of machines, observed; their logs; restarts.

**Later:** scaling.

## Workloads

- **Kubernetes:** deployments, stateful sets, daemon sets and jobs, with their pods as instances.
- **Docker:** containers, grouped by Compose stack.
- **System services:** on every machine Lanvoy reads, its daemons and every unit that failed, as systemd shows them.

Each workload is traced down to its hardware: through the containers feature for Kubernetes and Docker, and directly to its machine for a system service.

## System services

- A machine's services are its daemons, the units that keep running, as opposed to jobs that run once: those that run, start or stop, or start at boot. A job shows only once it failed. What systemd runs for a person while they are signed in, their own service manager among them, belongs to their sessions, not to the machine, and does not show.
- Each shows its state: running, starting, stopping, stopped or failed; skipped, when systemd did not start it, since its conditions are not met, as a daemon for hardware a virtual machine lacks; ended, when a daemon that starts at boot ended on its own, as cloud-init's does once the machine is set up. Its journal tells a daemon that ended on its own from one stopped by hand.
- A daemon starts at boot when it is enabled and a unit that runs wants or requires it: one enabled for a firewall that is not installed does not.
- They are read with every read of the machine; those that need attention come first.

### Flags

| Level     | When                                                                                                                                 |
| --------- | ------------------------------------------------------------------------------------------------------------------------------------ |
| Act now   | A daemon failed, or one that starts at boot is stopped, neither skipped nor ended on its own, once the machine has finished starting |
| Attention | A job that runs once failed                                                                                                          |

A flag clears once its unit runs again, or is reset or disabled. While a machine starts or stops, its flags stay as they were.

## Restarts

Restarting a workload is a change. The workload stopping is what the engineer chose, so a restart is risky only when something else stops with it.

- A system service is restarted with systemctl, which starts a stopped daemon, and must still run 5 seconds later, which catches a daemon that dies right after it starts. A failed job runs again, and must end successfully. A daemon systemd skipped offers no restart.
- The running units systemd restarts along with it, those that require it, are bound to it or are part of it, stop too, which makes the restart risky.
- Restarting the SSH or network daemon Lanvoy reaches a machine through is allowed; the preview says so, and the step fails if Lanvoy cannot reach the machine afterwards.
- A system service is a workload, so a scope on its machine at any level covers restarting it.

## Logs

- Logs are read on demand: the latest 200 lines, then each new one, live. The page keeps the latest 2,000.
- Lanvoy does not store them; keeping logs is the work of a log system.
- Reading a workload's logs needs a scope that covers it, as the [access concept](../concepts/access.md) says. Reading is not a change, so a machine where every change needs approval asks none for it.
- A reading closes when its page closes it, when its session ends, or once the person's scopes no longer cover the workload.
- Each reading enters the history: who read which workload's logs, when and for how long.

## Actions

| Action                        | Steps                                                  | Effects                                                                                       |
| ----------------------------- | ------------------------------------------------------ | --------------------------------------------------------------------------------------------- |
| Restart a Kubernetes workload | Replace its pods one at a time, check each is ready    | None, unless it has a single pod, which stops briefly                                         |
| Restart a Docker container    | Restart it, check it is running                        | It stops briefly                                                                              |
| Restart a Compose stack       | Restart its containers in order, check each is running | Its containers stop briefly                                                                   |
| Restart a system service      | Restart it, check it still runs 5 seconds later        | It stops briefly; the running units that restart along with it stop too, which makes it risky |

## What Lanvoy reads

- Every workload's state, its instances and where they run.
- The services of every machine Lanvoy reads, with each read of the machine.

## What it needs

- The connections of the containers feature, for Kubernetes and Docker.
- Lanvoy's own account on each machine, for its system services and their logs.

## Failures

- A workload that does not come back after a restart fails the step, with its latest 20 log lines in the report.
- A Kubernetes restart whose new pods never become ready fails the step; Kubernetes keeps the old pods running.
- A machine that cannot be reached shows its services as last read, marked with when it was read.
