/*
 * What the core works out from its model, worked out the same way from the
 * sample: the layers, a thing's trace, capacity, search, and the names and
 * levels of things.
 */
import { ago, GB, GiB, type S, type Sample } from "./data";

type Level = S["ThingLevel"];

const rank: Record<Level, number> = {
  "act now": 0,
  attention: 1,
  off: 2,
  ok: 3,
};
const worse = (a: Level, b: Level): Level => (rank[b] < rank[a] ? b : a);

/** The thing a flag is about, as things are named. */
export function flagThing(f: S["Flag"]): string {
  if (f.subject.startsWith("workload:") || f.subject.startsWith("service:")) {
    return f.subject;
  }
  const kinds: Partial<Record<S["FlagThing"]["kind"], string>> = {
    machine: "machine",
    cluster: "cluster",
    "kubernetes cluster": "kubernetes",
    asset: "asset",
    subnet: "subnet",
  };
  const kind = f.thing ? kinds[f.thing.kind] : undefined;
  return kind && f.thing?.id !== undefined
    ? `${kind}:${String(f.thing.id)}`
    : "";
}

/** A thing's level from its flags alone: acknowledged ones count no more. */
export function flaggedAs(s: Sample, thing: string): Level {
  return s.flags
    .filter((f) => !f.acknowledgment && flagThing(f) === thing)
    .reduce<Level>((l, f) => worse(l, f.level), "ok");
}

function guestOf(m: S["Machine"]) {
  return m.cluster?.guest;
}

export function machineLevel(s: Sample, m: S["Machine"]): Level {
  let level = flaggedAs(s, `machine:${String(m.id)}`);
  if (!m.reachable && m.osReached) {
    level = worse(level, "act now");
  }
  const g = guestOf(m);
  if (g && g.state !== "running") {
    level = worse(level, "off");
  }
  return level;
}

export function machineState(m: S["Machine"]): string {
  const g = guestOf(m);
  if (g && g.state !== "running") {
    return g.state;
  }
  if (m.osReached && m.reachable) {
    return "answering";
  }
  if (m.osReached) {
    return "not answering";
  }
  if (m.managementInterface?.reachable) {
    return `power ${m.managementInterface.power.toLowerCase()}`;
  }
  return "no system reached";
}

function kindOf(m: S["Machine"]): string {
  const g = guestOf(m);
  if (g) {
    return g.kind === "lxc" ? "system container" : "virtual machine";
  }
  if (m.cluster?.member) {
    return "member";
  }
  return m.physical ? "physical machine" : "virtual machine";
}

function sizeText(n: number): string {
  if (n >= GiB) {
    const g = n / GiB;
    return Number.isInteger(g) ? `${String(g)} GiB` : `${g.toFixed(1)} GiB`;
  }
  return `${String(Math.round(n / 2 ** 20))} MiB`;
}

const count = (n: number, thing: string) =>
  n === 1 ? `1 ${thing}` : `${String(n)} ${thing}s`;

class Grouper {
  private groups = new Map<string, S["LayerGroup"]>();
  add(key: string, thing: string | undefined, name: string, r: S["LayerRow"]) {
    let g = this.groups.get(key);
    if (!g) {
      g = { thing, name, rows: [] };
      this.groups.set(key, g);
    }
    g.rows.push(r);
  }
  onMachine(m: S["Machine"], r: S["LayerRow"]) {
    if (m.cluster) {
      this.add(
        `1 ${m.cluster.name}`,
        `cluster:${String(m.cluster.id)}`,
        `Proxmox VE cluster ${m.cluster.name}`,
        r,
      );
    } else {
      this.add("2", undefined, "Machines in no cluster", r);
    }
  }
  list(): S["LayerGroup"][] {
    return [...this.groups.entries()]
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([, g]) => g);
  }
}

const serialOf = (m: S["Machine"]) =>
  m.serialNumber !== ""
    ? m.serialNumber
    : (m.managementInterface?.serialNumber ?? "");

const onMachine = (m: S["Machine"]): S["ThingRef"] => ({
  thing: `machine:${String(m.id)}`,
  name: m.hostName,
});

