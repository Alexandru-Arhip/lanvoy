import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";

type Cluster = Schemas["Cluster"];
type Pool = Schemas["ClusterPool"];
type Layout = NonNullable<Schemas["CreatePoolRequest"]["layout"]>;

/** The layouts an engineer can choose instead of Lanvoy's suggestion. */
const layouts: { value: Layout; text: string }[] = [
  { value: "mirror", text: "a mirror" },
  { value: "raid10", text: "striped mirrors" },
  { value: "raidz", text: "RAIDZ" },
  { value: "raidz2", text: "RAIDZ2" },
  { value: "raidz3", text: "RAIDZ3" },
];

/** The member's machine, by its name in the cluster; undefined for one Lanvoy does not reach. */
function memberMachine(cluster: Cluster, name: string): number | undefined {
  return cluster.status?.members.find((m) => m.name === name)?.machine;
}

/** A disk as a pool's form offers it: what it holds, or why it cannot serve. */
function offerText(d: Schemas["MemberDisk"]): string {
  switch (d.use) {
    case "empty":
      return `${d.text}, empty`;
    case "holds-data":
      return `${d.text}, holds ${d.holds ?? "data"}: wiped once its loss is approved`;
    default:
      return `${d.text}: ${d.why ?? "in use"}`;
  }
}

function useChange() {
  const navigate = useNavigate();
  return (p: { change: number }) =>
    navigate({ to: "/changes/$change", params: { change: p.change } });
}

/** The member's disks, read from it when a form needs them. */
function useDisks(cluster: number, machine: number | undefined) {
  return $api.useQuery(
    "get",
    "/clusters/{cluster}/members/{machine}/disks",
    { params: { path: { cluster, machine: machine ?? 0 } } },
    { enabled: machine !== undefined },
  );
}

/** Creating a ZFS pool on a member's disks, with Lanvoy's suggested layout and its reason, previewed as a change. */
export function CreatePool({ cluster }: { cluster: Cluster }) {
  const onSuccess = useChange();
  const create = $api.useMutation("post", "/clusters/{cluster}/pools", {
    onSuccess,
  });
  const members = (cluster.status?.members ?? []).filter(
    (m) => m.online && m.machine !== undefined,
  );
  const [member, setMember] = useState<number | undefined>();
  const machine = member ?? members[0]?.machine;
  const disks = useDisks(cluster.id, machine);
  const [name, setName] = useState("");
  const [chosen, setChosen] = useState<string[]>([]);
  const [layout, setLayout] = useState<Layout | "">("");
  const [add, setAdd] = useState(true);
  if (members.length === 0) {
    return null;
  }
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    if (machine === undefined) {
      return;
    }
    create.mutate({
      params: { path: { cluster: cluster.id } },
      body: {
        machine,
        name,
        disks: chosen,
        add,
        ...(layout ? { layout } : {}),
      },
    });
  };
  return (
    <>
      <h3>Create a ZFS pool</h3>
      <form onSubmit={submit} data-testid="create-pool">
        <label>
          Member{" "}
          <select
            value={machine}
            onChange={(e) => {
              setMember(Number(e.target.value));
              setChosen([]);
            }}
          >
            {members.map((m) => (
              <option key={m.name} value={m.machine}>
                {m.name}
              </option>
            ))}
          </select>
        </label>{" "}
        <label>
          Pool name{" "}
          <input
            value={name}
            required
            onChange={(e) => {
              setName(e.target.value);
            }}
          />
        </label>
        <fieldset>
          <legend>Disks</legend>
          {disks.isError && <p role="alert">{message(disks.error)}</p>}
          {(disks.data?.disks ?? []).map((d) => (
            <p key={d.path}>
              <label>
                <input
                  type="checkbox"
                  disabled={d.use === "in-use"}
                  checked={chosen.includes(d.path)}
                  onChange={(e) => {
                    setChosen(
                      e.target.checked
                        ? [...chosen, d.path]
                        : chosen.filter((p) => p !== d.path),
                    );
                  }}
                />{" "}
                {offerText(d)}
              </label>
            </p>
          ))}
        </fieldset>
        <label>
          Layout{" "}
          <select
            value={layout}
            onChange={(e) => {
              setLayout(e.target.value as Layout | "");
            }}
          >
            <option value="">Lanvoy&apos;s suggestion: mirrors</option>
            {layouts.map((l) => (
              <option key={l.value} value={l.value}>
                {l.text}
              </option>
            ))}
          </select>
        </label>{" "}
        <span data-testid="layout-reason">
          {layout === "" || layout === "mirror" || layout === "raid10"
            ? disks.data?.mirrorReason
            : disks.data?.raidzNote}
        </span>{" "}
        <label>
          <input
            type="checkbox"
            checked={add}
            onChange={(e) => {
              setAdd(e.target.checked);
            }}
          />{" "}
          Add it to the cluster as storage
        </label>{" "}
        <button
          type="submit"
          disabled={create.isPending || chosen.length === 0 || !name}
        >
          Preview creating the pool
        </button>
      </form>
      {create.isError && <p role="alert">{message(create.error)}</p>}
    </>
  );
}

