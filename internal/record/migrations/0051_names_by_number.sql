-- People are named by number in what Lanvoy keeps, as design/concepts/
-- security.md describes under "Personal data": stored text holds tokens such
-- as ⟦person:7⟧ and ⟦user:7⟧, which history.named fills in with the
-- person's name or user name now, so replacing a name reaches every text at
-- once. A new account waits as a request, by number, until its change runs.

-- An account asked for, until its change runs; the change names it by
-- number, so no name enters the change's parameters.
CREATE TABLE accounts.account_requests (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name       text NOT NULL,
    username   text NOT NULL CHECK (username ~ '^[a-z][a-z0-9_-]{0,31}$'),
    role       text NOT NULL CHECK (role IN ('engineer', 'admin')),
    created_by bigint REFERENCES accounts.people,
    added_at   timestamptz NOT NULL,
    -- The person the change created, once it ran.
    person_id  bigint REFERENCES accounts.people
);

-- When a person's name was replaced with a label; such an account is never
-- enabled again.
ALTER TABLE accounts.people ADD COLUMN replaced_at timestamptz;

-- A machine account's comment carries its user name alone, so it keeps no
-- copy of the person's name.
ALTER TABLE live.machine_accounts DROP COLUMN name;

-- The user name an account still has on its machine while renaming it is
-- owed, as when a person's name is replaced; none once it is renamed.
ALTER TABLE live.machine_accounts ADD COLUMN held_as text;

-- named fills in the people a text names by number: ⟦person:N⟧ with the
-- name, ⟦user:N⟧ with the user name, ⟦request:N⟧ and ⟦request-user:N⟧ with
-- those of an account asked for. A number that names no one reads as
-- "someone".
CREATE FUNCTION history.named(text text) RETURNS text
LANGUAGE plpgsql STABLE AS $$
DECLARE
    found  text[];
    filled text := text;
    value  text;
BEGIN
    IF text IS NULL OR strpos(text, '⟦') = 0 THEN
        RETURN text;
    END IF;
    FOR found IN SELECT regexp_matches(text, '⟦(person|user|request|request-user):([0-9]+)⟧', 'g') LOOP
        value := CASE found[1]
            WHEN 'person' THEN (SELECT p.name FROM accounts.people p WHERE p.id = found[2]::bigint)
            WHEN 'user' THEN (SELECT a.username FROM accounts.accounts a WHERE a.person_id = found[2]::bigint)
            WHEN 'request' THEN (SELECT r.name FROM accounts.account_requests r WHERE r.id = found[2]::bigint)
            ELSE (SELECT r.username FROM accounts.account_requests r WHERE r.id = found[2]::bigint)
        END;
        filled := replace(filled, '⟦' || found[1] || ':' || found[2] || '⟧', coalesce(value, 'someone'));
    END LOOP;
    RETURN filled;
END
$$;
GRANT EXECUTE ON FUNCTION history.named(text) TO lanvoy;

-- The history's listing fills its summaries in, so they name people as they
-- are named now; the rest is as 0049 made it.
CREATE OR REPLACE VIEW history.entries AS
SELECT e.at, e.kind, e.key, e.person_id, e.about_person_id, e.machine_id, e.change_id, history.named(e.summary) AS summary,
       e.cluster_id, e.kubernetes_cluster_id, e.asset_id