function workloadState(w: S["KubernetesWorkload"]): [string, Level] {
  if (w.kind === "Job") {
    return [`${String(w.ready)} of ${String(w.desired)} succeeded`, "ok"];
  }
  return [
    `${String(w.ready)} of ${String(w.desired)} ready`,
    w.ready < w.desired ? "attention" : "ok",
  ];
}

function podState(p: S["KubernetesPod"]): [string, Level] {
  if (p.waiting) {
    return [`${p.phase.toLowerCase()}, ${p.waiting}`, "attention"];
  }
  if (p.phase === "Succeeded") {
    return ["succeeded", "ok"];
  }
  return p.ready
    ? ["ready", "ok"]
    : [`${p.phase.toLowerCase()}, not ready`, "attention"];
}

function containerState(c: S["DockerContainer"]): [string, Level] {
  if (c.attention) {
    return [
      `${c.state}, restarted ${String(c.restartCount)} times`,
      "attention",
    ];
  }
  return [
    c.state === "running" ? `running since ${c.since.slice(0, 10)}` : c.state,
    c.state === "running" ? "ok" : "off",
  ];
}

function serviceLevel(
  s: Sample,
  m: S["Machine"],
  u: S["SystemService"],
): Level {
  const flagged = flaggedAs(s, `service:${String(m.id)}:${u.unit}`);
  if (flagged !== "ok") {
    return flagged;
  }
  return u.state === "running"
    ? "ok"
    : u.state === "failed"
      ? "attention"
      : "off";
}

function noted(s: Sample, thing: string | undefined): boolean {
  return (
    thing !== undefined &&
    s.notes.some((n) => n.thing === thing && n.text !== "")
  );
}

