-- A machine Lanvoy knows through its management interface alone has no
-- operating system read yet: its address, system and start stay empty until
-- Lanvoy reaches one over SSH. Its serial number is half its hardware
-- identity, beside the system UUID.
ALTER TABLE live.machines
    ALTER COLUMN read_at DROP NOT NULL,
    ALTER COLUMN started_at DROP NOT NULL,
    ADD COLUMN serial_number text NOT NULL DEFAULT '';

-- The management interfaces of the machines, one per protocol: where each
-- answers, the certificate Lanvoy trusts there, Lanvoy's own account with
-- its password sealed, the system it manages and how it identifies it, and
-- what Lanvoy read last.
CREATE TABLE live.machine_interfaces (
    machine_id bigint NOT NULL REFERENCES live.machines (id),
    protocol text NOT NULL CHECK (protocol IN ('redfish')),
    address text NOT NULL UNIQUE,
    certificate text NOT NULL,
    username text NOT NULL,
    password bytea NOT NULL,
    system_path text NOT NULL,
    uuid text NOT NULL,
    serial_number text NOT NULL,
    connected_at timestamptz NOT NULL,
    connected_by bigint REFERENCES history.changes (id),
    -- Each round of reads: the power and the health of the whole system.
    read_at timestamptz,
    power text NOT NULL DEFAULT '',
    health text NOT NULL DEFAULT '',
    reachable boolean NOT NULL DEFAULT true,
    missed_reads integer NOT NULL DEFAULT 0 CHECK (missed_reads >= 0),
    read_error text NOT NULL DEFAULT '',
    -- The full read: the hardware, the firmware and the sensors, and why
    -- the last try failed, if it did.
    hardware jsonb,
    hardware_read_at timestamptz,
    hardware_error text NOT NULL DEFAULT '',
    PRIMARY KEY (machine_id, protocol)
);

-- A machine's management interface is lost and regained apart from its
-- operating system.
ALTER TABLE history.machine_reachability DROP CONSTRAINT machine_reachability_event_check;
ALTER TABLE history.machine_reachability ADD CONSTRAINT machine_reachability_event_check
    CHECK (event IN ('lost', 'regained', 'observed', 'interface lost', 'interface regained'));
