import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";
import type { components } from "../api/schema";

type MachineNetwork = components["schemas"]["MachineNetwork"];
type LanvoyInterface = components["schemas"]["LanvoyInterface"];
type PlanSubnet = components["schemas"]["PlanSubnet"];
type InterfaceRequest = components["schemas"]["InterfaceRequest"];

type Kind = "bond" | "bridge" | "vlan";

interface Row {
  kind: Kind;
  name: string;
  named: boolean; // The engineer typed the name.
  cards: string[];
  mode: string;
  port: string;
  parent: string;
  vlan: number;
  subnet: number;
}

const uses = (i: LanvoyInterface): string[] => {
  if (i.kind === "bond") return i.cards;
  if (i.kind === "bridge") return i.port ? [i.port] : [];
  return [i.parent];
};

// withDependents names an interface and those built on it, those on top
// first, as removing takes them away.
function withDependents(list: LanvoyInterface[], name: string): string[] {
  const out: string[] = [];
  const visit = (n: string) => {
    for (const i of list) {
      if (uses(i).includes(n) && !out.includes(i.name)) visit(i.name);
    }
    if (!out.includes(n)) out.push(n);
  };
  visit(name);
  return out;
}

function describe(i: LanvoyInterface): string {
  let text: string;
  if (i.kind === "bond") {
    text = `bond of ${i.cards.join(" and ")}, ${i.mode}`;
  } else if (i.kind === "bridge") {
    text = i.port ? `bridge over ${i.port}` : "bridge with no port";
  } else {
    text = `VLAN ${String(i.vlan)} on ${i.parent}`;
  }
  if (i.address) text += `, ${i.address}`;
  if (i.movedFrom) text += `, with ${i.movedFrom}'s addresses`;
  return `${i.name}: ${text}`;
}

function request(r: Row): InterfaceRequest {
  const out: InterfaceRequest = { kind: r.kind, name: r.name };
  if (r.kind === "bond") Object.assign(out, { cards: r.cards, mode: r.mode });
  if (r.kind === "bridge") out.port = r.port;
  if (r.kind === "vlan") Object.assign(out, { parent: r.parent, vlan: r.vlan });
  if (r.subnet) out.subnet = r.subnet;
  return out;
}