export function layer(s: Sample, name: string): S["LayerGroup"][] | undefined {
  const g = new Grouper();
  const row = (r: Omit<S["LayerRow"], "noted">): S["LayerRow"] => ({
    ...r,
    noted: noted(s, r.thing),
  });
  switch (name) {
    case "services":
      for (const k of s.kubernetes) {
        for (const w of k.workloads) {
          const [state, level] = workloadState(w);
          const thing = `workload:${String(k.id)}:${w.namespace}:${w.kind}:${w.name}`;
          g.add(
            `0 ${k.name}`,
            `kubernetes:${String(k.id)}`,
            `Kubernetes cluster ${k.name}`,
            row({
              thing,
              name: `${w.namespace}/${w.name}`,
              kind: w.kind.toLowerCase(),
              state,
              level: worse(level, flaggedAs(s, thing)),
              on: { thing: `kubernetes:${String(k.id)}`, name: k.name },
              details: [count(w.pods.length, "pod")],
            }),
          );
        }
      }
      for (const m of s.machines) {
        for (const st of m.docker?.stacks ?? []) {
          const running = st.containers.filter(
            (c) => c.state === "running",
          ).length;
          g.onMachine(
            m,
            row({
              thing: `stack:${String(m.id)}:${st.project}`,
              name: st.project,
              kind: "Compose stack",
              state: `${String(running)} of ${String(st.containers.length)} running`,
              level: st.containers.reduce<Level>(
                (l, c) => worse(l, containerState(c)[1]),
                "ok",
              ),
              on: onMachine(m),
              details: [],
            }),
          );
        }
        for (const c of m.docker?.containers ?? []) {
          const [state, level] = containerState(c);
          g.onMachine(
            m,
            row({
              thing: `container:${String(m.id)}:${c.name}`,
              name: c.name,
              kind: "Docker container",
              state,
              level,
              on: onMachine(m),
              details: [c.image],
            }),
          );
        }
        for (const u of m.services?.units ?? []) {
          g.onMachine(
            m,
            row({
              thing: `service:${String(m.id)}:${u.unit}`,
              name: u.unit,
              kind: "system service",
              state: u.state,
              level: serviceLevel(s, m, u),
              on: onMachine(m),
              details: [u.description],
            }),
          );
        }
      }
      break;
    case "containers":
      for (const k of s.kubernetes) {
        for (const w of k.workloads) {
          for (const p of w.pods) {
            const [state, level] = podState(p);
            const node = k.nodes.find((n) => n.name === p.node);
            g.add(
              `0 ${k.name}`,
              `kubernetes:${String(k.id)}`,
              `Kubernetes cluster ${k.name}`,
              row({
                thing: `pod:${String(k.id)}:${w.namespace}:${p.name}`,
                name: `${w.namespace}/${p.name}`,
                kind: "pod",
                state,
                level,
                on:
                  node?.machine !== undefined
                    ? {
                        thing: `machine:${String(node.machine)}`,
                        name: node.machineName ?? node.name,
                      }
                    : undefined,
                details: [
                  `of ${w.kind.toLowerCase()} ${w.name}`,
                  `node ${p.node}`,
                ],
              }),
            );
          }
        }
      }
      for (const m of s.machines) {
        const all = [
          ...(m.docker?.stacks ?? []).flatMap((st) =>
            st.containers.map((c) => ({ c, project: st.project })),
          ),
          ...(m.docker?.containers ?? []).map((c) => ({ c, project: "" })),
        ];
        for (const { c, project } of all) {
          const [state, level] = containerState(c);
          g.onMachine(
            m,
            row({
              thing: `container:${String(m.id)}:${c.name}`,
              name: c.name,
              kind: "Docker container",
              state,
              level,
              on: onMachine(m),
              details: project ? [c.image, `stack ${project}`] : [c.image],
            }),
          );
        }
      }
      break;
    case "guests":
      for (const m of s.machines) {
        const guest = guestOf(m);
        if (!guest) {
          continue;
        }
        const host = s.machines.find((h) => h.id === m.cluster?.host);
        const addresses = guest.interfaces.flatMap((i) => i.addresses);
        g.onMachine(
          m,
          row({
            thing: `machine:${String(m.id)}`,
            name: guest.name,
            kind: guest.kind === "lxc" ? "system container" : "virtual machine",
            state: guest.state,
            level: machineLevel(s, m),
            on: host ? onMachine(host) : { name: guest.node },
            details: [
              `${guest.kind === "lxc" ? "CT" : "VM"} ${String(guest.id)}`,
              `${String(guest.cpus)} processors`,
              sizeText(guest.memory),
              ...(addresses.length > 0 ? [addresses.join(", ")] : []),
            ],
          }),
        );
      }
      break;
    case "systems":
      for (const m of s.machines) {
        if (!m.osReached) {
          continue;
        }
        const host = s.machines.find((h) => h.id === m.cluster?.host);
        const waiting = m.updates?.pending.length ?? 0;
        g.onMachine(
          m,
          row({
            thing: `machine:${String(m.id)}`,
            name: m.hostName,
            kind: kindOf(m),
            state: machineState(m),
            level: machineLevel(s, m),
            on: host ? onMachine(host) : undefined,
            details: [
              `${m.distribution} ${m.version}`.trim(),
              `kernel ${m.kernel}`,
              ...(waiting > 0 ? [`${String(waiting)} updates waiting`] : []),
            ],
          }),
        );
      }
      break;
    case "metal":
      for (const m of s.machines) {
        if (!m.physical) {
          continue;
        }
        const asset = s.assets.find((a) => a.machine === m.id);
        const mi = m.managementInterface;
        g.onMachine(
          m,
          row({
            thing: `machine:${String(m.id)}`,
            name: m.hostName,
            kind: "physical machine",
            state: machineState(m),
            level: machineLevel(s, m),
            on: asset
              ? { thing: `asset:${String(asset.id)}`, name: asset.name }
              : undefined,
            details: [
              `${m.maker} ${m.model}`.trim(),
              ...(serialOf(m) ? [`serial number ${serialOf(m)}`] : []),
              ...(mi
                ? [
                    `${mi.protocol === "ipmi" ? "IPMI" : "Redfish"} at ${mi.address}`,
                    `power ${mi.power.toLowerCase()}`,
                  ]
                : []),
              ...(asset?.placePath ? [asset.placePath] : []),
            ],
          }),
        );
      }
      break;
    case "network": {
      const out: S["LayerGroup"][] = [];
      for (const sn of s.plan.subnets) {
        const name = sn.vlan
          ? `VLAN ${String(sn.vlan.vlanId)}, ${sn.vlan.name}`
          : "No VLAN";
        let group = out.find((o) => o.name === name);
        if (!group) {
          group = { name, rows: [] };
          out.push(group);
        }
        const thing = `subnet:${String(sn.id)}`;
        const ref = { thing, name: sn.network };
        group.rows.push(
          row({
            thing,
            name: sn.network,
            kind: "subnet",
            state: usageText(sn),
            level: flaggedAs(s, thing),
            details: [sn.purpose],
          }),
        );
        for (const a of sn.assignments) {
          group.rows.push(
            row({
              thing: a.machine ? `machine:${String(a.machine)}` : undefined,
              name: a.address,
              kind: "address",
              state: "assigned",
              level: "ok",
              on: ref,
              details: [a.machine ? `${a.hostName} ${a.interface}` : a.device],
            }),
          );
        }
        for (const u of sn.unknown) {
          group.rows.push(
            row({
              name: u.address,
              kind: "address",
              state: "in use outside the plan",
              level: "attention",
              on: ref,
              details: [u.mac],
            }),
          );
        }
      }
      return out.sort((a, b) => a.name.localeCompare(b.name));
    }
    default:
      return undefined;
  }
  const groups = g.list();
  for (const group of groups) {
    group.rows.sort((a, b) => rank[a.level] - rank[b.level]);
  }
  return groups;
}

