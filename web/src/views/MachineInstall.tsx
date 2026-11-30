import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { when } from "../format";

type Inspection = Schemas["Inspection"];
type Disk = Schemas["InspectedDisk"];

/** diskText names a disk as the boot image read it. */
function diskText(d: Disk): string {
  const parts = [
    d.model,
    `${String(Math.round(d.sizeBytes / 1e9))} GB ${d.kind}`,
    d.serialNumber && `serial number ${d.serialNumber}`,
  ].filter(Boolean);
  return `${d.name} (${parts.join(", ")})`;
}

/** proxmox reports whether a release of the catalog is Proxmox's. */
const proxmox = (release: string) => release.startsWith("proxmox-");

/**
 * Inspecting a machine through Lanvoy's boot image, and installing a system
 * of the catalog on it over Redfish, each previewed as a change.
 */
export function MachineInstall({
  machine,
  mi,
  inspection,
}: {
  machine: number;
  mi: Schemas["ManagementInterface"];
  inspection?: Inspection;
}) {
  const navigate = useNavigate();
  const toChange = (p: { change: number }) =>
    navigate({ to: "/changes/$change", params: { change: p.change } });
  const plan = $api.useQuery("get", "/plan");
  const catalog = $api.useQuery("get", "/catalog");
  const inspect = $api.useMutation("post", "/machines/{machine}/inspect", {
    onSuccess: toChange,
  });
  const install = $api.useMutation("post", "/machines/{machine}/install", {
    onSuccess: toChange,
  });
  const [subnet, setSubnet] = useState(0);
  const [release, setRelease] = useState("");
  const [disk, setDisk] = useState("");
  const [name, setName] = useState("");
  const [repository, setRepository] = useState<
    "enterprise" | "no-subscription" | ""
  >("");

  if (mi.protocol !== "redfish") {
    return (
      <section data-testid="install">
        <h2>Installing</h2>
        <p>
          IPMI installs nothing; connect the machine&apos;s interface over
          Redfish to inspect and install it.
        </p>
      </section>
    );
  }
  if (mi.virtualMedia !== true) {
    return (
      <section data-testid="install">
        <h2>Installing</h2>
        <p>
          {mi.virtualMedia === false
            ? "The management interface offers no CD as virtual media, which some vendors sell as a license; inspecting and installing over Redfish need it."
            : "Lanvoy has not read yet whether the interface offers virtual media."}
        </p>
      </section>
    );
  }

  const subnets = plan.data?.subnets ?? [];
  const releases = (catalog.data?.releases ?? []).filter((r) => r.offered);
  // Until the engineer chooses, the first of each is chosen.
  const chosenSubnet = subnet !== 0 ? subnet : (subnets[0]?.id ?? 0);
  const chosenRelease = release !== "" ? release : (releases[0]?.id ?? "");
  const chosenDisk = disk !== "" ? disk : (inspection?.disks[0]?.name ?? "");
  const previewInspect = (event: SubmitEvent) => {
    event.preventDefault();
    inspect.mutate({
      params: { path: { machine } },
      body: { subnet: chosenSubnet },
    });
  };
  const previewInstall = (event: SubmitEvent) => {
    event.preventDefault();
    install.mutate({
      params: { path: { machine } },
      body: {
        release: chosenRelease,
        disk: chosenDisk,
        name,
        subnet: chosenSubnet,
        ...(proxmox(chosenRelease) && repository ? { repository } : {}),
      },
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
                , serial number {inspection.serialNumber || "not reported"},
                system UUID {inspection.uuid}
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
                  .map(
                    (d) =>
                      `${diskText(d)}, ${d.empty ? "empty" : "holds data"}`,
                  )
                  .join("; ") || "none found"}
              </td>
            </tr>
          </tbody>
        </table>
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
        <>
          <h3>Install</h3>
          <p>
            Installing erases the chosen disk, so a disk that holds data needs
            approval; an empty one is confirmed empty again before anything is
            written.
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
            {subnetPicker}{" "}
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
              disabled={install.isPending || !mi.reachable || !name}
            >
              Preview installing
            </button>
          </form>
          {install.isError && <p role="alert">{message(install.error)}</p>}
        </>
      )}
    </section>
  );
}
