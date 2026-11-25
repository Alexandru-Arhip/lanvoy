-- Accounts, their second factors and sessions, as design/concepts/access.md
-- and design/concepts/security.md describe, with the history of accounts
-- created and of sign-in locks.

-- One account per person. The user name becomes the person's account on the
-- machines their scopes cover, so it follows Linux's rules for account names.
CREATE TABLE accounts.accounts (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    person_id       bigint NOT NULL UNIQUE REFERENCES accounts.people,
    username        text NOT NULL UNIQUE CHECK (username ~ '^[a-z][a-z0-9_-]{0,31}$'),
    role            text NOT NULL CHECK (role IN ('engineer', 'admin')),
    password_hash   text NOT NULL,
    created_at      timestamptz NOT NULL,
    disabled_at     timestamptz,

    -- Failed sign-ins in a row, and what they impose on the next attempt.
    failed_sign_ins integer NOT NULL DEFAULT 0 CHECK (failed_sign_ins >= 0),
    next_attempt_at timestamptz,
    locked_until    timestamptz
);

-- Authenticator apps. The secret is encrypted, bound to its account.
CREATE TABLE accounts.authenticators (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    account_id     bigint NOT NULL REFERENCES accounts.accounts,
    secret         bytea NOT NULL,
    -- The time step of the last code accepted, so each code works once.
    last_used_step bigint NOT NULL DEFAULT 0,
    created_at     timestamptz NOT NULL
);
CREATE INDEX ON accounts.authenticators (account_id);

-- Sessions, found by the hash of their token; the token itself is never
-- stored, so a copy of the database cannot take one over.
CREATE TABLE accounts.sessions (
    token_hash     bytea PRIMARY KEY,
    account_id     bigint NOT NULL REFERENCES accounts.accounts,
    started_at     timestamptz NOT NULL,
    last_active_at timestamptz NOT NULL
);
CREATE INDEX ON accounts.sessions (account_id);

CREATE TABLE history.account_creations (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at timestamptz NOT NULL,
    person_id   bigint NOT NULL REFERENCES accounts.people,
    role        text NOT NULL,
    -- Empty when the account was created on the Lanvoy machine's command line.
    created_by  bigint REFERENCES accounts.people
);
CALL history.guard('history.account_creations');

CREATE TABLE history.sign_in_locks (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    recorded_at  timestamptz NOT NULL,
    person_id    bigint NOT NULL REFERENCES accounts.people,
    locked_until timestamptz NOT NULL
);
CALL history.guard('history.sign_in_locks');
