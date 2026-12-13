# Operating systems

Configures, updates and opens the operating systems of machines, and manages who can sign in to them.

## Scope

**First version:** Debian and Ubuntu LTS; configuration, updates, users, SSH keys, the terminal. It works the same on physical machines, virtual machines and system containers, and on Proxmox VE and Proxmox Backup Server machines, which run Debian underneath and take their packages from Proxmox's official repositories as well.

**Later:** other distributions, scheduled updates.

## Configuration

Configuration is a fixed list of named settings:

| Setting       | What Lanvoy manages                                                              |
| ------------- | -------------------------------------------------------------------------------- |
| Name          | The machine's host name                                                          |
| Time          | Time zone and time servers                                                       |
| DNS resolvers | Taken from the machine's subnet in the address plan                              |
| Network       | As the network feature describes                                                 |
| Packages      | Installing and removing them, from the distribution's official repositories only |
| Console       | Sending the console to serial, so the text console works                         |

Lanvoy does not edit arbitrary files, templates or scripts. Engineers who need them use the terminal, and the record catches what changes. The list grows one setting at a time, each by decision.

- **Name:** renaming keeps the new name resolving on the machine, and the name lasts across restarts: cloud-init leaves a name it did not set as it is. Proxmox VE and Proxmox Backup Server hosts are not renamed: their guests' configuration, certificates and cluster rely on the name.
- **Time servers:** the servers Lanvoy sets replace the distribution's, so the machine uses those alone, whether chrony or systemd-timesyncd keeps its time. Setting none gives the distribution's back. Time servers are set on the machines the engineer chooses.
- **DNS resolvers:** each machine the engineer chooses takes the DNS servers the address plan gives the subnet of the address Lanvoy reaches it on, or gets its own back; a machine outside the plan's subnets, or in one without DNS servers, is refused. Lanvoy writes them where the machine's own tool keeps them, for networks set up with netplan or ifupdown2:
  - On netplan, in Lanvoy's own file, on the interface holding that address, whose DHCP stops giving others; the network applies again, so the step runs under the 2-minute timer of network changes and reverts on its own if Lanvoy loses the machine. A machine whose DNS servers another's netplan file sets is refused, since a later file could only add to them.
  - On Proxmox, in the nameserver lines of `/etc/resolv.conf`, as Proxmox's own screen writes them; Lanvoy keeps the machine's own lines to give them back.
  - Each read takes the DNS servers the machine uses, and its page shows whether they are its subnet's. A change made by hand is an outside change.
- **Packages:** the official repositories are Debian's, Ubuntu's and Proxmox's own: a package counts as official when it comes from a source only the distribution's archive key can sign. Proxmox's enterprise and no-subscription repositories both count; Lanvoy uses whichever the machine has configured, and never adds, removes or switches them, since a subscription is the company's choice. The machine's page shows which one a Proxmox machine uses.
  - Lanvoy reads the packages installed by choice, and where each came from. A package installed or removed by hand is an outside change; versions change with updates.
  - Each preview fetches the package lists first and shows apt's own simulation: every package installed, upgraded or removed, and the services that stop or restart. A change that stops or restarts a service, or removes packages beyond the ones named, needs approval.
  - While any configured source fails, Lanvoy changes no packages on the machine, and a flag names the source and the fix; a Proxmox enterprise repository that refuses the machine needs a subscription key, or the no-subscription repository instead.
  - Removing keeps configuration files. Lanvoy removes only packages that came from an official repository, and never one whose removal would take away the SSH server or sudo, through which it reaches the machine.
  - Undoing an installation removes what it added and installs again what it replaced; undoing a removal installs the removed packages again, perhaps in a newer version.
- **Console:** sending the console to serial starts a login prompt there at once; kernel messages follow from the next restart, which the preview says. Lanvoy turns it on through GRUB on the machines the engineer chooses, and through the kernel command line too on those that boot through `proxmox-boot-tool`; turning it off removes only what Lanvoy added: a console the machine's own settings send to serial stays.

## Users and SSH keys

