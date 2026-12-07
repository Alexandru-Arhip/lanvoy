# Storage and backups

Creates and watches the storage of clusters, and backs up their guests with Proxmox Backup Server.

## Scope

**First version:** local disks and ZFS; NFS and Ceph observed; scheduled backups, restores and retention with Proxmox Backup Server.

**Later:** Ceph operations, LVM operations, off-site copies of backups, restoring single files.

## A cluster's storage

- Each storage a cluster defines shows what backs it, its state and space on each member that may use it, and the guests with a disk on it. Its page shows them; nothing is changed.
- A storage that an online member cannot use is flagged to act on now, naming the guests on that member.

## Local storage

- Every pool Lanvoy creates is ZFS. Members Lanvoy installs get ZFS on their system disk as well, mirrored when two disks are chosen.
- For pools that hold the disks of guests, Lanvoy suggests mirrors, which serve random access quickly and rebuild fast after a failure: a mirror for two or three disks, striped mirrors, in pairs, for an even number from four. For an odd number from five it suggests none, and says to leave one out or choose RAIDZ. RAIDZ, RAIDZ2 and RAIDZ3 stay available for backup and bulk storage. The reason is shown next to the suggestion.
- Every pool an engineer creates survives a failed disk: Lanvoy creates none of a single disk, and no dRAID; a member installed on one disk is the exception. Pools keep Proxmox VE's sector size and compression.
- A new pool takes empty disks, or disks holding data nothing uses, which Lanvoy wipes once the engineer approves their loss. Proxmox VE's API serves its wipe to root alone, so Lanvoy runs the same call through `pvesh` over SSH. A disk in use is not offered, and its member's form says why: mounted, or a pool's, LVM's, a device mapper's or Ceph's. Lanvoy reads the disks again just before creating, and a disk that changed since the preview fails the step.
- A pool joins the cluster as the storage of its name, for guests' disks and containers. A pool of the same name on another member joins that storage, so guests on it can move between those members. Creating a pool adds it, unless the engineer chooses otherwise; adding is an action of its own too, for a pool created without it or by hand. Lanvoy then waits up to a minute until the member can use it and the cluster lists its space, which guests are placed by.
- Replacing a disk swaps any disk of a pool, failed or still working, for one of the member's disks at least as large, offered as for a new pool. Lanvoy starts it over SSH, since Proxmox VE's API has no call for it, and waits as long as the rebuild advances. For the pool a member runs from, the new disk first takes a healthy disk's partitions and is made bootable with `proxmox-boot-tool`, as Proxmox VE's guide says. A replacement locks its pool alone, so the cluster's other changes go on during a rebuild.
- Destroying a pool is refused while any guest has a disk on it, templates and stopped guests included; volumes on it that no guest uses are listed among its effects. The pool a member runs from is never destroyed. The member leaves the pool's storage, or the storage goes when no other member uses it, and the pool's disks are wiped. Lanvoy checks for guests again just before.
- Lanvoy reads each pool's health, its disks with the errors each met, the result of its last integrity check and the space used, with every read of its cluster.
- A pool that is not healthy is flagged to act on now, naming its failing disks and the guests that use it; so is one that lost data it cannot repair. A healthy pool whose disks met errors, or whose last integrity check repaired data, is flagged for attention.
- Other local storage that already exists, such as LVM on adopted members, is observed and not operated: volume groups and thin pools show their size and use.

## Shared storage

- NFS and Ceph are observed: their health, their space and the guests that use them.
- Ceph's own health is flagged as Ceph reports it: an error to act on now, a warning for attention.

## Backups

