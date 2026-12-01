# Virtual machines

Forms Proxmox VE clusters and runs their virtual machines and LXC containers.

## Scope

**First version:** Proxmox VE; forming clusters; virtual machines, LXC containers, clones, snapshots, migration; maintenance of members.

**Later:** high availability, a quorum device for two-member clusters, installing from an ISO inside a virtual machine. Backups belong to the storage and backups feature.

## Connecting a cluster

- An engineer gives the address of one member, and an account for the members Lanvoy does not reach yet: root, or one that may use sudo without a password. Through Lanvoy's own account on that member, or else the account given, Lanvoy reads the cluster, connects each member it does not reach as connecting a machine does, creates its own account on the cluster's API, `lanvoy@pam`, with the Administrator role and an API token, then forgets the account given. A cluster whose members Lanvoy reaches already connects with no account.
- Lanvoy trusts the members' certificates through the cluster's own certificate authority, which it reads over SSH, and never a certificate on first sight.
- It needs Proxmox VE 9 with pve-cluster 9.1.13 or later, which gives every cluster its ID.
- Lanvoy reads the cluster every 30 seconds, since Proxmox VE offers no events, and each guest's state from the member that hosts it, as the cluster's own list lags by up to ten seconds. A guest's state, member, processors, memory or name changed outside Lanvoy, and a guest created or deleted there, are outside changes.

## Forming a cluster

- Members are installed with Proxmox VE's own automated installer, through the bare metal feature. Lanvoy writes the installer's answers: the name, the address from the plan, its own account and the company's emergency keys.
- Lanvoy creates the cluster on the first member and joins the others one at a time, checking each join before the next.
- Cluster traffic shares the main network by default. Lanvoy suggests a subnet of its own from the address plan, which is safer.
- Existing Proxmox VE clusters are discovered and adopted, with no reinstall.
- A cluster of two members stops when either goes down, because neither side holds a majority. Lanvoy flags such a cluster in the preview and on the cluster itself, without forbidding it.

## Creating a virtual machine or LXC container

- A virtual machine starts from its distribution's official cloud image and is set up at first boot through cloud-init. An LXC container starts from Proxmox VE's official template.
- Lanvoy fills in the name, the address from the plan, its own account, the company's emergency keys and the engineers' accounts. The result is built, so Lanvoy operates it fully from the start.
- The engineer chooses the processors, memory, disk size, storage and network: a bridge, with a VLAN and a subnet from the plan.
- Lanvoy suggests the member with the most room and shows why, such as "most free memory". The engineer can choose another.

## Maintenance

- Putting a member into maintenance moves every guest away. Virtual machines move while running. LXC containers restart on another member, since Proxmox VE cannot move them while they run, so they stop briefly.
- Guests that cannot move, such as one using a device plugged into that member, are listed in the preview; the engineer chooses to stop them or to cancel.
- Each guest goes to the member with the most room. If the other members cannot hold everything, the action is refused, and the preview says why.
- A member in maintenance receives no new guests.
- Returning from maintenance asks whether to move back the guests that left. Nothing moves on its own.
- Updating the cluster takes each member in turn through maintenance, updates, a restart if needed and its return. It stops at the first failure, so at most one member is out at a time.
- In a cluster of one, maintenance has nowhere to move the guests, and the preview shows them all stopping.

## Actions

A guest is a virtual machine or an LXC container.

| Action                    | Steps                                                                               | Effects                                                                           |
| ------------------------- | ----------------------------------------------------------------------------------- | --------------------------------------------------------------------------------- |
| Form a cluster            | Install the members, create the cluster on the first, join the others one at a time | Destroys the data on the members' chosen disks unless they are empty              |
| Add a member              | Install it, join it, check the cluster agrees                                       | Destroys the data on its chosen disks unless they are empty                       |
| Remove a member           | Check it holds no guests, take it out of the cluster, check the cluster agrees      | None; refused while it holds guests                                               |
| Create a guest            | Create it from its image or template, start it, sign in to check                    | None                                                                              |
| Start, shut down, restart | Ask the guest, wait, check its state                                                | Shutting down or restarting stops what runs on it                                 |
| Force stop                | Stop the guest without asking it                                                    | Stops what runs on it; unsaved data may be lost                                   |
| Change resources          | Change processors, memory or disk size, restart if needed                           | A needed restart stops what runs on it; disks only grow                           |
| Clone                     | Copy the guest, give the copy its own name and address                              | None                                                                              |
| Take a snapshot           | Record the guest's state                                                            | None                                                                              |
| Roll back to a snapshot   | Return the guest to the snapshot                                                    | Destroys everything since the snapshot; cannot be undone                          |
| Delete a snapshot         | Remove it                                                                           | Destroys the snapshot; cannot be undone                                           |
| Migrate                   | Move the guest to another member                                                    | A virtual machine keeps running; an LXC container stops briefly                   |
| Delete a guest            | Stop it, remove it and its disks                                                    | Destroys its data; cannot be undone                                               |
| Maintenance               | Move every guest away, mark the member                                              | LXC containers stop briefly; guests that cannot move stop if the engineer chooses |
| Return from maintenance   | Unmark the member, move guests back if the engineer chose to                        | LXC containers moved back stop briefly                                            |
| Update the cluster        | For each member in turn: maintenance, updates, restart if needed, return            | As for maintenance, one member at a time                                          |

## What Lanvoy reads

- The cluster: its members, whether it holds a majority, and each member's processors, memory and storage in use.
- Every guest: its state, resources, current host, disks, snapshots, addresses and system UUID.

## What it needs

- Proxmox VE in a version the catalog supports.
- Lanvoy's own account on every member, both for the Proxmox VE API and over SSH.
- The guest agent in virtual machines, for their addresses and for clean shutdowns. Virtual machines Lanvoy creates have it.

## Failures

- A member that fails to join stops the change. It stays installed but outside the cluster, and retrying joins it.
- A migration that fails leaves the guest running where it was.
- A guest that fails to move during maintenance stops the change. The report lists the guests that moved, and the member is not marked.
- A cluster without a majority refuses every change on its members' and guests' systems, and is flagged. Switching a member's power through its management interface stays possible, since starting members is how a cluster regains its majority, and people's accounts follow access changes at once, so a disabled person is locked out.
- A guest that does not finish its first boot, or that Lanvoy cannot sign in to, fails the step, with its console's last output in the report.

