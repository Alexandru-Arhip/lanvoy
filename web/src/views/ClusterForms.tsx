import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { when } from "../format";

type Machine = Schemas["Machine"];
type Subnet = Schemas["PlanSubnet"];
type Repository = Schemas["FormClusterRequest"]["repository"];

/** A member as the engineer chooses it: its disk, the second one its system is mirrored onto, empty for none, its name, and the card for the cluster's traffic. */
interface Choice {
  disk: string;
  mirror: string;
  name: string;
  card: string;
}

/** A disk as the inspection read it, for a member's choice. */
function inspectedDiskText(d: Schemas["InspectedDisk"]): string {
  return `${d.name}, ${String(Math.round(d.sizeBytes / 1e9))} GB ${d.empty ? "empty" : "not empty"}`;
}

/** The machines a member can be installed on: inspected, in no cluster, and installed over Redfish. */
function candidates(machines: Machine[] | undefined): Machine[] {
  return (machines ?? []).filter(
    (m) =>
      m.inspection &&
      !m.cluster &&
      m.managementInterface?.protocol === "redfish" &&
      m.managementInterface.virtualMedia === true,
  );
}

function subnetText(s: Subnet): string {
  return `${s.network}${s.vlan ? ` (VLAN ${String(s.vlan.vlanId)})` : ""}${s.purpose ? `, ${s.purpose}` : ""}`;
}

/** The cards a member's bridge on the cluster's subnet can go over: those its main address is not on. */
function spareCards(m: Machine): Schemas["InspectedCard"][] {
  return (m.inspection?.networkCards ?? []).filter(
    (c) => c.name !== m.inspection?.reached,
  );
}

/** The fields of one member: its disk, its host name, and the card for the cluster's traffic when it needs one. */
function MemberFields({
  m,
  choice,
  needsCard,
  onChange,
}: {
  m: Machine;
  choice: Choice;
  needsCard: boolean;
  onChange: (c: Choice) => void;
}) {
  return (
    <>
      <label>
        Disk of {m.hostName}{" "}
        <select
          value={choice.disk}
          onChange={(e) => {
            onChange({ ...choice, disk: e.target.value });
          }}
        >
          {(m.inspection?.disks ?? []).map((d) => (
            <option key={d.name} value={d.name}>
              {inspectedDiskText(d)}
            </option>
          ))}
        </select>
      </label>{" "}
      <label>
        Mirror of {m.hostName}{" "}
        <select
          value={choice.mirror}
          onChange={(e) => {
            onChange({ ...choice, mirror: e.target.value });
          }}
        >
          <option value="">none: ZFS on one disk</option>
          {(m.inspection?.disks ?? [])
            .filter((d) => d.name !== choice.disk)
            .map((d) => (
              <option key={d.name} value={d.name}>
                {inspectedDiskText(d)}
              </option>
            ))}
        </select>
      </label>{" "}
      <label>
        Host name of {m.hostName}{" "}
        <input
          value={choice.name}
          onChange={(e) => {
            onChange({ ...choice, name: e.target.value });
          }}
          required
        />
      </label>
      {needsCard && (
        <>
          {" "}
          <label>
            Card for the cluster&apos;s traffic on {m.hostName}{" "}
            <select
              value={choice.card}
              onChange={(e) => {
                onChange({ ...choice, card: e.target.value });
              }}
            >
              {spareCards(m).map((c) => (
                <option key={c.name} value={c.name}>
                  {c.name}
                </option>
              ))}
            </select>
          </label>
        </>
      )}
    </>
  );
}

function firstChoice(m: Machine): Choice {
  return {
    disk: m.inspection?.disks[0]?.name ?? "",
    mirror: "",
    name: "",
    card: spareCards(m)[0]?.name ?? "",
  };
}

function RepositoryField({
  value,
  onChange,
}: {
  value: Repository;
  onChange: (r: Repository) => void;
}) {
  return (
    <label>
      Proxmox repository{" "}
      <select
        value={value}
        onChange={(e) => {
          onChange(e.target.value as Repository);
        }}
      >
        <option value="no-subscription">No-subscription</option>
        <option value="enterprise">Enterprise</option>
      </select>
    </label>
  );
}

