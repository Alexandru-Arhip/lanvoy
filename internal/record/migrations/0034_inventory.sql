-- The inventory, as design/features/inventory.md describes: the places the
-- admins define and the assets engineers enter. Both are entered facts:
-- every edit enters the history.

-- A place: a site, a building, a room, nested at any depth, or a rack,
-- always a last level, with its height in units.
CREATE TABLE facts.places (
    id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    parent_id bigint REFERENCES facts.places,
    name      text NOT NULL,
    rack      boolean NOT NULL DEFAULT false,
    height    integer CHECK (height BETWEEN 1 AND 100),
    CHECK (rack = (height IS NOT NULL)),
    UNIQUE NULLS NOT DISTINCT (parent_id, name)
);

-- An asset: something the company owns. A tag and a serial number are each
-- unique among assets when given, ignoring case; a rack position is the
-- lowest unit an asset takes and how many it takes.
CREATE TABLE facts.assets (
    id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tag               text,
    name              text NOT NULL,
    kind              text NOT NULL CHECK (kind IN ('server', 'switch', 'disk', 'laptop', 'other')),
    maker             text NOT NULL DEFAULT '',
    model             text NOT NULL DEFAULT '',
    serial_number     text,
    state             text NOT NULL DEFAULT 'in use' CHECK (state IN ('in use', 'spare', 'in repair', 'retired')),
    place_id          bigint REFERENCES facts.places,
    rack_unit         integer CHECK (rack_unit >= 1),
    rack_units        integer CHECK (rack_units >= 1),
    owner             text NOT NULL DEFAULT '',
    supplier          text NOT NULL DEFAULT '',
    purchased_on      date,
    price             numeric(14, 2) CHECK (price >= 0),
    currency          text CHECK (currency ~ '^[A-Z]{3}$'),
    order_reference   text NOT NULL DEFAULT '',
    warranty_ends     date,
    warranty_provider text NOT NULL DEFAULT '',
    notes             text NOT NULL DEFAULT '',
    CHECK ((rack_unit IS NULL) = (rack_units IS NULL)),
    CHECK ((price IS NULL) = (currency IS NULL))
);
CREATE UNIQUE INDEX assets_tag ON facts.assets (lower(tag)) WHERE tag IS NOT NULL;
CREATE UNIQUE INDEX assets_serial_number ON facts.assets (lower(serial_number)) WHERE serial_number IS NOT NULL;

-- Every edit of the inventory: who, which part, and what it was and
-- became. An asset or place deleted keeps its edits.
CREATE TABLE history.inventory_edits (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at timestamptz NOT NULL,
    person_id   bigint NOT NULL REFERENCES accounts.people,
    asset_id    bigint,
    place_id    bigint,
    part        text NOT NULL,
    before      text NOT NULL,
    after       text NOT NULL
);
CALL history.guard('history.inventory_edits');

-- The history names each edit of the inventory.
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
       i.person_id, NULL, NULL, NULL,
       i.part || ': ' || i.before || ' → ' || i.after
FROM history.inventory_edits i;
