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

- **Over Redfish:** Lanvoy attaches an installation image it serves itself as virtual media and boots the machine from it. Some vendors sell virtual media as a license, so Lanvoy checks that the machine offers it before offering this way.
- **From a USB stick:** on a machine without usable virtual media, the engineer downloads a copy of [Lanvoy's boot image](#lanvoys-boot-image) for the stick, valid for one installation and a limited time, and boots the machine from it once. Lanvoy carries out the rest and identifies the machine by its hardware when the stick starts.
- **IPMI** serves power, the console and health only; it installs nothing.

## Lanvoy's boot image

One image of Lanvoy's own serves the USB stick and the wipe, and also starts as virtual media.

- It is Debian 13, built from official sources at one dated snapshot of Debian's archive, the same bytes at every build, and shipped in Lanvoy's signed package.
- Debian's signed boot loader and kernel start it, so Secure Boot may stay on. The whole system runs from memory and writes nothing to the machine's disks. It needs UEFI.
- One file starts as a CD, the way virtual media shows it, and from a USB stick.
- Each copy carries the settings of one use: the machine's address, the gateway, Lanvoy's own address and key, and an SSH host key made for that copy alone.
- It needs no DHCP: it puts the address on the first network card with a link from which the gateway answers, or Lanvoy itself where both are on one subnet. Its screen and serial console show the address and that it waits for Lanvoy; it offers no login.
- Lanvoy tries to reach it over SSH every few seconds, trusts only the host key of that copy, and signs in as root with its own, the only one the image takes. A different host key at that address means another system answers, and Lanvoy stops.
- Through it Lanvoy reads the hardware identity, matched as [the model](../concepts/model.md#identity) says: system UUID, serial number, maker and product name. With it come each network card's MAC address, and each disk's name, model, serial number, size, kind (NVMe, SSD or HDD) and whether it is empty: with no partition table and no signature of a file system or other format. A disk the image cannot read is not empty. The medium the image started from is left out.

## An installation

The engineer chooses:

- the operating system and its version, from the catalog;
- the disk to install on;
- the name;
- the address, offered by Lanvoy as the next free one in the chosen subnet of the address plan.

Lanvoy writes the unattended installation itself, with the address and the name, its own account and key, and the company's emergency keys. When the installation finishes, Lanvoy signs in over SSH with its own account to check it. The machine enters the model, identified by its hardware, and its asset is created or linked.

Installing erases the chosen disk, so it counts as destroying data and needs approval, unless Lanvoy can confirm the disk is empty. The USB stick can read the disk; Redfish usually cannot.

## Actions

| Action    | Steps                                                                                                                                                                        | Effects                                                                |
| --------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------- |
| Install   | Attach the image or start from the stick, write the unattended installation, boot, wait, sign in to check                                                                    | On a disk that is not empty, destroys its data, which cannot be undone |
| Power on  | Power on through the management interface; wait until the operating system answers over SSH where Lanvoy reaches one, and otherwise until the interface reports the power on | None; shutting down undoes it                                          |
| Shut down | Ask the operating system to shut down where Lanvoy acts on it, and otherwise press the power button through the management interface; confirm the power is off               | Stops what runs on it                                                  |
| Force off | Cut the power through the management interface; never a shutdown that escalates on its own                                                                                   | Stops what runs on it; unsaved data may be lost                        |
| Restart   | Restart cleanly through the operating system where Lanvoy acts on it, and otherwise through the management interface                                                         | Stops what runs on it, briefly                                         |
| Wipe      | Boot Lanvoy's boot image, erase every disk, report the method used per disk                                                                                                  | Destroys all data; cannot be undone                                    |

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

- Lanvoy boots the machine into [its boot image](#lanvoys-boot-image), over Redfish or from the stick.
- Each disk is erased with the strongest method it supports: its own secure erase where it has one, otherwise one full overwrite.
- The report lists the method used for each disk.
- Afterwards, the engineer marks the machine's asset as spare or retired.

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
- For installing over Redfish: virtual media, and a path from the management interface to the Lanvoy machine to fetch the image.
- For installing from a USB stick: someone at the machine once. The stick carries the address chosen for the installation, so it needs no DHCP.
- For the console: serial-over-LAN switched on, and on an interface connected over Redfish, IPMI over the network as well, which some vendors ship switched off. Systems Lanvoy installs send their console to it.

## Failures

- A management interface that cannot be reached, that shows another certificate than the one Lanvoy trusts, or whose replies fail the session's integrity check: actions through it do not start.
- Virtual media missing or unlicensed: installing over Redfish is not offered, and the USB stick is.
- An installation that does not finish in time, or a machine Lanvoy cannot sign in to afterwards: the step fails, with the console's last output in the report. Retrying starts the installation again on the same disk.
- A disk that refuses its secure erase is overwritten instead, and the report says so. A disk that fails during a wipe stops the change, and the report names it as not wiped.
