-- Approvals, as design/concepts/changes.md and design/concepts/access.md
-- describe, and whether a change is an access change, which always needs
-- one.

-- Changes recorded before this migration were none of them access changes.
-- New ones must say.
ALTER TABLE history.changes ADD COLUMN access boolean NOT NULL DEFAULT false;
ALTER TABLE history.changes ALTER COLUMN access DROP DEFAULT;

-- One approval per change; it covers exactly the steps the change's preview
-- showed, which cannot be edited.
CREATE TABLE history.approvals (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at   timestamptz NOT NULL,
    change_id     bigint NOT NULL UNIQUE REFERENCES history.changes,
    approved_by   bigint NOT NULL REFERENCES accounts.people,
    -- An admin who approves their own change gives a reason, and the
    -- approval is marked as theirs for the other admins to see.
    self_approval boolean NOT NULL,
    reason        text NOT NULL DEFAULT '',
    CHECK (NOT self_approval OR reason <> '')
);
CALL history.guard('history.approvals');
