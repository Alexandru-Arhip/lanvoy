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

## Docker containers

- A machine's containers are all of Docker's, stopped ones included, on a machine running Docker Engine, as the [containers feature](containers.md) reads them. They are read with every read of the machine; those that need attention come first.
- The containers of a Compose stack show under it, in the order Compose starts them; the rest follow, by name. A stack is running when all its containers run, partly running when some do, and stopped when none do.
- Each shows its image, its state, how long it has been in it, how many times Docker restarted it, its restart policy, and its health where it has a health check.
- A container whose restart policy restarts it after any exit, always, unless-stopped or on-failure without a limit, shows as stopped by hand once it has exited: Docker restarts such a container unless someone stopped it. One without such a policy that exited on the signal `docker stop` sends shows as stopped.
- A machine whose Docker daemon does not run shows that, and no containers.

### Flags

| Level     | When                                                                                                                                                                         |
| --------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Act now   | A container restarts in a loop, fails its health check, is dead, was killed for want of memory, or exited after Docker used up its on-failure tries; Docker's daemon stopped |
| Attention | A container without a policy that restarts it exited with an error                                                                                                           |

A flag clears once its container runs again or is removed, or once the daemon runs again.

## Restarts

Restarting a workload is a change. The workload stopping is what the engineer chose, so a restart is risky only when something else stops with it.

- A system service is restarted with systemctl, which starts a stopped daemon, and must still run 5 seconds later, which catches a daemon that dies right after it starts. A failed job runs again, and must end successfully. A daemon systemd skipped offers no restart.
- The running units systemd restarts along with it, those that require it, are bound to it or are part of it, stop too, which makes the restart risky.
- Restarting the SSH or network daemon Lanvoy reaches a machine through is allowed; the preview says so, and the step fails if Lanvoy cannot reach the machine afterwards.
- A container is restarted with `docker restart`, which starts one stopped by hand, and must still run 5 seconds later without Docker having restarted it meanwhile. A container with a health check must also turn healthy within its start period and three checks, 5 minutes at most. A dead container offers no restart.
- The running containers of its stack that depend on it lose it while it restarts, which makes the restart risky.
- A Compose stack restarts its containers one at a time, in the order Compose starts them, each after those it depends on, and checks each before the next; a container that does not come back stops the restart there. Lanvoy needs neither the stack's files nor `docker compose`.
- System services and containers are workloads, so a scope on their machine at any level covers restarting them.
- A Kubernetes deployment, stateful set or daemon set is restarted as `kubectl rollout restart` does: Lanvoy stamps the time on its pod template, and Kubernetes replaces its pods as the workload's own strategy says, never changed by Lanvoy. The preview says that pace: a deployment's defaults start each new pod before stopping an old one, so nothing stops, even with a single pod; a deployment set to Recreate, a stateful set or a daemon set stops a pod before its replacement is ready.
- A workload that stops altogether meanwhile, every pod at once or its single pod, makes the restart risky. A job runs once and offers no restart, nor does a workload whose strategy, OnDelete, replaces a pod only once someone deletes it, nor one with no pods.
- A Kubernetes restart succeeds once every pod is of the new template and ready, and still so 5 seconds later, which catches pods that crash right after they start. It fails once Kubernetes says a deployment passed its own progress deadline, or the rollout goes 10 minutes without a further pod being ready, the limit Lanvoy keeps for stateful sets and daemon sets, which have none of their own. Lanvoy rolls nothing back: a retry restarts again.
- A Kubernetes workload's scope is its cluster's, at any level.

## Logs

- Logs are read on demand: the latest 200 lines, then each new one, live. The page keeps the latest 2,000.
- A Kubernetes pod's logs are read one container at a time, its default container first, the one Kubernetes' own tools pick; a pod with several offers a choice. A container that crashed and restarted also offers the logs of its run before, which Kubernetes keeps, one run deep. A reading of a pod that ends shows that it ended, on its last lines.
- Lanvoy does not store them; keeping logs is the work of a log system.
- Reading a workload's logs needs a scope that covers it, as the [access concept](../concepts/access.md) says. Reading is not a change, so a machine where every change needs approval asks none for it.
- A reading closes when its page closes it, when its session ends, or once the person's scopes no longer cover the workload.
- Each reading enters the history: who read which workload's logs, when and for how long.

## Actions

| Action                        | Steps                                                                                                     | Effects                                                                                                         |
| ----------------------------- | --------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------- |
| Restart a Kubernetes workload | Stamp its pod template, follow the rollout until every pod is new and ready, and still so 5 seconds later | Its pods are replaced at the pace its strategy sets; a workload that stops altogether meanwhile makes it risky  |
| Restart a Docker container    | Restart it, check it still runs 5 seconds later, and turns healthy where it has a health check            | It stops briefly; the running containers of its stack that depend on it lose it meanwhile, which makes it risky |
| Restart a Compose stack       | Restart its containers one at a time, in Compose's order, checking each before the next                   | Its containers stop briefly, each in turn                                                                       |
| Restart a system service      | Restart it, check it still runs 5 seconds later                                                           | It stops briefly; the running units that restart along with it stop too, which makes it risky                   |

## What Lanvoy reads

- Every workload's state, its instances and where they run.
- The services of every machine Lanvoy reads, and the containers of every machine running Docker Engine, with each read of the machine.

## What it needs

- The connections of the containers feature, for Kubernetes and Docker.
- Lanvoy's own account on each machine, for its system services, its containers and their logs.

## Failures

- A workload that does not come back after a restart fails the step, with its latest 20 log lines in the report.
- A Kubernetes restart whose new pods never become ready fails the step, with the state and latest 20 log lines of up to three pods that are not ready, those of the run before when the current one wrote none. A deployment keeps its old pods running meanwhile; a stateful set or daemon set may have replaced some, which the report counts.
- A machine that cannot be reached shows its services and containers as last read, marked with when it was read.
