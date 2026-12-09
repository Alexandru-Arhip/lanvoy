-- Kubernetes clusters, as design/features/containers.md describes: a cluster
-- Lanvoy connected, by the name an engineer gave it, its identity, the UID
-- of its kube-system namespace, the address of its API, the certificate
-- authority Lanvoy trusts there, the token of Lanvoy's own account, sealed,
-- and what Lanvoy read last of it.
CREATE TABLE live.kubernetes_clusters (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name         text NOT NULL UNIQUE,
    platform_id  text NOT NULL UNIQUE,
    server       text NOT NULL,
    authority    text NOT NULL,
    token_secret bytea,
    connected_at timestamptz NOT NULL,
    connected_by bigint REFERENCES history.changes,
    read_at      timestamptz,
    read         jsonb,
    reachable    boolean NOT NULL DEFAULT true,
    missed_reads integer NOT NULL DEFAULT 0 CHECK (missed_reads >= 0),
    read_error   text NOT NULL DEFAULT ''
);