- Lanvoy creates an account for each engineer on every adopted or built machine their scopes cover at the whole or guests level, with administrator rights, and locks it when the scope goes. A machine adopted later gets the accounts as it is adopted.
- The account's SSH keys come from the engineer's Lanvoy profile, so engineers can also sign in directly, without Lanvoy, when they need to.
- Each person manages the SSH keys in their own profile, confirming each change with a fresh code from their authenticator. An admin can remove anyone's key, as an access change.
- Disabling a person in Lanvoy locks their accounts on every machine at once. Locking expires the account, which stops its SSH keys too, removes them along with its administrator rights, and ends its sessions; its files stay.
- An account's comment holds only its user name and Lanvoy's mark. Replacing a person's name, as [security](../concepts/security.md#personal-data) describes, renames their locked accounts and home folders after the person's number.
- A machine that does not answer when an account changes is brought in line when it answers again. Until then a flag says so, to act on now while it still lets a locked person sign in.
- Lanvoy never takes over a user it did not create: an existing user with a person's name stops the change that would create the account.
- Lanvoy's own account serves Lanvoy's steps only; no one's terminal uses it.
- Other local users, such as service accounts, are created, given new keys and removed through Lanvoy, each change on the machines the engineer chooses. Users that already exist on adopted machines are shown, not changed.
- A local user signs in with the SSH keys the engineer gives, never with a password, and gets no administrator rights: root belongs to people, whom disabling locks out. A service that needs root is set up from an engineer's terminal.
- Checking that a local user can sign in asks what sshd itself would: the account has not expired and has a login shell, its keys are in place with the ownership sshd requires, and sshd's configuration lets it in.
- A local user takes neither a person's user name nor Lanvoy's own, and a person takes no local user's name.

## Terminal

The terminal signs in as the engineer's own account on the machine, so the machine's own logs show who did what. It opens on adopted and built machines, once the engineer's account is in place there. Who may open one, how it signs in, and what is recorded, is in the [security concept](../concepts/security.md).

## Updates

- Lanvoy reads pending updates on every machine and marks the security ones: those from the distribution's security suite. Proxmox publishes no separate one, so its own updates are not marked. A machine with security updates waiting is flagged.
- Lanvoy works the pending updates out again whenever the machine's package lists or packages change, from the lists the machine fetches itself; it fetches them only when they are a day old. A machine needs a restart when it runs an older kernel than the newest installed, or when its system says so.
- Applying updates is a change on the machines the engineer chooses: security updates only, or all of them, from the official repositories alone. The change installs exactly the versions its preview showed, and keeps dependencies marked as such. Updates cannot be undone, so applying them needs approval.
- When an update needs a restart, the preview says so. Restarting is a separate step the engineer includes or leaves for later; with several machines, each restarts only once the one before answers again, and one that does not answer within ten minutes stops the change. Restarting is also an action of its own.
- Updating the members of a cluster one at a time is an action of the virtual machines feature.
- Lanvoy never updates a machine on its own, and leaves a machine's own automatic updates as they are. What a machine installs on its own is recorded as one outside change per read, and the machine's page says it updates itself. Lanvoy's own package changes wait for the package lock such updates hold.

## Actions

| Action                     | Steps                                                          | Effects                                                                       |
| -------------------------- | -------------------------------------------------------------- | ----------------------------------------------------------------------------- |
| Change a setting           | Write the setting, apply it, read it back                      | A new name changes the DNS records the machine needs, which the preview lists |
| Install a package          | Install it from the official repository, check it is installed | Services it replaces restart                                                  |
| Remove a package           | Check what depends on it, remove it, check it is gone          | Stops the services that need it                                               |
| Apply updates              | Install the chosen updates, check the new versions             | Services restart as their packages require; a needed restart is shown         |
| Restart                    | Restart cleanly, wait until the machine answers                | Stops what runs on it, briefly                                                |
| Create a local user        | Create the account and its keys, check it can sign in          | None                                                                          |
| Change a local user's keys | Replace its keys, check it can sign in                         | None                                                                          |
| Remove a local user        | Lock the account, then remove it and its files                 | Destroys the user's files; cannot be undone                                   |

## What Lanvoy reads

- The distribution, its version, the kernel and the time since the last start.
- Every setting in the list above.
- Installed packages and pending updates, with security updates marked, and whether a restart is needed.
- Local users and their SSH keys.
- Its system services, as the [services feature](services.md) describes.

## What it needs

- Debian, Ubuntu LTS, Proxmox VE or Proxmox Backup Server, in a version the catalog supports.
- Lanvoy's own account, with administrator rights: the machine is adopted or built.
- A path from the machine to the official repositories, directly or through the company's proxy or mirror.

## Failures

- A package outside the official repositories is not offered.
- An update that fails halfway stops the change, with the package manager's output in the report. Retrying repairs the package state before it continues.
- A machine that does not answer after a restart fails the step; the engineer reaches it through its console.
