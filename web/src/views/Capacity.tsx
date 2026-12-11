import { Link } from "@tanstack/react-router";

import { $api, message, type Schemas } from "../api/client";
import { binary, when } from "../format";

type Cluster = Schemas["ClusterCapacity"];

/** The share of a whole, as a whole percentage, rounded down. */
function percent(part: number, whole: number): number {
  return whole > 0 ? Math.floor((part / whole) * 100) : 0;
}

/**
 * A bar of use, colored by the thresholds it passed; the figure beside it
 * says the same in words, so the color is never the only signal.
 */
function Bar({
  part,
  whole,
  attention,
  actNow,
}: {
  part: number;
  whole: number;
  attention?: number;
  actNow?: number;
}) {
  const share = whole > 0 ? part / whole : 0;
  const level =
    actNow !== undefined && share >= actNow
      ? "now"
      : attention !== undefined && share >= attention
        ? "attn"
        : "ok";
  return (
    <span className={`bar ${level}`} aria-hidden="true">
      <span style={{ width: `${String(Math.min(share, 1) * 100)}%` }} />
    </span>
  );
}

/** Processors: what running guests are given, against the cores, and the load. */
function processors(cores: number, given: number, load: number): string {
  const ratio =
    cores > 0 ? `, ${(given / cores).toFixed(1).replace(/\.0$/, "")} to 1` : "";
  return `${String(given)} given on ${String(cores)} cores${ratio}; ${String(Math.round(load * 100))}% busy`;
}

/** Memory: what running guests are given, against the total, and what is used now. */
function memory(total: number, given: number, used: number): string {
  return `${binary(given)} of ${binary(total)} given to running guests; ${binary(used)} used now`;
}

/** The members' sum, as the cluster's own row. */
function sum(c: Cluster) {
  const members = c.members;
  const cores = members.reduce((n, m) => n + m.cores, 0);
  return {
    cores,
    given: members.reduce((n, m) => n + m.cpusGiven, 0),
    load:
      cores > 0 ? members.reduce((n, m) => n + m.load * m.cores, 0) / cores : 0,
    memory: members.reduce((n, m) => n + m.memory, 0),
    memoryGiven: members.reduce((n, m) => n + m.memoryGiven, 0),
    memoryUsed: members.reduce((n, m) => n + m.memoryUsed, 0),
  };
}

/** Whether the other members could hold the largest member's guests. */
export function Reckoning({ cluster }: { cluster: Cluster }) {
  const r = cluster.reckoning;
  if (cluster.members.length < 2) {
    return (
      <p data-testid={`reckoning-${cluster.name}`}>
        A cluster of one: its guests have no other member to go to.
      </p>
    );
  }
  if (!r) {
    return <p data-testid={`reckoning-${cluster.name}`}>Not reckoned yet.</p>;
  }
  return (
    <p
      data-testid={`reckoning-${cluster.name}`}
      role={r.holds ? undefined : "status"}
    >
      {r.holds
        ? `If ${r.member}, its largest member, went down, the others could hold its guests.`
        : `If ${r.member}, its largest member, went down, the others could not hold every guest: ${r.why ?? ""}.`}{" "}
      <span className="muted">Reckoned {when(r.at)}.</span>
    </p>
  );
}

