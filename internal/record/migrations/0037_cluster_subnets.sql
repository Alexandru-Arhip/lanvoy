-- Forming clusters, as design/features/virtual-machines.md describes: the
-- plan subnet a cluster Lanvoy formed carries its traffic on, which a member
-- added later takes an address in; NULL for one that shares the main
-- network, or that Lanvoy did not form.
ALTER TABLE live.clusters ADD COLUMN cluster_subnet bigint REFERENCES facts.subnets ON DELETE SET NULL;
