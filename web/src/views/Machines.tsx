import { Link } from "@tanstack/react-router";

import { $api, message } from "../api/client";
import { answers, powerText, system, when } from "../format";
import { Sticks } from "./Sticks";

export function Machines() {
  const machines = $api.useQuery("get", "/machines");
  if (machines.isError) {
    return <p role="alert">{message(machines.error)}</p>;
  }
  if (!machines.data) {
    return <p>Loading…</p>;
  }
  return (
    <>
      <h1>Machines</h1>
      {machines.data.length === 0 ? (
        <p>
          No machine is connected yet. <Link to="/connect">Connect one</Link>,
          or{" "}
          <Link to="/connect-interface">
            connect a server&apos;s management interface
          </Link>
          .
        </p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>Machine</th>
              <th>Address</th>
              <th>System</th>
              <th>State</th>
              <th>Cluster</th>
              <th>Answers</th>
              <th>Power</th>
              <th>Time zone</th>
              <th>Read</th>
            </tr>
          </thead>
          <tbody>
            {machines.data.map((m) => (
              <tr key={m.id} data-testid={`machine-${String(m.id)}`}>
                <td>
                  <Link to="/machines/$machine" params={{ machine: m.id }}>
                    {m.hostName}
                  </Link>
                </td>
                <td>{m.address}</td>
                <td>{system(m)}</td>
                <td>
                  {m.state}
                  {m.wipedAt ? ", wiped" : ""}
                </td>
                <td>
                  {m.cluster &&
                    `${m.cluster.guest ? `${m.cluster.guest.kind === "lxc" ? "container" : "virtual machine"} on` : "member of"} ${m.cluster.name}`}
                </td>
                <td>{answers(m)}</td>
                <td>
                  {m.managementInterface
                    ? powerText(m.managementInterface)
                    : "no management interface"}
                </td>
                <td>{m.timeZone}</td>
                <td>{when(m.readAt ?? m.managementInterface?.readAt)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <Sticks />
    </>
  );
}
