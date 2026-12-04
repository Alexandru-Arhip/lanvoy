-- Members in maintenance, as design/features/virtual-machines.md describes:
-- when a member went into maintenance and the change that put it there, and
-- what that maintenance did with each guest, which returning reads.

ALTER TABLE live.machines
    ADD COLUMN maintenance_since  timestamptz,
    ADD COLUMN maintenance_change bigint REFERENCES history.changes;

-- Each guest a member's maintenance dealt with: moved to another member,
-- shut down on it, or left on it, stopped already.
CREATE TABLE live.maintenance_guests (
    member_id  bigint NOT NULL REFERENCES live.machines,
    machine_id bigint NOT NULL REFERENCES live.machines,
    moved_to   text,
    shut_down  boolean NOT NULL DEFAULT false,
    PRIMARY KEY (member_id, machine_id),
    CONSTRAINT moved_or_shut_down CHECK (moved_to IS NULL OR NOT shut_down)
);
CREATE INDEX ON live.maintenance_guests (machine_id);
