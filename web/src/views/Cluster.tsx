import { Link, useNavigate } from "@tanstack/react-router";

import { $api, message } from "../api/client";
import { addressesText, binary, guestKind, when } from "../format";
import { clusterRoute } from "../router";
import { AddMember, MemberMaintenance, UpdateCluster } from "./ClusterForms";
import { CreateGuest } from "./GuestForms";

export function Cluster() {
  const { cluster: id } = clusterRoute.useParams();
  const cluster = $api.useQuery("get", "/clusters/{cluster}", {
    params: { path: { cluster: id } },
  });
  const machines = $api.useQuery("get", "/machines");
  const navigate = useNavigate();
  const remove = $api.useMutation(
    "post",
    "/clusters/{cluster}/members/{machine}/remove",
    {
      onSuccess: (p) =>
        navigate({ to: "/changes/$change", params: { change: p.change } }),
    },
  );
  if (cluster.isError) {
    return <p role="alert">{message(cluster.error)}</p>;
  }
  if (!cluster.data) {
    return <p>Loading…</p>;
  }
  const c = cluster.data;
  const guests = (machines.data ?? []).filter(
    (m) => m.cluster?.id === c.id && m.cluster.guest,
  );
  return (
    <>
      <h1>{c.name}</h1>
      {!c.reachable && (
        <p role="status">
          Unreachable: what follows was read on {when(c.readAt)}. {c.readError}
        </p>
      )}
      {c.status && !c.status.majority && (
        <p role="alert">
          {c.name} has lost its majority, so it refuses every change until most
          of its members answer again.
        </p>
      )}
      <table>
        <tbody>
          <tr>
            <th>Cluster ID</th>
            <td>{c.platformId}</td>
          </tr>
          <tr>
            <th>Majority</th>
            <td data-testid="majority">
              {c.status
                ? c.status.standalone
                  ? "held: a cluster of one"
                  : c.status.majority
                    ? "held"
                    : "lost"
                : "not read yet"}
            </td>
          </tr>
          <tr>
            <th>Proxmox VE</th>
            <td>{c.status?.version ?? "not read yet"}</td>
          </tr>
          <tr>
            <th>Connected</th>
            <td>{when(c.connectedAt)}</td>
          </tr>
          <tr>
            <th>Read</th>
            <td>{when(c.readAt)}</td>
          </tr>
        </tbody>
      </table>
      {c.status && (
        <>
          <h2>Members</h2>
          <table data-testid="members">
            <thead>
              <tr>
                <th>Member</th>
                <th>Address</th>
                <th>Online</th>
                <th>Processors</th>
                <th>Memory</th>
                <th>Local disk</th>
                <th>Maintenance</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {c.status.members.map((m) => (
                <tr key={m.name} data-testid={`member-${m.name}`}>
                  <td>
                    {m.machine !== undefined ? (
                      <Link
                        to="/machines/$machine"
                        params={{ machine: m.machine }}
                      >
                        {m.name}
                      </Link>
                    ) : (
                      `${m.name}, which Lanvoy does not reach`
                    )}
                  </td>
                  <td>{m.address}</td>
                  <td>{m.online ? "yes" : "no"}</td>
                  <td>
                    {String(m.cpus)}, {String(Math.round(m.cpuUsed * 100))}%
                    busy
                  </td>
                  <td>
                    {binary(m.memoryUsed)} of {binary(m.memory)}
                  </td>
                  <td>
                    {binary(m.diskUsed)} of {binary(m.disk)}
                  </td>
                  <td>
                    {c.reachable && c.status?.majority ? (
                      <MemberMaintenance cluster={c} member={m} />
                    ) : m.maintenance ? (
                      `since ${when(m.maintenance.since)}`
                    ) : (
                      "no"
                    )}
                  </td>
                  <td>
                    {m.machine !== undefined && (
                      <button
                        type="button"
                        aria-label={`Preview removing ${m.name}`}
                        disabled={remove.isPending}
                        onClick={() => {
                          if (m.machine !== undefined) {
                            remove.mutate({
                              params: {
                                path: { cluster: c.id, machine: m.machine },
                              },
                            });
                          }
                        }}
                      >
                        Remove
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {remove.isError && <p role="alert">{message(remove.error)}</p>}
          <h2>Storage</h2>
          <table>
            <thead>
              <tr>
                <th>Storage</th>
                <th>Member</th>
                <th>Type</th>
                <th>Used</th>
              </tr>
            </thead>
            <tbody>
              {c.status.storage.map((s) => (
                <tr key={`${s.node}/${s.name}`}>
                  <td>{s.name}</td>
                  <td>{s.shared ? "shared" : s.node}</td>
                  <td>{s.type}</td>
                  <td>
                    {binary(s.used)} of {binary(s.size)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
      <h2>Guests</h2>
      {guests.length === 0 ? (
        <p>None.</p>
      ) : (
        <table data-testid="guests">
          <thead>
            <tr>
              <th>Guest</th>
              <th>Kind</th>
              <th>ID</th>
              <th>State</th>
              <th>Member</th>
              <th>Processors</th>
              <th>Memory</th>
              <th>Addresses</th>
            </tr>
          </thead>
          <tbody>
            {guests.map((m) => {
              const g = m.cluster?.guest;
              if (!g) {
                return null;
              }
              return (
                <tr key={m.id} data-testid={`guest-${String(g.id)}`}>
                  <td>
                    <Link to="/machines/$machine" params={{ machine: m.id }}>
                      {g.name}
                    </Link>
                  </td>
                  <td>
                    {guestKind(g)}
                    {g.template ? ", template" : ""}
                  </td>
                  <td>{g.id}</td>
                  <td>{g.state}</td>
                  <td>{g.node}</td>
                  <td>{g.cpus === 0 ? "all" : g.cpus}</td>
                  <td>{binary(g.memory)}</td>
                  <td>{addressesText(g)}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
      {c.reachable && c.status?.majority && <CreateGuest cluster={c} />}
      {c.reachable && c.status?.majority && <UpdateCluster cluster={c} />}
      <AddMember cluster={c} />
    </>
  );
}
