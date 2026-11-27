# Catalog

What Lanvoy can install, in which versions, and from where.

## Scope

**First version:** Debian, Ubuntu LTS, Proxmox VE, Proxmox Backup Server.

**Later:** upgrading to a new major version, Kubernetes distributions.

## Versions

The catalog follows a rule, not a list of version numbers. A version is offered while its publisher supports it with security updates, and once Lanvoy has verified it; new releases are added after Lanvoy's own tests, not on release day.

| System                            | Offered while                                                              |
| --------------------------------- | -------------------------------------------------------------------------- |
| Debian                            | Its regular security support lasts                                         |
| Ubuntu LTS                        | Its standard support lasts, not the paid extended support                  |
| Proxmox VE, Proxmox Backup Server | It is the current major version or the previous one, until its end of life |

- When a version's support ends, Lanvoy stops offering new installations of it. Machines already on it are flagged and still operated, until a Lanvoy update drops the version, announced in advance; after that they are observed.
- Support dates ship with Lanvoy and are updated through its own packages.
- Until major upgrades arrive, a machine on an ending version is reinstalled through Lanvoy or upgraded by hand, and the record catches the change.

## Sources

- Images come only from their publishers' own servers, through the company's proxy if there is one. Lanvoy's own stick and wipe images ship in its signed packages.
- Each image is checked against its publisher's signature before use. The publishers' keys ship with Lanvoy and are updated through its signed packages.
- Lanvoy keeps downloaded images on the Lanvoy machine, since it serves them for installs over Redfish and on USB sticks. Machines still take their packages from the official repositories, as the [operating systems feature](operating-systems.md) defines them: Proxmox's enterprise and no-subscription repositories both count, whichever the machine has configured.

## Actions

The catalog has no actions of its own: installing and creating choose from it. Lanvoy downloads an image the first time it is needed, or ahead of time when an engineer asks, and removes the images of versions it no longer offers.

## What it needs

- Outbound access from the Lanvoy machine to the publishers' servers, directly or through the company's proxy.
- Space on the Lanvoy machine for the images in use.

## Failures

- An image whose signature does not match is refused and flagged, and nothing is installed from it.
- An image that cannot be downloaded stops the change before anything is installed.
