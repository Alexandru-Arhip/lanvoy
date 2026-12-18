import { Link, useNavigate } from "@tanstack/react-router";
import { type ReactNode, type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { sizeNamed, when } from "../format";

type Inspection = Schemas["Inspection"];
type Disk = Schemas["InspectedDisk"];
type ManagementInterface = Schemas["ManagementInterface"];
type Stick = Schemas["Stick"];

/** diskText names a disk as the boot image read it; its size once, where its model names it. */
function diskText(d: Disk): string {
  const parts = [
    d.model,
    sizeNamed(d.model, d.sizeBytes)
      ? d.kind
      : `${String(Math.round(d.sizeBytes / 1e9))} GB ${d.kind}`,
    d.serialNumber && `serial number ${d.serialNumber}`,
  ].filter(Boolean);
  return `${d.name} (${parts.join(", ")})`;
}

/** proxmox reports whether a release of the catalog is Proxmox's. */
const proxmox = (release: string) => release.startsWith("proxmox-");

/** noVirtualMedia says why a machine installs from a USB stick. */
function noVirtualMedia(mi?: ManagementInterface): string {
  if (!mi) {
    return "This machine has no management interface Lanvoy reaches, so it installs from a USB stick.";
  }
  if (mi.protocol !== "redfish") {
    return "IPMI offers no virtual media, so this machine installs from a USB stick; connect its interface over Redfish to install over it.";
  }
  if (mi.virtualMedia === false) {
    return "The management interface offers no CD as virtual media, which some vendors sell as a license, so this machine installs from a USB stick.";
  }
  return "Lanvoy has not read yet whether the interface offers virtual media; until then, this machine installs from a USB stick.";
}

/**
 * Inspecting a machine through Lanvoy's boot image, and installing a system
 * of the catalog on it, over Redfish or from a USB stick, each previewed as
 * a change.
 */
export function MachineInstall({
  machine,
  mi,
  inspection,
  stick,
}: {
  machine: number;
  mi?: ManagementInterface;
  inspection?: Inspection;
  stick?: Stick;
}) {
  const navigate = useNavigate();
  const plan = $api.useQuery("get", "/plan");
  const inspect = $api.useMutation("post", "/machines/{machine}/inspect", {
    onSuccess: (p: { change: number }) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [subnet, setSubnet] = useState(0);

  if (!(mi?.protocol === "redfish" && mi.virtualMedia === true)) {
    return (
      <section data-testid="install">
        <h2>Installing</h2>
        <p>{noVirtualMedia(mi)}</p>
        {stick && inspection ? (
          <>
            <p data-testid="waiting-stick">
              USB stick {stick.id}, made by {stick.madeByName}, waits on this
              machine at {stick.address}, valid until {when(stick.expiresAt)}.
              The installation writes the installer over it.
            </p>
            <InspectionTable inspection={inspection} />
            <InstallForm
              machine={machine}
              inspection={inspection}
              reachable
              subnet={stick.subnet}
              subnetField={
                <span>at {stick.address}, which the stick carries</span>
              }
            />
          </>
        ) : (
          <p>
            <Link to="/">Make a USB stick</Link>, write it onto a stick of 8 GB
            or more, and start this machine from it once; Lanvoy then reads it,
            and offers the installation here.
          </p>
        )}
      </section>
    );
  }

  const subnets = plan.data?.subnets ?? [];
  // Until the engineer chooses, the first is chosen.
  const chosenSubnet = subnet !== 0 ? subnet : (subnets[0]?.id ?? 0);
  const previewInspect = (event: SubmitEvent) => {
    event.preventDefault();
    inspect.mutate({
      params: { path: { machine } },
      body: { subnet: chosenSubnet },
    });
  };
  const subnetPicker = (
    <label>
      Subnet{" "}
      <select
        value={chosenSubnet}
        onChange={(e) => {
          setSubnet(Number(e.target.value));
        }}
      >
        {subnets.map((s) => (
          <option key={s.id} value={s.id}>
            {s.network}
            {s.vlan ? ` (VLAN ${String(s.vlan.vlanId)})` : ""}
            {s.purpose ? `, ${s.purpose}` : ""}
          </option>
        ))}
      </select>
    </label>
  );

  return (
    <section data-testid="install">
      <h2>Inspecting and installing</h2>
      <p>
        Lanvoy starts the machine from its own boot image as virtual media, with
        the next free address of a subnet, to read its hardware, network cards
        and disks; then it installs a system of the catalog on a disk it found.
      </p>

      <h3>Inspection</h3>
      {inspection ? (
        <InspectionTable inspection={inspection} />
      ) : (
        <p>Not inspected yet.</p>
      )}
      <form onSubmit={previewInspect}>
        {subnetPicker}{" "}
        <button
          type="submit"
          disabled={inspect.isPending || !mi.reachable || subnets.length === 0}
        >
          Preview inspecting
        </button>
      </form>
      {subnets.length === 0 && <p>Add a subnet to the address plan first.</p>}
      {inspect.isError && <p role="alert">{message(inspect.error)}</p>}

      {inspection && (
        <InstallForm
          machine={machine}
          inspection={inspection}
          reachable={mi.reachable}
          subnet={chosenSubnet}
          subnetField={subnetPicker}
        />
      )}
    </section>
  );
}

/** InspectionTable shows what the boot image last read of a machine. */
function InspectionTable({ inspection }: { inspection: Inspection }) {
  return (
    <table data-testid="inspection">
      <tbody>
        <tr>
          <th>Inspected</th>
          <td>{when(inspection.inspectedAt)}</td>
        </tr>
        <tr>
          <th>Identity</th>
          <td>
            {[inspection.manufacturer, inspection.model]
              .filter(Boolean)
              .join(" ")}
            , serial number {inspection.serialNumber || "not reported"}, system
            UUID {inspection.uuid}
          </td>
        </tr>
        <tr>
          <th>Network cards</th>
          <td data-testid="inspected-cards">
            {inspection.networkCards
              .map(
                (c) =>
                  `${c.name} ${c.mac}${c.name === inspection.reached ? ", reaches the gateway" : ""}`,
              )
              .join("; ")}
          </td>
        </tr>
        <tr>
          <th>Disks</th>
          <td data-testid="inspected-disks">
            {inspection.disks
              .map((d) => `${diskText(d)}, ${d.empty ? "empty" : "holds data"}`)
              .join("; ") || "none found"}
          </td>
        </tr>
      </tbody>
    </table>
  );
}

/**
 * InstallForm previews installing a system of the catalog on a disk the
 * inspection found, in subnet, which subnetField shows or chooses.
 */
function InstallForm({
  machine,
  inspection,
  reachable,
  subnet,
  subnetField,
}: {
  machine: number;
  inspection: Inspection;
  reachable: boolean;
  subnet: number;
  subnetField: ReactNode;
}) {
  const navigate = useNavigate();
  const catalog = $api.useQuery("get", "/catalog");
  const install = $api.useMutation("post", "/machines/{machine}/install", {
    onSuccess: (p: { change: number }) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [release, setRelease] = useState("");
  const [disk, setDisk] = useState("");
  const [mirror, setMirror] = useState("");
  const [name, setName] = useState("");
  const [repository, setRepository] = useState<
    "enterprise" | "no-subscription" | ""
  >("");
  const releases = (catalog.data?.releases ?? []).filter((r) => r.offered);
  // Until the engineer chooses, the first of each is chosen.
  const chosenRelease = release !== "" ? release : (releases[0]?.id ?? "");
  const chosenDisk = disk !== "" ? disk : (inspection.disks[0]?.name ?? "");
  const previewInstall = (event: SubmitEvent) => {
    event.preventDefault();
    install.mutate({
      params: { path: { machine } },
      body: {
        release: chosenRelease,
        disk: chosenDisk,
        ...(proxmox(chosenRelease) && mirror && mirror !== chosenDisk
          ? { mirror }
          : {}),
        name,
        subnet,
        ...(proxmox(chosenRelease) && repository ? { repository } : {}),
      },
    });
  };

  return (
    <>
      <h3>Install</h3>
      <p>
        Installing erases the chosen disk, so a disk that holds data needs
        approval; an empty one is confirmed empty again before anything is
        written. Proxmox installs on ZFS, mirrored when a second disk is chosen.
      </p>
      <form onSubmit={previewInstall}>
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
          Disk{" "}
          <select
            value={chosenDisk}
            onChange={(e) => {
              setDisk(e.target.value);
            }}
          >
            {inspection.disks.map((d) => (
              <option key={d.name} value={d.name}>
                {diskText(d)}, {d.empty ? "empty" : "holds data"}
              </option>
            ))}
          </select>
        </label>{" "}
        {proxmox(chosenRelease) && (
          <label>
            Mirror{" "}
            <select
              value={mirror}
              onChange={(e) => {
                setMirror(e.target.value);
              }}
            >
              <option value="">none: ZFS on one disk</option>
              {inspection.disks
                .filter((d) => d.name !== chosenDisk)
                .map((d) => (
                  <option key={d.name} value={d.name}>
                    {diskText(d)}, {d.empty ? "empty" : "holds data"}
                  </option>
                ))}
            </select>
          </label>
        )}{" "}
        <label>
          Name{" "}
          <input
            value={name}
            required
            onChange={(e) => {
              setName(e.target.value);
            }}
          />
        </label>{" "}
        {subnetField}{" "}
        {proxmox(chosenRelease) && (
          <label>
            Proxmox repository{" "}
            <select
              value={repository}
              required
              onChange={(e) => {
                setRepository(
                  e.target.value as "enterprise" | "no-subscription" | "",
                );
              }}
            >
              <option value="">choose</option>
              <option value="enterprise">
                enterprise, with a subscription
              </option>
              <option value="no-subscription">no-subscription</option>
            </select>
          </label>
        )}{" "}
        <button
          type="submit"
          disabled={install.isPending || !reachable || !name}
        >
          Preview installing
        </button>
      </form>
      {install.isError && <p role="alert">{message(install.error)}</p>}
    </>
  );
}
