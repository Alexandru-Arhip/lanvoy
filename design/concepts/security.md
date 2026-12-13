# Security

Lanvoy holds the keys to every machine, cluster and management interface it manages, so breaking into Lanvoy means breaking into the infrastructure. This concept states what Lanvoy protects and how.

## What Lanvoy protects

| Asset                              | Why it matters                                          |
| ---------------------------------- | ------------------------------------------------------- |
| Credentials to the infrastructure  | They open every target Lanvoy manages                   |
| Accounts                           | They decide who can change what                         |
| The record                         | Its history is only worth something while it stays true |
| The Lanvoy machine and its backups | They hold all of the above                              |

## Credentials to the infrastructure

- For its own steps, Lanvoy uses its own account on every target, never a person's or a shared root account. Its actions are identifiable on the target, and removing Lanvoy means removing one account per target. Installing and updating systems needs full administrator rights, so this account brings traceability, not less power.
- Its credentials are never shown to anyone, admins included, and never enter the history or an export. Every export of the documentation is checked against every secret Lanvoy keeps before it leaves, and refused if it holds one, as the [documentation feature](../features/documentation.md) describes.
- Lanvoy trusts the key each target shows when it is connected, and only that one: a machine's SSH host key, a management interface's or a backup server's certificate, by its fingerprint. A target that shows another is refused until an engineer connects it again, which is approved as access; a management interface or a backup server is also flagged, since someone may stand between it and Lanvoy. An IPMI interface shows no key: signing in proves that it knows Lanvoy's password, and Lanvoy takes only replies it signed and encrypted with that session's key.
- Engineers have accounts of their own on the machines their scopes cover, created and locked by Lanvoy, with SSH keys from their Lanvoy profile. Each person changes their own keys with a fresh code from their authenticator, so a stolen session alone plants no key. The terminal signs in with these accounts, and engineers can also use them to sign in directly, without Lanvoy; what they change then reaches the record as an outside change. Direct sign-in uses the keys in people's profiles, so engineers work without Lanvoy even while it is down. Certificates from Lanvoy's authority that expire within a day or a week were rejected for it: they would end a disabled person's access on machines Lanvoy cannot reach, but an outage of Lanvoy longer than a certificate's life would lock engineers out when they most need in, and renewing them would be a chore for every engineer.
- A cluster backs up through an account of its own on its backup server, whose one token may back up and restore the cluster's own backups, and nothing else: a cluster taken over cannot delete them. Each cluster's backups are encrypted with a key of its own, which Lanvoy keeps as a secret and shows once, as a printable copy.
- The company keeps its own emergency access to every target, outside Lanvoy, and Lanvoy never removes it.
- The company registers its emergency SSH public keys in Lanvoy once. Every machine Lanvoy installs or creates gets them in an emergency account, so the company keeps access to what Lanvoy builds as well.

## Reaching Lanvoy

- Only the web interface and the API listen, over HTTPS only. From outside the company network, Lanvoy is reached only through the VPN.
- Failed sign-ins are slowed down, then the account is locked for a while. Every lock enters the history.
- A session ends after a period of inactivity.
- The second factor is asked again at the moment of approving a change or changing access.

## Terminal sessions

The terminal and a machine's text console, in the browser, are the ways to change the infrastructure through Lanvoy without a preview or checks. Each opens as a session under these rules.

- A terminal or a console opens only on a machine that the engineer's scopes cover at the whole or guests level.
- On a cluster or machine where every change needs approval, opening one needs approval too: an approved grant opens one terminal, or one console, within 15 minutes; the grant says which.
- The terminal signs in through Lanvoy's own SSH certificate authority, whose key is encrypted with the data key. Each session gets a throwaway key and a certificate valid for a minute, naming the engineer and the session and allowing a terminal alone. The machines trust the authority only for the accounts Lanvoy keeps, each certificate only for its own account, so the machine's own logs show who signed in.
- The console reaches the machine through its management interface, with Lanvoy's own account there, so the interface's own log shows Lanvoy, and Lanvoy's history shows the engineer. It reaches the machine below its operating system: whoever opens it can restart the machine into its boot loader, past the accounts Lanvoy keeps.
- Disabling a person closes their open terminals and consoles at once; losing a scope closes theirs on that machine.
- The history keeps who opened a terminal or a console, on which machine, when and for how long. What is typed is not recorded.
- A change detected during a session, or right after it closes, is recorded as an outside change made during that engineer's session, since Lanvoy cannot prove the session made it.

## The Lanvoy machine