function usage(sn: S["PlanSubnet"]) {
  const bits = Number(sn.network.split("/")[1] ?? "24");
  const hosts = 2 ** (32 - bits) - 2;
  const reserved = sn.reserved.reduce(
    (n, r) =>
      n + Number(r.last.split(".")[3]) - Number(r.first.split(".")[3]) + 1,
    0,
  );
  const assigned = sn.assignments.length;
  const used = assigned + reserved + (sn.gateway ? 1 : 0);
  return {
    hosts,
    assigned,
    reserved,
    gateway: sn.gateway !== "",
    used,
    left: hosts - used,
  };
}

function usageText(sn: S["PlanSubnet"]): string {
  const u = usage(sn);
  return `${String(u.assigned)} assigned, ${String(u.left)} of ${String(u.hosts)} left`;
}

export function capacity(s: Sample): S["Capacity"] {
  return {
    clusters: s.clusters.map((c) => ({
      id: c.id,
      name: c.name,
      members: (c.status?.members ?? []).map((m) => {
        const guests = s.machines.filter(
          (g) =>
            g.cluster?.id === c.id &&
            g.cluster.guest?.node === m.name &&
            g.cluster.guest.state === "running",
        );
        return {
          name: m.name,
          machine: m.machine,
          online: m.online,
          inMaintenance: false,
          cores: m.cpus / 2,
          cpusGiven: guests.reduce(
            (n, g) => n + (g.cluster?.guest?.cpus ?? 0),
            0,
          ),
          load: m.cpuUsed,
          memory: m.memory,
          memoryGiven: guests.reduce(
            (n, g) => n + (g.cluster?.guest?.memory ?? 0),
            0,
          ),
          memoryUsed: m.memoryUsed,
        };
      }),
      reckoning:
        c.id === 1
          ? { member: "pve2", holds: true, at: ago(5) }
          : {
              member: "test1",
              holds: false,
              why: "test3 is offline, so test2 alone could not take test1's 16 GiB of guests and its own",
              at: ago(5),
            },
    })),
    pools: s.clusters
      .flatMap((c) =>
        (c.status?.pools ?? []).map((p) => ({
          cluster: c.id,
          clusterName: c.name,
          member: p.member,
          name: p.name,
          kind: "ZFS pool",
          size: p.size,
          used: p.used,
        })),
      )
      .concat(
        s.clusters.flatMap((c) =>
          (c.status?.thinPools ?? []).map((t) => ({
            cluster: c.id,
            clusterName: c.name,
            member: t.member,
            name: `${t.volumeGroup}/${t.name}`,
            kind: "LVM thin pool",
            size: t.size,
            used: t.used,
            metadataSize: t.metadataSize,
            metadataUsed: t.metadataUsed,
          })),
        ),
      ),
    storage: s.clusters.flatMap((c) =>
      (c.status?.storage ?? [])
        .filter((st) => st.shared)
        .map((st) => ({
          cluster: c.id,
          clusterName: c.name,
          name: st.name,
          kind: st.type,
          size: st.members[0]?.size ?? 0,
          used: st.members[0]?.used ?? 0,
        })),
    ),
    datastores: s.backupServer.datastores.map((d) => ({
      server: s.backupServer.machine,
      serverName: s.backupServer.name,
      name: d.name,
      size: d.total,
      used: d.used,
    })),
    subnets: s.plan.subnets.map((sn) => ({
      id: sn.id,
      network: sn.network,
      vlan: sn.vlan?.vlanId,
      ...usage(sn),
    })),
  };
}

