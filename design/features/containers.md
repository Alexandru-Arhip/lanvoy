# Containers

Observes Kubernetes clusters and Docker containers, and traces them down to their hardware.

## Scope

**First version:** Kubernetes clusters and Docker containers, observed and traced to their hardware. Restarting workloads belongs to the services feature.

**Later:** forming and upgrading Kubernetes clusters, adding and removing nodes, operating Docker containers and Compose stacks.

## Connecting

- **Kubernetes:** connecting the cluster gives Lanvoy its credentials once. Lanvoy creates its own service account with them, able to read everything and to restart workloads, then forgets the credentials it was given.
- **Docker:** Lanvoy reads it over SSH on the machine, with its own account, through `sudo` and the `docker` command. Compose stacks are recognized from the labels Compose puts on its containers. Nothing is installed or changed on the machine.
- Only Docker Engine counts: a machine where the `docker` command answers through Podman shows no containers. A daemon systemd stopped is not asked anything, since asking would start it again through its socket.

## Tracing

- Every Kubernetes node reports its machine's system UUID, the identity Lanvoy already holds for physical machines and that Proxmox VE gives each virtual machine. Lanvoy matches the two, so the chain from a workload down to the physical machine holds even when names differ.
- Docker containers run on the machine they are read from.
- A node whose machine Lanvoy does not know is shown as not traced.

## What Lanvoy reads

- **Kubernetes:** the cluster's version; nodes with their state and resources; namespaces; deployments, stateful sets, daemon sets and jobs, with their pods and the nodes those run on.
- **Docker:** its version; containers with their state and image, grouped by Compose stack, with each stack's services and what each depends on, as Compose records them.

## What it needs

- **Kubernetes:** its API, reachable from the Lanvoy machine, and credentials allowed to create a service account, given once.
- **Docker:** Lanvoy's own account on the machine, allowed to read Docker and to restart containers.

## Failures

- A cluster or machine that cannot be reached is shown with its last known state, marked with when it was read.
- A node that cannot be traced is shown as such, and its workloads stop at the node.
