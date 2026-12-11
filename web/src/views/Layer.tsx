import { Link } from "@tanstack/react-router";
import { useState } from "react";

import { $api, message } from "../api/client";
import type { LayerName } from "../router";
import { dotLevel, hasPage } from "../things";
import { NotedMark, ThingLink } from "./things";
import { Dot } from "./Tree";

/** What each tab of the layers view lists. */
const layers = {
  services: {
    title: "Services",
    about:
      "Kubernetes workloads, Docker's Compose stacks and containers outside any, and each machine's system services.",
  },
  containers: {
    title: "Containers",
    about:
      "Kubernetes pods, with the machine their node is, and Docker containers.",
  },
  guests: {
    title: "Guests",
    about:
      "Proxmox VE's virtual machines and system containers, with the member hosting each.",
  },
  systems: {
    title: "Operating systems",
    about: "Every machine whose system Lanvoy reaches.",
  },
  metal: {
    title: "Bare metal",
    about: "The physical machines, with their management interface and asset.",
  },
  network: {
    title: "Network",
    about:
      "The address plan's subnets by VLAN, with their assignments and the addresses in use outside the plan.",
  },
} as const;

/**
 * One tab of the layers view, as the interface concept lays it out: a table
 * grouped by cluster, then by the machines in no cluster, what needs
 * attention first in each group, with a filter.
 */
export function Layer({ layer }: { layer: LayerName }) {
  const rows = $api.useQuery("get", "/layers/{layer}", {
    params: { path: { layer } },
  });
  const [filter, setFilter] = useState("");
  const words = filter.trim().toLowerCase();
  const about = layers[layer];
  return (
    <>
      <h1>{about.title}</h1>
      <p>{about.about}</p>
      <label className="grow">
        Filter
        <input
          type="search"
          value={filter}
          placeholder="By name, kind, state or where it runs"
          onChange={(e) => {
            setFilter(e.target.value);
          }}
        />
      </label>
      {rows.isError && <p role="alert">{message(rows.error)}</p>}
      {rows.data?.length === 0 && <p>Nothing here yet.</p>}
      {rows.data?.map((group) => {
        const shown = group.rows.filter((r) =>
          [r.name, r.kind, r.state, r.on?.name, ...r.details]
            .join(" ")
            .toLowerCase()
            .includes(words),
        );
        if (shown.length === 0) {
          return null;
        }
        // A column of trace links only where a row has a page; the others
        // open their trace from their name.
        const traced = shown.some((r) => r.thing && hasPage(r.thing));
        return (
          <section key={group.name} aria-label={group.name}>
            <h2>
              {group.thing ? (
                <ThingLink thing={group.thing}>{group.name}</ThingLink>
              ) : (
                group.name
              )}
            </h2>
            <table>
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Kind</th>
                  <th>State</th>
                  <th>On</th>
                  <th>Details</th>
                  {traced && <th>Trace</th>}
                </tr>
              </thead>
              <tbody>
                {shown.map((r) => (
                  <tr key={`${r.thing ?? ""} ${r.name} ${r.kind}`}>
                    <td>
                      {r.thing ? (
                        <ThingLink thing={r.thing}>{r.name}</ThingLink>
                      ) : (
                        r.name
                      )}
                      {r.noted && <NotedMark name={r.name} />}
                    </td>
                    <td>{r.kind}</td>
                    <td>
                      <Dot level={dotLevel(r.level)} state={r.level} />{" "}
                      {r.state}
                    </td>
                    <td>
                      {r.on &&
                        (r.on.thing ? (
                          <ThingLink thing={r.on.thing}>{r.on.name}</ThingLink>
                        ) : (
                          r.on.name
                        ))}
                    </td>
                    <td>{r.details.filter(Boolean).join(" · ")}</td>
                    {traced && (
                      <td>
                        {r.thing && hasPage(r.thing) && (
                          <Link
                            to="/trace"
                            search={{ thing: r.thing }}
                            aria-label={`Trace ${r.name}`}
                          >
                            Trace
                          </Link>
                        )}
                      </td>
                    )}
                  </tr>
                ))}
              </tbody>
            </table>
          </section>
        );
      })}
    </>
  );
}
