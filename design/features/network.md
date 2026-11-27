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
| Subnet         | A range, such as 10.20.0.0/24, its VLAN if it has one, its gateway, the company's DNS servers and its purpose                                                                                                |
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

Lanvoy configures bridges, bonds and VLAN interfaces on machines, with the standard tools of Debian, Ubuntu LTS and Proxmox VE. On a machine whose network is set up with another tool, network changes are not offered.

- The machine applies new network settings with a timer of 2 minutes.
- If Lanvoy reaches the machine on its new settings in time, it confirms them, and the change goes on.
- If not, the machine restores its previous settings on its own, and the step is reported as failed and reverted.

This is the exception to "nothing is undone automatically" stated in the changes concept.

## DNS

Lanvoy checks DNS but does not write to it in the first version.

- When Lanvoy assigns an address, the preview lists the records the machine needs: its name to its address, and back.
- After the change, Lanvoy looks the name up. A missing or wrong record is flagged as a disagreement until it is fixed in the company's DNS.

## Actions

| Action                                     | Steps                                                                         | Effects                                                                                                        |
| ------------------------------------------ | ----------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------- |
| Assign an address                          | Probe the address, record the assignment                                      | None until a change uses it                                                                                    |
| Configure a bridge, bond or VLAN interface | Write the settings, apply them with the timer, confirm                        | Interrupts traffic on the interfaces it replaces, briefly; reverts on its own if the machine cannot be reached |
| Remove a bridge, bond or VLAN interface    | Check nothing uses it, write the settings, apply them with the timer, confirm | Stops what uses it, such as virtual machines on a bridge                                                       |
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
- A machine that stays unreachable after reverting needs its console; the report says so, and the machine is shown as unreachable.
- A missing DNS record does not fail the change; it is flagged until fixed.
