-- The packages installed by choice on each machine, with where each came
-- from, and the Proxmox repositories in use, as
-- design/features/operating-systems.md describes. NULL until read.
ALTER TABLE live.machines ADD COLUMN packages jsonb;
