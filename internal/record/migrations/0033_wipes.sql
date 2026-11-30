-- What a running step says of where it stands, as a long wipe does; it
-- goes when the run ends.
CREATE TABLE engine.step_progress (
    change_id bigint NOT NULL,
    position  integer NOT NULL,
    note      text NOT NULL,
    noted_at  timestamptz NOT NULL,
    PRIMARY KEY (change_id, position)
);

-- When a machine was wiped, and by which change; NULL for one never wiped.
ALTER TABLE live.machines
    ADD COLUMN wiped_at timestamptz,
    ADD COLUMN wiped_by bigint REFERENCES history.changes;

-- A wipe running in Lanvoy's boot image on a machine, so that a retry
-- reaches it: the address the image took, its host key and Lanvoy's key
-- into it, encrypted with the data key. It goes once the wipe ends.
CREATE TABLE live.wipes (
    machine_id bigint PRIMARY KEY REFERENCES live.machines ON DELETE CASCADE,
    change_id  bigint NOT NULL REFERENCES history.changes,
    address    inet NOT NULL,
    host_key   bytea NOT NULL,
    lanvoy_key bytea NOT NULL,
    began_at   timestamptz NOT NULL
);
