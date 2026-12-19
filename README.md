<p align="center">
  <img src="assets/logo.svg" width="112" alt="Lanvoy logo">
</p>

<h1 align="center">Lanvoy™</h1>

<p align="center"><b>The envoy between your servers, clusters and networks.</b></p>

<p align="center">One interface that shows your on-premises infrastructure, operates it safely,<br>and keeps its documentation current.</p>

<p align="center">
  <a href="#why-lanvoy">Why Lanvoy</a> ·
  <a href="#features">Features</a> ·
  <a href="#how-it-works">How it works</a> ·
  <a href="#status">Status</a> ·
  <a href="#requirements">Requirements</a>
</p>

---

## Why Lanvoy

Infrastructure teams run their servers from many consoles: the hardware's own interface, Proxmox VE, Kubernetes, SSH sessions, a spreadsheet for the inventory, a wiki that falls behind. Lanvoy brings them into one place, and does the routine work between them.

<table>
<tr>
<td width="50%" valign="top">
<h3>See every layer</h3>
Bare metal, operating systems, virtual machines, containers and services in one live model, from a server's sensors to the workloads it carries. Lanvoy notices what changed outside it, and says so.
</td>
<td width="50%" valign="top">
<h3>Change with confidence</h3>
Every change shows its effects before it runs, waits for an admin's approval when it is risky, is checked step by step, and stops cleanly on failure. The history keeps who did what, and why.
</td>
</tr>
<tr>
<td valign="top">
<h3>Documentation that stays current</h3>
Pages and diagrams are generated from the live model, so they never fall behind. Engineers add their notes; Lanvoy exports everything as HTML or Markdown, every day.
</td>
<td valign="top">
<h3>Secure by design</h3>
It runs on a machine you own, with no agent on your servers. Its secrets are encrypted with a key sealed to its TPM, its updates are signed, and its backups are encrypted with a recovery key you keep offline.
</td>
</tr>
</table>

## Features

<table>
<tr><td width="56" align="center"><img src="assets/icons/changes.svg" width="40" alt=""></td>
<td><b>Safe changes</b><br>Effects previewed · each step checked · clean stop on failure · report of what was done</td></tr>
<tr><td align="center"><img src="assets/icons/dashboard.svg" width="40" alt=""></td>
<td><b>Dashboard</b><br>Live state of every layer · health · usage · capacity · flags · outside changes detected · full history</td></tr>
<tr><td align="center"><img src="assets/icons/access.svg" width="40" alt=""></td>
<td><b>Access</b><br>Admins and engineers · scoped access · admin approval for risky actions · API</td></tr>
<tr><td align="center"><img src="assets/icons/catalog.svg" width="40" alt=""></td>
<td><b>Catalog</b><br>What can be installed · supported versions · official sources only</td></tr>
<tr><td align="center"><img src="assets/icons/bare-metal.svg" width="40" alt=""></td>
<td><b>Bare metal</b><br>Install over Redfish or USB stick · power · console · hardware health · firmware versions · wipe</td></tr>
<tr><td align="center"><img src="assets/icons/operating-systems.svg" width="40" alt=""></td>
<td><b>Operating systems</b><br>Debian · Ubuntu LTS · configuration · updates · users · SSH keys · terminal in the browser</td></tr>
<tr><td align="center"><img src="assets/icons/virtual-machines.svg" width="40" alt=""></td>
<td><b>Virtual machines</b><br>Proxmox VE clusters · LXC containers · clones · snapshots · migration · high availability</td></tr>
<tr><td align="center"><img src="assets/icons/containers.svg" width="40" alt=""></td>
<td><b>Containers</b><br>Kubernetes clusters · upgrades · nodes added or removed · Docker containers · Compose stacks</td></tr>
<tr><td align="center"><img src="assets/icons/services.svg" width="40" alt=""></td>
<td><b>Services</b><br>Workloads traced to their hardware · scaling · restarts · logs · system services</td></tr>
<tr><td align="center"><img src="assets/icons/network.svg" width="40" alt=""></td>
<td><b>Network</b><br>Address plan · VLANs · subnets · unknown addresses flagged · bridges · bonds</td></tr>
<tr><td align="center"><img src="assets/icons/storage.svg" width="40" alt=""></td>
<td><b>Storage and backups</b><br>Local disks · ZFS · NFS · Ceph · scheduled backups · restores · retention · Proxmox Backup Server</td></tr>
<tr><td align="center"><img src="assets/icons/inventory.svg" width="40" alt=""></td>
<td><b>Inventory</b><br>Company assets · hardware read from servers · purchases · warranties · locations · owners</td></tr>
<tr><td align="center"><img src="assets/icons/documentation.svg" width="40" alt=""></td>
<td><b>Documentation</b><br>Generated from the live model · diagrams · engineers' notes · always current · export</td></tr>
</table>

The first version operates bare metal, operating systems, virtual machines, the network, storage and backups. Containers and services are observed and restarted; operating them fully comes next.

## How it works

1. **Install the Lanvoy machine.** From the installer, written onto a USB stick with an image writer such as `dd` or balenaEtcher, onto a small server, or as one image into a virtual machine: Debian with Lanvoy inside, set up at its console in minutes.
2. **Connect what you run.** Lanvoy reaches your servers over SSH, Redfish and IPMI, and your clusters through the APIs of Proxmox VE and Kubernetes. Nothing is installed on them.
3. **Operate and document.** Install systems on bare metal, create virtual machines, update packages, manage access and backups, then read the documentation, all from the browser.

## Status

The first version is built and tested end to end, in a lab of virtual servers, Proxmox VE clusters, Kubernetes, and bare metal reached over Redfish and IPMI. Its release is in preparation: the public package repository and the release images. The [First version milestone](https://github.com/Alexandru-Arhip/lanvoy/milestone/1) tracks what remains.

## Requirements

Lanvoy runs on a dedicated machine on the company network, outside the infrastructure it manages, with a TPM 2.0, a fixed address and outbound internet access.

| Tier       | Processor | Memory | Disk        |
| ---------- | --------- | ------ | ----------- |
| Production | 4 cores   | 8 GB   | 128 GB, SSD |
| Evaluation | 2 cores   | 4 GB   | 32 GB       |

A virtual machine with a virtual TPM is enough for evaluation. Details are in the [requirements](design/architecture.md#requirements).

## Architecture

| Component      | Choice                                                           |
| -------------- | ---------------------------------------------------------------- |
| Lanvoy machine | Debian stable image, one per company                             |
| Core           | Go: the model, the step engine and the connectors in one service |
| Record         | PostgreSQL                                                       |
| Connectors     | Agentless: Redfish, IPMI, SSH and the platforms' APIs            |
| Interface      | TypeScript and React                                             |
| API            | REST, described in OpenAPI; WebSockets                           |
| Sign-in        | Local accounts with a required second factor                     |
| Secrets        | Encrypted, with the key sealed to the TPM                        |
| Updates        | Signed packages from Lanvoy's own repository                     |
| Backups        | Daily, encrypted with a recovery key kept offline                |

Reasons and details: [design/architecture.md](design/architecture.md).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

Lanvoy is free software, licensed under the [GNU Affero General Public License, version 3 only](LICENSE) (`AGPL-3.0-only`). Anyone may use, study, change and share it. Whoever shares it, or offers a changed version to others over a network, passes it on under the same license, with its source.

Copyright © 2026 Alexandru Arhip.

Lanvoy™ and its logo are trademarks of Alexandru Arhip, which the license does not cover.
