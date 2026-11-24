# Services

Shows the workloads that serve people, traces each to its hardware, reads their logs and restarts them.

## Scope

**First version:** the workloads of Kubernetes and Docker, and the system services of machines, observed; their logs; restarts.

**Later:** scaling.

## Workloads

- **Kubernetes:** deployments, stateful sets, daemon sets and jobs, with their pods as instances.
- **Docker:** containers, grouped by Compose stack.
- **System services:** the operating system's own units, on every machine Lanvoy reads.

Each workload is traced down to its hardware: through the containers feature for Kubernetes and Docker, and directly to its machine for a system service.

## Restarts

Restarting a workload is a change. The workload stopping is what the engineer chose, so a restart is risky only when something else stops with it.

## Logs

- Logs are read on demand: the latest lines, then live.
- Lanvoy does not store them; keeping logs is the work of a log system.
- Reading a workload's logs needs a scope that covers it, as the [access concept](../concepts/access.md) says.

## Actions

| Action                        | Steps                                                  | Effects                                               |
| ----------------------------- | ------------------------------------------------------ | ----------------------------------------------------- |
| Restart a Kubernetes workload | Replace its pods one at a time, check each is ready    | None, unless it has a single pod, which stops briefly |
| Restart a Docker container    | Restart it, check it is running                        | It stops briefly                                      |
| Restart a Compose stack       | Restart its containers in order, check each is running | Its containers stop briefly                           |
| Restart a system service      | Restart it, check it is running                        | It stops briefly                                      |

## What Lanvoy reads

- Every workload's state, its instances and where they run.
- The state of the system services on every machine Lanvoy reads.

## What it needs

- The connections of the containers feature, for Kubernetes and Docker.
- Lanvoy's own account on each machine, for its system services and their logs.

## Failures

- A workload that does not come back after a restart fails the step, with its latest log lines in the report.
- A Kubernetes restart whose new pods never become ready fails the step; Kubernetes keeps the old pods running.