/** Forming a cluster: its name, its members, the subnets and the repository, previewed as a change. */
export function FormCluster() {
  const navigate = useNavigate();
  const machines = $api.useQuery("get", "/machines");
  const plan = $api.useQuery("get", "/plan");
  const form = $api.useMutation("post", "/clusters/form", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [name, setName] = useState("");
  const [chosen, setChosen] = useState<number[]>([]);
  const [choices, setChoices] = useState<Record<number, Choice>>({});
  const [subnet, setSubnet] = useState(0);
  const [clusterSubnet, setClusterSubnet] = useState<number | undefined>();
  const [repository, setRepository] = useState<Repository>("no-subscription");

  const offered = candidates(machines.data);
  const subnets = plan.data?.subnets ?? [];
  const mainSubnet = subnet !== 0 ? subnet : (subnets[0]?.id ?? 0);
  // Lanvoy suggests a subnet whose purpose names cluster traffic.
  const suggested = subnets.find((s) => /cluster/i.test(s.purpose));
  const ownSubnet = clusterSubnet ?? suggested?.id ?? 0;
  const own = subnets.find((s) => s.id === ownSubnet);
  const needsCard = own !== undefined && !own.vlan;

  const toggle = (m: Machine, on: boolean) => {
    setChosen(on ? [...chosen, m.id] : chosen.filter((id) => id !== m.id));
    if (on && !choices[m.id]) {
      setChoices({ ...choices, [m.id]: firstChoice(m) });
    }
  };
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    form.mutate({
      body: {
        name,
        subnet: mainSubnet,
        ...(ownSubnet ? { clusterSubnet: ownSubnet } : {}),
        repository,
        members: chosen.map((id) => {
          const c = choices[id] ?? { disk: "", mirror: "", name: "", card: "" };
          return {
            machine: id,
            disk: c.disk,
            ...(c.mirror && c.mirror !== c.disk ? { mirror: c.mirror } : {}),
            name: c.name,
            ...(needsCard && c.card ? { card: c.card } : {}),
          };
        }),
      },
    });
  };

  return (
    <>
      <h2>Form a cluster</h2>
      <p>
        Lanvoy installs Proxmox VE on each member, creates the cluster on the
        first one chosen, and joins the others in turn. Cluster traffic runs on
        a subnet of its own, which is safer, or shares the main network. A
        member is a machine Lanvoy has inspected, which installs over Redfish.
      </p>
      {offered.length === 0 ? (
        <p>No inspected machine waits to become a member.</p>
      ) : (
        <form onSubmit={submit}>
          <label>
            Cluster name{" "}
            <input
              value={name}
              onChange={(e) => {
                setName(e.target.value);
              }}
              required
            />
          </label>
          <fieldset>
            <legend>Members, the first chosen creating the cluster</legend>
            {offered.map((m) => (
              <p key={m.id}>
                <label>
                  <input
                    type="checkbox"
                    checked={chosen.includes(m.id)}
                    onChange={(e) => {
                      toggle(m, e.target.checked);
                    }}
                  />{" "}
                  {m.hostName}
                </label>{" "}
                {chosen.includes(m.id) && (
                  <MemberFields
                    m={m}
                    choice={choices[m.id] ?? firstChoice(m)}
                    needsCard={needsCard}
                    onChange={(c) => {
                      setChoices({ ...choices, [m.id]: c });
                    }}
                  />
                )}
              </p>
            ))}
          </fieldset>
          <label>
            Subnet of the members&apos; addresses{" "}
            <select
              value={mainSubnet}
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
          <label>
            Subnet of the cluster&apos;s traffic{" "}
            <select
              value={ownSubnet}
              onChange={(e) => {
                setClusterSubnet(Number(e.target.value));
              }}
            >
              <option value={0}>None: share the main network</option>
              {subnets.map((s) => (
                <option key={s.id} value={s.id}>
                  {subnetText(s)}
                </option>
              ))}
            </select>
          </label>{" "}
          <RepositoryField value={repository} onChange={setRepository} />{" "}
          <button
            type="submit"
            disabled={form.isPending || chosen.length === 0}
          >
            Preview forming the cluster
          </button>
        </form>
      )}
      {form.isError && <p role="alert">{message(form.error)}</p>}
    </>
  );
}

/** Adding a member to a cluster, previewed as a change. */
export function AddMember({ cluster }: { cluster: Schemas["Cluster"] }) {
  const navigate = useNavigate();
  const machines = $api.useQuery("get", "/machines");
  const plan = $api.useQuery("get", "/plan");
  const add = $api.useMutation("post", "/clusters/{cluster}/members", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [machine, setMachine] = useState(0);
  const [choice, setChoice] = useState<Choice | undefined>();
  const [subnet, setSubnet] = useState(0);
  const [repository, setRepository] = useState<Repository>("no-subscription");
  const offered = candidates(machines.data);
  const subnets = plan.data?.subnets ?? [];
  const m = offered.find((o) => o.id === machine) ?? offered[0];
  const mainSubnet = subnet !== 0 ? subnet : (subnets[0]?.id ?? 0);
  const own = subnets.find((s) => s.id === cluster.clusterSubnet);
  const needsCard = own !== undefined && !own.vlan;
  if (!m) {
    return (
      <>
        <h2>Add a member</h2>
        <p>No inspected machine waits to become a member.</p>
      </>
    );
  }
  const current = choice ?? firstChoice(m);
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    add.mutate({
      params: { path: { cluster: cluster.id } },
      body: {
        machine: m.id,
        disk: current.disk,
        ...(current.mirror && current.mirror !== current.disk
          ? { mirror: current.mirror }
          : {}),
        name: current.name,
        subnet: mainSubnet,
        repository,
        ...(needsCard && current.card ? { card: current.card } : {}),
      },
    });
  };
  return (
    <>
      <h2>Add a member</h2>
      <form onSubmit={submit}>
        <label>
          Machine{" "}
          <select
            value={m.id}
            onChange={(e) => {
              setMachine(Number(e.target.value));
              setChoice(undefined);
            }}
          >
            {offered.map((o) => (
              <option key={o.id} value={o.id}>
                {o.hostName}
              </option>
            ))}
          </select>
        </label>{" "}
        <MemberFields
          m={m}
          choice={current}
          needsCard={needsCard}
          onChange={setChoice}
        />{" "}
        <label>
          Subnet of its address{" "}
          <select
            value={mainSubnet}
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
        <RepositoryField value={repository} onChange={setRepository} />{" "}
        <button type="submit" disabled={add.isPending}>
          Preview adding the member
        </button>
      </form>
      {add.isError && <p role="alert">{message(add.error)}</p>}
    </>
  );
}