/** A thing's name and kind, for its note and its box. */
export function describe(
  s: Sample,
  thing: string,
): { name: string; kind: string } {
  const [kind = "", id = "", ...rest] = thing.split(":");
  const n = Number(id);
  switch (kind) {
    case "company":
      return { name: "the company", kind: "company" };
    case "machine": {
      const m = s.machines.find((x) => x.id === n);
      return { name: m?.hostName ?? thing, kind: m ? kindOf(m) : "machine" };
    }
    case "cluster":
      return {
        name: s.clusters.find((c) => c.id === n)?.name ?? thing,
        kind: "Proxmox VE cluster",
      };
    case "kubernetes":
      return {
        name: s.kubernetes.find((k) => k.id === n)?.name ?? thing,
        kind: "Kubernetes cluster",
      };
    case "asset":
      return {
        name: s.assets.find((a) => a.id === n)?.name ?? thing,
        kind: "asset",
      };
    case "subnet":
      return {
        name: s.plan.subnets.find((x) => x.id === n)?.network ?? thing,
        kind: "subnet",
      };
    case "vlan": {
      const v = s.plan.vlans.find((x) => x.id === n);
      return { name: v ? `VLAN ${String(v.vlanId)}` : thing, kind: "VLAN" };
    }
    case "place":
      return {
        name: s.places.find((p) => p.id === n)?.name ?? thing,
        kind: "place",
      };
    case "workload":
      return {
        name: `${rest[0] ?? ""}/${rest[2] ?? ""}`,
        kind: (rest[1] ?? "workload").toLowerCase(),
      };
    case "pod":
      return { name: `${rest[0] ?? ""}/${rest[1] ?? ""}`, kind: "pod" };
    case "stack":
      return { name: rest[0] ?? "", kind: "Compose stack" };
    case "container":
      return { name: rest[0] ?? "", kind: "Docker container" };
    case "service":
      return { name: rest.join(":"), kind: "system service" };
  }
  return { name: thing, kind };
}

/** A thing's level, as its box shows it. */
function levelOf(s: Sample, thing: string): Level {
  const [kind = "", id = ""] = thing.split(":");
  if (kind === "machine") {
    const m = s.machines.find((x) => x.id === Number(id));
    return m ? machineLevel(s, m) : "ok";
  }
  if (kind === "cluster") {
    const c = s.clusters.find((x) => x.id === Number(id));
    return worse(
      flaggedAs(s, thing),
      c?.status?.members.some((m) => !m.online) ? "attention" : "ok",
    );
  }
  return flaggedAs(s, thing);
}

function box(
  s: Sample,
  thing: string,
  state: string,
  details: string[],
): S["TraceBox"] {
  const { name, kind } = describe(s, thing);
  return {
    thing,
    name,
    kind,
    state,
    level: levelOf(s, thing),
    details,
    noted: noted(s, thing),
  };
}

function machineBox(s: Sample, m: S["Machine"]): S["TraceBox"] {
  return box(
    s,
    `machine:${String(m.id)}`,
    machineState(m),
    [m.address, `${m.distribution} ${m.version}`.trim()].filter(Boolean),
  );
}

