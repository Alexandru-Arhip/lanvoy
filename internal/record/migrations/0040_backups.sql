-- Backups, as design/features/storage-and-backups.md describes: what each
-- cluster's datastore keeps, the backup jobs Lanvoy keeps on clusters, the
-- runs their members report, and the backups the backup servers hold.

-- How many daily, weekly and monthly backups of each guest an attachment's
-- datastore keeps, which the backup server's prune job applies.
ALTER TABLE live.backup_attachments
    ADD COLUMN keep_daily   integer NOT NULL DEFAULT 7 CHECK (keep_daily >= 0),
    ADD COLUMN keep_weekly  integer NOT NULL DEFAULT 4 CHECK (keep_weekly >= 0),
    ADD COLUMN keep_monthly integer NOT NULL DEFAULT 6 CHECK (keep_monthly >= 0),
    ADD CONSTRAINT keeps_backups CHECK (keep_daily + keep_weekly + keep_monthly > 0);

-- A backup job Lanvoy keeps on a cluster, which the cluster runs as
-- lanvoy-<id>, to an attachment's storage: on the days of the week named,
-- at a time of day in the time zone of the members, which run it; covering
-- every guest, those on one member, or the guests chosen, by ID. written_at
-- is when Lanvoy last wrote it to the cluster, empty until it has.
-- missed_at is the run a member should have started and none did, or that
-- came while Lanvoy could not reach the backup server, with why; empty
-- once a run has backed up every guest the job covers.
CREATE TABLE live.backup_jobs (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    cluster_id    bigint NOT NULL REFERENCES live.clusters,
    attachment_id bigint NOT NULL REFERENCES live.backup_attachments,
    name          text NOT NULL CHECK (name <> ''),
    days          text[] NOT NULL CHECK (cardinality(days) BETWEEN 1 AND 7),
    at            text NOT NULL CHECK (at ~ '^[0-2][0-9]:[0-5][0-9]$'),
    time_zone     text NOT NULL,
    covers        text NOT NULL CHECK (covers IN ('all', 'member', 'guests')),
    member        text,
    guests        integer[] NOT NULL DEFAULT '{}',
    created_at    timestamptz NOT NULL,
    written_at    timestamptz,
    missed_at     timestamptz,
    missed_why    text NOT NULL DEFAULT '',
    UNIQUE (cluster_id, name),
    CONSTRAINT member_named CHECK ((covers = 'member') = (member IS NOT NULL)),
    CONSTRAINT guests_named CHECK ((covers = 'guests') = (cardinality(guests) > 0))
);
CREATE INDEX ON live.backup_jobs (attachment_id);

-- Since when each job has covered each guest, as the cluster's reads find
-- it: a guest is not stale before its job's first run could back it up.
CREATE TABLE live.backup_coverage (
    job_id     bigint NOT NULL REFERENCES live.backup_jobs ON DELETE CASCADE,
    machine_id bigint NOT NULL REFERENCES live.machines,
    since      timestamptz NOT NULL,
    PRIMARY KEY (job_id, machine_id)
);
CREATE INDEX ON live.backup_coverage (machine_id);

-- A run of a job on one member, as its backup task reports it: who started
-- it, the member's scheduler or Lanvoy, when, and once it ended, when, with
-- its exit status and the error it ended with outside any guest. Runs are
-- kept a year.
CREATE TABLE live.backup_runs (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    cluster_id bigint NOT NULL REFERENCES live.clusters,
    job_id     bigint NOT NULL REFERENCES live.backup_jobs ON DELETE CASCADE,
    member     text NOT NULL,
    upid       text NOT NULL,
    started_by text NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at   timestamptz,
    status     text NOT NULL DEFAULT '',
    error      text NOT NULL DEFAULT '',
    UNIQUE (cluster_id, upid)
);
CREATE INDEX ON live.backup_runs (job_id, started_at);

-- Each guest's result in a run: backed up, or why not.
CREATE TABLE live.backup_run_guests (
    run_id     bigint NOT NULL REFERENCES live.backup_runs ON DELETE CASCADE,
    guest_id   integer NOT NULL,
    machine_id bigint REFERENCES live.machines,
    ok         boolean NOT NULL,
    reason     text NOT NULL DEFAULT '',
    PRIMARY KEY (run_id, guest_id)
);
CREATE INDEX ON live.backup_run_guests (machine_id);

-- The backups an attachment's datastore holds, as the backup server lists
-- them: of a guest, by kind and ID, taken at a time; the guest as Lanvoy
-- knew it when it first read the backup, by its record, name and whether
-- Lanvoy built it, so a guest deleted since can be restored as new; the job
-- its notes name; its size and encryption; its last verification.
CREATE TABLE live.backups (
    attachment_id   bigint NOT NULL REFERENCES live.backup_attachments,
    kind            text NOT NULL CHECK (kind IN ('qemu', 'lxc')),
    guest_id        integer NOT NULL,
    taken_at        timestamptz NOT NULL,
    machine_id      bigint REFERENCES live.machines,
    guest_name      text NOT NULL,
    built           boolean NOT NULL,
    job_id          bigint REFERENCES live.backup_jobs ON DELETE SET NULL,
    notes           text NOT NULL DEFAULT '',
    size            bigint NOT NULL,
    encrypted       boolean NOT NULL,
    key_fingerprint text NOT NULL DEFAULT '',
    verified        text NOT NULL DEFAULT '' CHECK (verified IN ('', 'ok', 'failed')),
    verified_at     timestamptz,
    PRIMARY KEY (attachment_id, kind, guest_id, taken_at)
);
CREATE INDEX ON live.backups (machine_id);
