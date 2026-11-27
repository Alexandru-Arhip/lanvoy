-- The settings Lanvoy reads from each machine beyond its facts, as
-- design/features/operating-systems.md lists them: the time servers and the
-- console. NULL until read.
ALTER TABLE live.machines ADD COLUMN settings jsonb;
