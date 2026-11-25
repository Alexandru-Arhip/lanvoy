-- Operating machines: the company's emergency keys, an entered fact that
-- adopting puts on every machine, and changes made to undo others, as
-- design/concepts/changes.md describes.

-- Each key is one authorized_keys line: public, so no secret.
CREATE TABLE facts.emergency_keys (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    public_key text NOT NULL UNIQUE,
    added_at   timestamptz NOT NULL
);

-- A change made to undo another names it.
ALTER TABLE history.changes ADD COLUMN undoes bigint REFERENCES history.changes;
