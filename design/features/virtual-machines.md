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
- Lanvoy creates the cluster on the first member and joins the others one at a time, checking each join before the next: the cluster lists the member and holds its majority.
- A member joins over SSH as root, with no password at any point, since the installer leaves root with none: before each join, Lanvoy adds the joining member's root key to the keys the cluster's members share, and the first member's host key, which Lanvoy made at its installation, to the joining member's known hosts. The alternative, a root password set for the join, would let the API take that password from the network meanwhile. A Proxmox VE cluster's members trust each other's root keys anyway, for migration.
- Cluster traffic shares the main network by default. Lanvoy suggests a subnet of its own from the address plan, which is safer: one whose purpose names cluster traffic. On such a subnet, each member gets an interface, through the network steps of the network feature: a VLAN interface on the bridge its main address is on, for a subnet with a VLAN, or else a bridge over a spare card the engineer chooses, each with the next free address of the plan. The cluster's first corosync link runs there, and a second on the main network, as a fallback.
- A lone host is a cluster of one: adding a member to it creates the cluster on it first, under its own name, its traffic on the main network, as it has no other.
- Existing Proxmox VE clusters are discovered and adopted, with no reinstall.
- A cluster of two members stops when either goes down, because neither side holds a majority. Lanvoy flags such a cluster in the preview and on the cluster itself, without forbidding it.

## Removing a member

- Removing a member is refused while the cluster holds a guest on it, as Proxmox VE's own way of removing a node asks. Lanvoy shuts the member down through its system, and confirms the power off through its management interface where it has one; then takes it out of the cluster through another member, with its root key from the members' keys and its folder from `/etc/pve/nodes`. When one member remains, it takes one expected vote first, so it keeps its majority.
- The member stays in the model, off, out of the cluster, and flagged until it is installed anew or wiped: started as it is, it would disturb the cluster. Adding it back installs it anew, as adding any member does. Separating it in place, as Proxmox VE also allows, would leave it the cluster's configuration, keys and storage settings.

## Creating a virtual machine or LXC container

- A virtual machine starts from its distribution's official cloud image and is set up at first boot through cloud-init. An LXC container starts from Proxmox VE's official template. Both images come from the [catalog](catalog.md), which checks them on the Lanvoy machine: the member fetches its image from Lanvoy through Proxmox VE's own download, checked against the checksum the publisher gives, into its storage `local`, which Lanvoy lets hold them, and keeps it for the next guest. The checksum, not the certificate of Lanvoy's address, is what guards the image.
- Lanvoy fills in the name, the address from the plan, its own account, the company's emergency keys and the engineers' accounts. The result is built, so Lanvoy operates it fully from the start.
  - A virtual machine takes its name, address, Lanvoy's account and a host key Lanvoy makes from a seed for cloud-init, which Lanvoy writes and puts on the member through the API, and installs the guest agent from its system's repositories. Lanvoy takes the seed away once it signs in, since it holds the private half of the host key.
  - A container takes its name and address from Proxmox VE, unprivileged, then Lanvoy's account, sudo from its system's repositories and a host key Lanvoy makes from a setup Lanvoy runs inside it through the member.
  - Lanvoy signs in with the host key it made, so it never trusts one on first sight, then adds the emergency account and the engineers' accounts as adopting a machine does.
- The engineer chooses the processors, memory, disk size, storage and network: a bridge, with a VLAN and a subnet from the plan.
- Lanvoy suggests the member with the most room and shows why, such as "most free memory". A member's room is its memory less what its running guests are given, compared to the MiB: members within one are tied, the first by name suggested. A member that is offline, lacks the storage, room on it or the bridge cannot hold the guest, and the form says why. The engineer can choose another, even one with less free memory than the guest is given, which Proxmox VE allows.
- While a virtual machine's first boot runs, Lanvoy holds its console, the serial port that `qm terminal` uses, from its member, as it holds a physical machine's during an installation.

## Running a guest

- Lanvoy starts, shuts down, restarts and stops a guest through its cluster, on whichever member holds it now. Shutting down and restarting ask its operating system; Lanvoy never stops a guest by force on its own.
- Processors and memory change while a container runs; a running virtual machine takes them at a restart, which the preview shows. A disk only grows, while the guest runs.
- Deleting a guest stops it, deletes it with its disks, and gives its addresses back to the plan; it leaves the machines list.

## Copying a guest

