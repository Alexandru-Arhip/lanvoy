# Contributing to Lanvoy

## Development

Building Lanvoy needs Go 1.27.4 or later and Node.js 26, the version in `.nvmrc`. The tests also need Docker, which runs their PostgreSQL. The Makefile runs the common tasks:

| Command             | Purpose                                                                                                         |
| ------------------- | --------------------------------------------------------------------------------------------------------------- |
| `make fmt`          | Formats the Go code and the interface                                                                           |
| `make lint`         | Verifies formatting, lints, checks types and finds known vulnerabilities                                        |
| `make test`         | Runs the tests                                                                                                  |
| `make build`        | Builds the interface and `bin/lanvoy` with it built in                                                          |
| `make package`      | Builds a release of Lanvoy and its Debian package, in `bin/`                                                    |
| `make repository`   | Builds Lanvoy's package repository, in `bin/repository/`                                                        |
| `make image`        | Builds the Lanvoy machine image, in `bin/image/`                                                                |
| `make check`        | Does what GitHub Actions verifies on each pull request                                                          |
| `make generate`     | Generates the API's Go and TypeScript code from `api/openapi.yaml`                                              |
| `make serve`        | Runs Lanvoy on https://127.0.0.1:8443 with the development database                                             |
| `make web-dev`      | Runs the interface from source on https://localhost:5173, beside `make serve`                                   |
| `make db-up`        | Starts PostgreSQL for development and the tests, with its data in memory                                        |
| `make db-down`      | Stops PostgreSQL and discards its data                                                                          |
| `make create-admin` | Creates the first admin in the development database                                                             |
| `make lab-up`       | Creates the lab machines in libvirt and their management interfaces; the first run also builds the Proxmox disk |
| `make lab-down`     | Destroys the lab machines and their management interfaces; the verified image stays                             |
| `make lab-test`     | Proves the connectors and the package on the lab machines, which `lab-up` creates                               |
| `make lab-e2e`      | Walks the walking skeleton in a browser on the lab, with Playwright                                             |
| `make lab-image`    | Builds the image, boots it in the lab, and sets it up through its serial console                                |

golangci-lint and govulncheck are pinned in `tools/go.mod`, the interface's tools in `web/package-lock.json`.

Development builds and tests carry the `dev` tag and read their data key from a file: `make db-up` creates one in `.dev/`, outside git. Release builds, which only `make package` makes, take the key from the TPM through systemd, and cannot read a key file.

The command line takes its settings from the environment:

| Variable                            | Holds                                                |
| ----------------------------------- | ---------------------------------------------------- |
| `LANVOY_DATABASE_URL`               | The database URL of the core's own role, `lanvoy`    |
| `LANVOY_MIGRATION_DATABASE_URL`     | The database URL that migrations use, as a superuser |
| `LANVOY_DEV_KEY_FILE`               | The data key file of a development build             |
| `LANVOY_TLS_CERT`, `LANVOY_TLS_KEY` | A development build's certificate and its key        |
| `LANVOY_LISTEN`                     | The address it serves on; 127.0.0.1:8443 by default  |

The interface is built into the binary with the `webui` build tag, so `make build` and `make serve` build it first; a binary without it answers its pages with a note. `api/openapi.yaml` describes the API. The Go types and server, and the interface's types, are generated from it; edit the description, then run `make generate`. A development build makes a self-signed certificate in `.dev/tls/` the first time it serves, and serves it while the record holds none. The Lanvoy machine keeps its certificate in the record, its key encrypted with the data key: setup makes one, and an admin can replace it from the interface.

`packaging/` holds the Debian package: its control file, maintainer scripts, systemd service and default settings, which `make package` assembles around a release build with `dpkg-deb`. The package runs Lanvoy as the system user `lanvoy` on Debian's PostgreSQL, reached over its local socket without a password, and brings the record up to date at every upgrade. It installs only on a machine with a TPM 2.0 and seals a new data key to that TPM, bound to no boot state yet ([#64](https://github.com/Alexandru-Arhip/lanvoy/issues/64)); systemd unseals the key for the service alone. Its settings live in `/etc/lanvoy/lanvoy.env`, which the `lanvoy` command reads too.

Once installed, the machine's screen shows Lanvoy's console, `lanvoy console`, in place of the login prompt: setup there shows the recovery key once, makes the certificate and creates the first admin, and only then does Lanvoy's service start. Afterwards the console shows the address and the certificate's fingerprint, and recovers access with the recovery key. `make create-admin` creates a first admin without a recovery key, which only development builds can do.

