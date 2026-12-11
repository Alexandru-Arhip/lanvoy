import { Link } from "@tanstack/react-router";

import type { Schemas } from "../api/client";
import { when } from "../format";

export function HistoryTable({ entries }: { entries: Schemas["Entry"][] }) {
  if (entries.length === 0) {
    return <p>Nothing has happened here yet.</p>;
  }
  return (
    <table>
      <thead>
        <tr>
          <th>When</th>
          <th>What</th>
          <th>Who</th>
          <th>Machine</th>
          <th>Details</th>
        </tr>
      </thead>
      <tbody>
        {entries.map((e, i) => (
          <tr key={`${e.at}-${String(i)}`}>
            <td>{when(e.at)}</td>
            <td>
              {e.change ? (
                <Link to="/changes/$change" params={{ change: e.change }}>
                  {e.kind}
                </Link>
              ) : e.noteVersion ? (
                <Link
                  to="/notes/versions/$version"
                  params={{ version: e.noteVersion }}
                >
                  {e.kind}
                </Link>
              ) : (
                e.kind
              )}
            </td>
            <td>
              {e.who}
              {e.about ? `, about ${e.about.name}` : ""}
            </td>
            <td>
              {e.machine ? (
                <Link to="/machines/$machine" params={{ machine: e.machine }}>
                  {e.machineName}
                </Link>
              ) : null}
            </td>
            <td>{e.summary}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}
