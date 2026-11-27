-- The address plan, as design/features/network.md describes: what engineers
-- enter of their VLANs, subnets, reserved ranges and assignments, from which
-- Lanvoy hands out addresses. IPv4 only.

CREATE TABLE facts.vlans (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    vlan_id integer NOT NULL UNIQUE CHECK (vlan_id BETWEEN 1 AND 4094),
    name    text NOT NULL
);

-- Subnets never overlap; the range is fixed once entered.
CREATE TABLE facts.subnets (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    network     cidr NOT NULL,
    vlan        bigint REFERENCES facts.vlans,
    gateway     inet,
    dns_servers inet[] NOT NULL DEFAULT '{}',
    purpose     text NOT NULL DEFAULT '',
    CHECK (family(network) = 4 AND masklen(network) BETWEEN 8 AND 30),
    CHECK (gateway IS NULL OR gateway << network),
    EXCLUDE USING gist (network inet_ops WITH &&)
);

-- Addresses in a subnet that Lanvoy never hands out.
CREATE TABLE facts.reserved_ranges (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    subnet  bigint NOT NULL REFERENCES facts.subnets ON DELETE CASCADE,
    first   inet NOT NULL,
    last    inet NOT NULL,
    purpose text NOT NULL DEFAULT '',
    CHECK (first <= last)
);

-- An address tied to a machine's network interface, or to a device Lanvoy
-- does not manage, named by an engineer.
CREATE TABLE facts.assignments (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    address    inet NOT NULL UNIQUE,
    subnet     bigint NOT NULL REFERENCES facts.subnets,
    machine_id bigint REFERENCES live.machines,
    interface  text NOT NULL DEFAULT '',
    device     text NOT NULL DEFAULT '',
    note       text NOT NULL DEFAULT '',
    CHECK ((machine_id IS NOT NULL AND interface <> '' AND device = '')
        OR (machine_id IS NULL AND interface = '' AND device <> ''))
);

-- Every edit of the plan: who, which part, and what it was and became.
CREATE TABLE history.plan_edits (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at timestamptz NOT NULL,
    person_id   bigint NOT NULL REFERENCES accounts.people,
    machine_id  bigint REFERENCES live.machines,
    part        text NOT NULL,
    before      text NOT NULL,
    after       text NOT NULL
);
CALL history.guard('history.plan_edits');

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
           || CASE WHEN ts.id IS NULL THEN '' ELSE ', during the terminal session of ' || tp.name END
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
SELECT s.recorded_at, 'terminal session', 'terminal session:' || s.id,
       s.person_id, NULL, s.machine_id, s.grant_change,
       CASE WHEN e.session_id IS NULL THEN 'open'
            ELSE 'closed after ' || justify_interval(date_trunc('second', e.recorded_at - s.recorded_at)) END
FROM history.terminal_sessions s
LEFT JOIN history.terminal_session_ends e ON e.session_id = s.id
UNION ALL
SELECT p.recorded_at, 'plan edit', 'plan edit:' || p.id,
       p.person_id, NULL, p.machine_id, NULL,
       p.part || ': ' || p.before || ' → ' || p.after
FROM history.plan_edits p;
