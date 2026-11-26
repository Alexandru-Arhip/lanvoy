-- The products a machine runs beyond its distribution, such as Proxmox VE
-- on Debian, as design/features/operating-systems.md describes: a list of
-- names and versions. NULL until Lanvoy reads them, so the first reading is
-- no outside change.
ALTER TABLE live.machines ADD COLUMN products jsonb;
