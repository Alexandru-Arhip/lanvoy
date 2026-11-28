-- The catalog, as design/features/catalog.md describes.

-- The company's HTTPS proxy, through which Lanvoy downloads the catalog's
-- images; empty for none.
CREATE TABLE facts.catalog_proxy (
    only_one boolean PRIMARY KEY DEFAULT true CHECK (only_one),
    url      text NOT NULL DEFAULT ''
);
INSERT INTO facts.catalog_proxy DEFAULT VALUES;

-- A machine whose version an update of Lanvoy's drops from the catalog is
-- observed from then on, which its history shows beside it losing and
-- regaining reach.
ALTER TABLE history.machine_reachability DROP CONSTRAINT machine_reachability_event_check;
ALTER TABLE history.machine_reachability ADD CONSTRAINT machine_reachability_event_check
    CHECK (event IN ('lost', 'regained', 'observed'));