- A clone is a full copy of a guest Lanvoy built, on its member and storage, with its resources, made while the original runs. Proxmox VE has a virtual machine's guest agent freeze its filesystems while the copy completes, and copies a running container only from a snapshot, which Lanvoy takes, then deletes; a running container on storage that takes no snapshots must be shut down first. A linked clone needs a template, which cannot run, in place of the original; a copy on another member, shared storage. The copy moves afterward instead.
- The copy takes a new identity before it reaches the network. Proxmox VE gives its cards new MAC addresses, while the original's network settings select theirs by that address, so they never apply to the copy. A virtual machine takes a new seed for cloud-init, whose new instance ID has cloud-init set its name, its address from the plan and a host key Lanvoy makes. A container takes its name with its address from Proxmox VE, then its host key from the setup Lanvoy runs inside it. Either gets a new machine ID, and Lanvoy's own account keeps only its new key.
- The engineer gives the copy's name and its subnet, the original's by default. Lanvoy signs in with the new host key, then adds the emergency account and the engineers' accounts, as for a new guest. A member with less free memory than the copy is given holds it, as Proxmox VE allows, and the preview says so.
- Lanvoy copies only the guests it built, whose systems it knows take a new identity from it.

## Snapshots

- A snapshot records a guest's disks, without its memory: a running virtual machine's filesystems are frozen through its guest agent while it is taken, and a running container is frozen. It needs storage that takes snapshots, such as LVM-thin, ZFS, Ceph or qcow2 files; Lanvoy asks Proxmox VE, and refuses where it reports none. The engineer names it, as Proxmox VE requires: a letter, then 1 to 39 letters, digits, hyphens or underscores; a description may follow.
- Rolling back returns the disks to the snapshot. A running guest stops, starts again from it, and Lanvoy waits until it signs in; a stopped guest stays stopped. Recording memory as well would return a running guest as it was, without a restart, but it takes room as large as that memory, pauses the guest while it is written, leaves its clock stale, along with its connections. Containers cannot record their memory.
- Right after a rollback, Lanvoy brings the guest's accounts in line with access now, because the snapshot holds them as they were then: people locked out after it are locked again, those given access later get their accounts back with the keys of their profiles, and the emergency keys are set. The snapshot's accounts work only until that step ends, a few seconds after the guest starts, which the preview says. A guest that stays stopped is brought in line when it next answers, flagged meanwhile. Whatever else differs, packages or settings for instance, is recorded as the rollback's result, not an outside change.

## Moving a guest

- The engineer chooses the member, or takes Lanvoy's suggestion, ranked by room as for a new guest. The member needs the guest's storage, under the same name, with room for its disks, and its bridge. For a virtual machine, Proxmox VE's check adds the members it refuses, and a device of its member's own, passed through to it, keeps it where it is.
- A running virtual machine moves while it runs: its memory, with its disks on its member's own storage, crosses the network encrypted over SSH, on the cluster's first link, as Proxmox VE does by default. A running container shuts down through its system, never by force; Proxmox VE moves it stopped, and Lanvoy starts it on its new member. A stopped guest moves stopped.
- A move locks the cluster, as creating a guest does, so no other change fills the member it moves to.

## Maintenance

- Putting a member into maintenance moves every guest away, stopped ones included: left behind, they could not start while it is down. Virtual machines move while running. LXC containers restart on another member, since Proxmox VE cannot move them while they run, so they stop briefly. A stopped guest moves as it is.
- Each guest goes to the member with the most room. Running guests go before stopped ones, the largest memory first, each counted against those placed earlier. A running guest needs its whole memory free there, where a single move may overcommit: maintenance that did so could leave members swapping. The member also needs the guest's storage, room on it and its bridge, and for a virtual machine, Proxmox VE's check. If the other members cannot hold everything, the action is refused, and the preview names each guest without a member, with why. Each move checks that its member still has the room before it runs.
- A guest cannot move when no other member could take it, however empty: it uses a device plugged into its own, Proxmox VE refuses them all, or its storage or bridge exists nowhere else. Guests that cannot move are listed in the preview; the engineer chooses to shut the running ones down, through their systems, or to cancel. Shutdowns come after every move, so a failed one stops no guest needlessly.
- A member in maintenance receives no new guests: Lanvoy's room for creating, copying or moving a guest leaves it out. Lanvoy keeps the mark in its record, beside what was done to each guest. Proxmox VE's own maintenance mode belongs to high availability, and moves only what that manages. A guest put on a marked member through Proxmox VE's interface is an outside change, which Lanvoy flags.
- Returning from maintenance asks whether to move back the guests that left. Nothing moves on its own. It unmarks the member, starts what maintenance shut down, then, as chosen, moves back each guest still where it was sent, if there is room. A guest moved elsewhere since, deleted, or grown beyond the room stays, which the preview says.
- Updating the cluster takes each member in turn through maintenance, updates, a restart if needed and its return. It stops at the first failure, so at most one member is out at a time.
  - Members go by name, each taking its guests back at its return, so every plan starts from the layout the engineer made, which the preview shows in full.
  - Each installs the official updates its lists offer, at the versions previewed, as applying them does. The restart is decided after them, from the member itself: a newer kernel, or its system asking. A member with neither updates nor a needed restart is left out.
  - The update is refused while a member is offline, unreached or in maintenance, and the cluster stays locked throughout.
  - In a cluster of two, the preview says that the member left alone holds no majority while the other restarts: its guests keep running, but the cluster changes nothing until both answer.