/** What lies below machines: their members, hardware, storage and network. */
function below(s: Sample, ms: S["Machine"][]): S["TraceTier"][] {
  const hosts: S["TraceTier"] = { name: "Members", this: false, boxes: [] };
  const hardware: S["TraceTier"] = { name: "Hardware", this: false, boxes: [] };
  const storage: S["TraceTier"] = { name: "Storage", this: false, boxes: [] };
  const network: S["TraceTier"] = { name: "Network", this: false, boxes: [] };
  const seen = new Set<string>();
  const once = (t: S["TraceTier"], b: S["TraceBox"]) => {
    const key = `${t.name} ${b.thing ?? b.name}`;
    if (!seen.has(key)) {
      seen.add(key);
      t.boxes.push(b);
    }
  };
  for (const m of ms) {
    const host = s.machines.find((h) => h.id === m.cluster?.host);
    const metal = host ?? (m.physical ? m : undefined);
    if (host) {
      once(hosts, machineBox(s, host));
    }
    const asset = metal && s.assets.find((a) => a.machine === metal.id);
    if (asset) {
      once(
        hardware,
        box(s, `asset:${String(asset.id)}`, asset.state, [
          `${asset.maker} ${asset.model}`,
          asset.placePath,
        ]),
      );
    }
    const c = s.clusters.find((x) => x.id === m.cluster?.id);
    for (const d of m.cluster?.guest?.disks ?? []) {
      const st = c?.status?.storage.find((x) => x.name === d.storage);
      once(storage, {
        name: d.storage,
        kind: st ? `${st.type} storage` : "storage",
        state: "available",
        level: "ok",
        details: [st?.backing ?? ""],
        noted: false,
      });
    }
    for (const p of c?.status?.pools.filter(
      (x) => x.member === (metal?.cluster?.member ?? ""),
    ) ?? []) {
      once(storage, {
        name: `${p.name} on ${p.member}`,
        kind: "ZFS pool",
        state: p.health.toLowerCase(),
        level: p.health === "ONLINE" ? "ok" : "act now",
        details: [`${sizeText(p.used)} of ${sizeText(p.size)} used`],
        noted: false,
      });
    }
    const subnet = s.plan.subnets.find((sn) =>
      sn.assignments.some((a) => a.machine === m.id),
    );
    if (subnet) {
      once(
        network,
        box(s, `subnet:${String(subnet.id)}`, usageText(subnet), [
          subnet.purpose,
        ]),
      );
    }
  }
  return [hosts, hardware, storage, network];
}

/** What runs above machines: their services, pods and guests. */
function above(s: Sample, ms: S["Machine"][]): S["TraceTier"][] {
  const services: S["TraceTier"] = { name: "Services", this: false, boxes: [] };
  const pods: S["TraceTier"] = { name: "Pods", this: false, boxes: [] };
  const guests: S["TraceTier"] = { name: "Guests", this: false, boxes: [] };
  for (const m of ms) {
    for (const st of m.docker?.stacks ?? []) {
      const running = st.containers.filter((c) => c.state === "running").length;
      services.boxes.push(
        box(
          s,
          `stack:${String(m.id)}:${st.project}`,
          `${String(running)} of ${String(st.containers.length)} running`,
          [`on ${m.hostName}`],
        ),
      );
    }
    const units = m.services?.units ?? [];
    if (units.length > 0) {
      const failed = units.filter((u) => u.state === "failed").length;
      services.boxes.push({
        name: "System services",
        kind: `on ${m.hostName}`,
        state: failed
          ? `${String(failed)} failed`
          : `${String(units.length)} running`,
        level: failed ? "attention" : "ok",
        details: [],
        noted: false,
      });
    }
    for (const k of s.kubernetes) {
      const node = k.nodes.find((n) => n.machine === m.id);
      for (const w of k.workloads) {
        for (const p of w.pods.filter((x) => x.node === node?.name)) {
          const [state, level] = podState(p);
          pods.boxes.push({
            thing: `pod:${String(k.id)}:${w.namespace}:${p.name}`,
            name: `${w.namespace}/${p.name}`,
            kind: "pod",
            state,
            level,
            details: [`of ${w.kind.toLowerCase()} ${w.name}`],
            noted: false,
          });
        }
      }
    }
    for (const g of s.machines.filter((x) => x.cluster?.host === m.id)) {
      guests.boxes.push(machineBox(s, g));
    }
  }
  return [services, pods, guests].filter((t) => t.boxes.length > 0);
}

function chain(
  thisBox: S["TraceBox"],
  up: S["TraceTier"][],
  down: S["TraceTier"][],
): S["TraceTier"][] {
  return [
    ...up,
    { name: "This", this: true, boxes: [thisBox] },
    ...down.filter((t) => t.boxes.length > 0),
  ];
}

