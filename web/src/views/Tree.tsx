import { Link, useRouterState } from "@tanstack/react-router";
import { ChevronDown, ChevronRight, Search } from "lucide-react";
import {
  type KeyboardEvent,
  type ReactNode,
  useEffect,
  useRef,
  useState,
} from "react";

import { $api, type Schemas } from "../api/client";

type Machine = Schemas["Machine"];
type Cluster = Schemas["Cluster"];
type Kubernetes = Schemas["KubernetesClusterSummary"];

/** A state dot, with its state in words for those who cannot see the color. */
export function Dot({ level, state }: { level: Level; state: string }) {
  return (
    <span
      className={`dot ${level}`}
      role="img"
      aria-label={state}
      title={state}
    />
  );
}

type Level = "ok" | "attn" | "now" | "off";

function machineState(m: Machine): [Level, string] {
  if (!m.reachable) {
    return ["now", "not answering"];
  }
  if (!m.osReached) {
    return ["off", "no system reached"];
  }
  return ["ok", "answering"];
}

function clusterState(c: Cluster): [Level, string] {
  if (!c.reachable) {
    return ["now", "not answering"];
  }
  if (c.status && !c.status.majority) {
    return ["now", "no majority"];
  }
  return ["ok", "answering"];
}

function kubernetesState(k: Kubernetes): [Level, string] {
  if (!k.reachable) {
    return ["now", "not answering"];
  }
  if (k.readyNodes < k.nodes) {
    return [
      "attn",
      `${String(k.readyNodes)} of ${String(k.nodes)} nodes ready`,
    ];
  }
  return ["ok", "all nodes ready"];
}

const matches = (name: string, filter: string) =>
  name.toLowerCase().includes(filter.trim().toLowerCase());

/**
 * The infrastructure, always in view beside the page: Proxmox VE clusters
 * with their members, Kubernetes clusters, machines in no cluster, and the
 * plan's subnets. Arrow keys move through it, as in any tree.
 */
