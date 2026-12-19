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

- When a version's support ends, Lanvoy stops offering new installations and adoptions of it. Machines already on it are still operated, until a Lanvoy update drops the version, announced in advance; after that they are observed, which their history shows.
- A machine raises a flag for attention 90 days before the support of its system, or of a product it runs, ends, so the reinstallation can be planned, and one to act on once it has ended.
- Support dates ship with Lanvoy, in one table with each version's image source and key, and are updated through its own packages.
- Until major upgrades arrive, a machine on an ending version is reinstalled through Lanvoy or upgraded by hand, and the record catches the change.

## Sources

- Images come only from their publishers' own servers, through the company's proxy if there is one. Lanvoy's own [boot image](bare-metal.md#lanvoys-boot-image) ships in its signed package.
- Each version's image is its publisher's own installer, in its newest point release, installed unattended: Debian's netinst image, with a preseed file; Ubuntu's live server image, with autoinstall; the Proxmox VE and Proxmox Backup Server installers, with their answer files. Cloud images would be faster, but Proxmox publishes none, and the installer is the path each publisher supports.
- Guests of the [virtual machines feature](virtual-machines.md) start from images of their own: a virtual machine from its system's cloud image, Debian's `genericcloud` image or Ubuntu's server cloud image; an LXC container from Proxmox's standard template for its system, where Proxmox VE 9 has one, which Ubuntu 22.04 lacks.
- Each image is checked against its publisher's signature: the signature on Debian's list of SHA-512 checksums and Ubuntu's lists of SHA-256 checksums, then the image's checksum; the signature Proxmox puts on each installer itself, and on its index of templates, which gives each template's SHA-512 checksum. Debian signs no checksums for its cloud images, so Lanvoy checks one against the list of SHA-512 checksums beside it, read over HTTPS from Debian's own server: the one image whose trust is that server's certificate rather than a signature. The publishers' keys ship with Lanvoy, each pinned to the fingerprint its publisher names, and are updated through its signed packages: Ubuntu signs its cloud images with a key of their own, apart from its CD key. Lanvoy checks the image when it downloads it, and again before each use, since it keeps the checksums and signatures beside it.
- Lanvoy keeps one image of each kind for each version on the Lanvoy machine, in `/var/lib/lanvoy/images`, since it serves them for installs over Redfish and on USB sticks, and to the members of clusters that create guests: a newer point release or build replaces the older once checked, and a download keeps its name only once checked. Machines still take their packages from the official repositories, as the [operating systems feature](operating-systems.md) defines them: Proxmox's enterprise and no-subscription repositories both count, whichever the machine has configured.
- The company's HTTPS proxy is set by an admin on the Catalog page, as a change, which enters the history; Lanvoy keeps no proxy credentials.

## Actions

The catalog has no actions of its own: installing and creating choose from it. Lanvoy downloads an image the first time it is needed, or ahead of time when an engineer asks on the Catalog page, which shows each version, the end of its support and each of its images: not downloaded, waiting while another downloads, downloading, with how much of it has come, checking, checked or refused. One download runs at a time; downloading changes no machine, so it is no change. Every day, Lanvoy removes the images of versions it no longer offers.

## What it needs

- Outbound access from the Lanvoy machine to the publishers' servers, directly or through the company's proxy.
- Space on the Lanvoy machine for the images in use.

## Failures

- An image whose signature does not match is refused and flagged, and nothing is installed from it; one altered on the Lanvoy machine is removed.
- An image that cannot be downloaded stops the change before anything is installed.
- A download the Lanvoy machine has no room for is refused, saying how much it needs; Lanvoy keeps 1 GiB spare.
