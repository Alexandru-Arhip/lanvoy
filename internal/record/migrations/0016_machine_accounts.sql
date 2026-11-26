-- Engineers' accounts on machines, as design/features/operating-systems.md
-- and design/concepts/security.md describe.

-- Each person's SSH public keys, from their profile: one authorized_keys
-- line each.
CREATE TABLE accounts.ssh_keys (
    person_id   bigint NOT NULL REFERENCES accounts.people,
    fingerprint text NOT NULL,
    line        text NOT NULL,
    added_at    timestamptz NOT NULL,
    PRIMARY KEY (person_id, fingerprint)
);

-- The account each person should have on each machine their scopes covered:
-- active with their keys, or locked. owed_since is set while the machine
-- has yet to be brought in line, because it did not answer.
CREATE TABLE live.machine_accounts (
    machine_id bigint NOT NULL REFERENCES live.machines,
    person_id  bigint NOT NULL REFERENCES accounts.people,
    username   text NOT NULL,
    name       text NOT NULL,
    active     boolean NOT NULL,
    keys       text[] NOT NULL,
    owed_since timestamptz,
    PRIMARY KEY (machine_id, person_id)
);

-- What Lanvoy did on a machine once it answered again, owed by a change
-- that ran while it did not.
CREATE TABLE history.account_catch_ups (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at timestamptz NOT NULL,
    machine_id  bigint NOT NULL REFERENCES live.machines,
    person_id   bigint NOT NULL REFERENCES accounts.people,
    username    text NOT NULL,
    active      boolean NOT NULL,
    keys        integer NOT NULL
);
CALL history.guard('history.account_catch_ups');

-- The local users Lanvoy reads on each machine: NULL until read.
ALTER TABLE live.machines ADD COLUMN local_users jsonb;

-- The listing gains what machines caught up on; the rest is as 0014 made it.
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
FROM history.recoveries h
UNION ALL
SELECT b.recorded_at, 'backup', 'backup:' || b.id,
       b.started_by, NULL, NULL, NULL,
       CASE b.outcome
           WHEN 'succeeded' THEN b.object || ', ' || pg_size_pretty(b.size) || ', SHA-256 ' || b.sha256
           ELSE b.object || ' failed: ' || b.reason
       END
FROM history.backups b
UNION ALL
SELECT u.recorded_at, 'update', 'update:' || u.id,
       u.started_by, NULL, NULL, NULL,
       u.kind || ' ' || u.from_version || ' → ' || u.to_version || ': ' || u.outcome
           || CASE WHEN u.reason = '' THEN '' ELSE ', ' || u.reason END
FROM history.updates u
UNION ALL
SELECT h.recorded_at, 'setup code', 'setup code:' || h.id,
       h.issued_by, h.person_id, NULL, NULL, 'valid until ' || h.expires_at
FROM history.setup_codes h
UNION ALL
SELECT h.recorded_at, 'account set up', 'account set up:' || h.id,
       h.person_id, h.person_id, NULL, NULL, NULL
FROM history.account_setups h
UNION ALL
SELECT h.recorded_at, 'account caught up', 'account caught up:' || h.id,
       NULL, h.person_id, h.machine_id, NULL,
       CASE WHEN h.active THEN 'the account ' || h.username || ' put in place, with ' || h.keys || ' keys'
            ELSE 'the account ' || h.username || ' locked' END
FROM history.account_catch_ups h;