export function Tree() {
  const path = useRouterState({ select: (s) => s.location.pathname });
  const clusters = $api.useQuery("get", "/clusters");
  const machines = $api.useQuery("get", "/machines");
  const kubernetes = $api.useQuery("get", "/kubernetes-clusters");
  const plan = $api.useQuery("get", "/plan");
  const [filter, setFilter] = useState("");
  const [toggled, setToggled] = useState<Record<number, boolean>>({});
  const root = useRef<HTMLDivElement>(null);

  const byId = new Map((machines.data ?? []).map((m) => [m.id, m]));
  const members = new Set(
    (clusters.data ?? []).flatMap((c) =>
      (c.status?.members ?? []).flatMap((m) =>
        m.machine === undefined ? [] : [m.machine],
      ),
    ),
  );
  const alone = (machines.data ?? []).filter((m) => !members.has(m.id));

  // One tab stop for the whole tree: the page in view, or else the first item.
  useEffect(() => {
    const items =
      root.current?.querySelectorAll<HTMLElement>('[role="treeitem"]');
    if (!items || items.length === 0) {
      return;
    }
    const current =
      Array.from(items).find((i) => i.getAttribute("aria-current")) ?? items[0];
    for (const item of items) {
      item.tabIndex = item === current ? 0 : -1;
    }
  });

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const items = Array.from(
      root.current?.querySelectorAll<HTMLElement>('[role="treeitem"]') ?? [],
    );
    const at = items.indexOf(document.activeElement as HTMLElement);
    const move = (to: number) => {
      items[Math.max(0, Math.min(items.length - 1, to))]?.focus();
      e.preventDefault();
    };
    if (e.key === "ArrowDown") {
      move(at + 1);
    } else if (e.key === "ArrowUp" && at > 0) {
      move(at - 1);
    } else if (e.key === "Home") {
      move(0);
    } else if (e.key === "End") {
      move(items.length - 1);
    } else if (
      (e.key === "ArrowRight" || e.key === "ArrowLeft") &&
      items[at]?.dataset.cluster
    ) {
      const id = Number(items[at].dataset.cluster);
      setToggled((t) => ({ ...t, [id]: e.key === "ArrowRight" }));
      e.preventDefault();
    }
  };

  const shownClusters = (clusters.data ?? []).filter(
    (c) =>
      matches(c.name, filter) ||
      (c.status?.members ?? []).some((m) => matches(m.name, filter)),
  );
  const shownKubernetes = (kubernetes.data ?? []).filter((k) =>
    matches(k.name, filter),
  );
  const shownMachines = alone.filter((m) => matches(m.hostName, filter));
  const shownSubnets = (plan.data?.subnets ?? []).filter((s) =>
    matches(s.network, filter),
  );

  return (
    <aside className="tree" aria-label="Infrastructure tree">
      <label className="filter">
        <Search aria-hidden="true" size={14} />
        <input
          type="search"
          placeholder="Filter"
          aria-label="Filter the tree"
          value={filter}
          onChange={(e) => {
            setFilter(e.target.value);
          }}
          onKeyDown={(e) => {
            if (e.key === "ArrowDown") {
              root.current
                ?.querySelector<HTMLElement>('[role="treeitem"]')
                ?.focus();
              e.preventDefault();
            }
          }}
        />
      </label>
      <div ref={root} onKeyDown={onKeyDown}>
        <Group title="Proxmox VE clusters" count={shownClusters.length}>
          {shownClusters.map((c) => {
            const here = path === `/clusters/${String(c.id)}`;
            const inside = (c.status?.members ?? []).some(
              (m) =>
                m.machine !== undefined &&
                path === `/machines/${String(m.machine)}`,
            );
            const open = filter.trim() !== "" || (toggled[c.id] ?? inside);
            const shownMembers = (c.status?.members ?? []).filter(
              (m) => matches(c.name, filter) || matches(m.name, filter),
            );
            const [level, state] = clusterState(c);
            const count = c.status?.members.length ?? 0;
            return (
              <li key={c.id} role="none">
                <Link
                  to="/clusters/$cluster"
                  params={{ cluster: c.id }}
                  role="treeitem"
                  aria-expanded={count > 0 ? open : undefined}
                  aria-current={here ? "page" : undefined}
                  data-cluster={c.id}
                  className={`node${here ? " here" : ""}`}
                >
                  <span
                    className="twisty"
                    aria-hidden="true"
                    onClick={(e) => {
                      e.preventDefault();
                      e.stopPropagation();
                      setToggled((t) => ({ ...t, [c.id]: !open }));
                    }}
                  >
                    {count === 0 ? null : open ? (
                      <ChevronDown size={12} />
                    ) : (
                      <ChevronRight size={12} />
                    )}
                  </span>
                  <Dot level={level} state={state} />
                  <span className="name">{c.name}</span>
                  <span className="kind">
                    {c.status?.standalone
                      ? "standalone"
                      : `${String(count)} members`}
                  </span>
                </Link>
                {open && shownMembers.length > 0 && (
                  <ul role="group">
                    {shownMembers.map((m) => {
                      const machine =
                        m.machine === undefined
                          ? undefined
                          : byId.get(m.machine);
                      const memberHere =
                        m.machine !== undefined &&
                        path === `/machines/${String(m.machine)}`;
                      const [ml, ms]: [Level, string] = machine
                        ? machineState(machine)
                        : m.online
                          ? ["ok", "online"]
                          : ["now", "offline"];
                      const inner = (
                        <>
                          <span className="twisty" aria-hidden="true" />
                          <Dot level={ml} state={ms} />
                          <span className="name">{m.name}</span>
                          <span className="kind">member</span>
                        </>
                      );
                      return (
                        <li key={m.name} role="none">
                          {m.machine === undefined ? (
                            <span
                              role="treeitem"
                              className="node"
                              data-depth="1"
                            >
                              {inner}
                            </span>
                          ) : (
                            <Link
                              to="/machines/$machine"
                              params={{ machine: m.machine }}
                              role="treeitem"
                              aria-current={memberHere ? "page" : undefined}
                              className={`node${memberHere ? " here" : ""}`}
                              data-depth="1"
                            >
                              {inner}
                            </Link>
                          )}
                        </li>
                      );
                    })}
                  </ul>
                )}
              </li>
            );
          })}
        </Group>
        <Group title="Kubernetes clusters" count={shownKubernetes.length}>
          {shownKubernetes.map((k) => {
            const here = path === `/kubernetes/${String(k.id)}`;
            const [level, state] = kubernetesState(k);
            return (
              <li key={k.id} role="none">
                <Link
                  to="/kubernetes/$cluster"
                  params={{ cluster: k.id }}
                  role="treeitem"
                  aria-current={here ? "page" : undefined}
                  className={`node${here ? " here" : ""}`}
                >
                  <span className="twisty" aria-hidden="true" />
                  <Dot level={level} state={state} />
                  <span className="name">{k.name}</span>
                  <span className="kind">{k.version}</span>
                </Link>
              </li>
            );
          })}
        </Group>
        <Group title="Machines" count={shownMachines.length}>
          {shownMachines.map((m) => {
            const here = path === `/machines/${String(m.id)}`;
            const [level, state] = machineState(m);
            return (
              <li key={m.id} role="none">
                <Link
                  to="/machines/$machine"
                  params={{ machine: m.id }}
                  role="treeitem"
                  aria-current={here ? "page" : undefined}
                  className={`node${here ? " here" : ""}`}
                >
                  <span className="twisty" aria-hidden="true" />
                  <Dot level={level} state={state} />
                  <span className="name">{m.hostName}</span>
                  <span className="kind">
                    {m.distribution
                      ? `${m.distribution} ${m.version}`
                      : "no system"}
                  </span>
                </Link>
              </li>
            );
          })}
        </Group>
        <Group title="Network" count={shownSubnets.length}>
          {shownSubnets.map((s) => (
            <li key={s.id} role="none">
              <Link to="/plan" role="treeitem" className="node">
                <span className="twisty" aria-hidden="true" />
                <span className="name mono">{s.network}</span>
                <span className="kind">
                  {s.vlan ? `VLAN ${String(s.vlan.vlanId)}` : "no VLAN"}
                </span>
              </Link>
            </li>
          ))}
        </Group>
      </div>
    </aside>
  );
}

/** A heading and its part of the tree; a group with nothing in it is left out. */
function Group({
  title,
  count,
  children,
}: {
  title: string;
  count: number;
  children: ReactNode;
}) {
  if (count === 0) {
    return null;
  }
  return (
    <section>
      <h2 className="tree-heading">{title}</h2>
      <ul role="tree" aria-label={title}>
        {children}
      </ul>
    </section>
  );
}
