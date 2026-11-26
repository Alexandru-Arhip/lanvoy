-- Scopes, as design/concepts/access.md describes: what each person may
-- change, a machine at one of three levels, read downward along runs on;
-- clusters arrive with step 7. Connecting a machine gives the person who
-- asked for it the whole scope on it.
CREATE TABLE accounts.scopes (
    person_id  bigint NOT NULL REFERENCES accounts.people,
    machine_id bigint NOT NULL REFERENCES live.machines,
    level      text NOT NULL CHECK (level IN ('whole', 'guests', 'workloads')),
    given_at   timestamptz NOT NULL,
    PRIMARY KEY (person_id, machine_id)
);
CREATE INDEX ON accounts.scopes (machine_id);

-- A machine on which every change needs approval, not only risky ones.
ALTER TABLE live.machines ADD COLUMN approval_for_every_change boolean NOT NULL DEFAULT false;

-- Why a change needed approval beyond its effects, as its preview showed:
-- it reached outside its requester's scopes, or onto a machine that asks
-- approval for every change. A run checks them again before it starts.
ALTER TABLE history.changes ADD COLUMN scope_reasons text[] NOT NULL DEFAULT '{}';

-- The machines connected before scopes existed go to whoever connected them.
INSERT INTO accounts.scopes (person_id, machine_id, level, given_at)
SELECT c.requested_by, m.id, 'whole', m.connected_at
FROM live.machines m JOIN history.changes c ON c.id = m.connected_by
ON CONFLICT DO NOTHING;
