# Storage and backups

Creates and watches the storage of clusters, and backs up their guests with Proxmox Backup Server.

## Scope

**First version:** local disks and ZFS; NFS and Ceph observed; scheduled backups, restores and retention with Proxmox Backup Server.

**Later:** Ceph operations, LVM operations, off-site copies of backups, restoring single files.

## Local storage

- Every pool Lanvoy creates is ZFS. Members Lanvoy installs get ZFS on their system disk as well, mirrored when two disks are chosen.
- For pools that hold the disks of guests, Lanvoy suggests mirrors, which serve random access quickly and rebuild fast after a failure. RAIDZ stays available for backup and bulk storage. The reason is shown next to the suggestion.
- Lanvoy reads each pool's health, disk errors, the result of its last integrity check and the space used. A degraded pool is flagged, and its preview lists the guests that use it.
- Other local storage that already exists, such as LVM on adopted members, is observed and not operated.

## Shared storage

NFS and Ceph are observed: their health, their space and the guests that use them.

## Backups

- The backup server runs on its own physical machine, outside the cluster it protects. Lanvoy installs it from the catalog through the bare metal feature, or adopts an existing one. A backup server that is a guest of the cluster it backs up is flagged, since the backups would go down with the cluster.
- Lanvoy connects the backup server to a cluster as a storage.
- A backup job has a schedule, the guests it covers (all, chosen ones, or every guest on a member) and its retention: how many daily, weekly and monthly backups to keep. Lanvoy suggests 7, 4 and 6.
- Setting up a job is a change, previewed like any other. Its scheduled runs are the backup server's own work, and Lanvoy reads their results. A backup alters nothing in the guest, so this is not a change Lanvoy makes on its own.
- The backup server rereads stored backups on a schedule to prove they can be restored. Lanvoy switches this on for every datastore it sets up, and flags failures.
- A guest is restored as a new guest or over the existing one. Restoring over it destroys its current state, so it needs approval.

## Encryption

- Backups are encrypted before they leave the cluster, by default.
- Lanvoy keeps the key as a secret, recoverable through its own backups with the recovery key.
- When encryption is set up, Lanvoy shows the key once, as a printable copy the company keeps offline. No one sees it again.

## Actions

| Action                        | Steps                                                                                   | Effects                                                                                |
| ----------------------------- | --------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------- |
| Create a pool                 | Create it on the chosen disks, check its health                                         | Destroys the data on those disks unless they are empty                                 |
| Add a pool to the cluster     | Register it as storage, check it can be used                                            | None                                                                                   |
| Replace a disk                | Swap the failed disk for the new one, wait for the rebuild, check the pool's health     | The pool is slower during the rebuild; destroys the new disk's data unless it is empty |
| Destroy a pool                | Check no guest uses it, remove it from the cluster, destroy it                          | Destroys its data; refused while a guest uses it                                       |
| Connect a backup server       | Create a datastore with verification and encryption, add it to the cluster as a storage | None                                                                                   |
| Set up or change a backup job | Write the schedule, the guests and the retention                                        | None                                                                                   |
| Back up now                   | Run a job's backup at once                                                              | None                                                                                   |
| Restore as a new guest        | Restore the backup under a new name and address                                         | None                                                                                   |
| Restore over a guest          | Stop the guest, restore the backup, start it                                            | Destroys its current state; cannot be undone                                           |

## What Lanvoy reads

- Pools: health, disks, errors, the last integrity check, space, and the guests that use them.
- Shared storage: health, space, and the guests that use it.
- Backup servers: datastores, space, jobs, the result of every run and every verification, and the backups of each guest.
- A guest whose last successful backup is older than its job's schedule allows is flagged. Guests in no job are shown.

## What it needs

- For a pool: disks that are empty, or whose loss the engineer approves.
- For backups: Proxmox Backup Server in a version the catalog supports, on its own machine, reachable from every member of the cluster, with Lanvoy's own account on it.

## Failures

- A rebuild that fails leaves the pool degraded and flagged, and the step fails.
- A failed backup run is flagged on the guest and the job. Lanvoy does not run it again on its own; the next scheduled run does.
- A backup that fails verification is flagged.
- A backup server that cannot be reached starts no restore, and its jobs are flagged as not run.
- A restore over a guest that fails halfway leaves the guest stopped, and the report says so. Retrying restores it again.

