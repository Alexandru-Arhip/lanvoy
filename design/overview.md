# Overview

Lanvoy on one page: the problem, the layers it covers, the properties that hold across all of them, and where it stops. Platforms, protocols and components are named in the README and the architecture, not here.

## The problem

An on-premises infrastructure is a stack of layers, each run with its own tools, such as a server's management console, a virtualization platform's interface, a container platform's command line, a spreadsheet of addresses and a wiki of notes.

- No tool sees the whole.
- The engineer carries information between tools by hand, and nothing checks it.
- The documentation falls behind the day it is written.

The more layers, the more of this routine, and the more room for error.

## Layers

Lanvoy covers every layer of an on-premises infrastructure, each running on the ones below it:

- **Bare metal:** physical servers.
- **Operating systems:** on servers and virtual machines.
- **Virtual machines:** guests of a virtualization platform.
- **Containers:** run by a container platform.
- **Services:** the workloads people use.

Across all layers: the network, storage and backups, the company's inventory and the documentation.

Each platform joins through a connector of its own. A new platform adds a connector, never a new way of working: the properties below hold for every one.

## Properties

- **One interface.** Every layer is shown and operated in one place. Each platform's own tools remain an emergency fallback.
- **Connected.** Lanvoy knows how the layers depend on each other and traces every service to its hardware.
- **Previewed.** The effect of a change is shown across layers before it runs.
- **The engineer decides.** Every change starts with an engineer; risky ones also wait for an admin's approval.
- **Checked.** Lanvoy runs each step and checks it before the next. A change stops at the first failure, with a report of what was done.
- **Nothing copied by hand.** Lanvoy carries information between steps: a new cluster takes its addresses from the address plan.
- **Live.** Lanvoy shows the infrastructure as it is. Changes made outside it are detected and recorded, not reverted.
- **On record.** Who changed what and when, along with what the infrastructure cannot tell: purchases, warranties, locations, owners.
- **Self-documenting.** Documentation is generated from what Lanvoy sees, so it stays current.
- **Agentless.** Lanvoy installs nothing of its own on managed machines.
- **Official sources only.** Everything Lanvoy installs comes from its publisher.

## Who it is for

- The IT engineers of a company that runs its own infrastructure.
- One Lanvoy per company. Everyone who changes the infrastructure works in it, as an admin or an engineer, each within a scope.
- People outside IT never use Lanvoy; they use the services it runs.

## Where it runs

- On a dedicated machine on the company network, outside the infrastructure it manages.
- Used from a web browser or through an API.
- With outbound internet access to official sources; reached from outside only through the company's VPN.

## Where it stops

- **On-premises only.** Public clouds are not managed.
- **No network services of its own.** The company's DHCP and DNS stay in place.
- Which areas stay with dedicated tools, such as network equipment or monitoring, is not decided yet ([#3](https://github.com/Alexandru-Arhip/lanvoy/issues/3)).
