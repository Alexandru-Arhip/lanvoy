import { Link } from "@tanstack/react-router";
import { Fragment } from "react";

import type { Schemas } from "../api/client";
import { binary, when } from "../format";
import { CreatePool, PoolActions } from "./PoolForms";

type Status = Schemas["ClusterStatus"];

/** The guests on a storage or pool, each a link to its machine; "none" for none. */
function Guests({ guests }: { guests: Schemas["StorageGuest"][] }) {
  if (guests.length === 0) {
    return <>none</>;
  }
  return (
    <>
      {guests.map((g, i) => (
        <Fragment key={g.machine}>
          {i > 0 && ", "}
          <Link to="/machines/$machine" params={{ machine: g.machine }}>
            {g.name}
          </Link>
        </Fragment>
      ))}
    </>
  );
}

/** Where a storage stands on each member that may use it. */
function membersText(s: Schemas["ClusterStorage"]): string {
  if (s.disabled) {
    return "switched off";
  }
  return s.members.map((m) => `${m.member}: ${m.state}`).join(", ") || "none";
}

/** A storage's space: once for a shared one, which every member sees alike; on each member otherwise. */
function spaceText(s: Schemas["ClusterStorage"]): string {
  const read = s.members.filter((m) => m.size > 0);
  const first = read.at(0);
  if (!first) {
    return "not known";
  }
  if (s.shared) {
    return `${binary(first.used)} of ${binary(first.size)}`;
  }
  return read
    .map((m) => `${m.member}: ${binary(m.used)} of ${binary(m.size)}`)
    .join(", ");
}

/** What part of a whole is used, as "25%". */
function percent(used: number, size: number): string {
  return size > 0 ? `${String(Math.round((used / size) * 100))}%` : "none";
}

/** The errors a disk met, as "3 checksum"; empty for none. */
function diskErrors(d: Schemas["PoolDisk"]): string {
  return [
    d.read > 0 ? `${String(d.read)} read` : "",
    d.write > 0 ? `${String(d.write)} write` : "",
    d.checksum > 0 ? `${String(d.checksum)} checksum` : "",
  ]
    .filter((e) => e !== "")
    .join(", ");
}

function diskText(d: Schemas["PoolDisk"]): string {
  const errors = diskErrors(d);
  return [
    d.group ? `${d.group}: ` : "",
    d.name,
    d.message ? ` (${d.message})` : "",
    ` ${d.state}`,
    errors ? `, errors: ${errors}` : "",
  ].join("");
}

/** A pool's last scrub or resilver, as read; what ZFS wrote when it could not be read. */
function checkText(p: Schemas["ClusterPool"]): string {
  const c = p.lastCheck;
  if (!c) {
    return p.scan ?? "none yet";
  }
  if (c.inProgress) {
    return `${c.kind} in progress since ${when(c.at)}`;
  }
  if (c.canceled) {
    return `${c.kind} canceled on ${when(c.at)}`;
  }
  return `${c.kind} on ${when(c.at)}: repaired ${c.repaired}, ${String(c.errors)} ${c.errors === 1 ? "error" : "errors"} left`;
}

function healthText(p: Schemas["ClusterPool"]): string {
  return [
    p.health,
    p.status ? `: ${p.status}` : "",
    p.errors !== "No known data errors" ? ` ${p.errors}.` : "",
    p.action ? ` ZFS advises: ${p.action}` : "",
  ].join("");
}

