# Bare metal

Installs, powers, watches and wipes physical machines.

## Scope

**First version:**

- Installing an operating system over Redfish or from a USB stick.
- Power, console, hardware health, firmware versions, wipe.

**Later:** firmware updates.

## Connecting a management interface

- Connecting is an access change. Lanvoy signs in over Redfish once with the account the engineer gives, creates its own account there, `lanvoy`, with the Administrator role, and then forgets the given credentials. Installing and wiping need virtual media and boot settings, which lesser roles often may not change.
- Lanvoy's password on the interface is random: 20 characters, with capitals, small letters, digits and a punctuation mark, since IPMI allows 20 bytes and most interfaces share their accounts between the two protocols. It is encrypted like Lanvoy's SSH keys.
- On an interface that keeps accounts in fixed slots, Lanvoy fills an empty one; where an account named `lanvoy` exists, Lanvoy sets its password. An interface that refuses, for lack of a free slot or by its own rules, fails the connection with the reason it gives.
- Lanvoy trusts the one certificate the interface shows when it is connected, by its SHA-256 fingerprint, which the preview shows. An interface that later shows another counts as unreachable at once, and is flagged to act on, until an engineer connects it again, which is approved like the first time.
- The interface must manage a single system and report its system UUID. The interface and the operating system Lanvoy reaches over SSH are one machine when their hardware identity matches, as [the model](../concepts/model.md#identity) says.
- A machine known through its interface alone is observed: Lanvoy reads it and switches its power, and names it by the host name the interface reports, or else by its serial number.

## Installing

- **Over Redfish:** Lanvoy attaches an installation image it serves itself as virtual media and boots the machine from it. Some vendors sell virtual media as a license, so Lanvoy checks that the machine offers it before offering this way.
- **From a USB stick:** on a machine without usable virtual media, the engineer downloads a stick image from Lanvoy, valid for one installation and for a limited time, and boots the machine from it once. Lanvoy carries out the rest and identifies the machine by its hardware when the stick starts.
- **IPMI** serves power, the console and health only; it installs nothing.
- The stick image and the wipe image are Lanvoy's own, built from official sources and shipped in its signed packages.

## An installation

The engineer chooses:

- the operating system and its version, from the catalog;
- the disk to install on;
- the name;
- the address, offered by Lanvoy as the next free one in the chosen subnet of the address plan.

Lanvoy writes the unattended installation itself, with the address and the name, its own account and key, and the company's emergency keys. When the installation finishes, Lanvoy signs in over SSH with its own account to check it. The machine enters the model, identified by its hardware, and its asset is created or linked.

Installing erases the chosen disk, so it counts as destroying data and needs approval, unless Lanvoy can confirm the disk is empty. The USB stick can read the disk; Redfish usually cannot.

## Actions

| Action    | Steps                                                                                                     | Effects                                                                |
| --------- | --------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------- |
| Install   | Attach the image or start from the stick, write the unattended installation, boot, wait, sign in to check                                                                                     | On a disk that is not empty, destroys its data, which cannot be undone |
| Power on  | Power on through the management interface; wait until the operating system answers over SSH where Lanvoy reaches one, and otherwise until the interface reports the power on                | None; shutting down undoes it                                          |
| Shut down | Ask the operating system to shut down where Lanvoy acts on it, and otherwise press the power button through the management interface; confirm the power is off                              | Stops what runs on it                                                  |
| Force off | Cut the power through the management interface; never a shutdown that escalates on its own                                                                                                   | Stops what runs on it; unsaved data may be lost                        |
| Restart   | Restart cleanly through the operating system where Lanvoy acts on it, and otherwise through the management interface                                                                         | Stops what runs on it, briefly                                         |
| Wipe      | Boot the wipe image, erase every disk, report the method used per disk                                                                                                                         | Destroys all data; cannot be undone                                    |

- Lanvoy acts on an operating system that is adopted or built and answers over SSH, as [the model](../concepts/model.md#observed-adopted-and-built) says. Shutting down and restarting go through it there, since whether a system heeds the power button depends on its own settings, while SSH tells plainly whether it accepted.
- A machine may take 10 minutes to switch its power and come up, since a server's own checks at start can take several. A shutdown not finished by then fails: Lanvoy never forces the power off on its own.
- Without an operating system to ask, Lanvoy can confirm only that the interface took a restart and reports the power on.
- Each action works on any machine with a management interface that answers, an observed one included, and one change can take several machines, one step each.

## Console

The console in the first version is the text console, through serial-over-LAN, which both Redfish and IPMI offer. A graphical console differs by vendor; until Lanvoy offers one, engineers use the vendor's own interface with the company's own credentials.

## Wipe

- Lanvoy boots the machine into a wipe image it serves, over Redfish or from the stick.
- Each disk is erased with the strongest method it supports: its own secure erase where it has one, otherwise one full overwrite.
- The report lists the method used for each disk.
- Afterwards, the engineer marks the machine's asset as spare or retired.

## What Lanvoy reads

- Power state.
- Health from the sensors: temperatures, fans, power supplies, memory errors, disk state.
- The hardware: processors, memory, disks, network cards. It becomes the live part of the machine's asset.
- Firmware versions, from Redfish; IPMI often reports only the management interface's own.
- The hardware identity: system UUID and serial number.

Each round of reads, every 30 seconds, takes the power state and the whole system's health, which costs a request or two. The full read, of everything else, comes every hour, after each change of Lanvoy's, and when the system's health changes: it takes dozens of requests, and some interfaces slow down or fail under frequent polling, while the interface is the one way in when the system is down.

- Anything not healthy is flagged, in one flag per machine that lists each part: for attention when they warn, to act on when one is critical. A system that reports trouble in no part Lanvoy reads is flagged as a whole.
- The power switched outside Lanvoy enters the history as an outside change, and so do processors, memory, disks and network cards added or removed, and firmware versions changed, from one full read to the next.
- An interface that misses 3 reads in a row is unreachable, and the history records it lost and regained. Another system answering at its address is a failed read.

## What it needs

- The management interface's address, and an account on it that Lanvoy uses once to create its own; the given credentials are then forgotten.
- For installing over Redfish: virtual media, and a path from the management interface to the Lanvoy machine to fetch the image.
- For installing from a USB stick: someone at the machine once. The stick carries the address chosen for the installation, so it needs no DHCP.
- For the console: serial-over-LAN switched on. Systems Lanvoy installs send their console to it.

## Failures

- A management interface that cannot be reached, or that shows another certificate than the one Lanvoy trusts: actions through it do not start.
- Virtual media missing or unlicensed: installing over Redfish is not offered, and the USB stick is.
- An installation that does not finish in time, or a machine Lanvoy cannot sign in to afterwards: the step fails, with the console's last output in the report. Retrying starts the installation again on the same disk.
- A disk that refuses its secure erase is overwritten instead, and the report says so. A disk that fails during a wipe stops the change, and the report names it as not wiped.