- The Lanvoy machine needs a TPM 2.0, built into its hardware or firmware, or virtual for evaluation. Lanvoy does not run without one.
- The key that encrypts Lanvoy's secrets is sealed to the machine's TPM alone, so a copied disk reveals nothing. Someone at the machine's console who boots another system could still unseal it, so the company sets a firmware setup password and turns off booting from other media, among the Lanvoy machine's requirements ([#9](https://github.com/Alexandru-Arhip/lanvoy/issues/9)).
- Binding the seal to the state the machine boots in comes once Lanvoy's releases ship unified kernels signed with Lanvoy's own key: Secure Boot and a boot policy Lanvoy signs then bind it together, and survive updates. Until then, any way to bind it risks an update locking the machine out until the recovery key is typed at its console, possibly during an outage. Binding to Secure Boot's state alone was rejected: the machine's image does not boot through Secure Boot, so it would protect nothing. Binding to the measured boot loader and kernel, each update allowed ahead with systemd's pcrlock, was rejected too: the tool is experimental, and an update it fails to predict locks the machine out.
- The machine's screen and its first serial port show Lanvoy's console in place of a login prompt. Setup happens there, after the machine's address is set by hand if the network has no DHCP; afterwards the console shows the address to open Lanvoy at, with its certificate's fingerprint, and offers recovery.
- The machine has no SSH server and no other login, and its firewall lets in only HTTPS.
- At setup, Lanvoy creates a recovery key and shows it once; the company keeps it offline. It decrypts the backups and the secrets on a fresh Lanvoy machine. Without it, a lost machine means lost secrets and history.
- Lanvoy serves the certificate setup made, until an admin replaces it with the company's own from the interface. Whoever holds the certificate's key can read every sign-in, so a replacement is an access change, approved with a fresh code, and can be undone. Lanvoy refuses a certificate whose key does not match, that is not valid now, or that does not name the address the admin opened Lanvoy at.
- The certificate's key is a secret like any other: it is kept in the record, encrypted with the data key.
- Act-now flags leave the machine by email only through the company's own mail server, set as an access change. Lanvoy checks the server's certificate, never sends a password over an unencrypted connection, and keeps that password encrypted with the data key.
- A fresh machine's console offers to restore a Lanvoy machine from a backup instead of setting up a new one. The recovery key is typed only there, at the machine itself, and the restored data key is sealed to the new machine's TPM.
- The recovery key is the private half of an [age](https://age-encryption.org) key pair, shown as one line of characters with a checksum that catches typos. The Lanvoy machine keeps only the public half, and a copy of the data key encrypted to it; the company can read a backup with the `age` tool, without Lanvoy.

## Updates and backups

- Lanvoy installs only packages signed by its own repository.
- Lanvoy checks its repository every 15 minutes. A repository that fails the signature check is refused, and a flag says so; nothing installs from it.
- Fixes, which carry the system's security updates, install automatically within the update window and never while a change runs. The window lasts two hours from an hour the admins choose, in UTC, on the days they choose; it opens daily at 03:00 until they set it, which is a plain change.
- Feature updates wait for an admin to apply them, and so do fixes published after one. An admin applies the newest version at once from the Updates page, a feature update or a fix, without approval. Every update enters the history, with who applied it.
- Before each update, Lanvoy backs up and takes a snapshot of the whole machine, its boot partition included. If the update fails, the machine boots back into the snapshot, and a flag says why. Lanvoy does not try that version again; the next one published replaces it.
- Backups run daily and before every update, encrypted with the recovery key, to a location the company chooses: S3-compatible storage, over HTTPS. Setting where they go is an access change, since it is where Lanvoy's data leaves the machine.
- The company decides how long backups are kept, with the storage's own rules. Lanvoy never deletes a backup, so its access key needs only to write and read, and whoever takes over the machine cannot erase them.
- Lanvoy raises a flag, to act on now, when no destination is set, when the last backup failed, or when none has succeeded in 26 hours.
- Each backup is checked against its checksum after it is written, without being decrypted; a backup that fails the check is flagged.

## Recovery

- A person who loses their second factor is reset by another admin, as an access change, and registers a new factor at their next sign-in.
- Each person can register two second factors, so losing one is not an emergency.
- When the only admin loses access, recovery happens at the Lanvoy machine's own console, with the recovery key. It enters the history and is shown to everyone at their next sign-in.
- A recovery either restores an admin's access, with a new password and second factor, for an admin who lost theirs; or creates a new admin, for when no admin is left, so the history never credits a successor's actions to the person who left.
- No one outside the company can get into an installation, Lanvoy's maker included.

## Personal data

The history names the person behind every change. Where the law requires a company to erase a person:

- an admin can replace that person's name throughout the history with a neutral label, such as "former engineer 7"; every entry stays, and only the name goes;
- their user name gives way to one made of their number;
- only a disabled account's name is replaced, and it is never enabled again;
- no link from the label back to the name is kept;
- the replacement is approved like an access change, and enters the history without the old name.

Lanvoy never does this on its own; whether a request must be honored is the company's decision.

So that a replacement reaches every place Lanvoy wrote the name:

- Lanvoy never writes a person's name into text it keeps. A change's steps and every other stored text name the person by number, and the name, or the label, is filled in when shown. Engineers' accounts on the machines carry only their user name in their comment. Free text people typed, such as a reason, a note or an acknowledgment, is theirs, and Lanvoy does not rewrite it.
- A change to someone's SSH keys names them by fingerprint, since a key's comment often carries the name. Replacing a name removes the person's keys from their profile and their accounts on the machines, then renames those accounts with their home folders: at once on every machine Lanvoy reaches, on any other as soon as it answers.
- Replacing a name also rewrites the table that holds it, so the old version leaves the database's files, and forces a checkpoint and a switch of the write-ahead log, so the old name leaves the log once it is recycled. It deletes the machine's update snapshots taken before it, takes a fresh backup, and, when the daily export is set, writes a fresh export and removes the earlier archives Lanvoy wrote there.
- What still holds the name is said plainly. Backups taken before the replacement keep it until the company's own retention removes them, since Lanvoy never deletes a backup; the replacement's preview and its history entry say so, naming the oldest backup Lanvoy wrote. Documentation people downloaded, emails already sent, and blocks the file system freed earlier are out of Lanvoy's reach.

Searching every stored text for the name and rewriting it at the replacement was rejected: it needs a second exception to a history no one edits, and would change any text where the same words mean something else, such as a machine named after a person. Letting Lanvoy delete the backups taken before a replacement was rejected too: its access key would then need to delete, so whoever takes over the machine could erase every backup.