/** A cluster's storage, as design/features/storage-and-backups.md describes: each storage it defines, its members' ZFS pools and LVM, and its own Ceph; and, while the cluster takes changes, its pools' actions. */
export function ClusterStorage({
  cluster,
  status,
}: {
  cluster: Schemas["Cluster"];
  status: Status;
}) {
  const unread = status.storageReads.filter((r) => r.error);
  const operable = cluster.reachable && status.majority;
  return (
    <>
      <h2>Storage</h2>
      {unread.map((r) => (
        <p
          role="status"
          key={r.member}
          data-testid={`storage-read-${r.member}`}
        >
          The storage of {r.member} is not current: {r.error}.{" "}
          {r.readAt
            ? `What shows of it was read on ${when(r.readAt)}.`
            : "It was never read."}
        </p>
      ))}
      <table data-testid="storage">
        <thead>
          <tr>
            <th>Storage</th>
            <th>Type</th>
            <th>Backing</th>
            <th>Members</th>
            <th>Space</th>
            <th>Guests</th>
          </tr>
        </thead>
        <tbody>
          {status.storage.map((s) => (
            <tr key={s.name} data-testid={`storage-${s.name}`}>
              <td>{s.name}</td>
              <td>
                {s.type}
                {s.shared ? ", shared" : ""}
              </td>
              <td>{s.backing}</td>
              <td>{membersText(s)}</td>
              <td>{spaceText(s)}</td>
              <td>
                <Guests guests={s.guests} />
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {status.pools.length > 0 && (
        <>
          <h3>ZFS pools</h3>
          <table data-testid="pools">
            <thead>
              <tr>
                <th>Pool</th>
                <th>Member</th>
                <th>Health</th>
                <th>Disks</th>
                <th>Last check</th>
                <th>Space</th>
                <th>Guests</th>
                {operable && <th>Actions</th>}
              </tr>
            </thead>
            <tbody>
              {status.pools.map((p) => (
                <tr
                  key={`${p.member}/${p.name}`}
                  data-testid={`pool-${p.member}-${p.name}`}
                >
                  <td>{p.name}</td>
                  <td>{p.member}</td>
                  <td>{healthText(p)}</td>
                  <td>
                    <ul>
                      {p.disks.map((d) => (
                        <li key={`${d.group ?? ""}/${d.name}`}>
                          {diskText(d)}
                        </li>
                      ))}
                    </ul>
                  </td>
                  <td>{checkText(p)}</td>
                  <td>
                    {binary(p.used)} of {binary(p.size)}, {binary(p.free)} free
                  </td>
                  <td>
                    <Guests guests={p.guests} />
                  </td>
                  {operable && (
                    <td>
                      <PoolActions cluster={cluster} pool={p} />
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
      {operable && <CreatePool cluster={cluster} />}
      {(status.volumeGroups.length > 0 || status.thinPools.length > 0) && (
        <>
          <h3>LVM</h3>
          <table data-testid="lvm">
            <thead>
              <tr>
                <th>Volume group or thin pool</th>
                <th>Member</th>
                <th>Used</th>
              </tr>
            </thead>
            <tbody>
              {status.volumeGroups.map((vg) => (
                <tr
                  key={`${vg.member}/${vg.name}`}
                  data-testid={`vg-${vg.member}-${vg.name}`}
                >
                  <td>{vg.name}</td>
                  <td>{vg.member}</td>
                  <td>
                    {binary(vg.size - vg.free)} of {binary(vg.size)}
                  </td>
                </tr>
              ))}
              {status.thinPools.map((tp) => (
                <tr
                  key={`${tp.member}/${tp.volumeGroup}/${tp.name}`}
                  data-testid={`thin-${tp.member}-${tp.volumeGroup}-${tp.name}`}
                >
                  <td>
                    {tp.volumeGroup}/{tp.name}
                  </td>
                  <td>{tp.member}</td>
                  <td>
                    data {binary(tp.used)} of {binary(tp.size)}, metadata{" "}
                    {percent(tp.metadataUsed, tp.metadataSize)} of{" "}
                    {binary(tp.metadataSize)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
      {status.ceph && (
        <p data-testid="ceph">
          Ceph: {status.ceph.health || "not read yet"}
          {status.ceph.checks.length > 0
            ? `: ${status.ceph.checks.join("; ")}`
            : ""}
          .
          {status.ceph.error
            ? ` Not current, as read on ${when(status.ceph.readAt)}: ${status.ceph.error}.`
            : ""}
        </p>
      )}
    </>
  );
}
