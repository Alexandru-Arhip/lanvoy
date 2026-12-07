import { Link } from "@tanstack/react-router";

import type { Schemas } from "../api/client";
import { addressesText, binary, guestKind, when } from "../format";
import { GuestBackups } from "./ClusterBackups";
import { GuestActions } from "./GuestForms";

/** How a machine belongs to a cluster: as a member, or as a guest with what the cluster reads of it. */
export function MachineCluster({ m }: { m: Schemas["Machine"] }) {
  const c = m.cluster;
  if (!c) {
    return null;
  }
  const cluster = (
    <Link to="/clusters/$cluster" params={{ cluster: c.id }}>
      {c.name}
    </Link>
  );
  const g = c.guest;
  if (!g) {
    return (
      <p data-testid="machine-cluster">
        A member of the cluster {cluster}, which knows it as {c.member}.
        {c.maintenance &&
          ` In maintenance since ${when(c.maintenance)}: it takes no new guests.`}
        {!c.majority &&
          " The cluster has lost its majority, so it refuses every change."}
      </p>
    );
  }
  return (
    <section data-testid="machine-cluster">
      <h2>Guest</h2>
      <p>
        A {guestKind(g)}
        {g.template ? " template" : ""} of the cluster {cluster}, ID{" "}
        {String(g.id)}, read {when(g.readAt)}.
      </p>
      <table>
        <tbody>
          <tr>
            <th>State</th>
            <td data-testid="guest-state">{g.state}</td>
          </tr>
          <tr>
            <th>Member</th>
            <td>
              {c.host !== undefined ? (
                <Link to="/machines/$machine" params={{ machine: c.host }}>
                  {g.node}
                </Link>
              ) : (
                g.node
              )}
            </td>
          </tr>
          <tr>
            <th>Processors</th>
            <td>{g.cpus === 0 ? "all of its member's" : g.cpus}</td>
          </tr>
          <tr>
            <th>Memory</th>
            <td>{binary(g.memory)}</td>
          </tr>
          <tr>
            <th>Disks</th>
            <td>
              {g.disks.length === 0
                ? "none"
                : g.disks
                    .map((d) => `${d.name} ${binary(d.size)} on ${d.storage}`)
                    .join(", ")}
            </td>
          </tr>
          <tr>
            <th>Network cards</th>
            <td>
              {g.cards.length === 0
                ? "none"
                : g.cards
                    .map(
                      (n) =>
                        `${n.name} ${n.mac} on ${n.bridge}${n.vlan ? `, VLAN ${String(n.vlan)}` : ""}`,
                    )
                    .join(", ")}
            </td>
          </tr>
          <tr>
            <th>Addresses</th>
            <td data-testid="guest-addresses">{addressesText(g)}</td>
          </tr>
          <tr>
            <th>Snapshots</th>
            <td>
              {g.snapshots.length === 0
                ? "none"
                : g.snapshots
                    .map((s) => `${s.name}, ${when(s.taken)}`)
                    .join("; ")}
            </td>
          </tr>
        </tbody>
      </table>
      {c.majority ? (
        <GuestActions m={m} />
      ) : (
        <p role="alert">
          The cluster has lost its majority, so it refuses every change.
        </p>
      )}
      <h3>Backups</h3>
      <GuestBackups cluster={c.id} machine={m.id} exists={true} />
    </section>
  );
}