- The backup server belongs on a physical machine of its own, outside the cluster it protects. Lanvoy installs it from the catalog through the bare metal feature, or adopts an existing one. A backup server running on the cluster it backs up, as a guest or a member, is allowed but flagged, since its backups would go down with the cluster; attaching it says so before approval.
- Connecting a backup server is an access change, offered on a machine Lanvoy manages that runs Proxmox Backup Server. Over SSH, Lanvoy creates its own account there, `lanvoy@pam`, with the Admin role and an API token, and trusts the server's certificate alone, by the SHA-256 fingerprint the preview shows.
- Lanvoy attaches the backup server to a cluster as a storage, named after the server. Each cluster gets a datastore of its own there, named after the cluster, in a ZFS dataset of its own mounted at `/mnt/datastore/` and its name, on a pool the engineer chooses: the one the server runs from by default. A server without a ZFS pool cannot be attached.
- The cluster backs up through an account of its own on the server, `lanvoy-` and the cluster's name, whose one API token may back up to the cluster's datastore and restore its own backups, and nothing else. A cluster taken over cannot delete or prune its backups, so retention runs on the backup server itself. Lanvoy does not keep that token's secret; the cluster does.
- Before the storage is added, every online member must reach the server, trust its certificate and sign in, through Proxmox VE's own check. That check names its token's secret in an address Proxmox VE logs, so it uses a token made for the check and removed after it. Proxmox Backup Server applies new permissions a moment late, so Lanvoy uses each token only once the datastore is listed to it, waiting up to 30 seconds. Once the storage is added, Lanvoy waits up to a minute until every online member can use it; a member offline then is checked by the cluster's reads when it returns.
- A backup job has a schedule, days of the week and one time of day in its members' time zone, every day at 01:00 unless the engineer chooses otherwise, and the guests it covers: all, those on one member, or chosen ones. A guest created on the cluster, or moved onto that member, joins the job.
- Retention belongs to each cluster's datastore, not to a job: the backup server prunes it daily, keeping so many daily, weekly and monthly backups of each guest. Lanvoy suggests 7, 4 and 6 when attaching, and changing them is a change. A prune job covers a whole datastore, and the cluster's token cannot prune, so jobs prune nothing.
- Setting up, changing or deleting a job is a change, previewed like any other. Lanvoy writes each job to the cluster as one of Proxmox VE's own backup jobs, which every member's scheduler runs for its own guests, encrypted, while they run; a run missed while a member was off runs once it is back. Backing up a job's guests at once is a change too. A backup alters nothing in the guest, so Lanvoy starts none on its own.
- Each backup's notes name its job, and Proxmox VE writes them into the first line of every backup task's log, which ties each run to its job. With every read of the cluster, Lanvoy reads its jobs back, flagging one changed or removed outside Lanvoy, and each member's backup tasks, with each guest's result from a finished one's log; runs that ended while Lanvoy was down are read when it returns. With every read of a backup server, it reads the backups each attached datastore holds, with their verification. Runs are kept a year.
- Jobs made outside Lanvoy show on the cluster's page and are not changed. A guest counts as covered only by Lanvoy's own jobs: one covered only by an outside job shows among the guests in no job, with that job named.
- Deleting a guest takes it out of the jobs that name it, as Proxmox VE does; a job that named it alone goes.
- The backup server rereads stored backups on a schedule to prove they can be restored. Lanvoy switches this on for every datastore it sets up, daily: each backup not verified yet, and each again 30 days after its last verification. It flags failures. Garbage collection runs daily as well.
- Restoring over a guest shuts it down, restores the backup under its own ID, starts it again if it ran, and brings its accounts in line with access as it stands, since the backup holds them as they were. It destroys the guest's state since the backup, so it needs approval.
- Restoring as a new guest works as a copy does: Proxmox VE restores the backup under a new ID, on the member and storage chosen, the original's by default, stopped, with new MAC addresses, and the guest takes a new name, address and host key. Only guests Lanvoy built are restored as new, those deleted since included, so Lanvoy records each backup's guest, with its name, kind and whether Lanvoy built it, when it first reads the backup. Accounts the backup holds of people without access to the cluster's guests now are locked.
- A backup server Lanvoy cannot reach starts no restore.

## Encryption

- Backups are encrypted before they leave the cluster, by default.
- Each cluster has a key of its own, which Lanvoy makes when it attaches a backup server: 32 random bytes, in Proxmox Backup Server's key file format, without a passphrase, since the cluster backs up unattended.
- Lanvoy keeps the key as a secret, recoverable through its own backups with the recovery key. It seals the key before the cluster gets it, so an attach that fails never leaves backups encrypted with a key Lanvoy lacks.
- When encryption is set up, Lanvoy shows the key once, as a printable copy the company keeps offline: its text and fingerprint, the cluster and the backup server, and a QR code of the key. The copy is offered to the person who attached the backup server, on the server's page, and opening it enters the history. No one sees it again. Until it is opened, the backup server is flagged for attention.

## Actions

