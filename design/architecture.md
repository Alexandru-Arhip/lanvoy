# Architecture

How Lanvoy is built. Each choice comes with its reason and the main alternative rejected. The README summarizes these choices; where the two differ, this document is right.

## Components

| Component      | Choice                                                                               | Why                                                                                                                    | Rather than                                                                                                      |
| -------------- | ------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------- |
| Lanvoy machine | A Debian stable image, with Lanvoy as a system service; one per company              | Long support and predictable releases; the company installs one image, and the system and Lanvoy are updated together  | A package for any Linux the company picks, which multiplies what must be supported and secured                   |
| Core           | Go: one service holding the model, the step engine and the connectors                | A single binary, strong support for many connections at once, and the libraries of the platforms Lanvoy manages        | Several services, which add ways to fail on a single machine; Rust or Python, with fewer of the libraries needed |
| Step engine    | Part of the core, with every step stored in the record                               | Locks, reservations and interruptions stay consistent in one process and one database                                  | An external workflow engine, another service to run, secure and back up                                          |
| Record         | PostgreSQL, on the Lanvoy machine                                                    | Transactions for locks and reservations, history that the database itself keeps from being edited, mature backup tools | SQLite, weaker when observation and changes write at once; an external database, another machine to secure       |
| Interface      | TypeScript and React, served by the core                                             | The richest tools for an interface that updates live; nothing extra to install                                         | Pages rendered on the server, which cannot keep live state and terminals responsive                              |
| API            | REST, described in OpenAPI; WebSockets for live state and terminals                  | What scripts and tools expect, with documentation and clients generated from one description                           | GraphQL, harder to limit by scope and to document for scripts                                                    |
| Sign-in        | Local accounts with a required second factor: a security key or an authenticator app | No dependency on a directory for the first version                                                                     | Passwords alone                                                                                                  |
| Secrets        | Encrypted in the database, with the key sealed to the TPM                            | A copied disk reveals nothing                                                                                          | An external secret store, another service to protect                                                             |
| Certificates   | The company's own, or one Lanvoy generates at setup                                  | Works with or without a company certificate authority                                                                  | Plain HTTP, never acceptable for a tool holding these keys                                                       |

## Connectors

A connector reaches one platform or interface. Every connector provides the same five things, and nothing more:

1. **Identity:** what it reaches, identified by the model's rules.
2. **Observation:** live state, through events or regular reads, and the moment its source cannot be reached.
3. **Relations:** the **runs on** and **uses** links it knows.
4. **Steps:** each checking the state before acting and the result after.
5. **Effects:** for each step, what stops, what data is destroyed, and whether it can be undone.

Previews, risk, approvals, locks, reservations and history belong to the core alone. Adding a platform adds a connector and changes none of them.

Connectors are built into Lanvoy, not loaded as plugins: outside code would run next to the keys to the infrastructure, and every plugin would be one more version to keep compatible.

The connectors: Redfish and IPMI for management interfaces; SSH for operating systems and the containers they run; the APIs of Proxmox VE, Proxmox Backup Server and Kubernetes.

## Observation

- Fast-changing state, such as power, running guests and workloads, is followed through events wherever the platform offers them, and otherwise read every 30 seconds.
- Slow facts, such as hardware and firmware versions, are read every hour, and right after a change that touches them.
- A source counts as unreachable after 3 missed reads in a row, about 90 seconds.

## Sessions

A session ends after 30 minutes without activity, and after 12 hours in any case.

## Data

- The record lives in PostgreSQL on the Lanvoy machine: live state, entered facts, history, the steps of every change, and accounts.
- History tables accept only new rows; the core's own database account cannot edit or delete them.
- History refers to people by an internal identifier, with their names kept apart, including the user names platforms report for outside changes. That is how a name can be replaced where the law requires it without editing a single history row.
- Secrets are encrypted with a data key. The data key is sealed to the TPM, and a copy is encrypted with the recovery key.
- Data leaves the Lanvoy machine only as backups, documentation exports and flag emails, each to a destination the company chooses.

## Updates and backups

