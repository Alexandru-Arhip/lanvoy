<p align="center">
  <img src="assets/logo.svg" width="112" alt="Lanvoy logo">
</p>

<h1 align="center">Lanvoy</h1>

<p align="center"><b><i>The envoy between your servers, clusters and networks.</i></b></p>

<p align="center"><i>License: to be decided</i></p>

## What is Lanvoy?

Lanvoy unites your whole infrastructure in **one interface that both shows and operates it**. From that complete picture, it **generates documentation that never falls behind**, and takes **the routine work between tools** off the engineer: nothing copied by hand, every change previewed, every step checked.

Made for on-premises infrastructure in all its layers: **bare metal, operating systems, virtual machines, containers, services**.

## Features

<table>
<tr><td width="56" align="center"><img src="assets/icons/changes.svg" width="40" alt=""></td>
<td><b>Safe changes</b><br>Effects previewed · each step checked · clean stop on failure · report of what was done</td></tr>
<tr><td align="center"><img src="assets/icons/overview.svg" width="40" alt=""></td>
<td><b>Overview</b><br>Live state of every layer · health · usage · capacity · alerts · outside changes detected · full history</td></tr>
<tr><td align="center"><img src="assets/icons/access.svg" width="40" alt=""></td>
<td><b>Access</b><br>Admins and engineers · scoped access · admin approval for risky actions · API</td></tr>
<tr><td align="center"><img src="assets/icons/catalog.svg" width="40" alt=""></td>
<td><b>Catalog</b><br>What can be installed · supported versions · official sources only</td></tr>
<tr><td align="center"><img src="assets/icons/bare-metal.svg" width="40" alt=""></td>
<td><b>Bare metal</b><br>Install over Redfish, IPMI or USB stick · power · console · hardware health · firmware versions · wipe</td></tr>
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

## Install

**Not available yet:** Lanvoy is in design.

It will need a **dedicated machine** on the company network, outside the infrastructure it manages, with a TPM 2.0, a fixed address and outbound internet access. A virtual machine with a virtual TPM is enough for evaluation.

## Documentation

*To be written.*

## Architecture

| Component      | Choice                                                                                                                   |
| -------------- | ------------------------------------------------------------------------------------------------------------------------ |
| Lanvoy machine | Debian stable image; Lanvoy runs as a system service. One per company                                                    |
| Updates        | Signed packages from Lanvoy's own repository, for the system and Lanvoy together; security updates install automatically |
| Core           | Go: one service holding the model, the step engine, the connectors                                                       |
| Step engine    | Part of the core; every step is stored, so a restart never loses where a change stopped                                  |
| Record         | PostgreSQL, on the Lanvoy machine                                                                                        |
| Connectors     | Agentless: Redfish, IPMI, SSH; the Proxmox VE, Proxmox Backup Server and Kubernetes APIs                                 |
| Interface      | TypeScript and React, served by the core                                                                                 |
| API            | REST, described in OpenAPI; WebSockets for live state and terminals                                                      |
| Sign-in        | Local accounts with a required second factor: security key or authenticator app                                          |
| Secrets        | Encrypted in the database, with the key sealed to the machine's TPM                                                      |
| Certificates   | The company's own, or one Lanvoy generates at setup                                                                      |
| Network        | No DHCP or DNS of its own; reached from outside only through the company's VPN                                           |
| Backups        | Daily, encrypted with a recovery key the company keeps offline, to a location it chooses; restored onto a fresh image    |

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

*To be decided.*
