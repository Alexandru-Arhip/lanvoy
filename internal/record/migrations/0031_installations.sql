-- Whether the last full read found a CD the management interface offers as
-- virtual media, which inspecting and installing over Redfish need; NULL
-- until read.
ALTER TABLE live.machine_interfaces
    ADD COLUMN virtual_media boolean;

-- What Lanvoy's boot image last read of each machine: its hardware
-- identity, the card that reached the gateway, its network cards and its
-- disks, which the install form offers.
CREATE TABLE live.inspections (
    machine_id   bigint PRIMARY KEY REFERENCES live.machines (id) ON DELETE CASCADE,
    inspected_at timestamptz NOT NULL,
    report       jsonb NOT NULL
);
