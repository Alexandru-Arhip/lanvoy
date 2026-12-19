# Access

Who works in Lanvoy and what each person may change. How a change is approved is described in [changes](changes.md).

## People

Only the people who change the infrastructure use Lanvoy. People outside IT never use it; they use the services it runs. Each person has one of two roles:

- **Engineer:** changes the infrastructure within their scopes.
- **Admin:** does the same, approves changes within their scopes, and manages accounts.

## Scopes

A scope is a cluster or a machine, at one of three levels, read downward along **runs on**:

| Level     | Covers                                                                                 |
| --------- | -------------------------------------------------------------------------------------- |
| Whole     | The cluster or machine itself, and everything that runs on it                          |
| Guests    | The virtual machines and system containers on it, and their workloads; not its members |
| Workloads | Only the workloads on it                                                               |

- A person can hold several scopes.
- A member's own scope covers that member alone, whichever guests it hosts, so moving a guest never changes who may change it. Its cluster's scope, at the whole or guests level, or a scope on the guest itself, covers a guest. Previews still follow **runs on**: stopping a member shows the guests it hosts.
- Everyone sees everything; a scope limits only what a person can change.
- A Kubernetes cluster is a cluster here too: a scope on it at any level covers its workloads, restarting them and reading their pods' logs, and its whole level covers the cluster itself. It gives no account on any machine.
- Logs are the exception: reading a workload's logs needs a scope that covers it, at any level, because logs carry data, not only the shape of the infrastructure. Each reading enters the history.
- A change whose preview reaches outside the person's scopes needs approval from an admin whose scopes cover what is affected. When no active admin's scopes cover a machine, any admin approves changes reaching it, so that no machine becomes one no one can change.
- A cluster or machine can be marked so that every change reaching it needs approval, not only risky ones, whoever asks.
- Connecting a machine or a cluster gives the person who asked for it the whole scope on it. Every other scope is given or removed by an admin.
- A machine a USB stick brings into the model is in no one's scope until it is installed. Installing on it reaches outside every scope, so it needs an admin's approval, which also covers giving the person who asked the whole scope on it once it is built.
- Lanvoy's own settings, such as its backups, updates and certificate, the emergency keys and the people's accounts, are on no cluster or machine: only admins change them, whatever their scopes.

## Admins

Admins manage accounts and scopes for the whole company: they create and disable accounts, choose each person's role and give out scopes. Their approval of changes stays within their own scopes.

- An access change, such as making someone an admin, giving or removing a scope, marking a machine so every change needs approval, connecting a new machine or cluster, or removing a machine, needs another admin's approval, or the admin's own with a reason and their second factor, as for a risky change.
- The last admin cannot be disabled or made an engineer.
- The first admin is created when the Lanvoy machine is set up.
- A new person sets their own password and second factor from a setup code an admin gives them. The code works once, for 72 hours, and never enters the history; the account cannot sign in until it is set up.
- Every access change enters the history.
- Disabling a person locks their accounts at once on every machine Lanvoy reaches, and on any other as soon as Lanvoy reaches it; until then, the lock shows as owed. The company revokes the person's network access, such as their VPN, along with their Lanvoy account, so a machine Lanvoy cannot reach is closed to them from outside.
- Once a person is disabled, their name can be replaced with a neutral label through an access change that cannot be undone, which [security](security.md#personal-data) describes; the account is never enabled again.

## Sign-in

Every person signs in with a local account and a required second factor: a security key or an authenticator app. Signing in through a company directory is not decided yet ([#6](https://github.com/Alexandru-Arhip/lanvoy/issues/6)).

## API

The API can do everything the interface can, with the same previews, scopes and approvals.

- API access uses tokens tied to a person. A token acts as its owner, can be limited to fewer scopes than the owner holds, expires, and stops working when the account is disabled. Everything done through it is recorded under the owner's name.
- Approving is never done through the API, only by a person in the interface.
- Lanvoy includes no AI. An engineer may connect their own tools to the API, an AI assistant among them; Lanvoy neither supplies nor supports them, and the rules above apply to them as to any script.
