# Bare metal

Installs, powers, watches and wipes physical machines.

## Scope

**First version:**

- Installing an operating system over Redfish or from a USB stick.
- Power, console, hardware health, firmware versions, wipe.

**Later:** firmware updates.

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
| Install   | Attach the image or start from the stick, write the unattended installation, boot, wait, sign in to check | On a disk that is not empty, destroys its data, which cannot be undone |
| Power on  | Power on through the management interface, wait until the machine answers                                 | None                                                                   |
| Shut down | Ask the operating system to shut down, confirm the power is off                                           | Stops what runs on it                                                  |
| Force off | Cut the power through the management interface; never a shutdown that escalates on its own                | Stops what runs on it; unsaved data may be lost                        |
| Restart   | Restart cleanly through the operating system                                                              | Stops what runs on it, briefly                                         |
| Wipe      | Boot the wipe image, erase every disk, report the method used per disk                                    | Destroys all data; cannot be undone                                    |

## Console

The console in the first version is the text console, through serial-over-LAN, which both Redfish and IPMI offer. A graphical console differs by vendor; until Lanvoy offers one, engineers use the vendor's own interface with the company's own credentials.

## Wipe

- Lanvoy boots the machine into a wipe image it serves, over Redfish or from the stick.
- Each disk is erased with the strongest method it supports: its own secure erase where it has one, otherwise one full overwrite.
- The report lists the method used for each disk.
- Afterwards, the engineer marks the machine's asset as spare or retired.

## What Lanvoy reads

- Power state.
- Health from the sensors: temperatures, fans, power supplies, memory errors, disk state. Anything not healthy is flagged.
- The hardware: processors, memory, disks, network cards. It becomes the live part of the machine's asset.
- Firmware versions, from Redfish; IPMI often reports only the management interface's own.
- The hardware identity: system UUID and serial number.

## What it needs

- The management interface's address, and an account on it that Lanvoy uses once to create its own; the given credentials are then forgotten.
- For installing over Redfish: virtual media, and a path from the management interface to the Lanvoy machine to fetch the image.
- For installing from a USB stick: someone at the machine once. The stick carries the address chosen for the installation, so it needs no DHCP.
- For the console: serial-over-LAN switched on. Systems Lanvoy installs send their console to it.

## Failures

- A management interface that cannot be reached: actions on the machine do not start.
- Virtual media missing or unlicensed: installing over Redfish is not offered, and the USB stick is.
- An installation that does not finish in time, or a machine Lanvoy cannot sign in to afterwards: the step fails, with the console's last output in the report. Retrying starts the installation again on the same disk.
- A disk that refuses its secure erase is overwritten instead, and the report says so. A disk that fails during a wipe stops the change, and the report names it as not wiped.