export function trace(s: Sample, thing: string): S["Trace"] | undefined {
  const [kind = "", id = ""] = thing.split(":");
  const n = Number(id);
  const { name } = describe(s, thing);
  const ref = { thing, name };
  switch (kind) {
    case "machine": {
      const m = s.machines.find((x) => x.id === n);
      if (!m) {
        return undefined;
      }
      return {
        thing: ref,
        tiers: chain(machineBox(s, m), above(s, [m]), below(s, [m])),
      };
    }
    case "cluster": {
      const c = s.clusters.find((x) => x.id === n);
      if (!c) {
        return undefined;
      }
      const members = s.machines.filter(
        (m) => m.cluster?.id === n && m.cluster.member,
      );
      const guests = s.machines.filter(
        (m) => m.cluster?.id === n && m.cluster.guest,
      );
      const tiers = below(s, members);
      tiers[0] = {
        name: "Members",
        this: false,
        boxes: members.map((m) => machineBox(s, m)),
      };
      return {
        thing: ref,
        tiers: chain(
          box(s, thing, c.reachable ? "answering" : "not answering", [
            `Proxmox VE ${c.status?.version ?? ""}`,
            `${String(members.length)} members`,
          ]),
          [
            {
              name: "Guests",
              this: false,
              boxes: guests.map((g) => machineBox(s, g)),
            },
          ],
          tiers,
        ),
      };
    }
    case "kubernetes": {
      const k = s.kubernetes.find((x) => x.id === n);
      if (!k) {
        return undefined;
      }
      const ms = s.machines.filter((m) =>
        k.nodes.some((node) => node.machine === m.id),
      );
      const services: S["TraceTier"] = {
        name: "Services",
        this: false,
        boxes: k.workloads.map((w) => {
          const [state, level] = workloadState(w);
          return {
            thing: `workload:${String(k.id)}:${w.namespace}:${w.kind}:${w.name}`,
            name: `${w.namespace}/${w.name}`,
            kind: w.kind.toLowerCase(),
            state,
            level,
            details: [count(w.pods.length, "pod")],
            noted: false,
          };
        }),
      };
      const nodes: S["TraceTier"] = {
        name: "Nodes",
        this: false,
        boxes: ms.map((m) => machineBox(s, m)),
      };
      return {
        thing: ref,
        tiers: chain(
          box(s, thing, "answering", [
            k.version,
            `${String(k.nodes.length)} nodes`,
          ]),
          [services],
          [nodes, ...below(s, ms)],
        ),
      };
    }
    case "subnet": {
      const sn = s.plan.subnets.find((x) => x.id === n);
      if (!sn) {
        return undefined;
      }
      const ms = s.machines.filter((m) =>
        sn.assignments.some((a) => a.machine === m.id),
      );
      return {
        thing: ref,
        tiers: chain(
          box(s, thing, usageText(sn), [sn.purpose]),
          [
            {
              name: "Machines",
              this: false,
              boxes: ms.map((m) => machineBox(s, m)),
            },
          ],
          sn.vlan
            ? [
                {
                  name: "VLAN",
                  this: false,
                  boxes: [
                    box(s, `vlan:${String(sn.vlan.id)}`, sn.vlan.name, []),
                  ],
                },
              ]
            : [],
        ),
      };
    }
    case "asset": {
      const a = s.assets.find((x) => x.id === n);
      if (!a) {
        return undefined;
      }
      const m = s.machines.find((x) => x.id === a.machine);
      return {
        thing: ref,
        tiers: chain(
          box(s, thing, a.state, [
            `${a.maker} ${a.model}`,
            `serial number ${a.serialNumber}`,
          ]),
          m
            ? [{ name: "Machines", this: false, boxes: [machineBox(s, m)] }]
            : [],
          [
            {
              name: "Place",
              this: false,
              boxes: [
                box(
                  s,
                  `place:${String(a.place)}`,
                  a.placePath,
                  a.rackUnit
                    ? [
                        `units ${String(a.rackUnit)} to ${String(a.rackUnit + a.rackUnits - 1)}`,
                      ]
                    : [],
                ),
              ],
            },
          ],
        ),
      };
    }
  }
  const { kind: k } = describe(s, thing);
  return {
    thing: ref,
    tiers: chain(
      {
        thing,
        name,
        kind: k,
        state: "",
        level: levelOf(s, thing),
        details: [],
        noted: noted(s, thing),
      },
      [],
      [],
    ),
  };
}

