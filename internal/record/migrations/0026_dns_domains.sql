-- A subnet's DNS domain, as design/features/network.md describes: an address
-- it assigns to a machine needs the machine's name in it, and back. Empty
-- leaves the subnet unchecked.
ALTER TABLE facts.subnets ADD COLUMN domain text NOT NULL DEFAULT '';
