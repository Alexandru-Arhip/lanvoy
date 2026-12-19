import { Link, useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { useQueryClient } from "@tanstack/react-query";

import { $api, message } from "../api/client";
import { system, when } from "../format";
import { machineRoute } from "../router";
import { HardwareParts } from "./HardwareParts";
import { HistoryTable } from "./HistoryTable";
import { MachineInstall } from "./MachineInstall";
import { MachineWipe } from "./MachineWipe";
import { MachineRemoval } from "./MachineRemoval";
import { MachineBackupServer } from "./BackupServer";
import { MachineCluster } from "./MachineCluster";
import { MachineContainers } from "./MachineContainers";
import { MachineServices } from "./MachineServices";
import { MachineInterface } from "./MachineInterface";
import { NetworkChanges } from "./MachineNetwork";
import { NoteBox } from "./NoteBox";
import { ThingLinks } from "./things";

/** inSubnet reports whether an IPv4 address lies in a range such as 10.20.0.0/24. */
function inSubnet(address: string, network: string): boolean {
  const toNumber = (a: string) =>
    a.split(".").reduce((n, part) => n * 256 + Number(part), 0);
  const [base = "", bits = "32"] = network.split("/");
  const size = 2 ** (32 - Number(bits));
  return (
    Math.floor(toNumber(address) / size) === Math.floor(toNumber(base) / size)
  );
}

/** resolversText writes a machine's DNS servers, and how they stand to its subnet's in the plan. */
function resolversText(
  servers: string[],
  byLanvoy: boolean,
  subnet?: { network: string; dnsServers: string[] },
): string {
  let text = `${servers.join(", ") || "none"}, ${byLanvoy ? "set by Lanvoy" : "the machine's own"}`;
  if (subnet && subnet.dnsServers.length > 0) {
    const same =
      servers.length === subnet.dnsServers.length &&
      subnet.dnsServers.every((s) => servers.includes(s));
    text += same
      ? `; as the plan gives ${subnet.network}`
      : `; the plan gives ${subnet.network} ${subnet.dnsServers.join(", ")}`;
  }
  return text;
}

export function Machine() {
  const { machine: id } = machineRoute.useParams();
  const navigate = useNavigate();
  const path = { params: { path: { machine: id } } };
  const machine = $api.useQuery("get", "/machines/{machine}", path);
  const history = $api.useQuery("get", "/history", {
    params: { query: { thing: `machine:${String(id)}`, limit: 50 } },
  });
  const toChange = (p: { change: number }) =>
    navigate({ to: "/changes/$change", params: { change: p.change } });
  const adopt = $api.useMutation("post", "/machines/{machine}/adopt", {
    onSuccess: toChange,
  });
  const timeZone = $api.useMutation("post", "/machines/{machine}/time-zone", {
    onSuccess: toChange,
  });
  const mark = $api.useMutation("post", "/machines/{machine}/approval", {
    onSuccess: toChange,
  });
  const rename = $api.useMutation("post", "/machines/{machine}/name", {
    onSuccess: toChange,
  });
  const restart = $api.useMutation("post", "/restart", {
    onSuccess: toChange,
  });
  const client = useQueryClient();
  const confirm = $api.useMutation("post", "/machines/{machine}/identity", {
    onSuccess: () =>
      void client.invalidateQueries({
        predicate: (q) => String(q.queryKey[1]).startsWith("/machines"),
      }),
  });
  const plan = $api.useQuery("get", "/plan");
  const [zone, setZone] = useState("");
  const [name, setName] = useState("");

  if (machine.isError) {
    return <p role="alert">{message(machine.error)}</p>;
  }
  const m = machine.data;
  if (!m) {
    return <p>Loading…</p>;
  }
  const previewZone = (event: SubmitEvent) => {
    event.preventDefault();
    timeZone.mutate({ ...path, body: { zone } });
  };
  const previewRename = (event: SubmitEvent) => {
    event.preventDefault();
    rename.mutate({ ...path, body: { name } });
  };
  const proxmox = m.products.some((p) => p.name.startsWith("Proxmox"));

  return (
    <>
      <h1>{m.hostName}</h1>
      <ThingLinks thing={`machine:${String(m.id)}`} name={m.hostName} />
      {!m.goneAt && <NoteBox thing={`machine:${String(m.id)}`} />}
      {m.goneAt && (
        <p role="status">
          This machine left the model on {when(m.goneAt)}
          {m.goneWhy && `: ${m.goneWhy}`}. Its history stays; started from a USB
          stick or connected again, it comes back.
        </p>
      )}
      {m.answeredIdentity && (
        <section data-testid="identity-question">
          <p role="alert">
            {m.hostName} answers through Lanvoy&apos;s own account at{" "}
            {m.answeredIdentity.through}, with system UUID{" "}
            {m.answeredIdentity.uuid}
            {m.answeredIdentity.serialNumber &&
              ` and serial number ${m.answeredIdentity.serialNumber}`}
            , not {m.systemUuid}. Nothing reaches it until someone confirms it
            is the same machine, such as after a new motherboard; it then keeps
            its history, asset, scopes and addresses.
          </p>
          <button
            type="button"
            disabled={confirm.isPending}
            onClick={() => {
              if (m.answeredIdentity) {
                confirm.mutate({
                  ...path,
                  body: { uuid: m.answeredIdentity.uuid },
                });
              }
            }}
          >
            It is the same machine
          </button>
          {confirm.isError && <p role="alert">{message(confirm.error)}</p>}
        </section>
      )}
      {!m.osReached && !m.goneAt && !m.cluster?.guest && (
        <p role="status">
          Lanvoy knows this machine through its management interface alone. Once
          an operating system runs on it, connect the machine, and Lanvoy joins
          the two by its hardware.
        </p>
      )}
      {!m.osReached && !m.goneAt && m.cluster?.guest && (
        <p role="status">
          Lanvoy knows this guest through its cluster alone. Connect its system
          over SSH, and Lanvoy joins the two: a virtual machine by its system
          UUID, a container by the MAC address its cluster gave it.
        </p>
      )}
      <MachineCluster m={m} />
      {m.kubernetesNode && (
        <p data-testid="kubernetes-node">
          A node of the Kubernetes cluster{" "}
          <Link
            to="/kubernetes/$cluster"
            params={{ cluster: m.kubernetesNode.cluster }}
          >
            {m.kubernetesNode.clusterName}
          </Link>
          , as {m.kubernetesNode.node}.
        </p>
      )}
      <MachineBackupServer m={m} />
      {m.osReached && !m.reachable && (
        <p role="status">
          Unreachable: the facts below were read on {when(m.readAt)}.{" "}
          {m.readError}
        </p>
      )}
      <table>
        <tbody>
          <tr>
            <th>State</th>
            <td data-testid="machine-state">{m.state}</td>
          </tr>
          <tr>
            <th>System UUID</th>
            <td>{m.systemUuid}</td>
          </tr>
          <tr>
            <th>Serial number</th>
            <td>{m.serialNumber || "not known"}</td>
          </tr>
          {(m.maker || m.model) && (
            <tr>
              <th>Maker and model</th>
              <td data-testid="maker-model">
                {[m.maker, m.model].filter(Boolean).join(", ")}
              </td>
            </tr>
          )}
          <tr>
            <th>Asset</th>
            <td data-testid="machine-asset">
              {m.goneAt ? (
                "none: it left the model"
              ) : m.asset !== undefined ? (
                <Link to="/inventory/$asset" params={{ asset: m.asset }}>
                  Its asset in the inventory
                </Link>
              ) : m.physical ? (
                "not created yet"
              ) : m.virtualization ? (
                `none: its system runs on ${m.virtualization}`
              ) : (
                "none: not known to be physical"
              )}
            </td>
          </tr>
          {m.osReached && (
            <>
              <tr>
                <th>System</th>
                <td data-testid="system">
                  {system(m)}, kernel {m.kernel}
                </td>
              </tr>
              <tr>
                <th>Time zone</th>
                <td data-testid="time-zone">{m.timeZone}</td>
              </tr>
              <tr>
                <th>Time servers</th>
                <td data-testid="time-servers">
                  {m.settings
                    ? `${m.settings.timeServers.join(", ") || "none"}, ${
                        m.settings.lanvoyTimeServers.length > 0
                          ? "set by Lanvoy"
                          : "the distribution's"
                      }`
                    : "not read yet"}
                </td>
              </tr>
              <tr>
                <th>Console</th>
                <td data-testid="console">
                  {m.settings ? m.settings.console : "not read yet"}
                </td>
              </tr>
              <tr>
                <th>DNS servers</th>
                <td data-testid="resolvers">
                  {m.settings
                    ? resolversText(
                        m.settings.resolvers,
                        m.settings.lanvoyResolvers.length > 0,
                        (plan.data?.subnets ?? []).find((s) =>
                          inSubnet(m.address, s.network),
                        ),
                      )
                    : "not read yet"}
                </td>
              </tr>
              <tr>
                <th>Address</th>
                <td>{m.address}</td>
              </tr>
              <tr>
                <th>Started</th>
                <td>{when(m.startedAt)}</td>
              </tr>
              <tr>
                <th>Read</th>
                <td>{when(m.readAt)}</td>
              </tr>
            </>
          )}
          <tr>
            <th>Approval</th>
            <td data-testid="approval">
              {m.approvalForEveryChange
                ? "every change needs approval"
                : "risky changes need approval"}{" "}
              <button
                type="button"
                disabled={mark.isPending}
                onClick={() => {
                  mark.mutate({
                    ...path,
                    body: { required: !m.approvalForEveryChange },
                  });
                }}
              >
                {m.approvalForEveryChange
                  ? "Let changes that are not risky run without approval"
                  : "Make every change need approval"}
              </button>
            </td>
          </tr>
        </tbody>
      </table>
      {mark.isError && <p role="alert">{message(mark.error)}</p>}
      {m.physical && !m.managementInterface && m.systemHardware && (
        <>
          <h2>Hardware</h2>
          <p>As its system reads it; memory is what the system holds online.</p>
          <table data-testid="system-hardware">
            <tbody>
              <HardwareParts hw={m.systemHardware} />
            </tbody>
          </table>
        </>
      )}

      {m.managementInterface && (
        <MachineInterface machine={id} mi={m.managementInterface} />
      )}
      {(m.managementInterface ?? m.inspection ?? m.waitingStick) && (
        <MachineInstall
          machine={id}
          mi={m.managementInterface}
          inspection={m.inspection}
          stick={m.waitingStick}
        />
      )}
      {(m.managementInterface ?? m.inspection ?? m.waitingStick) && (
        <MachineWipe
          machine={id}
          mi={m.managementInterface}
          stick={m.waitingStick}
          wipedAt={m.wipedAt}
          wipedBy={m.wipedBy}
        />
      )}
      {!m.osReached && !m.goneAt && !m.cluster && (
        <MachineRemoval
          machine={id}
          viaInterface={m.managementInterface !== undefined}
        />
      )}

      {m.osReached && (
        <>
          <h2>Local users</h2>
          {m.localUsers.length === 0 ? (
            <p>None read yet.</p>
          ) : (
            <table>
              <thead>
                <tr>
                  <th>User</th>
                  <th>Kept by</th>
                  <th>State</th>
                  <th>SSH keys</th>
                </tr>
              </thead>
              <tbody>
                {m.localUsers.map((u) => (
                  <tr key={u.name} data-testid={`user-${u.name}`}>
                    <td>{u.name}</td>
                    <td>
                      {u.local
                        ? "Lanvoy, as a local user"
                        : u.lanvoy
                          ? "Lanvoy, for a person"
                          : "the machine"}
                    </td>
                    <td>{u.expired ? "locked" : "signs in"}</td>
                    <td>{u.keys.length === 0 ? "none" : u.keys.join(", ")}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}

          <MachineServices machine={id} services={m.services} />
          <MachineContainers machine={id} docker={m.docker} />

          <h2>Network</h2>
          {m.network ? (
            <section data-testid="network">
              <p>
                Set up with{" "}
                {m.network.tool === "none"
                  ? "a tool Lanvoy does not know"
                  : m.network.tool}
                .
              </p>
              <table>
                <thead>
                  <tr>
                    <th>Interface</th>
                    <th>Kind</th>
                    <th>State</th>
                    <th>Addresses</th>
                    <th>Switch port</th>
                  </tr>
                </thead>
                <tbody>
                  {m.network.interfaces.map((i) => (
                    <tr key={i.name} data-testid={`interface-${i.name}`}>
                      <td>{i.name}</td>
                      <td>
                        {i.kind}
                        {i.kind === "vlan" &&
                          ` ${String(i.vlanId)} on ${i.parent}`}
                        {i.master && `, in ${i.master}`}
                      </td>
                      <td>
                        {i.up ? (i.carrier ? "up" : "up, no link") : "down"}
                      </td>
                      <td>{i.addresses.join(", ")}</td>
                      <td>{i.switch || "not reported"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
              <p data-testid="routes">
                Routes:{" "}
                {m.network.routes.length === 0
                  ? "none"
                  : m.network.routes
                      .map(
                        (r) =>
                          `${r.destination}${r.gateway ? ` via ${r.gateway}` : ""} on ${r.interface}`,
                      )
                      .join("; ")}
              </p>
              <details>
                <summary>
                  Neighbors: {m.network.neighbors.length} addresses talked to
                  recently
                </summary>
                <ul>
                  {m.network.neighbors.map((n) => (
                    <li key={`${n.interface}-${n.address}`}>
                      {n.address} on {n.interface}, {n.mac}
                    </li>
                  ))}
                </ul>
              </details>
              {m.state !== "observed" && (
                <NetworkChanges
                  machine={id}
                  network={m.network}
                  subnets={plan.data?.subnets ?? []}
                />
              )}
            </section>
          ) : (
            <p>Not read yet.</p>
          )}

          <h2>Addresses in the plan</h2>
          {(() => {
            const mine = (plan.data?.subnets ?? []).flatMap((s) =>
              s.assignments.filter((a) => a.machine === id),
            );
            return mine.length === 0 ? (
              <p>The address plan assigns it no address.</p>
            ) : (
              <ul data-testid="assignments">
                {mine.map((a) => (
                  <li key={a.id}>
                    {a.address} on {a.interface}
                  </li>
                ))}
              </ul>
            );
          })()}

          <h2>Updates</h2>
          {m.updates ? (
            <section data-testid="updates">
              {m.updates.error && <p role="status">{m.updates.error}</p>}
              {m.updates.workedOut && (
                <p>
                  {m.updates.pending.length === 0
                    ? "No update is waiting."
                    : `${String(m.updates.pending.length)} waiting, ${String(m.updates.securityCount)} of them security updates.`}
                </p>
              )}
              {m.updates.restartNeeded && (
                <p>A restart is needed to finish updates it installed.</p>
              )}
              {m.updates.updatesItself && (
                <p>
                  It installs updates on its own, through unattended-upgrades;
                  the history records what it installs.
                </p>
              )}
              {m.updates.pending.length > 0 && (
                <details>
                  <summary>The updates waiting</summary>
                  <ul>
                    {m.updates.pending.map((u) => (
                      <li key={u.name}>
                        {u.name} {u.from ? `${u.from} → ` : "new, "}
                        {u.to}
                        {u.security && ", security"}
                        {!u.official && ", from another repository"}
                      </li>
                    ))}
                  </ul>
                </details>
              )}
            </section>
          ) : (
            <p>Not read yet.</p>
          )}
          {m.state !== "observed" && (
            <p>
              <Link to="/machine-updates">Apply updates</Link>
            </p>
          )}

          <h2>Packages installed by choice</h2>
          {m.packages ? (
            <>
              {m.packages.proxmox.length > 0 && (
                <p data-testid="proxmox-repositories">
                  Proxmox repositories in use: {m.packages.proxmox.join(", ")}
                </p>
              )}
              <ul data-testid="packages">
                {m.packages.chosen.map((p) => (
                  <li key={p.name}>
                    {p.name}
                    {p.origin === "other" && ", from another repository"}
                    {p.origin === "unknown" &&
                      ", whose origin shows once the machine fetches its package lists"}
                  </li>
                ))}
              </ul>
              {m.state !== "observed" && (
                <p>
                  <Link to="/packages">Install or remove packages</Link>
                </p>
              )}
            </>
          ) : (
            <p>Not read yet.</p>
          )}

          {m.state !== "observed" && (
            <p>
              <Link to="/machines/$machine/terminal" params={{ machine: id }}>
                Open a terminal
              </Link>
            </p>
          )}

          {m.state === "observed" ? (
            <section>
              <h2>Adopt</h2>
              <p>
                Adds the company&apos;s emergency keys and lets Lanvoy operate
                the machine.
              </p>
              <button
                type="button"
                disabled={adopt.isPending}
                onClick={() => {
                  adopt.mutate(path);
                }}
              >
                Preview adopting
              </button>
              {adopt.isError && <p role="alert">{message(adopt.error)}</p>}
            </section>
          ) : (
            <section>
              <h2>Time zone</h2>
              <form onSubmit={previewZone}>
                <label>
                  New time zone
                  <input
                    name="zone"
                    placeholder="Europe/Bucharest"
                    value={zone}
                    onChange={(e) => {
                      setZone(e.target.value);
                    }}
                    required
                  />
                </label>
                <button type="submit" disabled={timeZone.isPending}>
                  Preview the change
                </button>
              </form>
              {timeZone.isError && (
                <p role="alert">{message(timeZone.error)}</p>
              )}
              <h2>Name</h2>
              {proxmox ? (
                <p>
                  Proxmox hosts keep their name: their guests&apos;
                  configuration, certificates and cluster rely on it.
                </p>
              ) : (
                <form onSubmit={previewRename}>
                  <label>
                    New name, without a domain
                    <input
                      name="name"
                      placeholder="web-1"
                      value={name}
                      onChange={(e) => {
                        setName(e.target.value);
                      }}
                      required
                    />
                  </label>
                  <button type="submit" disabled={rename.isPending}>
                    Preview renaming
                  </button>
                </form>
              )}
              {rename.isError && <p role="alert">{message(rename.error)}</p>}
              {!m.managementInterface && (
                <>
                  <h2>Restart</h2>
                  <p>
                    Restarting stops everything on the machine briefly; Lanvoy
                    waits until it answers again.
                  </p>
                  <button
                    type="button"
                    disabled={restart.isPending}
                    onClick={() => {
                      restart.mutate({ body: { machines: [id] } });
                    }}
                  >
                    Preview restarting
                  </button>
                  {restart.isError && (
                    <p role="alert">{message(restart.error)}</p>
                  )}
                </>
              )}
              <p>
                <Link to="/settings">
                  Change the time servers or the console of machines
                </Link>
              </p>
            </section>
          )}
        </>
      )}

      <h2>History</h2>
      {history.data && <HistoryTable entries={history.data} />}
    </>
  );
}