/** What can be done to a pool: adding it to the cluster, replacing one of its disks, destroying it. */
export function PoolActions({
  cluster,
  pool,
}: {
  cluster: Cluster;
  pool: Pool;
}) {
  const onSuccess = useChange();
  const machine = memberMachine(cluster, pool.member);
  const path = {
    cluster: cluster.id,
    machine: machine ?? 0,
    pool: pool.name,
  };
  const add = $api.useMutation(
    "post",
    "/clusters/{cluster}/pools/{machine}/{pool}/storage",
    { onSuccess },
  );
  const destroy = $api.useMutation(
    "post",
    "/clusters/{cluster}/pools/{machine}/{pool}/destroy",
    { onSuccess },
  );
  const replace = $api.useMutation(
    "post",
    "/clusters/{cluster}/pools/{machine}/{pool}/replace",
    { onSuccess },
  );
  const [replacing, setReplacing] = useState(false);
  const disks = useDisks(cluster.id, replacing ? machine : undefined);
  const failing = pool.disks.find((d) => d.state !== "ONLINE");
  const [old, setOld] = useState("");
  const [fresh, setFresh] = useState("");
  if (machine === undefined) {
    return null;
  }
  const oldDisk =
    old !== "" ? old : (failing?.name ?? pool.disks[0]?.name ?? "");
  const offered = (disks.data?.disks ?? []).filter((d) => d.use !== "in-use");
  const newDisk = fresh !== "" ? fresh : (offered[0]?.path ?? "");
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    replace.mutate({ params: { path }, body: { old: oldDisk, new: newDisk } });
  };
  const failed = [add, destroy, replace].find((m) => m.isError);
  return (
    <>
      {pool.storage.length === 0 && (
        <button
          type="button"
          aria-label={`Preview adding ${pool.name} on ${pool.member} to the cluster`}
          disabled={add.isPending}
          onClick={() => {
            add.mutate({ params: { path } });
          }}
        >
          Add to the cluster
        </button>
      )}{" "}
      <button
        type="button"
        aria-label={`Preview replacing a disk of ${pool.name} on ${pool.member}`}
        onClick={() => {
          setReplacing(!replacing);
        }}
      >
        Replace a disk
      </button>{" "}
      <button
        type="button"
        aria-label={`Preview destroying ${pool.name} on ${pool.member}`}
        disabled={destroy.isPending}
        onClick={() => {
          destroy.mutate({ params: { path } });
        }}
      >
        Destroy
      </button>
      {replacing && (
        <form
          onSubmit={submit}
          data-testid={`replace-${pool.member}-${pool.name}`}
        >
          <label>
            Disk to replace{" "}
            <select
              value={oldDisk}
              onChange={(e) => {
                setOld(e.target.value);
              }}
            >
              {pool.disks.map((d) => (
                <option key={d.name} value={d.name}>
                  {d.name}
                  {d.message ? ` (${d.message})` : ""} {d.state}
                </option>
              ))}
            </select>
          </label>{" "}
          <label>
            New disk{" "}
            <select
              value={newDisk}
              onChange={(e) => {
                setFresh(e.target.value);
              }}
            >
              {offered.map((d) => (
                <option key={d.path} value={d.path}>
                  {offerText(d)}
                </option>
              ))}
            </select>
          </label>{" "}
          <button type="submit" disabled={replace.isPending || !newDisk}>
            Preview the replacement
          </button>
          {disks.isError && <p role="alert">{message(disks.error)}</p>}
        </form>
      )}
      {failed?.error && <p role="alert">{message(failed.error)}</p>}
    </>
  );
}
