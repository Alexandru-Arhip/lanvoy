-- Machines, as design/concepts/model.md describes, and how Lanvoy signs in to
-- them. The credentials a person gives to connect a machine wait, encrypted,
-- in the engine's working state until Lanvoy's own account works.

CREATE TABLE live.machines (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- What the machine is: its system UUID. Its address and host name are
    -- labels, so changing them never splits its history.
    system_uuid  uuid NOT NULL UNIQUE,
    address      text NOT NULL,
    state        text NOT NULL CHECK (state IN ('observed', 'adopted', 'built')),
    connected_at timestamptz NOT NULL,

    -- What Lanvoy last read from it, and when.
    read_at      timestamptz NOT NULL,
    host_name    text NOT NULL,
    distribution text NOT NULL,
    version      text NOT NULL,
    kernel       text NOT NULL,
    started_at   timestamptz NOT NULL,
    time_zone    text NOT NULL
);

-- Lanvoy's own account on each machine: a key of its own for that machine,
-- encrypted, and the host key the machine showed when it was connected.
CREATE TABLE live.machine_access (
    machine_id  bigint PRIMARY KEY REFERENCES live.machines,
    username    text NOT NULL,
    private_key bytea NOT NULL,
    host_key    text NOT NULL
);

-- Credentials given to connect a machine, encrypted, found by the handle the
-- connecting change names. They go once Lanvoy's own account works, or after
-- a day.
CREATE TABLE engine.given_credentials (
    handle   uuid PRIMARY KEY,
    secret   bytea NOT NULL,
    given_at timestamptz NOT NULL
);
