-- The addresses Lanvoy sees in use, as design/features/network.md describes:
-- in the neighbor tables of the machines it manages, on their own
-- interfaces, and in probes and scans, each with the MAC that answered, when
-- one did. An address unseen for seven days drops out.
CREATE TABLE live.seen_addresses (
    address    inet NOT NULL,
    mac        text NOT NULL,
    seen_by    bigint REFERENCES live.machines,
    how        text NOT NULL CHECK (how IN ('neighbor', 'own', 'probe', 'scan')),
    first_seen timestamptz NOT NULL,
    last_seen  timestamptz NOT NULL,
    PRIMARY KEY (address, mac)
);

-- Scanning, which an admin switches on per subnet, and when each subnet was
-- last scanned.
ALTER TABLE facts.subnets ADD COLUMN scanning boolean NOT NULL DEFAULT false;
CREATE TABLE live.subnet_scans (
    subnet     bigint PRIMARY KEY REFERENCES facts.subnets ON DELETE CASCADE,
    scanned_at timestamptz NOT NULL
);

-- Ranges seen on machines that an engineer dismissed as no part of the plan.
CREATE TABLE facts.dismissed_ranges (
    network cidr PRIMARY KEY
);
