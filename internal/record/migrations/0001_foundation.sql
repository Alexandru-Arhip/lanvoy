-- The record's foundation, as design/concepts/record.md and
-- design/architecture.md describe it.
--
-- Each part of the record has its own schema, and the schema decides what
-- the core's role, lanvoy, may do with the tables in it. Every object
-- belongs to lanvoy_owner, which only migrations act as.

CREATE SCHEMA live;     -- What Lanvoy reads from the infrastructure.
CREATE SCHEMA facts;    -- What engineers enter.
CREATE SCHEMA history;  -- What happened; only ever added to.
CREATE SCHEMA accounts; -- People, their accounts and their names.

GRANT USAGE ON SCHEMA live, facts, history, accounts TO lanvoy;

-- The core gets its rights on each table as the table is created, so none
-- depends on a grant someone must remember.
ALTER DEFAULT PRIVILEGES IN SCHEMA live, facts, accounts
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO lanvoy;
ALTER DEFAULT PRIVILEGES IN SCHEMA history
    GRANT SELECT, INSERT ON TABLES TO lanvoy;

-- No role may call a function or procedure unless it is granted.
ALTER DEFAULT PRIVILEGES REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;

-- History is only added to. The core's role lacks the right to update or
-- delete it; this guard also refuses the owner, and a delete cascading from
-- another table, which runs with the owner's rights.
CREATE FUNCTION history.refuse_edit() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog
AS $$
BEGIN
    RAISE EXCEPTION 'history is only added to: % on %.% refused',
        TG_OP, TG_TABLE_SCHEMA, TG_TABLE_NAME
        USING ERRCODE = 'insufficient_privilege';
END;
$$;

-- The database, not the core, sets when each entry was recorded.
CREATE FUNCTION history.stamp() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path = pg_catalog
AS $$
BEGIN
    NEW.recorded_at := now();
    RETURN NEW;
END;
$$;

-- Every history table has a recorded_at column and is guarded as it is
-- created:
--
--     CALL history.guard('history.example');
CREATE PROCEDURE history.guard(target regclass)
    LANGUAGE plpgsql
    SET search_path = pg_catalog
AS $$
BEGIN
    IF NOT EXISTS (
        SELECT FROM pg_attribute
        WHERE attrelid = target
          AND attname = 'recorded_at'
          AND atttypid = 'timestamptz'::regtype
          AND NOT attisdropped
    ) THEN
        RAISE EXCEPTION 'history table % has no recorded_at timestamptz column', target;
    END IF;

    EXECUTE format('CREATE TRIGGER stamp BEFORE INSERT ON %s '
        'FOR EACH ROW EXECUTE FUNCTION history.stamp()', target);
    EXECUTE format('CREATE TRIGGER refuse_edit BEFORE UPDATE OR DELETE ON %s '
        'FOR EACH ROW EXECUTE FUNCTION history.refuse_edit()', target);
    EXECUTE format('CREATE TRIGGER refuse_truncate BEFORE TRUNCATE ON %s '
        'FOR EACH STATEMENT EXECUTE FUNCTION history.refuse_edit()', target);
END;
$$;

-- Every name the history refers to: people with accounts, and the user
-- names platforms report for outside changes. History keeps only the id,
-- so a name can be replaced where the law requires it, as
-- design/concepts/security.md describes, without editing history.
CREATE TABLE accounts.people (
    id   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text NOT NULL CHECK (name <> '')
);