FROM (
WITH change_machines AS (
    SELECT c.id AS change_id,
           coalesce(
               (SELECT substring(t FROM '^machine:([0-9]+)$')::bigint
                FROM unnest(c.targets) t WHERE t ~ '^machine:[0-9]+$' LIMIT 1),
               (SELECT m.id FROM live.machines m WHERE m.connected_by = c.id ORDER BY m.id LIMIT 1)) AS machine_id,
           (SELECT substring(t FROM '^cluster:([0-9]+)$')::bigint
            FROM unnest(c.targets) t WHERE t ~ '^cluster:[0-9]+$' LIMIT 1) AS cluster_id,
           (SELECT substring(t FROM '^kubernetes:([0-9]+)$')::bigint
            FROM unnest(c.targets) t WHERE t ~ '^kubernetes:[0-9]+$' LIMIT 1) AS kubernetes_cluster_id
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
        FROM history.change_steps s WHERE s.change_id = c.id) AS summary,
       cm.cluster_id AS cluster_id, cm.kubernetes_cluster_id AS kubernetes_cluster_id, NULL::bigint AS asset_id
FROM history.changes c JOIN change_machines cm ON cm.change_id = c.id
UNION ALL
SELECT a.recorded_at,
       CASE WHEN a.self_approval THEN 'self-approval' ELSE 'approval' END,
       'approval:' || a.id,
       a.approved_by, NULL, cm.machine_id, a.change_id, a.reason,
       cm.cluster_id, cm.kubernetes_cluster_id, NULL
FROM history.approvals a JOIN change_machines cm ON cm.change_id = a.change_id
UNION ALL
SELECT r.recorded_at, 'run', 'run:' || r.change_id || ':' || r.attempt,
       r.started_by, NULL, cm.machine_id, r.change_id,
       CASE WHEN r.attempt = 1 THEN 'started' ELSE 'retried, attempt ' || r.attempt END,
       cm.cluster_id, cm.kubernetes_cluster_id, NULL
FROM history.change_runs r JOIN change_machines cm ON cm.change_id = r.change_id
UNION ALL
SELECT o.recorded_at, 'outside change', 'outside change:' || o.id,
       o.made_by, ts.person_id, o.machine_id, NULL,
       o.fact || ': ' || o.before || ' → ' || o.after
           || CASE WHEN ts.id IS NULL THEN '' ELSE ', during the ' || ts.kind || ' session of ' || tp.name END,
       NULL, NULL, NULL
FROM history.outside_changes o
LEFT JOIN history.terminal_sessions ts ON ts.id = o.during_session
LEFT JOIN accounts.people tp ON tp.id = ts.person_id
UNION ALL
SELECT h.recorded_at, 'machine ' || h.event, 'reachability:' || h.id,
       NULL, NULL, h.machine_id, NULL, h.reason,
       NULL, NULL, NULL
FROM history.machine_reachability h
UNION ALL
SELECT h.recorded_at, 'account created', 'account created:' || h.id,
       h.created_by, h.person_id, NULL, NULL, h.role,
       NULL, NULL, NULL
FROM history.account_creations h
UNION ALL
SELECT h.recorded_at, 'sign-in lock', 'sign-in lock:' || h.id,
       NULL, h.person_id, NULL, NULL, 'locked until ' || h.locked_until,
       NULL, NULL, NULL
FROM history.sign_in_locks h
UNION ALL
SELECT h.recorded_at, 'recovery', 'recovery:' || h.id,
       NULL, h.person_id, NULL, NULL,
       CASE h.kind WHEN 'restored' THEN 'restored an admin''s access' ELSE 'created a new admin' END,
       NULL, NULL, NULL
FROM history.recoveries h
UNION ALL
SELECT b.recorded_at, 'backup', 'backup:' || b.id,
       b.started_by, NULL, NULL, NULL,
       CASE b.outcome
           WHEN 'succeeded' THEN b.object || ', ' || pg_size_pretty(b.size) || ', SHA-256 ' || b.sha256
           ELSE b.object || ' failed: ' || b.reason
       END,
       NULL, NULL, NULL
FROM history.backups b
UNION ALL
SELECT u.recorded_at, 'update', 'update:' || u.id,
       u.started_by, NULL, NULL, NULL,
       u.kind || ' ' || u.from_version || ' → ' || u.to_version || ': ' || u.outcome
           || CASE WHEN u.reason = '' THEN '' ELSE ', ' || u.reason END,
       NULL, NULL, NULL
FROM history.updates u
UNION ALL
SELECT h.recorded_at, 'setup code', 'setup code:' || h.id,
       h.issued_by, h.person_id, NULL, NULL, 'valid until ' || h.expires_at,
       NULL, NULL, NULL
FROM history.setup_codes h
UNION ALL
SELECT h.recorded_at, 'account set up', 'account set up:' || h.id,
       h.person_id, h.person_id, NULL, NULL, NULL,
       NULL, NULL, NULL
FROM history.account_setups h
UNION ALL
SELECT h.recorded_at, 'account caught up', 'account caught up:' || h.id,
       NULL, h.person_id, h.machine_id, NULL,
       CASE WHEN h.active THEN 'the account ' || h.username || ' put in place, with ' || h.keys || ' keys'
            ELSE 'the account ' || h.username || ' locked' END,
       NULL, NULL, NULL
FROM history.account_catch_ups h
UNION ALL
SELECT s.recorded_at, s.kind || ' session', s.kind || ' session:' || s.id,
       s.person_id, NULL, s.machine_id, s.grant_change,
       CASE WHEN e.session_id IS NULL THEN 'open'
            ELSE 'closed after ' || justify_interval(date_trunc('second', e.recorded_at - s.recorded_at)) END,
       NULL, NULL, NULL
FROM history.terminal_sessions s
LEFT JOIN history.terminal_session_ends e ON e.session_id = s.id
UNION ALL
SELECT p.recorded_at, 'plan edit', 'plan edit:' || p.id,
       p.person_id, NULL, p.machine_id, NULL,
       p.part || ': ' || p.before || ' → ' || p.after,
       NULL, NULL, NULL
FROM history.plan_edits p
UNION ALL
SELECT e.recorded_at, 'USB stick', 'USB stick:' || e.id,
       e.person_id, NULL, e.machine_id, NULL,
       'stick ' || e.stick_id || ' ' || e.event || CASE WHEN e.detail = '' THEN '' ELSE ': ' || e.detail END,
       NULL, NULL, NULL
FROM history.stick_events e
UNION ALL
SELECT i.recorded_at, 'inventory edit', 'inventory edit:' || i.id,
       i.person_id, NULL, i.machine_id, NULL,
       i.part || ': ' || i.before || ' → ' || i.after,
       NULL, NULL, i.asset_id
FROM history.inventory_edits i
UNION ALL
SELECT h.recorded_at, 'identity change', 'identity change:' || h.id,
       h.person_id, NULL, h.machine_id, NULL,
       'system UUID ' || h.before_uuid || ' → ' || h.after_uuid
           || CASE WHEN h.before_serial = h.after_serial THEN ''
                   ELSE ', serial number ' || coalesce(nullif(h.before_serial, ''), 'none') || ' → '
                        || coalesce(nullif(h.after_serial, ''), 'none') END
           || ', confirmed as the same machine',
       NULL, NULL, NULL
FROM history.identity_changes h
UNION ALL
SELECT h.recorded_at, 'machine gone', 'machine gone:' || h.id,
       h.person_id, NULL, h.machine_id, NULL, h.reason,
       NULL, NULL, NULL
FROM history.machine_departures h
UNION ALL
SELECT h.recorded_at, 'cluster ' || h.event, 'cluster reachability:' || h.id,
       NULL, NULL, NULL, NULL,
       c.name || CASE WHEN h.reason = '' THEN '' ELSE ': ' || h.reason END,
       h.cluster_id, NULL, NULL
FROM history.cluster_reachability h JOIN live.clusters c ON c.id = h.cluster_id
UNION ALL
SELECT v.recorded_at, 'encryption key shown', 'encryption key shown:' || v.id,
       v.person_id, NULL, a.server_id, NULL,
       'the printable copy of the key for the cluster ' || c.name || ', fingerprint ' || a.key_fingerprint,
       NULL, NULL, NULL
FROM history.backup_key_views v
JOIN live.backup_attachments a ON a.id = v.attachment_id
JOIN live.clusters c ON c.id = a.cluster_id
UNION ALL
SELECT r.recorded_at, 'log reading', 'log reading:' || r.id,
       r.person_id, NULL, r.machine_id, NULL,
       'the logs of ' || CASE
           WHEN r.pod IS NOT NULL THEN 'the pod ' || r.namespace || '/' || r.pod || ', container ' || r.container
                                       || CASE WHEN r.previous THEN ', its previous run' ELSE '' END
                                       || ', on the Kubernetes cluster ' || coalesce(k.name, '')
           WHEN r.unit IS NOT NULL THEN r.unit
           ELSE 'the container ' || r.container
       END || ', '
           || CASE WHEN e.reading_id IS NULL THEN 'open'
                   ELSE 'closed after ' || justify_interval(date_trunc('second', e.recorded_at - r.recorded_at)) END,
       NULL, r.kubernetes_cluster_id, NULL
FROM history.log_readings r
LEFT JOIN history.log_reading_ends e ON e.reading_id = r.id
LEFT JOIN live.kubernetes_clusters k ON k.id = r.kubernetes_cluster_id
UNION ALL
SELECT a.recorded_at, 'flag acknowledged', 'flag acknowledged:' || a.id,
       a.person_id, NULL, a.machine_id, NULL,
       a.message || ' Note: ' || a.note,
       NULL, NULL, NULL
FROM history.flag_acknowledgments a
UNION ALL
SELECT w.recorded_at, 'acknowledgment withdrawn', 'acknowledgment withdrawn:' || w.id,
       w.person_id, a.person_id, a.machine_id, NULL,
       a.message || ' Its note was: ' || a.note,
       NULL, NULL, NULL
FROM history.flag_acknowledgment_withdrawals w
JOIN history.flag_acknowledgments a ON a.id = w.acknowledgment_id
UNION ALL
SELECT n.recorded_at, 'note edit', 'note edit:' || n.id,
       n.person_id, NULL,
       substring(n.thing FROM '^(?:machine|service|container|stack):([0-9]+)(?::|$)')::bigint,
       NULL,
       CASE
           WHEN n.body = '' THEN 'Removed the note on ' || n.thing_name
           WHEN n.person_id IS NULL AND n.version = 1 THEN 'Moved the asset''s notes to the note on ' || n.thing_name
           WHEN p.body IS NULL OR p.body = '' THEN 'Wrote a note on ' || n.thing_name
           ELSE 'Edited the note on ' || n.thing_name
       END
           || CASE WHEN n.body = '' THEN ''
                   ELSE ': ' || nl.lines || CASE WHEN nl.lines = 1 THEN ' line' ELSE ' lines' END
                        || CASE WHEN p.body IS NULL OR p.body = '' THEN '' ELSE ', was ' || pl.lines END
              END
           || CASE WHEN n.warned THEN ', saved past a warning of a secret' ELSE '' END,
       substring(n.thing FROM '^cluster:([0-9]+)$')::bigint,
       substring(n.thing FROM '^(?:kubernetes|workload):([0-9]+)(?::|$)')::bigint,
       substring(n.thing FROM '^asset:([0-9]+)$')::bigint
FROM history.note_edits n
LEFT JOIN history.note_edits p ON p.thing = n.thing AND p.version = n.version - 1
-- How many lines each version has, not counting a last line break.
CROSS JOIN LATERAL (SELECT coalesce(array_length(string_to_array(rtrim(n.body, E'\n'), E'\n'), 1), 0) AS lines) nl
CROSS JOIN LATERAL (SELECT coalesce(array_length(string_to_array(rtrim(p.body, E'\n'), E'\n'), 1), 0) AS lines) pl
) e;