| Action                        | Steps                                                                                                                                                                                                                                                        | Effects                                                                                |
| ----------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | -------------------------------------------------------------------------------------- |
| Create a pool                 | Wipe the chosen disks that hold data, create the pool on them, check its health, add it to the cluster unless the engineer chooses otherwise                                                                                                                 | Destroys the data on those disks unless they are empty                                 |
| Add a pool to the cluster     | Register it as storage, check it can be used                                                                                                                                                                                                                 | None                                                                                   |
| Replace a disk                | Wipe the new disk if it holds data, swap the chosen disk for it over SSH, wait as long as the rebuild advances, check the pool's health                                                                                                                      | The pool is slower during the rebuild; destroys the new disk's data unless it is empty |
| Destroy a pool                | Check no guest uses it, remove it from the cluster, destroy it, wipe its disks                                                                                                                                                                               | Destroys its data; refused while a guest uses it                                       |
| Connect a backup server       | Create Lanvoy's own account on it, with an API token, and trust its certificate                                                                                                                                                                              | None                                                                                   |
| Attach a backup server        | Create a datastore with verification and a prune job with the retention, make and seal the key, create the cluster's account, check every online member reaches the server, add it to the cluster as encrypted storage, check every online member can use it | None                                                                                   |
| Change the retention          | Change the backup server's prune job                                                                                                                                                                                                                         | Backups past the new retention go at its next run                                      |
| Set up or change a backup job | Write the job to the cluster: its schedule and the guests it covers                                                                                                                                                                                          | None                                                                                   |
| Delete a backup job           | Remove it from the cluster; its backups stay until the retention prunes them                                                                                                                                                                                 | None                                                                                   |
| Back up now                   | Back up a job's guests at once, on each member that holds some                                                                                                                                                                                               | None                                                                                   |
| Restore as a new guest        | Restore the backup under a new ID, give it a new name, address and host key, sign in to check                                                                                                                                                                | None                                                                                   |
| Restore over a guest          | Shut the guest down, restore the backup, start it, bring its accounts in line                                                                                                                                                                                | Destroys its current state; cannot be undone                                           |

## What Lanvoy reads

- Pools: health, disks, errors, the last integrity check, space, and the guests that use them.
- Storage: what backs each, its state and space on each member, and the guests that use it; LVM volume groups and thin pools; Ceph's health.
- Backup servers: datastores and their space, and the backups each attached datastore holds, with every verification. Datastores and their space are read with every observation, those Lanvoy did not create included, and flagged as they fill, at the thresholds the dashboard sets.
- Clusters' backups: their jobs, Lanvoy's and those made outside it, and each member's backup tasks, with each guest's result.
- A guest whose last backup is older than the longest gap between two runs of its job, plus 6 hours for queued and long backups, is flagged; a guest in two jobs is measured against the more frequent one, and a guest that just joined a job from when it joined. Guests in no job of Lanvoy's are shown.

## What it needs

- For a pool: disks that are empty, or whose loss the engineer approves. Replacing a disk, and wiping one that holds data, need Lanvoy's own account on the member, over SSH.
- For backups: Proxmox Backup Server in a version the catalog supports, with a ZFS pool for the datastores, reachable from every member of the cluster, with Lanvoy's own account on it.

## Failures

- A member whose storage cannot be read keeps what was last read of it, shown with when and why; its flags stay as they were.
- A rebuild that fails leaves the pool degraded and flagged, and the step fails; so does a rebuild that has not advanced for 30 minutes.
- A failed backup run is flagged on the guest and the job, until a later run backs the guest up. Lanvoy does not run it again on its own; the next scheduled run does.
- A backup that fails verification is flagged on its guest.
- A job is flagged as not run when its time comes while Lanvoy cannot reach its backup server, naming the server, or when no member has started it an hour after its time. The flag clears with the job's next run that backs up every guest it covers.
- A backup server that cannot be reached starts no restore. It keeps what was last read of it, shown with when and why.
- A backup server that shows another certificate counts as unreachable, and is flagged to act on now until an engineer connects it again.
- An attach that fails leaves what it made on the backup server; retrying it takes up where it stopped, with the key it made. A member that cannot reach the server stops it before the cluster's storage changes.
- A restore over a guest that fails halfway leaves the guest stopped, and the report says so. Retrying restores it again.