/** A cluster's capacity: its row, then each member's, and its reckoning. */
export function ClusterCapacityTable({ cluster }: { cluster: Cluster }) {
  const total = sum(cluster);
  return (
    <>
      <table data-testid={`capacity-${cluster.name}`}>
        <thead>
          <tr>
            <th>Member</th>
            <th>Processors</th>
            <th>Memory</th>
          </tr>
        </thead>
        <tbody>
          <tr>
            <th>The cluster</th>
            <td>{processors(total.cores, total.given, total.load)}</td>
            <td>
              <Bar part={total.memoryGiven} whole={total.memory} />
              {memory(total.memory, total.memoryGiven, total.memoryUsed)}
            </td>
          </tr>
          {cluster.members.map((m) => (
            <tr key={m.name}>
              <td>
                {m.machine !== undefined ? (
                  <Link to="/machines/$machine" params={{ machine: m.machine }}>
                    {m.name}
                  </Link>
                ) : (
                  m.name
                )}
                {!m.online && ", offline"}
                {m.inMaintenance && ", in maintenance"}
              </td>
              <td>{processors(m.cores, m.cpusGiven, m.load)}</td>
              <td>
                <Bar part={m.memoryGiven} whole={m.memory} />
                {memory(m.memory, m.memoryGiven, m.memoryUsed)}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <Reckoning cluster={cluster} />
    </>
  );
}

/** A cluster's own capacity, on its page. */
export function ClusterCapacity({ id }: { id: number }) {
  const capacity = $api.useQuery("get", "/capacity");
  const cluster = capacity.data?.clusters.find((c) => c.id === id);
  if (!cluster) {
    return null;
  }
  return (
    <>
      <h2>Capacity</h2>
      <ClusterCapacityTable cluster={cluster} />
    </>
  );
}

const space = { attention: 0.8, actNow: 0.9 };

function where(s: Schemas["StorageCapacity"]): string {
  return s.member
    ? `${s.member}, of ${s.clusterName}`
    : `shared by ${s.clusterName}`;
}

function used(part: number, whole: number): string {
  return `${binary(part)} of ${binary(whole)}, ${String(percent(part, whole))}%`;
}

/**
 * Capacity, the last tab of the layers view, as the interface concept lays
 * it out: clusters, then pools and backup datastores, then subnets, each
 * group naming its thresholds.
 */
export function Capacity() {
  const capacity = $api.useQuery("get", "/capacity");
  if (capacity.isError) {
    return <p role="alert">{message(capacity.error)}</p>;
  }
  if (!capacity.data) {
    return <p>Loading…</p>;
  }
  const c = capacity.data;
  return (
    <>
      <h1>Capacity</h1>
      <p>
        What each cluster, member, pool and subnet holds, and what of it is in
        use.
      </p>
      <section aria-labelledby="capacity-clusters">
        <h2 id="capacity-clusters">Clusters</h2>
        <p className="thresholds">
          Room is judged by the memory running guests are given. A cluster is
          flagged for attention when its other members could not hold every
          guest of its largest member, reckoned as its maintenance would move
          them, every 5 minutes and after each change.
        </p>
        {c.clusters.length === 0 && <p>No cluster is connected.</p>}
        {c.clusters.map((cluster) => (
          <div key={cluster.id}>
            <h3>
              <Link to="/clusters/$cluster" params={{ cluster: cluster.id }}>
                {cluster.name}
              </Link>
            </h3>
            <ClusterCapacityTable cluster={cluster} />
          </div>
        ))}
      </section>
      <section aria-labelledby="capacity-pools">
        <h2 id="capacity-pools">Pools and backup datastores</h2>
        <p className="thresholds">
          Flagged at 80% full for attention, where ZFS starts to slow down, and
          at 90% to act on now; a flag falls back only 5 points below. A thin
          pool counts its data or its metadata, whichever is fuller.
        </p>
        {c.pools.length === 0 && c.datastores.length === 0 ? (
          <p>No pool or backup datastore.</p>
        ) : (
          <table data-testid="pools">
            <thead>
              <tr>
                <th>Pool</th>
                <th>Where</th>
                <th>Used</th>
              </tr>
            </thead>
            <tbody>
              {c.pools.map((p) => (
                <tr key={`${String(p.cluster)} ${p.member ?? ""} ${p.name}`}>
                  <td>
                    {p.kind === "zfs" ? "ZFS pool" : "LVM thin pool"} {p.name}
                  </td>
                  <td>{where(p)}</td>
                  <td>
                    <Bar part={p.used} whole={p.size} {...space} />
                    {used(p.used, p.size)}
                    {p.metadataSize !== undefined &&
                      p.metadataUsed !== undefined && (
                        <>; metadata {used(p.metadataUsed, p.metadataSize)}</>
                      )}
                  </td>
                </tr>
              ))}
              {c.datastores.map((d) => (
                <tr key={`${String(d.server)} ${d.name}`}>
                  <td>Datastore {d.name}</td>
                  <td>
                    <Link
                      to="/machines/$machine"
                      params={{ machine: d.server }}
                    >
                      {d.serverName}
                    </Link>
                  </td>
                  <td>
                    <Bar part={d.used} whole={d.size} {...space} />
                    {used(d.used, d.size)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        {c.storage.length > 0 && (
          <>
            <h3>Other storage</h3>
            <p className="thresholds">
              Shown, not flagged: Ceph warns on its own when nearly full, and a
              share belongs to the server that exports it.
            </p>
            <table data-testid="storage">
              <thead>
                <tr>
                  <th>Storage</th>
                  <th>Where</th>
                  <th>Used</th>
                </tr>
              </thead>
              <tbody>
                {c.storage.map((s) => (
                  <tr key={`${String(s.cluster)} ${s.member ?? ""} ${s.name}`}>
                    <td>
                      {s.name}, {s.kind}
                    </td>
                    <td>{where(s)}</td>
                    <td>
                      <Bar part={s.used} whole={s.size} />
                      {used(s.used, s.size)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </>
        )}
      </section>
      <section aria-labelledby="capacity-subnets">
        <h2 id="capacity-subnets">Subnets</h2>
        <p className="thresholds">
          Used means what Lanvoy can no longer hand out: the gateway, the
          assigned addresses and the reserved ranges. Flagged for attention at
          90% used; the flag falls back only 5 points below.
        </p>
        {c.subnets.length === 0 ? (
          <p>The address plan has no subnet.</p>
        ) : (
          <table data-testid="subnets">
            <thead>
              <tr>
                <th>Subnet</th>
                <th>Used</th>
              </tr>
            </thead>
            <tbody>
              {c.subnets.map((s) => (
                <tr key={s.id} data-testid={`subnet-${s.network}`}>
                  <td>
                    <Link to="/plan">{s.network}</Link>
                    {s.vlan !== undefined && `, VLAN ${String(s.vlan)}`}
                  </td>
                  <td>
                    <Bar part={s.used} whole={s.hosts} attention={0.9} />
                    {subnetText(s)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
    </>
  );
}

/** A subnet's use, as the flag says it: "229 of 254 used: 200 assigned, 28 reserved, the gateway; 25 left to hand out". */
function subnetText(s: Schemas["SubnetCapacity"]): string {
  const parts = [
    s.assigned > 0 ? `${String(s.assigned)} assigned` : "",
    s.reserved > 0 ? `${String(s.reserved)} reserved` : "",
    s.gateway ? "the gateway" : "",
  ].filter(Boolean);
  return `${String(s.used)} of ${String(s.hosts)} used${parts.length > 0 ? `: ${parts.join(", ")}` : ""}; ${String(s.left)} left to hand out`;
}
