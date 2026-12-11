-- Capacity, as design/features/dashboard.md describes it.

-- Each cluster's last reckoning: whether its other members could hold every
-- guest of its largest member, as its maintenance would move them, and why
-- not, with the figures. A cluster of one has none.
CREATE TABLE live.cluster_reckonings (
    cluster_id  bigint PRIMARY KEY REFERENCES live.clusters ON DELETE CASCADE,
    member      text NOT NULL,
    holds       boolean NOT NULL,
    why         text NOT NULL,
    reckoned_at timestamptz NOT NULL,
    CHECK (holds = (why = ''))
);
