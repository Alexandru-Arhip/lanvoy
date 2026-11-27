-- What Lanvoy reads of each machine's network, as
-- design/features/network.md describes: its interfaces, IPv4 addresses,
-- routes and neighbors, and the tool that sets it up. NULL until read.
ALTER TABLE live.machines ADD COLUMN network jsonb;