export function search(s: Sample, q: string): S["SearchResults"] {
  const query = q.trim().toLowerCase();
  const hit = (...texts: (string | undefined)[]) =>
    query !== "" && texts.some((t) => t?.toLowerCase().includes(query));
  const groups: S["SearchGroup"][] = [
    {
      name: "Machines",
      results: s.machines
        .filter((m) => hit(m.hostName, m.address, m.serialNumber))
        .map((m) => ({
          thing: `machine:${String(m.id)}`,
          name: m.hostName,
          kind: kindOf(m),
          detail: m.address || undefined,
        })),
    },
    {
      name: "Clusters",
      results: [
        ...s.clusters
          .filter((c) => hit(c.name))
          .map((c) => ({
            thing: `cluster:${String(c.id)}`,
            name: c.name,
            kind: "Proxmox VE cluster",
          })),
        ...s.kubernetes
          .filter((k) => hit(k.name))
          .map((k) => ({
            thing: `kubernetes:${String(k.id)}`,
            name: k.name,
            kind: "Kubernetes cluster",
          })),
      ],
    },
    {
      name: "Workloads",
      results: s.kubernetes.flatMap((k) =>
        k.workloads
          .filter((w) => hit(w.name, w.namespace))
          .map((w) => ({
            thing: `workload:${String(k.id)}:${w.namespace}:${w.kind}:${w.name}`,
            name: `${w.namespace}/${w.name}`,
            kind: w.kind.toLowerCase(),
            detail: k.name,
          })),
      ),
    },
    {
      name: "Assets",
      results: s.assets
        .filter((a) => hit(a.name, a.tag, a.serialNumber))
        .map((a) => ({
          thing: `asset:${String(a.id)}`,
          name: a.name,
          kind: a.kind,
          detail: a.tag,
        })),
    },
    {
      name: "Subnets",
      results: s.plan.subnets
        .filter(
          (sn) =>
            hit(sn.network, sn.purpose) ||
            sn.assignments.some((a) => a.address.startsWith(query)),
        )
        .map((sn) => ({
          thing: `subnet:${String(sn.id)}`,
          name: sn.network,
          kind: "subnet",
          detail: sn.purpose,
        })),
    },
  ].filter((g) => g.results.length > 0);
  return {
    groups,
    history: s.history
      .filter((h) => hit(h.entry.summary))
      .slice(0, 5)
      .map((h) => h.entry),
  };
}

export function noteListing(s: Sample): S["NoteListing"][] {
  return s.notes
    .filter((n) => n.text !== "")
    .map((n) => ({ ...n, level: levelOf(s, n.thing) }));
}

export function memberDisks(s: Sample, machine: number): S["MemberDisks"] {
  const m = s.machines.find((x) => x.id === machine);
  const disks = m?.systemHardware?.disks ?? [];
  return {
    disks: disks.map((d, i) => {
      const nvme = d.media === "SSD";
      const path = nvme
        ? `/dev/nvme${String(i)}n1`
        : `/dev/sd${String.fromCharCode(97 + i - 2)}`;
      const inRpool = nvme && i < 2;
      return {
        path,
        size: d.capacityBytes,
        text: `${path.replace("/dev/", "")}, ${String(Math.round(d.capacityBytes / GB))} GB ${nvme ? "NVMe" : "HDD"}`,
        model: d.model,
        serial: d.serialNumber,
        kind: nvme ? "nvme" : "hdd",
        health: "PASSED",
        use: inRpool || (m?.hostName === "pve3" && !nvme) ? "in-use" : "empty",
        holds: inRpool
          ? "the ZFS pool rpool"
          : !nvme && m?.hostName === "pve3"
            ? "the ZFS pool tank"
            : undefined,
      };
    }),
    mirrorReason: "",
    raidzNote: "A RAIDZ pool needs three disks or more of one size.",
  };
}

export function room(
  s: Sample,
  cluster: number,
  memory: number,
): S["ClusterRoom"] {
  const c = s.clusters.find((x) => x.id === cluster);
  const members = (c?.status?.members ?? []).map((m) => {
    const free = m.online ? m.memory - m.memoryUsed : 0;
    return {
      member: m.name,
      machine: m.machine ?? 0,
      free,
      holds: m.online && free >= memory,
      short: m.online && free < memory,
      why: m.online ? undefined : "it is offline",
    };
  });
  const best = [...members]
    .filter((m) => m.holds)
    .sort((a, b) => b.free - a.free)[0];
  return {
    members,
    suggested: best?.member ?? "",
    reason: best
      ? `${best.member} has the most memory free`
      : "no member has room for it",
  };
}
