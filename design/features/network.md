# Network

Keeps the address plan, flags addresses outside it, and configures the network of machines.

## Scope

**First version:** the address plan, VLANs, subnets, unknown addresses flagged, bridges and bonds on machines. IPv4 only.

**Later:** network equipment, IPv6, writing DNS records.

## Address plan

The address plan is intent, entered by engineers; the addresses in use are observed. Keeping the two apart is what lets Lanvoy spot the difference.

| Part           | Holds                                                                                                                                                                                                        |
| -------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| VLAN           | An ID and a name                                                                                                                                                                                             |
| Subnet         | A range, such as 10.20.0.0/24, its VLAN if it has one, its gateway, the company's DNS servers, its DNS domain and its purpose                                                                                |
| Reserved range | Addresses in a subnet that Lanvoy never hands out, such as the company's DHCP pool                                                                                                                           |
| Assignment     | An address tied to a machine's network interface, written by Lanvoy when it installs or creates something, or by an engineer; or to a device Lanvoy does not manage, such as a printer, named by an engineer |

- When Lanvoy needs an address, it offers the next free one in the chosen subnet: neither its network, broadcast nor gateway address, outside its reserved ranges and assigned to nothing. An engineer's assignment follows the same rules, each address once.
- Subnets never overlap, and a subnet's range stays as entered. A reserved range never covers an assignment.
- When Lanvoy sees a subnet in use on the machines it manages, it suggests adding it to the plan; an engineer accepts each suggestion, filled in with the machines it is on and a gateway from a default route, or dismisses it, which Lanvoy remembers. A range that only overlaps a plan subnet is not suggested.

## Unknown addresses

- Lanvoy always listens: it reads the neighbor tables of the machines it manages, which hold the addresses they have recently talked to.
- An admin can switch on scanning for a subnet, which probes every address in it. It is off by default, since some networks forbid it. While it is on, Lanvoy scans the subnet once a day, and any engineer can scan it at once; subnets of /20 or smaller are scanned.
- Before handing out an address no one is known to use, Lanvoy probes that one address. If something answers, the address is flagged and not used. An address seen in use is assigned to what uses it without a probe.
- A probe goes through a managed machine in the subnet, which pings the address and finds in its neighbor table whether something answered, even a device that ignores ping. Without such a machine, it goes from the Lanvoy machine, by ICMP and by TCP on a few common ports.
- An address seen in a plan subnet that is neither assigned, reserved nor the gateway is in use outside the plan, as is an assigned address answering with another MAC than its machine's interface. Each subnet raises one flag for them, as a disagreement. An engineer resolves it by adding the address to the plan, reserving it or tracking down the device; an address unseen for seven days drops out.

## Machine networks

Lanvoy configures bridges, bonds and VLAN interfaces on machines, with the standard tools of Debian, Ubuntu LTS and Proxmox VE: netplan and ifupdown2. On a machine whose network is set up with another tool, such as plain ifupdown or NetworkManager, network changes are not offered, and its page says why.

- **netplan:** Lanvoy writes a file of its own, `/etc/netplan/90-lanvoy.yaml`, and never edits another's.
- **ifupdown2:** Lanvoy edits `/etc/network/interfaces` itself, as Proxmox VE's own screens do, since Proxmox reads no interface from another file and its guests could not use Lanvoy's bridges otherwise. Each stanza Lanvoy writes carries the comment "Set up by Lanvoy", which Proxmox keeps and shows.

One change holds one machine, with any number of bonds, bridges and VLAN interfaces, applied together under one timer.

- **Bond:** its cards and a mode: active-backup, where the first card is the primary, or 802.3ad (LACP), which needs the switch set up to match.
- **Bridge:** its port, a card, a bond or none; spanning tree off and no forwarding delay, as Proxmox's installer sets them.
- **VLAN interface:** the interface it sits on and a VLAN of the plan.
- **Address:** any of them can take one address from the plan subnet on its VLAN, or from an untagged subnet for a bond or bridge. Lanvoy offers the next free one, probes it, and records the assignment when the run starts. The machine keeps its default route.

A card joins a bond or becomes a bridge's port with or without addresses. When it has them, they move onto the bond or bridge, set as they were, by DHCP or statically, which takes the card's MAC so a DHCP lease holds, and the plan's assignment follows them. On netplan, a card whose static addresses are set in another's file cannot join, since a later file cannot take them off; the form says why. Interfaces someone else set up, such as cloud-init's card or the `vmbr0` of Proxmox's installer, can serve as a port or carry a VLAN interface, but Lanvoy does not change or remove them.

The machine applies new network settings with a timer of 2 minutes:

