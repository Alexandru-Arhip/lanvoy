# Inventory

Keeps a record of everything the company owns, with the live hardware of every physical machine.

## Scope

**First version:** assets, hardware read from machines, purchases, warranties, locations, owners.

**Later:** disks tracked as assets that move between machines, attached files, custom fields.

## Assets

Every physical machine has an asset; an asset can also exist without a machine, such as a switch, a spare disk or a laptop. An asset's hardware is live state, and the rest is entered.

| Part     | Holds                                                                                                              |
| -------- | ------------------------------------------------------------------------------------------------------------------ |
| Identity | Asset tag, name, kind (server, switch, disk, laptop, other), maker, model, serial number                           |
| State    | In use, spare, in repair or retired                                                                                |
| Location | A place from a tree the admins define, such as site, room and rack, with the rack position for rack-mounted assets |
| Owner    | The person or team responsible, as a name; owners need no Lanvoy account                                           |
| Purchase | Supplier, date, price, order or invoice reference                                                                  |
| Warranty | End date and provider; flagged 60 days before it ends, and once it has ended                                       |
| Hardware | For physical machines only: processors, memory, disks and network cards, read live                                 |
| Notes    | Free text                                                                                                          |

- A machine's disks, with their serial numbers, appear in its hardware. A spare disk can be an asset of its own, and is not linked automatically once it is installed.
- Files such as invoices are not stored; their reference numbers are.
- There are no custom fields.

## Keeping the inventory

- A physical machine creates its own asset when it enters Lanvoy, discovered, added or created, with its maker, model, serial number and hardware filled in. The engineer adds the purchase, warranty, location and owner.
- Other assets are entered by hand or imported from a spreadsheet. An import is shown in full before anything is written: each row is shown as new, as an update or as a conflict, such as a serial number that already exists, and nothing is written until the engineer confirms.
- Any set of assets can be exported to a spreadsheet.
- Any engineer can edit assets, and every edit enters the history.
- An asset whose serial number matches a machine Lanvoy reads is linked to it. If their details disagree, the asset is flagged as a disagreement.
- Assets are retired, not deleted. One entered by mistake can be deleted, and the history keeps that it existed.

## Actions

Inventory edits change entered facts, not the infrastructure, so they need no steps and have no effects to preview, except an import, which is shown in full before it is written.

- Add, edit or delete an asset.
- Change an asset's state: in use, spare, in repair or retired.
- Import a spreadsheet; export one.
- Admins define the locations.

## What Lanvoy reads

The hardware and the serial number of every physical machine, through the bare metal feature.

## What it needs

For an import, a spreadsheet in CSV with a header row naming the fields. Lanvoy offers an empty one to fill in.

## Failures

- A conflicting row in an import is not written until it is resolved.
- A physical machine whose identity changes, such as after a new motherboard, keeps its asset only if the engineer confirms it is the same machine, as the model concept says.