- Updates come from Lanvoy's own package repository, signed, for the system and Lanvoy together. The system refuses any package without a valid signature.
- The repository holds the newest version of each package alone, about 360 MB, so it does not grow with releases. GitHub Pages serves it at Lanvoy's own domain, which survives a move of the repository or of its host. A machine's check costs a few kilobytes; an update downloads Lanvoy's package, about 120 MB, with the boot image inside, and the system packages that changed.
- A release is built from a tag, then waits for the owner's approval before its key signs it, on a runner that builds nothing; the release key's primary half stays offline, and the release environment holds only a subkey that signs.
- Each day, a check compares the Debian packages Lanvoy builds in with Debian's newest and, when Debian changed any, proposes a pull request that moves to them; a fix of Lanvoy then carries them.
- Fixes, which keep Lanvoy's major and minor version and carry the system's security updates, install in the window the admins choose, skipping it while a change runs. Feature updates wait for an admin.
- Database migrations only move forward. A failed update is undone by returning to a snapshot of the whole machine, its boot partition included, taken just before it, not by reverse migrations, which could drop history. The backup taken before it remains for losing the machine itself.
- A backup holds the database and Lanvoy's settings, encrypted with the public half of the recovery key. The Lanvoy machine can write backups but cannot read them; only the recovery key, kept offline, can.
- Restoring onto a fresh Lanvoy machine uses the recovery key to read the backup and to seal the data key to the new machine's TPM.

## Installing

- In a virtual machine, the Lanvoy machine image is imported as it is: a release holds it as qcow2, compressed within the format, about 580 MB; `make image` also writes it raw, 2.2 GB.
- On hardware, Lanvoy's installer writes it onto a disk: an ISO made from Lanvoy's boot image, which starts as a CD or from a USB stick, with the image compressed beside its boot partition. The ISO goes onto a stick whole, with an image writer; a stick that holds it as a file, as Ventoy's do, is not read, and the installer says how to write the stick instead.
  - It checks the machine first. Without a TPM 2.0 it writes nothing; what falls short of production it says, and goes on, since an evaluation runs on less.
  - It lists the disks it can write onto, never its own medium, each with its size, model, kind, and whether it holds partitions.
  - The person types the name of the disk to erase; nothing is chosen for them, even when there is one disk.
  - It writes the image, reads it back against its SHA-256, and has the firmware start that disk first.
  - It ends with the firmware settings below, Secure Boot first when it finds it still on, then restarts once its medium is out.
  - When it stops on an error, the error stays on its console until Enter is pressed there; the installer then starts again.

## Requirements

The Lanvoy machine runs outside the infrastructure it manages, with one wired network interface, a fixed address, from a DHCP reservation or set at its console before setup, and outbound internet access to official sources.

| Tier       | For                                  | Processor       | Memory | Disk        |
| ---------- | ------------------------------------ | --------------- | ------ | ----------- |
| Evaluation | A virtual machine with a virtual TPM | 2 cores, x86-64 | 4 GB   | 32 GB       |
| Production | Dedicated hardware                   | 4 cores, x86-64 | 8 GB   | 128 GB, SSD |

- The processor is x86-64, since Lanvoy's packages are built for it alone.
- The production disk holds, with room to spare: the system with its update snapshots, a few GB; the catalog's images, about 15 GB when it keeps every kind of every release it offers, one of them twice while a newer point release replaces it; the history, which Lanvoy never deletes. A change adds about 16 kB of history, its steps and events included, so 100 changes a day come to about 0.6 GB a year; outside changes with the other entries add about as much again.
- Its firmware: UEFI; a TPM 2.0, turned on; Secure Boot off, until Lanvoy's releases boot through it; a firmware setup password; booting from the internal disk alone, every other medium turned off. The last two keep anyone at the console from booting another system to unseal the data key, as the [security concept](concepts/security.md) describes.

What Lanvoy checks itself:

- Without a TPM 2.0, it does not run.
- At setup, then at every boot, it measures its processors, memory and disk, an SSD or not, against the production tier. What falls short raises one attention flag naming it, such as "4 GB of memory; production needs 8 GB". An evaluation leaves it raised, or acknowledges it.
- The firmware settings it cannot read are listed at its console during setup.

The tiers are fixed minimums for the first version, from what the lab showed; how they grow with the infrastructure is measured once a larger one exists.
