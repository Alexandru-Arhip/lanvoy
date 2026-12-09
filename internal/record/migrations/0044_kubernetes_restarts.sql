-- Restarting Kubernetes workloads and reading their pods' logs, as
-- design/features/services.md describes.

-- A scope is on a machine, a cluster or a Kubernetes cluster: one of the
-- three, as design/concepts/access.md says.
ALTER TABLE accounts.scopes ADD COLUMN kubernetes_cluster_id bigint REFERENCES live.kubernetes_clusters;
ALTER TABLE accounts.scopes DROP CONSTRAINT scope_target;
ALTER TABLE accounts.scopes ADD CONSTRAINT scope_target CHECK (num_nonnulls(machine_id, cluster_id, kubernetes_cluster_id) = 1);
ALTER TABLE accounts.scopes ADD CONSTRAINT scope_on_kubernetes UNIQUE (person_id, kubernetes_cluster_id);
CREATE INDEX ON accounts.scopes (kubernetes_cluster_id);

-- A reading of logs is of a machine's system service or container, or of a
-- pod's container on a Kubernetes cluster, of its current run or of the one
-- before.
ALTER TABLE history.log_readings ALTER COLUMN machine_id DROP NOT NULL;
ALTER TABLE history.log_readings ADD COLUMN kubernetes_cluster_id bigint REFERENCES live.kubernetes_clusters;
ALTER TABLE history.log_readings ADD COLUMN namespace text;
ALTER TABLE history.log_readings ADD COLUMN pod text;
ALTER TABLE history.log_readings ADD COLUMN previous boolean NOT NULL DEFAULT false;
ALTER TABLE history.log_readings ADD CONSTRAINT log_readings_one_place CHECK (
    (machine_id IS NOT NULL AND kubernetes_cluster_id IS NULL AND pod IS NULL AND namespace IS NULL AND NOT previous)
    OR (machine_id IS NULL AND kubernetes_cluster_id IS NOT NULL AND pod IS NOT NULL AND namespace IS NOT NULL AND unit IS NULL));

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
       o.made_by, ts.person_id, o.machine_id, NULL,
       o.fact || ': ' || o.before || ' → ' || o.after
           || CASE WHEN ts.id IS NULL THEN '' ELSE ', during the ' || ts.kind || ' session of ' || tp.name END
FROM history.outside_changes o
LEFT JOIN history.terminal_sessions ts ON ts.id = o.during_session
LEFT JOIN accounts.people tp ON tp.id = ts.person_id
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
FROM history.account_catch_ups h
UNION ALL
SELECT s.recorded_at, s.kind || ' session', s.kind || ' session:' || s.id,
       s.person_id, NULL, s.machine_id, s.grant_change,
       CASE WHEN e.session_id IS NULL THEN 'open'
            ELSE 'closed after ' || justify_interval(date_trunc('second', e.recorded_at - s.recorded_at)) END
FROM history.terminal_sessions s
LEFT JOIN history.terminal_session_ends e ON e.session_id = s.id
UNION ALL
SELECT p.recorded_at, 'plan edit', 'plan edit:' || p.id,
       p.person_id, NULL, p.machine_id, NULL,
       p.part || ': ' || p.before || ' → ' || p.after
FROM history.plan_edits p
UNION ALL
SELECT e.recorded_at, 'USB stick', 'USB stick:' || e.id,
       e.person_id, NULL, e.machine_id, NULL,
       'stick ' || e.stick_id || ' ' || e.event || CASE WHEN e.detail = '' THEN '' ELSE ': ' || e.detail END
FROM history.stick_events e
UNION ALL
SELECT i.recorded_at, 'inventory edit', 'inventory edit:' || i.id,
       i.person_id, NULL, i.machine_id, NULL,
       i.part || ': ' || i.before || ' → ' || i.after
FROM history.inventory_edits i
UNION ALL
SELECT h.recorded_at, 'identity change', 'identity change:' || h.id,
       h.person_id, NULL, h.machine_id, NULL,
       'system UUID ' || h.before_uuid || ' → ' || h.after_uuid
           || CASE WHEN h.before_serial = h.after_serial THEN ''
                   ELSE ', serial number ' || coalesce(nullif(h.before_serial, ''), 'none') || ' → '
                        || coalesce(nullif(h.after_serial, ''), 'none') END
           || ', confirmed as the same machine'
FROM history.identity_changes h
UNION ALL
SELECT h.recorded_at, 'machine gone', 'machine gone:' || h.id,
       h.person_id, NULL, h.machine_id, NULL, h.reason
FROM history.machine_departures h
UNION ALL
SELECT h.recorded_at, 'cluster ' || h.event, 'cluster reachability:' || h.id,
       NULL, NULL, NULL, NULL,
       c.name || CASE WHEN h.reason = '' THEN '' ELSE ': ' || h.reason END
FROM history.cluster_reachability h JOIN live.clusters c ON c.id = h.cluster_id
UNION ALL
SELECT v.recorded_at, 'encryption key shown', 'encryption key shown:' || v.id,
       v.person_id, NULL, a.server_id, NULL,
       'the printable copy of the key for the cluster ' || c.name || ', fingerprint ' || a.key_fingerprint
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
                   ELSE 'closed after ' || justify_interval(date_trunc('second', e.recorded_at - r.recorded_at)) END
FROM history.log_readings r
LEFT JOIN history.log_reading_ends e ON e.reading_id = r.id
LEFT JOIN live.kubernetes_clusters k ON k.id = r.kubernetes_cluster_id;
