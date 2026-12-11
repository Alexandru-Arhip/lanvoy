# Containers

Observes Kubernetes clusters and Docker containers, and traces them down to their hardware.

## Scope

**First version:** Kubernetes clusters and Docker containers, observed and traced to their hardware. Restarting workloads belongs to the services feature.

**Later:** forming and upgrading Kubernetes clusters, adding and removing nodes, operating Docker containers and Compose stacks; reading Kubernetes services and ingresses, which would show how a workload is reached, at the top of its trace, and need Lanvoy's account on each cluster to read them.

## Connecting

- **Kubernetes:** connecting the cluster gives Lanvoy a kubeconfig once, of which it uses one context, the current one unless another is chosen: the API's address, the cluster's certificate authority, which Lanvoy alone trusts there, and a token or a client certificate. With them, Lanvoy creates its own account, then forgets what it was given. Connecting is an access change.
- Lanvoy's account is the service account `lanvoy` in a namespace of the same name, bound to a cluster role of its own. It may read nodes, namespaces, pods, deployments, stateful sets, daemon sets, replica sets and jobs, read pods' logs, and restart deployments, stateful sets and daemon sets; it never reads secrets or config maps. Its token does not expire, so Lanvoy keeps reading after it was down or restored; deleting the token's secret, or the namespace, revokes it.
- A context that signs in through a program, as managed clouds' do, gives no certificate authority, or skips checking the cluster's certificate is refused, with the reason.
- **Docker:** Lanvoy reads it over SSH on the machine, with its own account, through `sudo` and the `docker` command. Compose stacks are recognized from the labels Compose puts on its containers. Nothing is installed or changed on the machine.
- Only Docker Engine counts: a machine where the `docker` command answers through Podman shows no containers. A daemon systemd stopped is not asked anything, since asking would start it again through its socket.

## Tracing

- Every Kubernetes node reports its machine's system UUID, the identity Lanvoy already holds for physical machines and that Proxmox VE gives each virtual machine. Lanvoy matches the two, so the chain from a workload down to the physical machine holds even when names differ.
- Docker containers run on the machine they are read from.
- A node whose machine Lanvoy does not know is shown as not traced.

## What Lanvoy reads

- **Kubernetes:** the cluster's version; nodes with their state and resources; namespaces; deployments, stateful sets, daemon sets and jobs, with their pods and the nodes those run on, a deployment's through its replica sets. A cluster is read every 30 seconds, as machines are, in pages of 500 objects.
- **Docker:** its version; containers with their state and image, grouped by Compose stack, with each stack's services and what each depends on, as Compose records them.

## What it needs

- **Kubernetes:** its API, reachable from the Lanvoy machine, and credentials allowed to create a service account, given once.
- **Docker:** Lanvoy's own account on the machine, allowed to read Docker and to restart containers.

## Failures

- A cluster or machine that cannot be reached is shown with its last known state, marked with when it was read. A Kubernetes cluster that refuses Lanvoy's token is flagged at once; connecting it again makes a new token.
- A node that cannot be traced is shown as such, and its workloads stop at the node.
