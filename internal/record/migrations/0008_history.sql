-- Outside changes and the history listing, as design/concepts/record.md
-- describes.

ALTER TABLE live.machines
    -- Changes at every start of the machine, unlike its start time, which
    -- moves when the clock is corrected.
    ADD COLUMN boot_id      text NOT NULL DEFAULT '',
    -- The change that connected the machine, whose target was an address.
    ADD COLUMN connected_by bigint REFERENCES history.changes;

-- A difference between two readings that no Lanvoy change explains.
CREATE TABLE history.outside_changes (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at timestamptz NOT NULL,
    machine_id  bigint NOT NULL REFERENCES live.machines,
    fact        text NOT NULL,
    before      text NOT NULL,
    after       text NOT NULL,
    -- Who made it, when the platform reports it; empty means outside Lanvoy.
    made_by     bigint REFERENCES accounts.people
);
CALL history.guard('history.outside_changes');

-- Every history entry in one shape, for listing. person_id is who acted;
-- about_person_id, whom the entry concerns. Names are looked up when
-- listing, so a replaced name shows its label everywhere.
CREATE VIEW history.entries AS
WITH change_machines AS (
    SELECT c.id AS change_id,
           coalesce(
               (SELECT substring(t FROM '^machine:([0-9]+)$')::bigint
                FROM unnest(c.targets) t WHERE t ~ '^machine:[0-9]+$' LIMIT 1),
               (SELECT m.id FROM live.machines m WHERE m.connected_by = c.id)) AS machine_id
    FROM history.changes c
)
SELECT c.recorded_at AS at,
       CASE WHEN c.access THEN 'access change' ELSE 'change' END AS kind,
       'change:' || c.id AS key,
       c.requested_by AS person_id,
       NULL::bigint AS about_person_id,
       cm.machine_id,
       c.id AS change_id,
       (SELECT string_agg(s.name, '; ' ORDER BY s.position)
        FROM history.change_steps s WHERE s.change_id = c.id) AS summary
FROM history.changes c JOIN change_machines cm ON cm.change_id = c.id
UNION ALL
SELECT a.recorded_at,
       CASE WHEN a.self_approval THEN 'self-approval' ELSE 'approval' END,
       'approval:' || a.id,
       a.approved_by, NULL, cm.machine_id, a.change_id, a.reason
FROM history.approvals a JOIN change_machines cm ON cm.change_id = a.change_id
UNION ALL
SELECT r.recorded_at, 'run', 'run:' || r.change_id || ':' || r.attempt,
       r.started_by, NULL, cm.machine_id, r.change_id,
       CASE WHEN r.attempt = 1 THEN 'started' ELSE 'retried, attempt ' || r.attempt END
FROM history.change_runs r JOIN change_machines cm ON cm.change_id = r.change_id
UNION ALL
SELECT o.recorded_at, 'outside change', 'outside change:' || o.id,
       o.made_by, NULL, o.machine_id, NULL,
       o.fact || ': ' || o.before || ' → ' || o.after
FROM history.outside_changes o
UNION ALL
SELECT h.recorded_at, 'machine ' || h.event, 'reachability:' || h.id,
       NULL, NULL, h.machine_id, NULL, h.reason
FROM history.machine_reachability h
UNION ALL
SELECT h.recorded_at, 'account created', 'account created:' || h.id,
       h.created_by, h.person_id, NULL, NULL, h.role
FROM history.account_creations h
UNION ALL
SELECT h.recorded_at, 'sign-in lock', 'sign-in lock:' || h.id,
       NULL, h.person_id, NULL, NULL, 'locked until ' || h.locked_until
FROM history.sign_in_locks h;
