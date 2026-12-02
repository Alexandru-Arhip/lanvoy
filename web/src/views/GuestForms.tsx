import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { binary, when } from "../format";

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

/** Whether an IPv4 address lies in a network written as address/bits. */
function inNetwork(address: string, network: string): boolean {
  const [base, bits] = network.split("/");
  const value = (a: string): number | null => {
    const parts = a.split(".").map(Number);
    if (parts.length !== 4 || parts.some((n) => !Number.isInteger(n))) {
      return null;
    }
    return parts.reduce((acc, n) => acc * 256 + n, 0);
  };
  const a = value(address);
  const b = value(base ?? "");
  const n = Number(bits);
  if (a === null || b === null || !Number.isInteger(n)) {
    return false;
  }
  const size = 2 ** (32 - n);
  return Math.floor(a / size) === Math.floor(b / size);
}

/** Copying a guest Lanvoy built, with its own name and an address from a subnet, the original's by default. */
function CloneGuest({
  m,
  toChange,
}: {
  m: Schemas["Machine"];
  toChange: (p: { change: number }) => Promise<void>;
}) {
  const plan = $api.useQuery("get", "/plan");
  const clone = $api.useMutation("post", "/machines/{machine}/clone", {
    onSuccess: toChange,
  });
  const [name, setName] = useState("");
  const [subnet, setSubnet] = useState(0);
  const subnets = plan.data?.subnets ?? [];
  const own = subnets.find((s) => inNetwork(m.address, s.network));
  const chosen = subnet !== 0 ? subnet : (own?.id ?? subnets[0]?.id ?? 0);
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    clone.mutate({
      params: { path: { machine: m.id } },
      body: { name, subnet: chosen },
    });
  };
  return (
    <form onSubmit={submit}>
      <label>
        Copy&apos;s name{" "}
        <input
          value={name}
          onChange={(e) => {
            setName(e.target.value);
          }}
          required
        />
      </label>{" "}
      <label>
        Subnet of the copy&apos;s address{" "}
        <select
          value={chosen}
          onChange={(e) => {
            setSubnet(Number(e.target.value));
          }}
        >
          {subnets.map((s) => (
            <option key={s.id} value={s.id}>
              {subnetText(s)}
            </option>
          ))}
        </select>
      </label>{" "}
      <button type="submit" disabled={clone.isPending}>
        Preview copying {m.hostName}
      </button>
      {clone.isError && <p role="alert">{message(clone.error)}</p>}
    </form>
  );
}

/** A guest's snapshots, each rolled back to or deleted, and a new one taken, each previewed as a change. */
function GuestSnapshots({
  m,
  g,
  toChange,
}: {
  m: Schemas["Machine"];
  g: Schemas["Guest"];
  toChange: (p: { change: number }) => Promise<void>;
}) {
  const take = $api.useMutation("post", "/machines/{machine}/snapshots", {
    onSuccess: toChange,
  });
  const rollback = $api.useMutation(
    "post",
    "/machines/{machine}/snapshots/{snapshot}/rollback",
    { onSuccess: toChange },
  );
  const remove = $api.useMutation(
    "post",
    "/machines/{machine}/snapshots/{snapshot}/delete",
    { onSuccess: toChange },
  );
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    take.mutate({
      params: { path: { machine: m.id } },
      body: { name, ...(description ? { description } : {}) },
    });
  };
  const failed = [take, rollback, remove].find((x) => x.isError);
  return (
    <div data-testid="guest-snapshots">
      <ul>
        {g.snapshots.map((s) => (
          <li key={s.name}>
            {s.name}, {when(s.taken)}
            {s.description ? `: ${s.description}` : ""}{" "}
            <button
              type="button"
              disabled={rollback.isPending}
              onClick={() => {
                rollback.mutate({
                  params: { path: { machine: m.id, snapshot: s.name } },
                });
              }}
            >
              Preview rolling back to {s.name}
            </button>{" "}
            <button
              type="button"
              disabled={remove.isPending}
              onClick={() => {
                remove.mutate({
                  params: { path: { machine: m.id, snapshot: s.name } },
                });
              }}
            >
              Preview deleting the snapshot {s.name}
            </button>
          </li>
        ))}
      </ul>
      <form onSubmit={submit}>
        <label>
          Snapshot name{" "}
          <input
            value={name}
            onChange={(e) => {
              setName(e.target.value);
            }}
            required
          />
        </label>{" "}
        <label>
          Description{" "}
          <input
            value={description}
            onChange={(e) => {
              setDescription(e.target.value);
            }}
          />
        </label>{" "}
        <button type="submit" disabled={take.isPending}>
          Preview taking a snapshot
        </button>
      </form>
      {failed?.error && <p role="alert">{message(failed.error)}</p>}
    </div>
  );
}

/** Moving a guest to another member, the one Lanvoy suggests or the one chosen, previewed as a change. */
function MigrateGuest({
  m,
  toChange,
}: {
  m: Schemas["Machine"];
  toChange: (p: { change: number }) => Promise<void>;
}) {
  const room = $api.useQuery("get", "/machines/{machine}/migration", {
    params: { path: { machine: m.id } },
  });
  const migrate = $api.useMutation("post", "/machines/{machine}/migrate", {
    onSuccess: toChange,
  });
  const [member, setMember] = useState("");
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    migrate.mutate({
      params: { path: { machine: m.id } },
      body: member ? { member } : {},
    });
  };
  return (
    <form onSubmit={submit}>
      {room.data && (
        <div data-testid="migration-room">
          <p>
            {room.data.suggested
              ? `Lanvoy suggests ${room.data.suggested}, with the ${room.data.reason}.`
              : "No other member can hold it."}
          </p>
          <ul>
            {room.data.members.map((r) => (
              <li key={r.member}>{roomText(r)}</li>
            ))}
          </ul>
        </div>
      )}
      {room.isError && <p>{message(room.error)}</p>}
      <label>
        Member to move it to{" "}
        <select
          value={member}
          onChange={(e) => {
            setMember(e.target.value);
          }}
        >
          <option value="">The one Lanvoy suggests</option>
          {(room.data?.members ?? [])
            .filter((r) => r.holds)
            .map((r) => (
              <option key={r.member} value={r.member}>
                {r.member}
              </option>
            ))}
        </select>
      </label>{" "}
      <button type="submit" disabled={migrate.isPending}>
        Preview moving {m.hostName}
      </button>
      {migrate.isError && <p role="alert">{message(migrate.error)}</p>}
    </form>
  );
}

/** A guest's actions: its power through its cluster, what it is given, its copies, snapshots and moves, and deleting it, each previewed as a change. */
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
      <h3>Snapshots</h3>
      <GuestSnapshots m={m} g={g} toChange={toChange} />
      {m.state === "built" && (
        <>
          <h3>Copy</h3>
          <CloneGuest m={m} toChange={toChange} />
        </>
      )}
      <h3>Move to another member</h3>
      <MigrateGuest m={m} toChange={toChange} />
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
