-- Observation, as design/architecture.md describes: every machine is read
-- every 30 seconds and counts as unreachable after 3 missed reads in a row.
-- Losing and regaining a machine enter the history, as
-- design/concepts/record.md asks.

ALTER TABLE live.machines
    ADD COLUMN reachable    boolean NOT NULL DEFAULT true,
    ADD COLUMN missed_reads integer NOT NULL DEFAULT 0 CHECK (missed_reads >= 0),
    -- Why the last read failed; empty after a read that worked.
    ADD COLUMN read_error   text NOT NULL DEFAULT '';

CREATE TABLE history.machine_reachability (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at timestamptz NOT NULL,
    machine_id  bigint NOT NULL REFERENCES live.machines,
    event       text NOT NULL CHECK (event IN ('lost', 'regained')),
    reason      text NOT NULL DEFAULT ''
);
CALL history.guard('history.machine_reachability');
