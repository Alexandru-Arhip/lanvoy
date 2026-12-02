import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { binary } from "../format";

type Kind = Schemas["CreateGuestRequest"]["kind"];

function subnetText(s: Schemas["PlanSubnet"]): string {
  return `${s.network}${s.vlan ? ` (VLAN ${String(s.vlan.vlanId)})` : ""}${s.purpose ? `, ${s.purpose}` : ""}`;
}

/** The storage of a cluster that holds a guest's disk: images for a virtual machine, rootdir for a container. */
function storageFor(c: Schemas["Cluster"], kind: Kind): string[] {
  const content = kind === "lxc" ? "rootdir" : "images";
  const names = (c.status?.storage ?? [])
    .filter((s) => s.content.length === 0 || s.content.includes(content))
    .map((s) => s.name);
  return [...new Set(names)].sort();
}

/** What a member's room says: its free memory, or why it cannot hold the guest. */
function roomText(r: Schemas["MemberRoom"]): string {
  if (!r.holds) {
    return `${r.member}: cannot hold it, since ${r.why ?? "it cannot"}`;
  }
  return `${r.member}: ${binary(r.free)} not given to running guests${r.short ? ", less than the guest is given" : ""}`;
}

/** Creating a virtual machine or a container on a cluster, on the member Lanvoy suggests or the one chosen, previewed as a change. */
export function CreateGuest({ cluster }: { cluster: Schemas["Cluster"] }) {
  const navigate = useNavigate();
  const catalog = $api.useQuery("get", "/catalog");
  const plan = $api.useQuery("get", "/plan");
  const create = $api.useMutation("post", "/clusters/{cluster}/guests", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [kind, setKind] = useState<Kind>("qemu");
  const [release, setRelease] = useState("");
  const [name, setName] = useState("");
  const [cpus, setCpus] = useState(1);
  const [memory, setMemory] = useState(1024);
  const [disk, setDisk] = useState(8);
  const [storage, setStorage] = useState("");
  const [bridge, setBridge] = useState("vmbr0");
  const [subnet, setSubnet] = useState(0);
  const [member, setMember] = useState("");

  const releases = (catalog.data?.releases ?? []).filter(
    (r) => r.offered && (kind === "lxc" ? r.template : r.cloud),
  );
  const chosenRelease =
    releases.find((r) => r.id === release)?.id ?? releases[0]?.id ?? "";
  const storages = storageFor(cluster, kind);
  const chosenStorage = storages.includes(storage)
    ? storage
    : (storages[0] ?? "");
  const subnets = plan.data?.subnets ?? [];
  const chosenSubnet = subnet !== 0 ? subnet : (subnets[0]?.id ?? 0);
  const room = $api.useQuery(
    "get",
    "/clusters/{cluster}/room",
    {
      params: {
        path: { cluster: cluster.id },
        query: { kind, memory, disk, storage: chosenStorage, bridge },
      },
    },
    { enabled: chosenStorage !== "" && bridge !== "" },
  );
  const members = cluster.status?.members ?? [];

  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    create.mutate({
      params: { path: { cluster: cluster.id } },
      body: {
        kind,
        release: chosenRelease,
        name,
        cpus,
        memory,
        disk,
        storage: chosenStorage,
        bridge,
        subnet: chosenSubnet,
        ...(member ? { member } : {}),
      },
    });
  };
  const number =
    (set: (n: number) => void) =>
    (e: { target: { value: string } }): void => {
      set(Number(e.target.value));
    };

  return (
    <>
      <h2>Create a guest</h2>
      <p>
        A virtual machine starts from its system&apos;s cloud image, set up at
        its first boot through cloud-init; a container, from Proxmox&apos;s
        template. Lanvoy gives it the next free address of its subnet, its own
        account, the emergency account, and the accounts of the people whose
        scopes cover the cluster&apos;s guests.
      </p>
      <form onSubmit={submit}>
        <label>
          Kind{" "}
          <select
            value={kind}
            onChange={(e) => {
              setKind(e.target.value as Kind);
            }}
          >
            <option value="qemu">Virtual machine</option>
            <option value="lxc">Container</option>
          </select>
        </label>{" "}
        <label>
          System{" "}
          <select
            value={chosenRelease}
            onChange={(e) => {
              setRelease(e.target.value);
            }}
          >
            {releases.map((r) => (
              <option key={r.id} value={r.id}>
                {r.name}
              </option>
            ))}
          </select>
        </label>{" "}
        <label>
          Guest name{" "}
          <input
            value={name}
            onChange={(e) => {
              setName(e.target.value);
            }}
            required
          />
        </label>{" "}
        <label>
          Processors{" "}
          <input
            type="number"
            min={1}
            value={cpus}
            onChange={number(setCpus)}
          />
        </label>{" "}
        <label>
          Memory, in MiB{" "}
          <input
            type="number"
            min={256}
            value={memory}
            onChange={number(setMemory)}
          />
        </label>{" "}
        <label>
          Disk, in GiB{" "}
          <input
            type="number"
            min={1}
            value={disk}
            onChange={number(setDisk)}
          />
        </label>{" "}
        <label>
          Storage{" "}
          <select
            value={chosenStorage}
            onChange={(e) => {
              setStorage(e.target.value);
            }}
          >
            {storages.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </select>
        </label>{" "}
        <label>
          Bridge{" "}
          <input
            value={bridge}
            onChange={(e) => {
              setBridge(e.target.value);
            }}
            required
          />
        </label>{" "}
        <label>
          Subnet of the guest&apos;s address{" "}
          <select value={chosenSubnet} onChange={number(setSubnet)}>
            {subnets.map((s) => (
              <option key={s.id} value={s.id}>
                {subnetText(s)}
              </option>
            ))}
          </select>
        </label>{" "}
        <label>
          Member{" "}
          <select
            value={member}
            onChange={(e) => {
              setMember(e.target.value);
            }}
          >
            <option value="">The one Lanvoy suggests</option>
            {members.map((m) => (
              <option key={m.name} value={m.name}>
                {m.name}
              </option>
            ))}
          </select>
        </label>
        {room.data && (
          <div data-testid="guest-room">
            <p>
              {room.data.suggested
                ? `Lanvoy suggests ${room.data.suggested}, with the ${room.data.reason}.`
                : `No member can hold it.`}
            </p>
            <ul>
              {room.data.members.map((r) => (
                <li key={r.member}>{roomText(r)}</li>
              ))}
            </ul>
          </div>
        )}
        {room.isError && <p role="alert">{message(room.error)}</p>}
        <button type="submit" disabled={create.isPending}>
          Preview creating the guest
        </button>
      </form>
      {create.isError && <p role="alert">{message(create.error)}</p>}
    </>
  );
}

/** A guest's actions: its power through its cluster, what it is given, and deleting it, each previewed as a change. */
export function GuestActions({ m }: { m: Schemas["Machine"] }) {
  const navigate = useNavigate();
  const toChange = (p: { change: number }) =>
    navigate({ to: "/changes/$change", params: { change: p.change } });
  const power = [
    {
      label: "Preview starting",
      mutation: $api.useMutation("post", "/power-on", { onSuccess: toChange }),
    },
    {
      label: "Preview shutting down",
      mutation: $api.useMutation("post", "/shut-down", { onSuccess: toChange }),
    },
    {
      label: "Preview restarting",
      mutation: $api.useMutation("post", "/restart", { onSuccess: toChange }),
    },
    {
      label: "Preview stopping by force",
      mutation: $api.useMutation("post", "/force-off", { onSuccess: toChange }),
    },
  ];
  const resources = $api.useMutation("post", "/machines/{machine}/resources", {
    onSuccess: toChange,
  });
  const remove = $api.useMutation("post", "/machines/{machine}/delete", {
    onSuccess: toChange,
  });
  const g = m.cluster?.guest;
  const firstDisk = g?.disks[0];
  const [cpus, setCpus] = useState<number | null>(null);
  const [memory, setMemory] = useState<number | null>(null);
  const [disk, setDisk] = useState<number | null>(null);
  if (!g) {
    return null;
  }
  const given = {
    cpus: cpus ?? g.cpus,
    memory: memory ?? Math.round(g.memory / 2 ** 20),
    disk: disk ?? (firstDisk ? Math.round(firstDisk.size / 2 ** 30) : 0),
  };
  const change = (event: SubmitEvent) => {
    event.preventDefault();
    resources.mutate({
      params: { path: { machine: m.id } },
      body: {
        cpus: given.cpus,
        memory: given.memory,
        ...(firstDisk ? { disk: given.disk } : {}),
      },
    });
  };
  const failed = [...power.map((a) => a.mutation), resources, remove].find(
    (x) => x.isError,
  );

  return (
    <div data-testid="guest-actions">
      <p>
        {power.map((a) => (
          <button
            key={a.label}
            type="button"
            disabled={a.mutation.isPending}
            onClick={() => {
              a.mutation.mutate({ body: { machines: [m.id] } });
            }}
          >
            {a.label}
          </button>
        ))}
      </p>
      <form onSubmit={change}>
        <label>
          Processors{" "}
          <input
            type="number"
            min={1}
            value={given.cpus}
            onChange={(e) => {
              setCpus(Number(e.target.value));
            }}
          />
        </label>{" "}
        <label>
          Memory, in MiB{" "}
          <input
            type="number"
            min={256}
            value={given.memory}
            onChange={(e) => {
              setMemory(Number(e.target.value));
            }}
          />
        </label>{" "}
        {firstDisk && (
          <label>
            Disk {firstDisk.name}, in GiB, which only grows{" "}
            <input
              type="number"
              min={Math.round(firstDisk.size / 2 ** 30)}
              value={given.disk}
              onChange={(e) => {
                setDisk(Number(e.target.value));
              }}
            />
          </label>
        )}{" "}
        <button type="submit" disabled={resources.isPending}>
          Preview changing what it is given
        </button>
      </form>
      <p>
        <button
          type="button"
          disabled={remove.isPending}
          onClick={() => {
            remove.mutate({ params: { path: { machine: m.id } } });
          }}
        >
          Preview deleting {m.hostName} with its disks
        </button>
      </p>
      {failed?.error && <p role="alert">{message(failed.error)}</p>}
    </div>
  );
}
