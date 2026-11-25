import { Link } from "@tanstack/react-router";

import { $api, message } from "../api/client";
import { when } from "../format";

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
          No machine is connected yet. <Link to="/connect">Connect one.</Link>
        </p>
      ) : (
        <table>
          <thead>
            <tr>
              <th>Machine</th>
              <th>Address</th>
              <th>System</th>
              <th>State</th>
              <th>Answers</th>
              <th>Time zone</th>
              <th>Read</th>
            </tr>
          </thead>
          <tbody>
            {machines.data.map((m) => (
              <tr key={m.id}>
                <td>
                  <Link to="/machines/$machine" params={{ machine: m.id }}>
                    {m.hostName}
                  </Link>
                </td>
                <td>{m.address}</td>
                <td>
                  {m.distribution} {m.version}
                </td>
                <td>{m.state}</td>
                <td>{m.reachable ? "yes" : "no: unreachable"}</td>
                <td>{m.timeZone}</td>
                <td>{when(m.readAt)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}
