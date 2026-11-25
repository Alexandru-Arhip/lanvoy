-- The certificates Lanvoy serves, as design/concepts/security.md describes:
-- the one made at setup, and those an admin gives. Each private key is a
-- secret, encrypted with the data key, so a copied disk reveals none.
CREATE TABLE facts.certificates (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- The certificate, then its intermediates, in PEM.
    chain       text NOT NULL,
    private_key bytea NOT NULL,
    fingerprint text NOT NULL UNIQUE,
    names       text[] NOT NULL,
    issuer      text NOT NULL,
    not_before  timestamptz NOT NULL,
    not_after   timestamptz NOT NULL,
    added_at    timestamptz NOT NULL,
    -- When it was first served; one never served is forgotten after a day.
    served_at   timestamptz
);

-- The certificate Lanvoy serves now.
CREATE TABLE facts.served_certificate (
    only_one       boolean PRIMARY KEY DEFAULT true CHECK (only_one),
    certificate_id bigint NOT NULL REFERENCES facts.certificates
);