- It keeps a copy of its settings, arms the timer, which also runs 2 minutes after a restart, and applies the new settings on its own, apart from Lanvoy's connection, which they may cut.
- Lanvoy reaches the machine again and reads its network. Once the new interfaces read as written, it confirms them, and the change goes on.
- If the machine answers but does not read as written in time, Lanvoy restores the previous settings at once, and the step fails, saying how they differed.
- If Lanvoy cannot reach it in time, the machine restores its previous settings on its own when the timer ends, and the step is reported as failed and reverted.

This is the exception to "nothing is undone automatically" stated in the changes concept; every preview marks such a step. An address the change moves or takes away is listed as stopping, so such a change needs approval.

Removing an interface is refused while anything uses it, and the refusal names what does: an interface built on it, a port on a bridge that Lanvoy did not set up, such as a guest's, a Proxmox guest whose settings name the bridge, even while stopped, or an address someone else set. One change can remove a bond, the bridge over it and the VLAN interface on that together. Addresses Lanvoy gave from the plan go with the interface, and their assignments are released; addresses moved from a card go back to it.

## DNS

Lanvoy checks DNS but does not write to it in the first version.

- **The names:** a subnet of the plan can have a DNS domain. Each address the plan assigns to a machine in a subnet with a domain needs two records: the machine's name in that domain pointing to the address, such as `web-1.lab.example.com`, and the address pointing back. Every such address of a machine needs its name; a VLAN's subnet can have a domain of its own. Devices, whose names are free text, and subnets without a domain or DNS servers are not checked.
- **The servers:** Lanvoy asks the subnet's DNS servers from the plan, from the Lanvoy machine, the name and the address apart. Any answer counts, "no such name" included; a server that does not answer within 2 seconds gives way to the next.
- **Previews:** a change that gives a machine an address or renames it ends with a step that lists the records the machine needs, such as "Check the DNS records web-1 needs: web-1.lab.example.com to 10.20.0.5, and back". The step looks them up, and never fails.
- **Flags:** each machine raises one flag, as a disagreement, listing each record that is missing or wrong and what it should be, or that no server of the plan's answers. Lanvoy checks again right after an edit of the plan touches the machine's addresses, which never waits on DNS, and every 5 minutes, so a fixed record clears the flag within 5 minutes.

## Actions

| Action                                     | Steps                                                                         | Effects                                                                                                        |
| ------------------------------------------ | ----------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------- |
| Assign an address                          | Probe the address, record the assignment                                      | None until a change uses it                                                                                    |
| Configure a bridge, bond or VLAN interface | Write the settings, apply them with the timer, confirm                        | Interrupts traffic on the interfaces it replaces, briefly; reverts on its own if the machine cannot be reached |
| Remove a bridge, bond or VLAN interface    | Check nothing uses it, write the settings, apply them with the timer, confirm | Interrupts traffic on its cards, briefly; reverts on its own if the machine cannot be reached                  |
| Scan a subnet                              | Probe every address in it, where scanning is switched on                      | None                                                                                                           |

Engineers and admins alike edit the address plan directly, as entered facts, and every edit enters the history with who made it, and what it was and became. An edit changes the record, not a machine, so it needs no preview or approval, and scopes, which cover machines, do not limit it; the changes that use the plan, such as configuring a machine's network, keep their own. A subnet that holds assignments cannot be removed until they are moved, nor a VLAN a subnet is on.

## What Lanvoy reads

- On managed machines: addresses, interfaces, bridges, bonds, VLAN interfaces, routes and neighbor tables.
- The switch port each machine is plugged into, where the machine reports it. Machines Lanvoy builds do.
- DNS lookups for the names of assigned addresses.

Lanvoy reads a machine's network at each read, through `ip`, IPv4 only, with the tool that sets it up: netplan, ifupdown, ifupdown2 or NetworkManager. The switch port comes from lldpd, where it runs; Lanvoy does not install it on machines it adopts. Loopback and the interfaces guests and containers bring and take away with themselves, such as Proxmox's taps and Docker's bridges, are left out.

- What a person sets up is an outside change when it changes by hand: an interface appearing or going, its kind, members or VLAN, its addresses, a new one from DHCP included, its state turned up or down, and the routes, without those the kernel adds for an address.
- The neighbor table and a cable's carrier change on their own; they are shown, and are no outside changes.
- An assignment to an interface its machine does not have is flagged as a disagreement until the plan or the machine is fixed.

## What it needs

- Lanvoy's own account on each machine.
- Networks set up with the standard tools of Debian, Ubuntu LTS and Proxmox VE, for network changes.
- The company's DNS servers, reachable from the Lanvoy machine.
- An admin's consent, per subnet, for scanning.

## Failures

- An address that answers its probe is not used, and is flagged.
- A machine that cannot be reached on its new settings reverts them; the step fails, and the report says so.
- A machine that answers but does not take its new settings as written is restored at once; the step fails, and the report says how they differed.
- A machine that stays unreachable after reverting needs its console; the report says so, and the machine is shown as unreachable.
- A missing DNS record does not fail the change; it is flagged until fixed.
