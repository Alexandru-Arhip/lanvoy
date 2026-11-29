-- IPMI interfaces beside Redfish ones. A machine has one management
-- interface, whatever its protocol: most interfaces that speak both share
-- their accounts, so a second one would set the password the first keeps.
ALTER TABLE live.machine_interfaces DROP CONSTRAINT machine_interfaces_protocol_check;
ALTER TABLE live.machine_interfaces ADD CONSTRAINT machine_interfaces_protocol_check
    CHECK (protocol IN ('redfish', 'ipmi'));
ALTER TABLE live.machine_interfaces DROP CONSTRAINT machine_interfaces_pkey;
ALTER TABLE live.machine_interfaces ADD PRIMARY KEY (machine_id);

-- The cipher suite an IPMI interface signs and encrypts with, chosen when
-- it is connected; Redfish trusts a certificate in its place, and IPMI
-- manages no system by path.
ALTER TABLE live.machine_interfaces ADD COLUMN cipher_suite smallint CHECK (cipher_suite IN (3, 17));
ALTER TABLE live.machine_interfaces ADD CONSTRAINT machine_interfaces_protection_check
    CHECK (CASE protocol
               WHEN 'ipmi' THEN cipher_suite IS NOT NULL AND certificate = '' AND system_path = ''
               ELSE cipher_suite IS NULL AND certificate <> ''
           END);
