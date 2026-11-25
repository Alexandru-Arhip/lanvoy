-- Lanvoy's own backups and the flags that tell of them, as
-- design/concepts/security.md describes.

-- Where backups go: S3-compatible storage the company chooses. Its secret key
-- is a secret, encrypted with the data key. A destination given for a change
-- that never used it is forgotten after a day.
CREATE TABLE facts.backup_destinations (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    endpoint   text NOT NULL CHECK (endpoint ~ '^https://'),
    bucket     text NOT NULL,
    prefix     text NOT NULL,
    access_key text NOT NULL,
    secret_key bytea NOT NULL,
    -- The company's own authority certificate, in PEM, or empty.
    authority  text NOT NULL,
    added_at   timestamptz NOT NULL,
    used_at    timestamptz
);

-- The destination backups go to now.
CREATE TABLE facts.current_backup_destination (
    only_one       boolean PRIMARY KEY DEFAULT true CHECK (only_one),
    destination_id bigint NOT NULL REFERENCES facts.backup_destinations
);

-- Every backup, with where it went and how it ended.
CREATE TABLE history.backups (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at timestamptz NOT NULL,
    -- Who asked for it; empty for the daily backup.
    started_by  bigint REFERENCES accounts.people,
    endpoint    text NOT NULL,
    bucket      text NOT NULL,
    object      text NOT NULL,
    outcome     text NOT NULL CHECK (outcome IN ('succeeded', 'failed')),
    size        bigint,
    -- The encrypted object's SHA-256, as written and as read back.
    sha256      text,
    reason      text NOT NULL DEFAULT ''
);
CALL history.guard('history.backups');

-- Flags: what someone should act on, which clears itself when its condition
-- ends, as design/concepts/glossary.md describes. One per subject.
CREATE TABLE live.flags (
    subject   text PRIMARY KEY,
    level     text NOT NULL CHECK (level IN ('act now', 'attention')),
    message   text NOT NULL,
    raised_at timestamptz NOT NULL
);

-- The listing gains the backups; the rest is as 0009 made it.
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
FROM history.backups b;