The package's version, `0.1.0~dev.<commit time>.<commit>`, rises with every commit, so a newer build always upgrades an older one.

`repository/` builds Lanvoy's own package repository with [aptly](https://www.aptly.info): the packages in `repository/packages`, those Lanvoy's package depends on, and Debian's required ones, each with its dependencies, from one dated `snapshot.debian.org` mirror of Debian, its updates and its security fixes, checked against Debian's signatures, plus Lanvoy's package. `make repository` publishes it as a static tree whose index is signed with a development key that `make` makes once in `.dev/repository-gnupg/`, outside git; the release key and the public repository come with the first release ([#74](https://github.com/Alexandru-Arhip/lanvoy/issues/74)).

`image/` holds the Lanvoy machine image, described for [mkosi](https://github.com/systemd/mkosi). `make image` builds it in a pinned Debian 13 container (`image/Containerfile`) from the repository alone, and writes `lanvoy.raw`, to write onto a disk or import into a hypervisor, and `lanvoy.qcow2`. The image lists only Lanvoy's repository, at `REPOSITORY_URL` (the lab's, `http://192.168.150.1:8080/`, by default), and trusts only its key. Its root file system is Btrfs, laid out in `image/mkosi.repart/`, so updates can snapshot the whole machine. At first boot the image grows to fill its disk. At every boot, `lanvoy-prepare.service` checks for a TPM, seals the data key, creates the database and applies migrations, each only when needed; installing the package on a running machine runs the same unit. Before setup, the console reaches root through `lanvoy setup-helper`, which systemd starts through `/run/lanvoy/setup.sock`, a socket only the `lanvoy` user can reach: a restore hands it the downloaded backup and the recovery key, and an address set by hand goes through it to `/etc/systemd/network/10-lanvoy.network`, ahead of the image's DHCP file. It refuses both once the machine is set up. Updates go the same way, through `lanvoy update-helper` at `/run/lanvoy/update.sock`: it refreshes apt's lists, snapshots the root into `.lanvoy-snapshots/` at the file system's top level and copies the EFI system partition, which holds the kernel, into `.lanvoy-boot/`, upgrades, and checks that Lanvoy answers; when the upgrade fails, it returns the EFI system partition to its copy, makes the snapshot the default subvolume and reboots. It leaves how each update ended in `/var/lib/lanvoy/update-outcomes/`, or, across a reboot into the snapshot, at the top level, from where `lanvoy-prepare.service` moves it. apt's own timers stay off.

## Lab

The lab is a few machines in libvirt on the developer's own computer, made the same way every time: two Debian 13 machines and an Ubuntu 24.04 LTS one from the official cloud images, pinned by build and checksum, a Proxmox machine from a disk built once, and a blank one. Each but the blank one has a virtual TPM 2.0. It needs libvirt with KVM, membership in the `libvirt` group, `genisoimage`, `swtpm` with `swtpm-tools`, Docker and `openssl`; nothing runs with sudo.

`make lab-up` creates, and `make lab-down` removes:

- the network `lanvoy-lab`, 192.168.150.0/24 behind NAT, with `lab-1` at .11, `lab-2` at .12, `lab-pve` at .14, `lab-3` at .15 and `lab-metal` at .16;
- the machines `lanvoy-lab-1` and `lanvoy-lab-2`, from Debian's image, and `lanvoy-lab-3`, from Ubuntu's, each with 2 CPUs and a 20 GiB disk over its image, and 2 GiB of memory, 1 GiB for `lab-3`;
- the machine `lanvoy-lab-pve`, with 4 GiB of memory, over the Proxmox disk;
- the machine `lanvoy-lab-metal`, blank, as a new server arrives: 2 GiB of memory, an empty 20 GiB disk, UEFI firmware, which waits 15 seconds before it starts, and a serial port, which listens on TCP `127.0.0.1:9016`, left powered off;
- the Redfish interfaces of lab-metal and lab-1: [sushy-tools](https://opendev.org/openstack/sushy-tools), OpenStack's Redfish emulator, one container each, built from `lab/sushy/` and run as the developer, in the `libvirt` group, so it switches its one machine's power through libvirt's socket. Each serves HTTPS with a certificate of its own on the lab network's address, at port 80 followed by the last number of its machine's address: lab-metal's at `https://192.168.150.1:8016`, lab-1's at `https://192.168.150.1:8011`. Each has one account, `admin`, with the password kept in `.dev/lab_bmc_password`, 16 characters, which IPMI keeps whole, and lets a client create accounts, as a real interface does. The image is the Metal3 project's, pinned by digest, with sushy-tools from the commit that brought account management, which no release holds yet.
- lab-metal's IPMI interface: OpenIPMI's `ipmi_sim`, from Debian 13, in a container built from `lab/ipmi/` and tagged with a digest of its build files, run as the developer, in the `libvirt` group. It answers IPMI 2.0 with cipher suite 3, since it lacks 17, at UDP `192.168.150.1:6216`, with the same account, and switches lab-metal's power through `virsh`. It reports lab-metal's UUID, in IPMI's byte order, and its serial number, as sushy-tools does, and reads a processor temperature, a fan and a power supply every second from files in `.dev/ipmi/lab-metal/sensors`, which the lab test changes. Its serial-over-LAN carries lab-metal's serial port, which it attaches to within 10 seconds of lab-metal starting, hence the firmware's wait; it drops the first packet typed in each session. `lab/lab.sh interfaces` starts the management interfaces again.

Each machine starts as the image is, with nothing installed or upgraded, and a new system UUID each time it is created. Its `debian` user, with sudo and the lab's SSH key in `.dev/`, holds the credentials given to Lanvoy when it connects the machine. The storage pool `lanvoy-lab` keeps the verified images and the Proxmox disk between runs; `lab/network.xml` names the machines.

The Proxmox disk, `lanvoy-pve-base.qcow2`, holds Debian 13 with Proxmox VE 9 and Proxmox Backup Server 4, installed by `lab/proxmox.sh` as Proxmox's guide for installing on Debian describes, from Proxmox's no-subscription repositories and its key, checked against the checksum the guide publishes. Proxmox keeps no dated snapshots of its repositories, so the disk is built once, the first time `make lab-up` needs it, and every run starts from the same versions, listed in `.dev/pve-base-versions`. `make lab-pve-base` builds it again from today's packages, after `make lab-down`. Once lab-pve is up, `make lab-up` turns off its enterprise repositories, as an administrator without a subscription would, since they refuse it, and gives it the network Proxmox's installer leaves, as `lab/proxmox-network.sh` writes it: its card in the bridge `vmbr0`, which holds its address, all set up by ifupdown2, with cloud-init's netplan, systemd-networkd and systemd-resolved out of the way; lab-pve then starts again. lab-1, lab-3 and lab-pve also have two cards each on a second, isolated network, `lanvoy-lab-data` in `lab/network-data.xml`, without DHCP, NAT or an address of this computer's, for bonds, bridges and VLAN interfaces.

`make lab-image` creates a third machine, `lab-image`, from the image, with a virtual TPM and its serial port on `127.0.0.1:4555`, sets its address by hand to `192.168.150.20`, outside the lab's DHCP range, and sets it up through that port as a person would, since the image has no SSH. The certificate must name that address, and the machine must keep it across a restart. Its test also backs the machine up to [SeaweedFS](https://github.com/seaweedfs/seaweedfs), an S3-compatible server it runs in a container on the lab's network, at `https://192.168.150.1:8333`, opens the backup with the recovery key, then updates the machine from a repository it serves on `192.168.150.1:8080` and rebuilds with repacked packages: a fix installs within the window, a repository signed with another key is refused, and a fix whose Lanvoy fails is undone by booting the snapshot, and feature update 0.2.0 waits until the admin applies it. It then recreates the machine from the image with a new TPM and restores it from that backup at its serial console. MinIO publishes no container images any more. `make lab-test` runs the tests tagged `lab` against the real machines, through real SSH, one package at a time, since some stop a machine others use: the connector's on lab-1, lab-3 and lab-pve; people's accounts on the same three, where an engineer signs in directly with her key, and lab-1 is stopped to show a lock owed and caught up; the terminal on the same three, signed in through Lanvoy's certificate authority, which each machine's own sshd log names; local users on the same three, created with a key that signs in without administrator rights, given a new key, then removed with their files; the settings on the same three, where lab-1 and lab-3 are renamed and lab-3 restarted to keep its new name, renaming lab-pve is refused, the time servers are set and given back, and the console, taken off serial by hand, is sent back; packages on the same three, where nginx is installed, removed and given back, chrony replaces systemd-timesyncd on lab-1 and is undone, a package installed by hand is an outside change, a package from a repository of the lab's own is refused, and lab-pve's enterprise repository, turned on by hand, refuses every change until it is off again; updates on the same three, where the pending ones show with the security ones flagged, one installed by hand is an outside change, lab-1 and lab-3 get their security updates and restart, lab-3 into its new kernel, and lab-pve gets every update; networks on the same three, where the data cards show unconfigured, lab-pve's address on `vmbr0`, an address added by hand is an outside change, lab-1 reads lab-3 as the switch on its first data card through lldpd, speaking CDP since a Linux bridge does not forward LLDP, and an assignment to an interface lab-1 lacks is flagged; unknown addresses, where the lab's subnet is suggested from lab-1 and lab-3, lab-2's address is refused because lab-2 answers its probe, then flagged until the plan names it, a scan through lab-1 finds lab-pve, and a data subnet set by hand is dismissed; network changes on lab-1, lab-3 and lab-pve, where a bond whose primary card sits on the data network takes lab-1's address and cuts Lanvoy off, so lab-1 restores its settings on its own after 2 minutes, each machine gets a bond of its data cards, a bridge over it and a VLAN 20 interface with an address from the plan, over which lab-1 reaches lab-3, a guest's port on lab-1's bridge and a Proxmox guest naming lab-pve's bridge refuse their removal, and removing gives the cards back; DNS on the same three, where lab-1's records in the lab's domain check out against libvirt's DNS, an address of lab-1's in the domain `data.lab` is flagged until the test adds its record to the lab network, renaming lab-1 lists and flags the records its new name needs until it is renamed back, and each machine takes its subnet's DNS servers, then its own back; management interfaces, where lab-metal's Redfish interface is connected and read, Lanvoy powers it on and forces it off, and a start through libvirt is an outside change, while lab-1's joins the machine connected over SSH, which then shuts down, powers on and restarts through its operating system, and lab-metal's IPMI interface is connected with cipher suite 3 and read, its processor's temperature, put out of range, is flagged until it is back, and Lanvoy powers lab-metal on and forces it off over IPMI, and lab-metal's console, opened over IPMI, shows its firmware start the UEFI shell, whose `ver` answers, while a second console is refused; the catalog's, which needs no lab machine, where the current images of Debian 13, Ubuntu 24.04 LTS, Proxmox VE 9 and Proxmox Backup Server 4 download from their publishers and check against the keys Lanvoy ships, and an altered copy is refused, the images staying in `.dev/images` between runs, about 7.7 GB, so a later run checks their signatures again and downloads only a new point release; and the package's and the repository's on lab-2. The repository's serves it from this computer on the lab's network and installs Lanvoy from it alone, then finds apt refusing it unsigned, signed with another key, or with a package altered. The package's test installs it, sets it up at its console, replaces its certificate, signs in over HTTPS, restarts the machine, upgrades the package, boots the disk with a new TPM and then with none, and purges it. `make lab-e2e` builds Lanvoy with its interface, serves it with a fresh database on port 8444, and walks the walking skeleton's done condition in Chromium, where lab-metal is connected over IPMI, its console opened in a second tab shows it start and takes what is typed, then it is connected over Redfish in IPMI's place, then sets the update window from the Updates page; Playwright downloads Chromium once. CI has no KVM, so they run on the developer's computer; each pull request that changes the SSH connector or the package reports their result.

## Branches

`main` is the only long-lived branch. Every change is made on its own branch, named `<type>/<topic>`, for example `docs/readme`.

## Commits

Commits follow [Conventional Commits](https://www.conventionalcommits.org/):

```
docs: add the README
```

- **Types:** `feat`, `fix`, `docs`, `refactor`, `test`, `build`, `ci`, `chore`.
- **Subject:** imperative, at most 72 characters, no period.
- **Body**, when needed: why the change was made, not what changed, wrapped at 72 characters.

## Pull requests

- One topic per pull request, kept small.
- **Title:** the same format as a commit subject.
- **Description:** **What**, in one to three bullets, and **Why**, in one short paragraph. Changes to code add **How it was checked**.
- Pull requests are squash-merged, so each becomes one commit on `main`. The branch is deleted after merging.
- Every pull request is reviewed and merged by the maintainer.

## Authorship

Commits and pull requests are attributed to people only. No tool or assistant is named as an author or co-author.

## Language

Everything in this repository is written in American English. Product names keep their own spelling.
