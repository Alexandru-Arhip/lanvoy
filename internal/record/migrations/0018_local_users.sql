-- Local users Lanvoy created on machines, such as service accounts, as
-- design/features/operating-systems.md describes: one row per machine, with
-- the keys Lanvoy put there. Users that already existed are only read.
CREATE TABLE live.local_users (
    machine_id bigint NOT NULL REFERENCES live.machines,
    username   text NOT NULL,
    comment    text NOT NULL,
    keys       text[] NOT NULL,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (machine_id, username)
);
CREATE INDEX ON live.local_users (username);
