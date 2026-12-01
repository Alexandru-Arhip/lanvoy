-- Proxmox VE clusters, as design/features/virtual-machines.md and
-- design/concepts/model.md describe: each identified by Proxmox VE's own
-- cluster ID, which a standalone member keeps as it forms a cluster and every
-- member that joins takes, with its members and guests among the machines,
-- and scopes on clusters, as design/concepts/access.md describes.

-- A cluster: its ID; its name, or its lone member's; the certificate
-- authority its members' certificates chain to, read over SSH; Lanvoy's own
-- API token, its secret sealed; and what Lanvoy read last.
CREATE TABLE live.clusters (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    platform_id  text NOT NULL UNIQUE,
    name         text NOT NULL,
    authority    text NOT NULL,
    connected_at timestamptz NOT NULL,
    connected_by bigint REFERENCES history.changes,
    token_id     text NOT NULL DEFAULT '',
    token_secret bytea,
    read_at      timestamptz,
    status       jsonb,
    reachable    boolean NOT NULL DEFAULT true,
    missed_reads integer NOT NULL DEFAULT 0 CHECK (missed_reads >= 0),
    read_error   text NOT NULL DEFAULT ''
);

-- A member is a machine of a cluster, under the name the cluster knows it
-- by. A guest is a machine of a cluster, identified by its ID there, with its
-- kind, what the cluster reads of it and the member that hosts it now. A
-- container has no system UUID of its own, and a virtual machine whose UUID
-- another machine has, as a copy restored elsewhere does, goes without.
ALTER TABLE live.machines
    ALTER COLUMN system_uuid DROP NOT NULL,
    ADD COLUMN cluster_id  bigint REFERENCES live.clusters,
    ADD COLUMN member_name text,
    ADD COLUMN guest_id    integer,
    ADD COLUMN guest_kind  text CHECK (guest_kind IN ('qemu', 'lxc')),
    ADD COLUMN guest       jsonb,
    ADD COLUMN host_id     bigint REFERENCES live.machines,
    ADD CONSTRAINT guest_identified CHECK ((guest_id IS NULL) = (guest_kind IS NULL)),
    ADD CONSTRAINT guest_of_a_cluster CHECK (guest_id IS NULL OR cluster_id IS NOT NULL),
    ADD CONSTRAINT member_or_guest CHECK (member_name IS NULL OR guest_id IS NULL),
    ADD CONSTRAINT member_of_a_cluster CHECK (member_name IS NULL OR cluster_id IS NOT NULL),
    ADD CONSTRAINT uuid_unless_guest CHECK (system_uuid IS NOT NULL OR guest_id IS NOT NULL);
CREATE UNIQUE INDEX machines_guest ON live.machines (cluster_id, guest_id) WHERE guest_id IS NOT NULL AND gone_at IS NULL;
CREATE UNIQUE INDEX machines_member ON live.machines (cluster_id, member_name) WHERE member_name IS NOT NULL AND gone_at IS NULL;

-- A scope names a machine or a cluster.
ALTER TABLE accounts.scopes
    DROP CONSTRAINT scopes_pkey,
    ALTER COLUMN machine_id DROP NOT NULL,
    ADD COLUMN cluster_id bigint REFERENCES live.clusters,
    ADD CONSTRAINT scope_target CHECK ((machine_id IS NULL) <> (cluster_id IS NULL)),
    ADD CONSTRAINT scope_on_machine UNIQUE (person_id, machine_id),
    ADD CONSTRAINT scope_on_cluster UNIQUE (person_id, cluster_id);
CREATE INDEX ON accounts.scopes (cluster_id);

-- What each person's scopes cover, machine by machine, read downward along
-- runs on: a scope on a machine covers that machine; a cluster's whole scope
-- covers its members and guests, and its guests scope its guests alone, each
-- as a whole; its workloads scope, their workloads.
CREATE VIEW accounts.coverage AS
SELECT person_id, machine_id, level FROM accounts.scopes WHERE machine_id IS NOT NULL
UNION ALL
SELECT s.person_id, m.id, CASE s.level WHEN 'workloads' THEN 'workloads' ELSE 'whole' END
FROM accounts.scopes s JOIN live.machines m ON m.cluster_id = s.cluster_id AND m.gone_at IS NULL
WHERE m.guest_id IS NOT NULL OR s.level <> 'guests';

-- Losing and regaining a cluster, as for a machine.
CREATE TABLE history.cluster_reachability (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at timestamptz NOT NULL,
    cluster_id  bigint NOT NULL REFERENCES live.clusters,
    event       text NOT NULL CHECK (event IN ('lost', 'regained')),
    reason      text NOT NULL DEFAULT ''
);
CALL history.guard('history.cluster_reachability');

-- The history names a cluster's reachability.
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
FROM history.cluster_reachability h JOIN live.clusters c ON c.id = h.cluster_id;