// NetworkChanges shows the interfaces Lanvoy set up on a machine, to remove
// them, and sets up new ones.
export function NetworkChanges({
  machine,
  network,
  subnets,
}: {
  machine: number;
  network: MachineNetwork;
  subnets: PlanSubnet[];
}) {
  const navigate = useNavigate();
  const path = { params: { path: { machine } } };
  const toChange = (p: { change: number }) =>
    navigate({ to: "/changes/$change", params: { change: p.change } });
  const configure = $api.useMutation("post", "/machines/{machine}/network", {
    onSuccess: toChange,
  });
  const remove = $api.useMutation(
    "post",
    "/machines/{machine}/network/remove",
    { onSuccess: toChange },
  );
  const [rows, setRows] = useState<Row[]>([]);
  const lanvoy = network.lanvoy ?? [];
  const changeable = network.tool === "netplan" || network.tool === "ifupdown2";
  const cards = network.interfaces
    .filter((i) => i.kind === "ethernet")
    .map((i) => i.name);
  const taken = new Set([
    ...network.interfaces.map((i) => i.name),
    ...lanvoy.map((i) => i.name),
    ...rows.map((r) => r.name),
  ]);
  const nextName = (prefix: string) => {
    let n = 0;
    while (taken.has(`${prefix}${String(n)}`)) n++;
    return `${prefix}${String(n)}`;
  };
  const add = (kind: Kind) => {
    const bridge = network.tool === "ifupdown2" ? "vmbr" : "br";
    setRows([
      ...rows,
      {
        kind,
        name:
          kind === "vlan" ? "" : nextName(kind === "bond" ? "bond" : bridge),
        named: false,
        cards: [],
        mode: "active-backup",
        port: "",
        parent: "",
        vlan: 0,
        subnet: 0,
      },
    ]);
  };
  const update = (k: number, patch: Partial<Row>) => {
    setRows(
      rows.map((r, j) => {
        if (j !== k) return r;
        const next = { ...r, ...patch };
        if (next.kind === "vlan" && !next.named && next.parent && next.vlan) {
          next.name = `${next.parent}.${String(next.vlan)}`;
        }
        return next;
      }),
    );
  };
  const bonds = [
    ...lanvoy.filter((i) => i.kind === "bond").map((i) => i.name),
    ...rows.filter((r) => r.kind === "bond").map((r) => r.name),
  ];
  const parents = [
    ...network.interfaces
      .filter((i) => i.kind !== "vlan" && i.kind !== "other")
      .map((i) => i.name),
    ...rows.filter((r) => r.kind !== "vlan").map((r) => r.name),
  ];
  const subnetsFor = (r: Row) =>
    subnets.filter((s) =>
      r.kind === "vlan" ? s.vlan?.vlanId === r.vlan : !s.vlan,
    );
  const preview = (event: SubmitEvent) => {
    event.preventDefault();
    configure.mutate({ ...path, body: { interfaces: rows.map(request) } });
  };

  return (
    <section data-testid="network-changes">
      <h3>Set up by Lanvoy</h3>
      {lanvoy.length === 0 ? (
        <p>Lanvoy set up no bond, bridge or VLAN interface here.</p>
      ) : (
        <ul data-testid="lanvoy-interfaces">
          {lanvoy.map((i) => (
            <li key={i.name}>
              {describe(i)}{" "}
              <button
                type="button"
                disabled={remove.isPending}
                onClick={() => {
                  remove.mutate({
                    ...path,
                    body: { names: withDependents(lanvoy, i.name) },
                  });
                }}
              >
                Remove {i.name}
              </button>
            </li>
          ))}
        </ul>
      )}
      {remove.isError && <p role="alert">{message(remove.error)}</p>}
      {!changeable ? (
        <p>
          Lanvoy changes networks set up with netplan or ifupdown2; this machine
          uses{" "}
          {network.tool === "none"
            ? "a tool Lanvoy does not know"
            : network.tool}
          .
        </p>
      ) : (
        <form onSubmit={preview}>
          <h3>Set up interfaces</h3>
          <p>
            The machine applies them under a timer of 2 minutes, and restores
            its previous settings unless Lanvoy reaches it on the new ones.
          </p>
          {rows.map((r, k) => {
            const n = String(k + 1);
            return (
              <fieldset key={k} data-testid={`interface-row-${n}`}>
                <legend>
                  {r.kind === "vlan" ? "VLAN interface" : r.kind}{" "}
                  <button
                    type="button"
                    onClick={() => {
                      setRows(rows.filter((_, j) => j !== k));
                    }}
                  >
                    Leave out interface {n}
                  </button>
                </legend>
                <label>
                  Name of interface {n}{" "}
                  <input
                    value={r.name}
                    onChange={(e) => {
                      update(k, { name: e.target.value, named: true });
                    }}
                  />
                </label>
                {r.kind === "bond" && (
                  <>
                    {cards.map((c) => (
                      <label key={c}>
                        <input
                          type="checkbox"
                          checked={r.cards.includes(c)}
                          onChange={(e) => {
                            update(k, {
                              cards: e.target.checked
                                ? [...r.cards, c]
                                : r.cards.filter((x) => x !== c),
                            });
                          }}
                        />{" "}
                        Card {c} in interface {n}
                      </label>
                    ))}
                    <label>
                      Mode of interface {n}{" "}
                      <select
                        value={r.mode}
                        onChange={(e) => {
                          update(k, { mode: e.target.value });
                        }}
                      >
                        <option value="active-backup">
                          active-backup, the first card primary
                        </option>
                        <option value="802.3ad">802.3ad (LACP)</option>
                      </select>
                    </label>
                  </>
                )}
                {r.kind === "bridge" && (
                  <label>
                    Port of interface {n}{" "}
                    <select
                      value={r.port}
                      onChange={(e) => {
                        update(k, { port: e.target.value });
                      }}
                    >
                      <option value="">none</option>
                      {[...cards, ...bonds].map((c) => (
                        <option key={c} value={c}>
                          {c}
                        </option>
                      ))}
                    </select>
                  </label>
                )}
                {r.kind === "vlan" && (
                  <>
                    <label>
                      Parent of interface {n}{" "}
                      <select
                        value={r.parent}
                        onChange={(e) => {
                          update(k, { parent: e.target.value });
                        }}
                      >
                        <option value="">choose</option>
                        {parents.map((c) => (
                          <option key={c} value={c}>
                            {c}
                          </option>
                        ))}
                      </select>
                    </label>
                    <label>
                      VLAN of interface {n}{" "}
                      <input
                        type="number"
                        min={1}
                        max={4094}
                        value={r.vlan || ""}
                        onChange={(e) => {
                          update(k, { vlan: Number(e.target.value) });
                        }}
                      />
                    </label>
                  </>
                )}
                <label>
                  Address of interface {n}{" "}
                  <select
                    value={r.subnet}
                    onChange={(e) => {
                      update(k, { subnet: Number(e.target.value) });
                    }}
                  >
                    <option value={0}>none</option>
                    {subnetsFor(r).map((s) => (
                      <option key={s.id} value={s.id}>
                        the next free one of {s.network}
                      </option>
                    ))}
                  </select>
                </label>
              </fieldset>
            );
          })}
          <p>
            <button
              type="button"
              onClick={() => {
                add("bond");
              }}
            >
              Add a bond
            </button>{" "}
            <button
              type="button"
              onClick={() => {
                add("bridge");
              }}
            >
              Add a bridge
            </button>{" "}
            <button
              type="button"
              onClick={() => {
                add("vlan");
              }}
            >
              Add a VLAN interface
            </button>
          </p>
          {rows.length > 0 && (
            <button type="submit" disabled={configure.isPending}>
              Preview setting them up
            </button>
          )}
          {configure.isError && <p role="alert">{message(configure.error)}</p>}
        </form>
      )}
    </section>
  );
}
