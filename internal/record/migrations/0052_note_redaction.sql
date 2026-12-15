-- A note's earlier version that holds a secret can be redacted, as
-- design/features/documentation.md describes under "Notes": its text gives
-- way to a line naming the change, while its author and time stay. It is
-- one of the history's two exceptions, as design/concepts/record.md
-- describes, and goes through one function, which changes nothing else.

-- The change that redacted a version, when, and how many lines the version
-- had, so the history's entries read as they did.
ALTER TABLE history.note_edits
    ADD COLUMN redacted_by    bigint REFERENCES history.changes,
    ADD COLUMN redacted_at    timestamptz,
    ADD COLUMN redacted_lines integer,
    ADD CONSTRAINT redacted_whole CHECK ((redacted_by IS NULL) = (redacted_at IS NULL) AND (redacted_by IS NULL) = (redacted_lines IS NULL)
        AND (redacted_by IS NULL OR body = ''));

-- The guard of the note edits: it refuses every edit but a redaction, and
-- that only from within history.redact_note_edit, which marks the version it
-- redacts for its own transaction.
CREATE FUNCTION history.refuse_note_edit() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND current_setting('lanvoy.redacting', true) = OLD.id::text
       AND OLD.redacted_by IS NULL AND NEW.redacted_by IS NOT NULL AND NEW.body = ''
       AND (NEW.id, NEW.recorded_at, NEW.person_id, NEW.thing, NEW.thing_name, NEW.version, NEW.warned)
           IS NOT DISTINCT FROM (OLD.id, OLD.recorded_at, OLD.person_id, OLD.thing, OLD.thing_name, OLD.version, OLD.warned) THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'history is only added to: % on %.% refused', TG_OP, TG_TABLE_SCHEMA, TG_TABLE_NAME
        USING ERRCODE = 'insufficient_privilege';
END;
$$;
DROP TRIGGER refuse_edit ON history.note_edits;
CREATE TRIGGER refuse_edit BEFORE UPDATE OR DELETE ON history.note_edits
    FOR EACH ROW EXECUTE FUNCTION history.refuse_note_edit();

-- redact_note_edit redacts one version for a change, as the owner, since the
-- core may not edit the history: it clears the text, keeps its line count,
-- and returns when. A version redacted already, or the note's current one,
-- is refused.
CREATE FUNCTION history.redact_note_edit(edit bigint, change bigint) RETURNS timestamptz
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE
    at timestamptz := now();
BEGIN
    IF EXISTS (SELECT FROM history.note_edits e JOIN facts.notes n ON n.thing = e.thing AND n.version = e.version WHERE e.id = edit) THEN
        RAISE EXCEPTION 'version % is the note''s current one; save the note without the secret first', edit;
    END IF;
    PERFORM set_config('lanvoy.redacting', edit::text, true);
    UPDATE history.note_edits
    SET body = '', redacted_by = change, redacted_at = at,
        redacted_lines = coalesce(array_length(string_to_array(rtrim(body, E'\n'), E'\n'), 1), 0)
    WHERE id = edit AND redacted_by IS NULL;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'no version % to redact', edit;
    END IF;
    PERFORM set_config('lanvoy.redacting', '', true);
    RETURN at;
END;
$$;
REVOKE ALL ON FUNCTION history.redact_note_edit(bigint, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION history.redact_note_edit(bigint, bigint) TO lanvoy;

-- Redacting rewrites the tables that held the text, so no old version of a
-- row stays in their files: the versions, and the note, which held it while
-- it was current.
GRANT MAINTAIN ON TABLE history.note_edits, facts.notes TO lanvoy;
ALTER TABLE history.note_edits ALTER COLUMN body SET STATISTICS 0;
ALTER TABLE facts.notes ALTER COLUMN body SET STATISTICS 0;

-- A redacted version's entry says so, and the entries around it keep their
-- line counts; the rest is as 0051 made it.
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
           WHEN nl.lines = 0 THEN 'Removed the note on ' || n.thing_name
           WHEN n.person_id IS NULL AND n.version = 1 THEN 'Moved the asset''s notes to the note on ' || n.thing_name
           WHEN pl.lines = 0 THEN 'Wrote a note on ' || n.thing_name
           ELSE 'Edited the note on ' || n.thing_name
       END
           || CASE WHEN nl.lines = 0 THEN ''
                   ELSE ': ' || nl.lines || CASE WHEN nl.lines = 1 THEN ' line' ELSE ' lines' END
                        || CASE WHEN pl.lines = 0 THEN '' ELSE ', was ' || pl.lines END
              END
           || CASE WHEN n.warned THEN ', saved past a warning of a secret' ELSE '' END
           || CASE WHEN n.redacted_by IS NULL THEN '' ELSE ', its text redacted by change ' || n.redacted_by END,
       substring(n.thing FROM '^cluster:([0-9]+)$')::bigint,
       substring(n.thing FROM '^(?:kubernetes|workload):([0-9]+)(?::|$)')::bigint,
       substring(n.thing FROM '^asset:([0-9]+)$')::bigint
FROM history.note_edits n
LEFT JOIN history.note_edits p ON p.thing = n.thing AND p.version = n.version - 1
-- How many lines each version has, not counting a last line break; a
-- redacted version keeps the count it had.
CROSS JOIN LATERAL (SELECT coalesce(n.redacted_lines,
    array_length(string_to_array(rtrim(n.body, E'\n'), E'\n'), 1), 0) AS lines) nl
CROSS JOIN LATERAL (SELECT coalesce(p.redacted_lines,
    array_length(string_to_array(rtrim(p.body, E'\n'), E'\n'), 1), 0) AS lines) pl
) e;
