# Model

What Lanvoy knows about an infrastructure, and how those things depend on each other. Changes, history and people are described in their own concepts.

## Kinds

| Kind     | What it is                                                                                                        |
| -------- | ----------------------------------------------------------------------------------------------------------------- |
| Machine  | Anything that can act as a server and that Lanvoy can reach: a physical or virtual machine, or a system container |
| Cluster  | One platform installed across one or more machines                                                                |
| Workload | What runs on a machine or a cluster to serve people                                                               |
| Network  | Subnets, VLANs, addresses                                                                                         |
| Storage  | Disks, pools, shares, backup targets                                                                              |
| Asset    | The inventory record of something the company owns: purchase, warranty, location, owner                           |

## Machines and workloads

The line between them is drawn by how a thing is managed, not by what it is:

- A **machine** is managed like a computer, with its own users, packages and updates. Physical servers, virtual machines and system containers (LXC, for example) are machines.
- A **workload** is deployed as an application, and replaced rather than updated. Application containers (Docker, for example), Kubernetes applications and system services are workloads.

Every feature of the operating systems layer works the same on every machine, whatever its kind.

## Clusters

A cluster is an installation of a platform that can span several machines, even while it has only one member. A lone virtualization host is a cluster of one, and growing it means adding members, with no change to how it is managed.

A machine running a platform that cannot span machines, such as Docker alone, is not a cluster: its workloads run on the machine itself.

## Relations

| Relation    | Between                                                                                                  | Meaning                                                           |
| ----------- | -------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------- |
| Runs on     | A workload and its machine or cluster; a cluster and its members; a virtual machine and its current host | If the lower one stops, the upper one stops                       |
| Uses        | A machine or workload and the storage or network it relies on: its disks, a share, an address, a VLAN    | If the storage or network fails, what uses it fails or degrades   |
| Recorded as | A physical machine and its asset                                                                         | No effect at runtime; links live hardware to its inventory record |

- A virtual machine or system container runs on its cluster through the member that hosts it now. When it moves, the relation follows, so tracing to hardware always shows where it is now.
- Previews follow **runs on** and **uses**, so turning off a storage machine shows the virtual machines whose disks it holds. **Recorded as** never appears in a preview.
- Every physical machine is recorded as an asset, but an asset can exist without a machine: a switch, a spare disk, a laptop.

## Identity

Each kind is identified by something the infrastructure guarantees. Names and addresses are labels, so a rename or a new address never splits a history.

| Kind                                | Identified by                                             | Unchanged by                              |
| ----------------------------------- | --------------------------------------------------------- | ----------------------------------------- |
| Physical machine                    | Its hardware: system UUID and serial number               | Reinstall, rename, new address, disk swap |
| Virtual machine or system container | Its cluster and the platform's ID within it               | Rename, moving to another member          |
| Cluster                             | The platform's cluster ID                                 | Rename, members joining or leaving        |
| Workload                            | The platform's name for it, within its machine or cluster | Restarts, scaling                         |

- A physical machine is one machine however Lanvoy reaches it: a management interface and an operating system are the same machine when the system UUID matches in any byte order vendors write it in: as written, with the bytes of its first three fields in the other order, as SMBIOS stores them, or with all 16 in the other order, as IPMI's specification sends them. Failing that, they are one when the serial number matches and is no placeholder, such as "To Be Filled By O.E.M.".
- A replaced motherboard changes a physical machine's identity. When the machine answers through Lanvoy's own account, at its management interface or over SSH with the host key Lanvoy knows, but with another system UUID, Lanvoy asks whether it is the same machine, and nothing reaches the machine meanwhile. Someone holding its whole scope confirms it, or an admin who may approve changes reaching it. Confirmed, it takes the new system UUID and the serial number its system reads, and keeps its history, asset, scopes and addresses. A system UUID another machine has is refused.
- A Proxmox VE cluster's ID is the one Proxmox VE gives every installation, in `/etc/pve/cluster-id`: a lone host keeps it as it forms a cluster, and every member that joins takes it. It needs Proxmox VE's pve-cluster 9.1.13 or later.
- A guest whose system Lanvoy reaches over SSH is the guest its cluster holds: a virtual machine by the system UUID its cluster writes into its firmware, a container by the MAC address its cluster gave its card, since a container has no firmware of its own and reads its host's, or none. A container that no connected cluster holds is not connected.
- A virtual machine deleted and created again is a new machine, even under the same name; its history starts anew. A guest created under an ID its cluster gave another before is told apart by the identifier Proxmox VE gives each guest as it creates it, or, from versions before 9.3, by its system UUID or its MAC address.

## Entering and leaving

Things enter the model in three ways:

- **Discovered:** connecting Lanvoy to a cluster reads in its members, virtual machines and workloads.
- **Added:** an engineer adds a machine through its management interface or its operating system. Adding the other later joins it to the same machine; until then, a machine known through its interface alone has no address and no system, and its history starts with the interface.
- **Created:** Lanvoy creates a virtual machine, or installs a physical machine from nothing.

They leave in two ways, and their history stays in both:

- **Removed:** Lanvoy stops managing a machine that still exists. Removing is an access change, offered for a machine Lanvoy knows without an operating system, outside clusters: one a USB stick brought in, or known through its management interface alone. Lanvoy stops reading the interface and forgets its credentials there, leaving its own account on it; the scopes on the machine go, the plan takes its addresses back, and its asset stays in the inventory, no longer linked to it. Removing a machine with an operating system is [#215](https://github.com/Alexandru-Arhip/lanvoy/issues/215).
- **Gone:** a virtual machine is deleted, or a physical machine is wiped and its asset marked as spare or retired; the asset stays in the inventory, no longer linked to it. Until it is marked, a wiped machine stays, known through its management interface, without a system. A machine with a system stays, whatever its asset's state. Connected again later, a physical machine is the same machine by its system UUID: it comes back with its history, and its asset links again by serial number.

Started from a USB stick or connected again, a removed machine comes back the same way. Something that disappears outside Lanvoy is recorded as an outside change.

## Observed, adopted and built

Lanvoy works on existing infrastructure as well as on what it builds. Every machine is in one of three states:

| State    | How a machine gets there                                                                        | What Lanvoy does                                       |
| -------- | ----------------------------------------------------------------------------------------------- | ------------------------------------------------------ |
| Observed | Lanvoy can read it                                                                              | Shows, traces and records it; acts on it only as below |
| Adopted  | An existing machine that meets Lanvoy's requirement, brought to its baseline by an adopt change | Everything a built machine allows                      |
| Built    | Installed or created by Lanvoy                                                                  | Everything, from the start                             |

- Connecting a machine or a cluster creates Lanvoy's own account there and changes nothing else. Connecting is an access change: any engineer can start it, and it is approved like one.
- Adopting is a change the engineer chooses, previewed like any other. It checks the requirement, adds the company's emergency keys, and rewrites nothing else.
- The requirement for adopting is an operating system from the catalog. A machine that fails it stays observed, with the reason shown, until it is reinstalled through Lanvoy.
- On an adopted machine, a setting written with a tool Lanvoy does not handle, such as LVM or another network tool, stays observed while the rest is operated.
- What an action needs depends on the way it reaches its target:
  - **through a management interface,** such as power, the console, installing and wiping: any physical machine Lanvoy reaches;
  - **through a platform's own API,** such as restarting a Kubernetes workload: the platform connected through Lanvoy's own account;
  - **through the operating system:** a machine adopted or built.
- An action on a cluster that acts on its members' operating systems needs all its members adopted or built.