/** What a member's maintenance did with a guest, and where the guest is now. */
function maintenanceGuestText(g: Schemas["MaintenanceGuest"]): string {
  if (!g.movedTo) {
    return `${g.name} stayed, ${g.shutDown ? "shut down by the maintenance" : "stopped already"}`;
  }
  if (!g.node) {
    return `${g.name} went to ${g.movedTo}, deleted since`;
  }
  return `${g.name} went to ${g.movedTo}, ${g.node === g.movedTo ? "still there" : `on ${g.node} now`}`;
}

/** A member's maintenance: putting it into maintenance, or returning it, each previewed as a change. */
export function MemberMaintenance({
  cluster,
  member,
}: {
  cluster: Schemas["Cluster"];
  member: Schemas["ClusterMember"];
}) {
  const navigate = useNavigate();
  const toChange = (p: { change: number }) =>
    navigate({ to: "/changes/$change", params: { change: p.change } });
  const maintain = $api.useMutation(
    "post",
    "/clusters/{cluster}/members/{machine}/maintenance",
    { onSuccess: toChange },
  );
  const giveBack = $api.useMutation(
    "post",
    "/clusters/{cluster}/members/{machine}/return",
    { onSuccess: toChange },
  );
  const [chosen, setChosen] = useState(false);
  const machine = member.machine;
  if (machine === undefined) {
    return null;
  }
  const marked = member.maintenance;
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    const params = { path: { cluster: cluster.id, machine } };
    if (marked) {
      giveBack.mutate({ params, body: { moveBack: chosen } });
    } else {
      maintain.mutate({ params, body: { shutDown: chosen } });
    }
  };
  const sent = marked ? giveBack : maintain;
  return (
    <form onSubmit={submit} data-testid={`maintenance-${member.name}`}>
      {marked && (
        <>
          <p>
            In maintenance since {when(marked.since)}: it takes no new guests.
          </p>
          {marked.guests.length > 0 && (
            <ul>
              {marked.guests.map((g) => (
                <li key={g.machine}>{maintenanceGuestText(g)}</li>
              ))}
            </ul>
          )}
        </>
      )}
      <label>
        <input
          type="checkbox"
          checked={chosen}
          onChange={(e) => {
            setChosen(e.target.checked);
          }}
        />{" "}
        {marked
          ? "Move the guests back"
          : "Shut down the guests that cannot move"}
      </label>{" "}
      <button type="submit" disabled={maintain.isPending || giveBack.isPending}>
        {marked
          ? `Preview returning ${member.name}`
          : `Preview maintenance of ${member.name}`}
      </button>
      {sent.isError && <p role="alert">{message(sent.error)}</p>}
    </form>
  );
}

/** Updating a cluster one member at a time, previewed as a change. */
export function UpdateCluster({ cluster }: { cluster: Schemas["Cluster"] }) {
  const navigate = useNavigate();
  const update = $api.useMutation("post", "/clusters/{cluster}/update", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [shutDown, setShutDown] = useState(false);
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    update.mutate({
      params: { path: { cluster: cluster.id } },
      body: { shutDown },
    });
  };
  return (
    <>
      <h2>Update the cluster</h2>
      <p>
        Each member with updates waiting goes in turn, by name, through
        maintenance, its updates, a restart if needed and its return, its guests
        moving back; the change stops at the first failure.
      </p>
      <form onSubmit={submit} data-testid="update-cluster">
        <label>
          <input
            type="checkbox"
            checked={shutDown}
            onChange={(e) => {
              setShutDown(e.target.checked);
            }}
          />{" "}
          Shut down the guests that cannot move
        </label>{" "}
        <button type="submit" disabled={update.isPending}>
          Preview updating the cluster
        </button>
      </form>
      {update.isError && <p role="alert">{message(update.error)}</p>}
    </>
  );
}