-- The SSH keys people gave, by fingerprint. A key change names its keys by
-- fingerprint, so no key's comment, which often carries the name, enters
-- its record; doing or undoing it finds the lines here.
CREATE TABLE accounts.key_lines (
    person_id   bigint NOT NULL REFERENCES accounts.people,
    fingerprint text NOT NULL,
    line        text NOT NULL,
    PRIMARY KEY (person_id, fingerprint)
);
INSERT INTO accounts.key_lines (person_id, fingerprint, line) SELECT person_id, fingerprint, line FROM accounts.ssh_keys;

-- Replacing a name rewrites the tables that held it, so no old version of a
-- row stays in their files; the SSH keys go too, as their comments often
-- carry the name.
GRANT MAINTAIN ON TABLE accounts.people, accounts.accounts, accounts.account_requests, accounts.ssh_keys, accounts.key_lines,
    live.machine_accounts, live.machines TO lanvoy;

-- The planner's statistics would copy the values of these columns into
-- pg_statistic, where no rewrite reaches: none are gathered for them, from
-- before any name is kept.
ALTER TABLE accounts.people ALTER COLUMN name SET STATISTICS 0;
ALTER TABLE accounts.accounts ALTER COLUMN username SET STATISTICS 0;
ALTER TABLE accounts.account_requests ALTER COLUMN name SET STATISTICS 0;
ALTER TABLE accounts.account_requests ALTER COLUMN username SET STATISTICS 0;
ALTER TABLE accounts.ssh_keys ALTER COLUMN line SET STATISTICS 0;
ALTER TABLE accounts.key_lines ALTER COLUMN line SET STATISTICS 0;
ALTER TABLE live.machine_accounts ALTER COLUMN username SET STATISTICS 0;
ALTER TABLE live.machine_accounts ALTER COLUMN held_as SET STATISTICS 0;
ALTER TABLE live.machine_accounts ALTER COLUMN keys SET STATISTICS 0;
ALTER TABLE live.machines ALTER COLUMN local_users SET STATISTICS 0;
