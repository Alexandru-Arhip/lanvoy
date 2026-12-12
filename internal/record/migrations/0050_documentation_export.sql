-- The documentation's daily export, as design/features/documentation.md
-- describes: to a file server over SFTP or to S3-compatible storage, at a
-- time an admin sets, its state kept so a failed export is tried again and
-- flagged.

-- The key Lanvoy signs in to a file server with, made once; its public half
-- is installed on the server, so no password is kept.
CREATE TABLE facts.export_key (
    only_one    boolean PRIMARY KEY DEFAULT true CHECK (only_one),
    public_key  text NOT NULL,
    private_key bytea NOT NULL,
    created_at  timestamptz NOT NULL
);

-- Settings given for a change that sets the daily export, as the mail
-- settings are: kept by id, the current ones named apart, the ones a change
-- never used swept away. Turned off, the export keeps its place.
CREATE TABLE facts.export_settings (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    enabled     boolean NOT NULL,
    at_time     text NOT NULL CHECK (at_time ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$'),
    kind        text NOT NULL CHECK (kind IN ('sftp', 's3')),
    -- A file server over SFTP: its host key, pinned, in authorized_keys
    -- form.
    host        text NOT NULL DEFAULT '',
    port        integer NOT NULL DEFAULT 22 CHECK (port BETWEEN 1 AND 65535),
    username    text NOT NULL DEFAULT '',
    folder      text NOT NULL DEFAULT '',
    host_key    text NOT NULL DEFAULT '',
    -- S3-compatible storage, its secret key sealed.
    endpoint    text NOT NULL DEFAULT '',
    bucket      text NOT NULL DEFAULT '',
    prefix      text NOT NULL DEFAULT '',
    access_key  text NOT NULL DEFAULT '',
    secret_key  bytea,
    authority   text NOT NULL DEFAULT '',
    added_at    timestamptz NOT NULL,
    used_at     timestamptz,
    CHECK (kind <> 'sftp' OR (host <> '' AND username <> '' AND host_key <> '')),
    CHECK (kind <> 's3' OR (endpoint <> '' AND bucket <> '' AND access_key <> '' AND secret_key IS NOT NULL))
);

CREATE TABLE facts.current_export_settings (
    only_one    boolean PRIMARY KEY DEFAULT true CHECK (only_one),
    settings_id bigint NOT NULL REFERENCES facts.export_settings
);

-- How the daily export went: its last attempt and why it failed, and the
-- last export written.
CREATE TABLE live.export_state (
    only_one     boolean PRIMARY KEY DEFAULT true CHECK (only_one),
    attempted_at timestamptz,
    error        text NOT NULL DEFAULT '',
    written_at   timestamptz,
    written      text NOT NULL DEFAULT ''
);
