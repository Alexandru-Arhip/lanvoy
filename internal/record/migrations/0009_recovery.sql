-- The recovery key and recoveries at the Lanvoy machine's console, as
-- design/concepts/security.md describes.

-- The recovery key's public half, and a copy of the data key encrypted to it.
-- The company keeps the private half offline; the Lanvoy machine never holds
-- it.
CREATE TABLE facts.recovery_key (
    only_one   boolean PRIMARY KEY DEFAULT true CHECK (only_one),
    recipient  text NOT NULL,
    data_key   bytea NOT NULL,
    created_at timestamptz NOT NULL
);

-- An admin's access restored, or a new admin created, with the recovery key.
CREATE TABLE history.recoveries (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at timestamptz NOT NULL,
    person_id   bigint NOT NULL REFERENCES accounts.people,
    kind        text NOT NULL CHECK (kind IN ('restored', 'created'))
);
CALL history.guard('history.recoveries');

-- The recoveries each account is yet to be shown, at its next sign-in.
CREATE TABLE accounts.recovery_notices (
    account_id  bigint NOT NULL REFERENCES accounts.accounts,
    recovery_id bigint NOT NULL REFERENCES history.recoveries,
    PRIMARY KEY (account_id, recovery_id)
);

-- The listing gains the recoveries; the rest is as 0008 made it.
CREATE OR REPLACE VIEW history.entries AS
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
FROM history.sign_in_locks h
UNION ALL
SELECT h.recorded_at, 'recovery', 'recovery:' || h.id,
       NULL, h.person_id, NULL, NULL,
       CASE h.kind WHEN 'restored' THEN 'restored an admin''s access' ELSE 'created a new admin' END
FROM history.recoveries h;
