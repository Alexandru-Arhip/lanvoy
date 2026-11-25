-- Changes, as design/concepts/changes.md describes. A change, the steps its
-- preview showed, each run and each step's progress are history: rows are
-- only added. The locks of running changes are the step engine's working
-- state, kept apart from the record.

CREATE TABLE history.changes (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at  timestamptz NOT NULL,
    requested_by bigint NOT NULL REFERENCES accounts.people,
    -- The kind of action and its parameters, from which a retry rebuilds
    -- the steps.
    action       text NOT NULL,
    parameters   jsonb NOT NULL,
    -- What the change acts on, locked while it runs.
    targets      text[] NOT NULL CHECK (cardinality(targets) > 0)
);
CALL history.guard('history.changes');

-- The steps the preview showed, in order, with their effects.
CREATE TABLE history.change_steps (
    change_id   bigint NOT NULL REFERENCES history.changes,
    position    integer NOT NULL CHECK (position > 0),
    recorded_at timestamptz NOT NULL,
    name        text NOT NULL,
    stops       text[] NOT NULL,
    destroys    text[] NOT NULL,
    undoable    boolean NOT NULL,
    PRIMARY KEY (change_id, position)
);
CALL history.guard('history.change_steps');

-- Each run of a change: the first, then every retry.
CREATE TABLE history.change_runs (
    change_id   bigint NOT NULL REFERENCES history.changes,
    attempt     integer NOT NULL CHECK (attempt > 0),
    recorded_at timestamptz NOT NULL,
    started_by  bigint NOT NULL REFERENCES accounts.people,
    PRIMARY KEY (change_id, attempt)
);
CALL history.guard('history.change_runs');

-- Each step's progress, one row per event, written as it happens, so a
-- change cut off by stopping Lanvoy shows where it stood.
CREATE TABLE history.step_events (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at timestamptz NOT NULL,
    change_id   bigint NOT NULL,
    attempt     integer NOT NULL,
    position    integer NOT NULL,
    event       text NOT NULL
        CHECK (event IN ('started', 'already_done', 'succeeded', 'failed', 'interrupted')),
    reason      text NOT NULL DEFAULT '',
    FOREIGN KEY (change_id, attempt) REFERENCES history.change_runs,
    FOREIGN KEY (change_id, position) REFERENCES history.change_steps
);
CALL history.guard('history.step_events');
CREATE INDEX ON history.step_events (change_id, id);

-- The step engine's working state: not part of the record, and kept only
-- while it holds.
CREATE SCHEMA engine;
GRANT USAGE ON SCHEMA engine TO lanvoy;
ALTER DEFAULT PRIVILEGES IN SCHEMA engine
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO lanvoy;

-- What running changes act on; a target has one lock at most.
CREATE TABLE engine.locks (
    target    text PRIMARY KEY,
    change_id bigint NOT NULL,
    attempt   integer NOT NULL,
    FOREIGN KEY (change_id, attempt) REFERENCES history.change_runs
);