- In a cluster of one, maintenance has nowhere to move the guests, and the preview shows them all stopping; returning starts them again.

## Actions

A guest is a virtual machine or an LXC container.

| Action                    | Steps                                                                                                | Effects                                                                            |
| ------------------------- | ---------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------- |
| Form a cluster            | Install the members, create the cluster on the first, join the others one at a time                  | Destroys the data on the members' chosen disks unless they are empty               |
| Add a member              | Install it, join it, check the cluster agrees                                                        | Destroys the data on its chosen disks unless they are empty                        |
| Remove a member           | Check it holds no guests, shut it down, take it out of the cluster, check the cluster agrees         | Stops the member; refused while it holds guests                                    |
| Create a guest            | Create it from its image or template, start it, sign in to check                                     | None                                                                               |
| Start, shut down, restart | Ask the guest, wait, check its state                                                                 | Shutting down or restarting stops what runs on it                                  |
| Force stop                | Stop the guest without asking it                                                                     | Stops what runs on it; unsaved data may be lost                                    |
| Change resources          | Change processors, memory or disk size, restart if needed                                            | A needed restart stops what runs on it; disks only grow                            |
| Clone                     | Copy the guest whole, give the copy its own name, address, host key and machine ID, sign in to check | None                                                                               |
| Take a snapshot           | Record the guest's disks                                                                             | None                                                                               |
| Roll back to a snapshot   | Return the guest's disks to the snapshot, start it again if it ran, bring its accounts in line       | Destroys everything since the snapshot; cannot be undone; a running guest restarts |
| Delete a snapshot         | Remove it                                                                                            | Destroys the snapshot; cannot be undone                                            |
| Migrate                   | Move the guest to another member                                                                     | A virtual machine keeps running; an LXC container stops briefly                    |
| Delete a guest            | Stop it, remove it and its disks                                                                     | Destroys its data; cannot be undone                                                |
| Maintenance               | Move every guest away, mark the member                                                               | LXC containers stop briefly; guests that cannot move stop if the engineer chooses  |
| Return from maintenance   | Unmark the member, start those it shut down, move guests back if the engineer chose to               | LXC containers moved back stop briefly                                             |
| Update the cluster        | For each member in turn: maintenance, updates, restart if needed, return                             | As for maintenance, one member at a time                                           |

## What Lanvoy reads

- The cluster: its members, whether it holds a majority, and each member's processors, memory and storage in use.
- Every guest: its state, resources, current host, disks, snapshots, addresses and system UUID.

## What it needs

- Proxmox VE in a version the catalog supports.
- Lanvoy's own account on every member, both for the Proxmox VE API and over SSH.
- The guest agent in virtual machines, for their addresses and for clean shutdowns. Virtual machines Lanvoy creates have it.

## Failures

- A member that fails to join stops the change. It stays installed but outside the cluster, and retrying joins it: a member that runs Proxmox VE under its name and address is not installed again.
- A move that fails leaves the guest running where it was: Proxmox VE keeps a virtual machine going, and Lanvoy starts a container there again. A container that moved but does not start on its new member stays there, stopped, and the report says so.
- A guest that fails to move during maintenance stops the change. The report lists the guests that moved, and the member is not marked.
- A cluster's update that fails stops at that member, which stays in maintenance with its guests away; those after it are untouched, and retrying continues.
- A cluster without a majority refuses every change on its members' and guests' systems, and is flagged. Switching a member's power through its management interface stays possible, since starting members is how a cluster regains its majority, and people's accounts follow access changes at once, so a disabled person is locked out.
- A guest that does not finish its first boot within 10 minutes, or that Lanvoy cannot sign in to, fails the step, with its console's last output in the report: a virtual machine's, or else what its setup printed. The guest stays, and retrying starts it anew, with new keys.

