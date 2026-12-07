import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { binary, when } from "../format";

type Machine = Schemas["Machine"];
type BackupServerData = Schemas["BackupServer"];
type Attachment = Schemas["BackupAttachment"];
type BackupKey = Schemas["BackupKey"];

/** The name a machine's read gives Proxmox Backup Server. */
const product = "Proxmox Backup Server";

/** A datastore's space: what is used of its size, and how full it is. */
function spaceText(d: Schemas["Datastore"]): string {
  if (d.error) {
    return `not known: ${d.error}`;
  }
  if (d.total === 0) {
    return "not known";
  }
  const full = Math.floor((d.used / d.total) * 100);
  return `${binary(d.used)} of ${binary(d.total)} used, ${String(full)}% full`;
}

/** Where a key's printable copy stands, as its attachment's row says it. */
function keyText(a: Attachment): string {
  if (!a.attached) {
    return "attaching has not finished; preview attaching again to take it up where it stopped";
  }
  if (a.keyShownAt) {
    return `its printable copy was opened by ${a.keyFor ?? "the person who attached it"} on ${when(a.keyShownAt)}; no one sees it again`;
  }
  return `its printable copy waits for ${a.keyFor ?? "the person who attached it"} to open it, once`;
}

/** A QR code drawn from its rows of modules, with the quiet zone of four modules around it that readers need. */
function QRCode({ rows }: { rows: string[] }) {
  const size = rows.length + 8;
  let path = "";
  rows.forEach((row, y) => {
    for (let x = 0; x < row.length; x++) {
      if (row.charAt(x) === "1") {
        path += `M${String(x + 4)} ${String(y + 4)}h1v1h-1z`;
      }
    }
  });
  return (
    <svg
      viewBox={`0 0 ${String(size)} ${String(size)}`}
      width="240"
      height="240"
      role="img"
      aria-label="The key as a QR code"
      shapeRendering="crispEdges"
    >
      <rect width={size} height={size} fill="#fff" />
      <path d={path} fill="#000" />
    </svg>
  );
}

/** The printable copy of a key, which Lanvoy shows this once. */
function KeyCopy({ k, onDone }: { k: BackupKey; onDone: () => void }) {
  return (
    <section className="key-copy" data-testid="key-copy">
      <h2>The key that encrypts the backups of the cluster {k.cluster}</h2>
      <p role="alert">
        This is the only time anyone sees this key. Print it and keep the paper
        offline: with it, the cluster&apos;s backups can be restored without
        Lanvoy. Lanvoy keeps it sealed, recoverable only through its own backups
        with the recovery key.
      </p>
      <table>
        <tbody>
          <tr>
            <th>Backup server</th>
            <td>{k.server}</td>
          </tr>
          <tr>
            <th>Datastore</th>
            <td>{k.datastore}</td>
          </tr>
          <tr>
            <th>Storage on the cluster</th>
            <td>{k.storage}</td>
          </tr>
          <tr>
            <th>Created</th>
            <td>{when(k.createdAt)}</td>
          </tr>
          <tr>
            <th>Fingerprint</th>
            <td data-testid="key-fingerprint">{k.fingerprint}</td>
          </tr>
        </tbody>
      </table>
      <QRCode rows={k.qr} />
      <pre data-testid="key-text">{k.text}</pre>
      <p className="no-print">
        <button
          type="button"
          onClick={() => {
            window.print();
          }}
        >
          Print
        </button>{" "}
        <button type="button" onClick={onDone}>
          I have kept it
        </button>
      </p>
    </section>
  );
}

