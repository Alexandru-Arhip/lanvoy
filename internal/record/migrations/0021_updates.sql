-- What Lanvoy holds of each machine's updates, as
-- design/features/operating-systems.md describes: those pending, as last
-- worked out, whether a restart is needed, whether the machine updates
-- itself, and the newest upgrade of dpkg's log accounted for. NULL until
-- read.
ALTER TABLE live.machines ADD COLUMN updates jsonb;
