# Bare metal

Installs, powers, watches and wipes physical machines.

## Scope

**First version:**

- Installing an operating system over Redfish or from a USB stick.
- Power, console, hardware health, firmware versions, wipe.

**Later:** firmware updates.

## Connecting a management interface

- Connecting is an access change. Lanvoy signs in over Redfish or IPMI once with the account the engineer gives, creates its own account there, `lanvoy`, as administrator, and then forgets the given credentials. Installing and wiping need virtual media and boot settings, which lesser roles often may not change.
- Lanvoy's password on the interface is random, with capitals, small letters, digits and a punctuation mark: 20 characters over Redfish; 16 over IPMI, which every IPMI interface keeps whole, while some cut a longer one to 16 without saying so. Either is too long to guess or crack. It is encrypted like Lanvoy's SSH keys.
- On an interface that keeps accounts in fixed slots, as every IPMI interface does, Lanvoy fills an empty one, from slot 3 on IPMI, since slot 1 is the anonymous user and slot 2 usually the vendor's administrator; where an account named `lanvoy` exists, Lanvoy sets its password. An interface that refuses, for lack of a free slot or by its own rules, fails the connection with the reason it gives.
- Over Redfish, Lanvoy trusts the one certificate the interface shows when it is connected, by its SHA-256 fingerprint, which the preview shows. An interface that later shows another counts as unreachable at once, and is flagged to act on, until an engineer connects it again, which is approved like the first time.
- Over IPMI, which has no certificate, Lanvoy signs in with IPMI 2.0 and cipher suite 17, or 3 where the interface lacks it, which the preview shows: both sign and encrypt every message, and in signing in each side proves it knows the account's password. Every other suite, and IPMI 1.5, is refused: they check no password, or would send the password Lanvoy sets in the clear. Lanvoy checks every reply against the session's key, and a reply that fails is a failed read.
- A machine has one management interface. Most interfaces that speak both protocols share their accounts, so a second connection would set the password the first keeps: connecting over Redfish takes the place of a machine's IPMI interface, and connecting over IPMI is refused on a machine connected over Redfish, which serves all IPMI does.
- The interface must manage a single system and report its system UUID. The interface and the operating system Lanvoy reaches over SSH are one machine when their hardware identity matches, as [the model](../concepts/model.md#identity) says.
- A machine known through its interface alone is observed: Lanvoy reads it and switches its power, and names it by the host name the interface reports, or else by its serial number.

## Installing

- **Over Redfish:** Lanvoy attaches a copy of the installer's image, carrying its answer, as virtual media it serves itself, and starts the machine from it once. Some vendors sell virtual media as a license, so Lanvoy offers this way only where the interface's full read finds a CD it offers as virtual media.
- **From a USB stick:** on a machine without usable virtual media, the engineer makes a [USB stick](#usb-sticks), a copy of [Lanvoy's boot image](#lanvoys-boot-image) for one installation, writes it onto a flash drive, and starts the machine from it once. Lanvoy identifies the machine by its hardware when it starts, reads it, and writes the installer over the stick once the installation runs.
- **IPMI** serves power, the console and health only; it installs nothing.

## Lanvoy's boot image

One image of Lanvoy's own serves the USB stick and the wipe, and also starts as virtual media.

- It is Debian 13, built from official sources at one dated snapshot of Debian's archive, the same bytes at every build, and shipped in Lanvoy's signed package.
- Debian's signed boot loader and kernel start it, so Secure Boot may stay on. The whole system runs from memory and writes nothing to the machine's disks. It needs UEFI.
- One file starts as a CD, the way virtual media shows it, and from a USB stick.
- Each copy carries the settings of one use: the machine's address, the gateway, Lanvoy's own address and key, and an SSH host key made for that copy alone. A stick's copy also carries its token, with Lanvoy's port and the SHA-256 of its public key.
- It needs no DHCP: it puts the address on the first network card with a link from which the gateway answers, or Lanvoy itself where both are on one subnet. It brings a card up only once udev has named it, so each card carries its predictable name, not the one the kernel gave it first. Its screen and serial console show the address and that it waits for Lanvoy; it offers no login.
- Lanvoy tries to reach it over SSH every few seconds, trusts only the host key of that copy, and signs in as root with its own, the only one the image takes. A different host key at that address means another system answers, and Lanvoy stops.
- Through it Lanvoy reads the hardware identity, matched as [the model](../concepts/model.md#identity) says: system UUID, serial number, maker and product name. With it come each network card's MAC address, and each disk's name, model, serial number, size, kind (NVMe, SSD or HDD) and whether it is empty: with no partition table and no signature of a file system or other format. A disk the image cannot read is not empty. The medium the image started from is left out.

## USB sticks

- An engineer makes a stick for an untagged subnet of the plan. It carries the next free address there, which the plan holds for it, and a token of its own. Only its maker downloads the image, which carries its keys, and writes it, with any image writer, onto a flash drive of 8 GB or more, as the installer later needs.
- A stick serves one installation, or one wipe. It stays valid for 24 hours, until Lanvoy writes an installer over it or a wipe's run through it begins, and may boot any number of times meanwhile, on any machine, each read anew. Past its time, the plan takes the address back, and a boot image still waiting on it switches the machine off.
- Once its address is up, the stick's boot image says over HTTPS that it has started, trusting only the public key of Lanvoy's certificate. Lanvoy reaches a stick it accepts over SSH, like a copy started from virtual media, then reads the machine; the image keeps waiting. A stick used already, or past its time, is refused: the image shows why on the screen and the serial console for a minute, then switches the machine off. A stick made before the certificate was replaced no longer reaches Lanvoy.
- Lanvoy identifies the machine by its hardware. A machine it does not know enters the model as observed, named by its serial number, in no one's [scope](../concepts/access.md#scopes) until it is installed.
- The history records each stick's making, downloads, starts, refusals, use and end, under the person who made it.

## Inspecting

Inspecting starts the machine from Lanvoy's boot image as virtual media, at the next free address of a subnet the engineer chooses, reads what the image reads, and switches the machine off. A machine that is on is shut down first, through its operating system where Lanvoy acts on it, and otherwise forced off. A machine without virtual media is inspected when a USB stick starts on it. Lanvoy keeps each machine's last inspection, whose disks the install form offers.

## An installation

The engineer chooses:

- the operating system and its version, from the catalog;
- the disk to install on, among those the machine's last inspection found, and, for Proxmox, a second one to mirror the system onto;
- the name;
- the address, offered by Lanvoy as the next free one in the chosen subnet of the address plan, or, from a USB stick, the stick's own;
- for Proxmox, its enterprise or no-subscription repository, since a subscription is the company's choice.

Lanvoy writes the unattended installation itself, as each publisher reads it, into a copy of the installer's image. The publisher's signed boot loader and kernel stay as they are, so Secure Boot may stay on. The installed system gets:

- Lanvoy's own account and key, and the emergency account with the company's keys, both with sudo, as connecting and adopting create them. Nobody signs in with a password: root has none, or one nobody keeps where the installer requires it.
- An SSH host key Lanvoy made for it, the only one Lanvoy trusts there.
- The address, without DHCP, on the network card through which the inspection reached the gateway, known by its MAC address, with the subnet's gateway, DNS servers and domain.
- The whole chosen disk, in the publisher's default layout for one disk; other disks stay untouched. Proxmox goes on ZFS, as [storage and backups](storage-and-backups.md#local-storage) says: a pool of the one disk, or a mirror of the two chosen.
- UTC, C.UTF-8 and a US keyboard, the distribution's own time servers, and its console on the screen and the first serial port: through GRUB, and, on a system that boots through `proxmox-boot-tool`, as Proxmox on ZFS does, through its kernel command line too. All of this counts as Lanvoy's, including what Proxmox's installer copies from its own boot options, so the [console setting](operating-systems.md#configuration) can take it off.
- For Debian, its minimal system with SSH, fetched from Debian's mirrors, through the company's proxy where there is one. Ubuntu installs from its image, with the security updates its mirrors offer where they answer. Proxmox installs from its image, then fetches sudo, which it ships without, from Debian's mirrors on its first start. Both go through the same proxy, which their package managers keep.

Through Redfish, Lanvoy serves the copy over HTTPS, at an address with a random token, to the management interface's own address alone, until the installation ends. The installer switches the machine off once done; Lanvoy then ejects the copy and powers the machine on from its disk, so the installer never runs twice, whatever boot order the interface keeps.

With a USB stick, Lanvoy writes the copy over it through the boot image, which runs from memory, then reads it back to check it. The image then renames the stick's `\EFI\BOOT\BOOTX64.EFI`, the file firmware starts from any removable disk. It adds a boot entry naming the renamed file alone, which firmware looks for on every drive, points `BootNext` at it, and restarts the machine. The installer thus runs once, whatever boot order is kept. It restarts the machine when done, and the stick, which starts nothing any more, leaves it to its disk. Once Lanvoy is about to write over it, the stick serves no other installation, whatever happens; a run that fails before, as when the installer's copy cannot be made, leaves the stick waiting on the machine with its address, for another try. From a stick, the installer starts with the screen as its main console, listed last, so the person at the machine sees its messages, an error included, where no management interface may read the serial port; through Redfish, the serial port is, which serial-over-LAN carries to the report. The installed system's console is the same either way from its first restart on; its first start keeps the installer's.

Where the console is offered, Lanvoy holds it while the installation runs, so the report keeps its last lines; opening it meanwhile is refused, naming the installation.

When the system answers over SSH and sudo works there, Lanvoy checks both accounts, the system on the chosen disks and the address on the chosen card. The machine enters the model as built, identified by its hardware, its address is assigned in the plan, and its asset is created or linked. Whatever happens, the media is ejected and the copy deleted.

Installing erases the chosen disks, so it counts as destroying data and needs approval, unless the machine's last inspection found them empty. Lanvoy then confirms that each empty one still is before writing anything, through the boot image, started once more as virtual media or still waiting on the stick. A disk an installation has started on no longer counts as empty, whether that installation finished or not.

## Actions

| Action    | Steps                                                                                                                                                                                                                                                            | Effects                                                                |
| --------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------- |
| Inspect   | Start Lanvoy's boot image as virtual media, read the hardware, network cards and disks, switch the machine off                                                                                                                                                   | None on a machine that is off; stops what runs on one that is on       |
| Install   | Confirm an empty disk is still empty; over Redfish, start the copy once, wait until the installer switches the machine off, eject it, power on; from a USB stick, write the copy over the stick, start it once; wait until the system answers over SSH, check it | On a disk that is not empty, destroys its data, which cannot be undone |
| Power on  | Power on through the management interface; wait until the operating system answers over SSH where Lanvoy reaches one, and otherwise until the interface reports the power on                                                                                     | None; shutting down undoes it                                          |
| Shut down | Ask the operating system to shut down where Lanvoy acts on it, and otherwise press the power button through the management interface; confirm the power is off                                                                                                   | Stops what runs on it                                                  |
| Force off | Cut the power through the management interface; never a shutdown that escalates on its own                                                                                                                                                                       | Stops what runs on it; unsaved data may be lost                        |
| Restart   | Restart cleanly through the operating system where Lanvoy acts on it, and otherwise through the management interface                                                                                                                                             | Stops what runs on it, briefly                                         |
| Wipe      | Start Lanvoy's boot image as virtual media or from a USB stick, sample every disk, erase each with its strongest method, check it, switch off, forget the operating system                                                                                       | Destroys all data; cannot be undone                                    |

- Lanvoy acts on an operating system that is adopted or built and answers over SSH, as [the model](../concepts/model.md#observed-adopted-and-built) says. Shutting down and restarting go through it there, since whether a system heeds the power button depends on its own settings, while SSH tells plainly whether it accepted.
- A machine may take 10 minutes to switch its power and come up, since a server's own checks at start can take several. A shutdown not finished by then fails: Lanvoy never forces the power off on its own.
- Without an operating system to ask, Lanvoy can confirm only that the interface took a restart and reports the power on. IPMI has no clean restart, only ones that cut the power, so over IPMI Lanvoy presses the power button, waits until the power is off, and powers the machine on; a machine that ignores the button is not restarted.
- Each action works on any machine with a management interface that answers, an observed one included, and one change can take several machines, one step each.

## Console

The console in the first version is the text console: the machine's serial port, through IPMI's serial-over-LAN, in the browser beside the terminal. A graphical console differs by vendor; until Lanvoy offers one, engineers use the vendor's own interface with the company's own credentials.

- Lanvoy opens serial-over-LAN with its own account, signed and encrypted like every IPMI session: on a machine's IPMI interface, or for a machine connected over Redfish at the same host, on the IPMI port the interface names, since most interfaces share their accounts between the two protocols. Redfish carries no console of its own; it says how the console is reached. The interface's own SSH console, which each vendor reaches with a command of its own, is not used.
- Each full read finds whether the console is offered: serial-over-LAN on over IPMI; over Redfish, a serial console reached over IPMI, with IPMI over the network on. A machine without it is not offered the console, and its page says why. Lanvoy never switches serial-over-LAN on; where the interface does not let Lanvoy's own account use it, Lanvoy lets it, and changes nothing else.
- Who may open a console, and what the history keeps of it, follows the terminal's rules in the [security concept](../concepts/security.md#terminal-sessions); it opens on any machine whose interface answers, an observed one too, and needs no account of the engineer's there.
- Serial-over-LAN carries one session at a time. A console someone holds is refused, with who holds it in Lanvoy, or that someone outside Lanvoy does; a holder that went away frees it within the minute an interface keeps an idle session. Lanvoy keeps the session alive while the console is open.

## Wipe

Wiping erases every disk of a machine through [Lanvoy's boot image](#lanvoys-boot-image): started as virtual media over Redfish, or from a USB stick waiting on the machine, which the wipe uses up. A machine that is on is shut down first, through its operating system where Lanvoy acts on it, and otherwise forced off. The medium the image started from is left alone.

- Each disk is erased with the strongest method it reports, as NIST SP 800-88 ranks them:
  - its own sanitize, with crypto erase where it offers one, otherwise block erase, on NVMe, SATA and SAS; on NVMe, only where the controller holds one namespace, since a sanitize erases them all;
  - for an NVMe disk without it, its format, with cryptographic erase where offered, otherwise user-data erase;
  - otherwise one overwrite with zeros, as for the volumes a hardware RAID controller shows in place of its disks.
- ATA's older Security Erase is not used: it needs a password set on the disk, and most firmware freezes it at start, which only a suspend or unplugging undoes.
- A disk that refuses its own erase is overwritten instead, and the report says so.
- Before the wipe, Lanvoy hashes samples of each disk: its first and last 16 MiB, and 1 MiB at each of 1,000 points between. A disk counts as wiped when its own command reported success, each sample reads zeros or other content than before, and no partition table or file system signature is left.
- The wipe runs in the boot image, every disk at once, so a dropped connection does not end it, nor does Lanvoy stopping; the step shows where each disk stands, and a retry follows a wipe still running. Each disk has as long as its size takes at 50 MB/s, plus an hour.
- The report lists each disk with its method and its check, and the machine is switched off.
- Lanvoy then forgets the machine's operating system, which no longer exists, and the plan takes its addresses back. The machine keeps its management interface, scopes and last inspection, which finds every disk empty, so it can be installed again at once; its page says when it was wiped, and by which change. It leaves the model once its asset is marked spare or retired, whichever of the wipe and the mark comes last, as [the model](../concepts/model.md#entering-and-leaving) says: Lanvoy stops reading its interface and forgets the interface's credentials, and its scopes go.
- Lanvoy's own account stays on the interface, since marking an asset takes no steps. Reset the interface when the hardware leaves the company.
- Wiping destroys all data and cannot be undone, so it always needs approval.

## What Lanvoy reads

- Power state.
- Health from the sensors: temperatures, fans, power supplies, memory errors, disk state.
- The hardware: processors, memory, disks, network cards, from Redfish; IPMI has no standard command for them. It becomes the live part of the machine's asset.
- Firmware versions, from Redfish; IPMI reports only the management interface's own.
- The hardware identity: system UUID and serial number; over IPMI, the system GUID and the serial number in the FRU data.

Each round of reads, every 30 seconds, takes the power state and the whole system's health, which costs a request or two over Redfish. The full read, of everything else, comes every hour, after each change of Lanvoy's, and when the system's health changes: it takes dozens of requests, and some interfaces slow down or fail under frequent polling, while the interface is the one way in when the system is down.

IPMI keeps no health of the whole system, so each round over IPMI reads every sensor, a request each, as monitoring tools commonly do, and a change of health needs no full read. A threshold sensor warns past a non-critical threshold and is critical past a critical or non-recoverable one; a discrete sensor is critical when a part failed, lost its input, met an uncorrectable error or tripped on heat, and warns when a failure is predicted or an error was corrected. A sensor that gives no reading, as many do not while the power is off, is left out.

- Anything not healthy is flagged, in one flag per machine that lists each part: for attention when they warn, to act on when one is critical. A system that reports trouble in no part Lanvoy reads is flagged as a whole.
- The power switched outside Lanvoy enters the history as an outside change, and so do processors, memory, disks and network cards added or removed, and firmware versions changed, from one full read to the next.
- An interface that misses 3 reads in a row is unreachable, and the history records it lost and regained. Another system answering at its address is a failed read.

## What it needs

- The management interface's address, and an account on it that Lanvoy uses once to create its own; the given credentials are then forgotten.
- For installing over Redfish: virtual media, and a path from the management interface to the Lanvoy machine to fetch the copy over HTTPS, from its own address, with Lanvoy's certificate trusted or unchecked.
- For installing from a USB stick: someone on site once, a flash drive of 8 GB or more, and an HTTPS path from the machine to Lanvoy. Its firmware must honor `BootNext` set from an operating system, which fwupd relies on too, and resolve a boot entry that names a file alone, as UEFI 2.6 requires. The stick carries its address, so it needs no DHCP.
- For the console: serial-over-LAN switched on, and on an interface connected over Redfish, IPMI over the network as well, which some vendors ship switched off. Systems Lanvoy installs send their console to it.

## Failures

- A management interface that cannot be reached, that shows another certificate than the one Lanvoy trusts, or whose replies fail the session's integrity check: actions through it do not start.
- Virtual media missing or unlicensed: installing over Redfish is not offered, and the USB stick is.
- An answer the installer cannot take is refused by the preview, which names what is missing, before anyone approves erasing a disk: Proxmox in a subnet without a DNS domain or server, or a disk's name, a serial number or a proxy address holding characters the answer cannot carry.
- An installation whose system does not answer within 60 minutes, or that Lanvoy cannot sign in to: the step fails, with the console's last 200 lines in the report where the console is offered. The media is ejected, the copy deleted and the address given back to the plan; the machine stays on, so its console shows where it stopped. Retrying starts the installation again on the same disk, which then needs approval.
- A management interface that asks for the copy from another address than its own is refused, and the report names the address seen. One that refuses Lanvoy's certificate fails the step with its own message.
- A USB stick used already, or past its time, is refused, as [USB sticks](#usb-sticks) says. A stick too small for the installer is refused by the preview, which names the size needed. Firmware that ignores `BootNext` never starts the installer, and the step fails after 60 minutes. An installation that fails once Lanvoy has written over the stick cannot be retried from it, since the installer now fills it: the engineer makes another, and the next attempt needs approval. One that fails before leaves the stick waiting, and a retry goes over it.
- A disk that refuses its own erase is overwritten instead, and the report says so. A disk that fails during a wipe, that runs past its time, or whose samples still hold what they held stops the change, once every other disk has ended: the report names it as not wiped, and Lanvoy forgets nothing.