/** Attaching the backup server to a cluster, previewed as a change: the cluster, and the pool its datastore lives on. */
function AttachForm({ b }: { b: BackupServerData }) {
  const navigate = useNavigate();
  const clusters = $api.useQuery("get", "/clusters");
  const path = { params: { path: { machine: b.machine } } };
  const pools = $api.useQuery(
    "get",
    "/machines/{machine}/backup-server/pools",
    path,
  );
  const attach = $api.useMutation(
    "post",
    "/machines/{machine}/backup-server/attachments",
    {
      onSuccess: (p) =>
        navigate({ to: "/changes/$change", params: { change: p.change } }),
    },
  );
  const [cluster, setCluster] = useState<number | undefined>();
  const [pool, setPool] = useState("");
  const [daily, setDaily] = useState(7);
  const [weekly, setWeekly] = useState(4);
  const [monthly, setMonthly] = useState(6);
  const attached = new Set(
    b.attachments.filter((a) => a.attached).map((a) => a.cluster),
  );
  const offered = (clusters.data ?? []).filter((c) => !attached.has(c.id));
  const chosen = cluster ?? offered[0]?.id;
  if (offered.length === 0) {
    return null;
  }
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    if (chosen === undefined) {
      return;
    }
    attach.mutate({
      ...path,
      body: {
        cluster: chosen,
        ...(pool ? { pool } : {}),
        keepDaily: daily,
        keepWeekly: weekly,
        keepMonthly: monthly,
      },
    });
  };
  return (
    <>
      <h3>Attach to a cluster</h3>
      <p>
        Creates a datastore named after the cluster, with daily verification,
        and adds it to the cluster as storage that every member must reach.
        Backups are encrypted before they leave the cluster, with a key whose
        printable copy you open once.
      </p>
      <form onSubmit={submit} data-testid="attach-backup-server">
        <label>
          Cluster{" "}
          <select
            value={chosen}
            onChange={(e) => {
              setCluster(Number(e.target.value));
            }}
          >
            {offered.map((c) => (
              <option key={c.id} value={c.id}>
                {c.name}
              </option>
            ))}
          </select>
        </label>
        <label>
          ZFS pool for the datastore{" "}
          <select
            value={pool}
            onChange={(e) => {
              setPool(e.target.value);
            }}
          >
            <option value="">
              {pools.data?.default
                ? `${pools.data.default}, which it runs from`
                : "the first it has"}
            </option>
            {(pools.data?.pools ?? [])
              .filter((p) => p !== pools.data?.default)
              .map((p) => (
                <option key={p} value={p}>
                  {p}
                </option>
              ))}
          </select>
        </label>
        {pools.isError && <p role="alert">{message(pools.error)}</p>}
        <fieldset>
          <legend>Backups kept of each guest</legend>
          {(
            [
              ["Daily", daily, setDaily],
              ["Weekly", weekly, setWeekly],
              ["Monthly", monthly, setMonthly],
            ] as const
          ).map(([label, value, set]) => (
            <label key={label}>
              {label}{" "}
              <input
                type="number"
                min={0}
                value={value}
                onChange={(e) => {
                  set(Number(e.target.value));
                }}
              />
            </label>
          ))}
        </fieldset>
        <button type="submit" disabled={attach.isPending}>
          Preview attaching
        </button>
      </form>
      {attach.isError && <p role="alert">{message(attach.error)}</p>}
    </>
  );
}

/** A backup server's datastores, the clusters it is attached to, and attaching it to another. */
function Connected({ b }: { b: BackupServerData }) {
  const [copy, setCopy] = useState<BackupKey | undefined>();
  const open = $api.useMutation(
    "post",
    "/machines/{machine}/backup-server/attachments/{cluster}/key",
    { onSuccess: setCopy },
  );
  if (copy) {
    return (
      <KeyCopy
        k={copy}
        onDone={() => {
          setCopy(undefined);
        }}
      />
    );
  }
  return (
    <section data-testid="backup-server">
      <h2>Backup server</h2>
      <p>
        Connected {when(b.connectedAt)}, trusting its certificate alone, SHA-256{" "}
        {b.fingerprint}. Datastores read {when(b.readAt)}.
        {b.readError && ` The last read failed: ${b.readError}`}
      </p>
      {b.datastores.length === 0 ? (
        <p>It has no datastore yet.</p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>Datastore</th>
              <th>Path</th>
              <th>Space</th>
              <th>Backups of</th>
            </tr>
          </thead>
          <tbody>
            {b.datastores.map((d) => (
              <tr key={d.name}>
                <td>{d.name}</td>
                <td>{d.path}</td>
                <td>{spaceText(d)}</td>
                <td>{d.cluster ? `the cluster ${d.cluster}` : "—"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {b.attachments.map((a) => (
        <p key={a.cluster} data-testid="backup-attachment">
          Attached to the cluster {a.clusterName} as the storage {a.storage}, in
          the datastore {a.datastore}, encrypted with the key {a.keyFingerprint}
          : {keyText(a)}.{" "}
          {a.keyYours && (
            <button
              type="button"
              disabled={open.isPending}
              onClick={() => {
                open.mutate({
                  params: { path: { machine: b.machine, cluster: a.cluster } },
                });
              }}
            >
              Open the printable copy of the key
            </button>
          )}
        </p>
      ))}
      {open.isError && <p role="alert">{message(open.error)}</p>}
      <AttachForm b={b} />
    </section>
  );
}

/** A machine running Proxmox Backup Server: connecting it as a backup server, or what it holds once connected. */
export function MachineBackupServer({ m }: { m: Machine }) {
  const navigate = useNavigate();
  const runs = m.osReached && m.products.some((p) => p.name === product);
  const path = { params: { path: { machine: m.id } } };
  const server = $api.useQuery(
    "get",
    "/machines/{machine}/backup-server",
    path,
    { enabled: runs },
  );
  const connect = $api.useMutation(
    "post",
    "/machines/{machine}/backup-server",
    {
      onSuccess: (p) =>
        navigate({ to: "/changes/$change", params: { change: p.change } }),
    },
  );
  if (!runs || server.isPending) {
    return null;
  }
  if (server.data) {
    return <Connected b={server.data} />;
  }
  return (
    <section data-testid="backup-server">
      <h2>Backup server</h2>
      <p>
        It runs Proxmox Backup Server. Connecting it creates Lanvoy&apos;s own
        account there, with an API token, and trusts its certificate alone; an
        access change.
      </p>
      <button
        type="button"
        disabled={connect.isPending}
        onClick={() => {
          connect.mutate(path);
        }}
      >
        Preview connecting it as a backup server
      </button>
      {connect.isError && <p role="alert">{message(connect.error)}</p>}
    </section>
  );
}
