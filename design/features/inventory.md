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

- An asset needs only a name and a kind. Its asset tag, the company's own label, and its serial number are each unique when given, ignoring case. Lanvoy neither generates tags nor prints them.
- A price is an amount with the code of its currency, such as EUR, and is never converted. Purchase and warranty dates are calendar dates.
- A warranty flag is for attention. It clears once the end date moves later, and a retired asset's warranty is never flagged.
- A machine's hardware comes from its management interface where it has one, or else from its own system, which gives the memory it holds online rather than each module.
- A machine's disks, with their serial numbers, appear in its hardware. A spare disk can be an asset of its own, and is not linked automatically once it is installed.
- Files such as invoices are not stored; their reference numbers are.
- There are no custom fields.

## Places

- Admins define where assets are: sites, buildings, rooms or anything else, nested at any depth. A rack is always the last level, and has a height in units, 42 unless given.
- An asset sits at any place. In a rack, its position is the lowest unit it takes and how many, which must fit inside and overlap no other asset's.
- A place that still holds others or assets cannot be deleted, and a rack keeps the units its assets take. Renaming or moving a place carries to everything within it.

## Keeping the inventory

- A machine is physical when it has a management interface, when its own system reports running on no hypervisor, or when Lanvoy's boot image read it, which starts on hardware alone. Virtual machines and containers never get an asset.
- A physical machine gets its asset as soon as Lanvoy knows it is physical, discovered, added or created: the asset entered with its serial number, if no machine has it yet, or else a new one, a server in use named after its host name, or its serial number while it has no system, with its maker, model and serial number filled in. The engineer adds the purchase, warranty, location and owner. A machine with a serial number another machine's asset holds, or a placeholder such as "To Be Filled By O.E.M.", gets an asset without one.
- Other assets are entered by hand or imported from a spreadsheet. An import is shown in full before anything is written: each row is shown as new, as an update or as a conflict, such as a serial number that already exists, and nothing is written until the engineer confirms.
- Any set of assets can be exported to a spreadsheet.
- Any engineer can edit assets, and every edit enters the history.
- An asset whose serial number matches a machine Lanvoy reads is linked to it, ignoring case and surrounding spaces. From then on, its maker, model and serial number are entered facts: where they differ from what Lanvoy reads, the asset is flagged as a disagreement, for attention, until they agree again.
- Assets are retired, not deleted. One entered by mistake can be deleted, and the history keeps that it existed. A physical machine's asset is never deleted.

## Actions

Inventory edits change entered facts, not the infrastructure, so they need no steps and have no effects to preview, except an import, which is shown in full before it is written.

- Add, edit or delete an asset.
- Change an asset's state: in use, spare, in repair or retired.
- Import a spreadsheet; export one.
- Admins define the places: add, rename, move or delete one.

## What Lanvoy reads

The hardware and the serial number of every physical machine, through the bare metal feature.

## What it needs

For an import, a spreadsheet in CSV with a header row naming the fields. Lanvoy offers an empty one to fill in.

## Failures

- A conflicting row in an import is not written until it is resolved.
- A physical machine whose identity changes, such as after a new motherboard, keeps its asset only if the engineer confirms it is the same machine, as the model concept says.
