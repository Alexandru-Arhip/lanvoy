import { screen, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";

import type { Schemas } from "../api/client";
import { renderApp, session } from "../test-app";

const GiB = 2 ** 30;

const capacity: Schemas["Capacity"] = {
  clusters: [
    {
      id: 2,
      name: "office",
      members: [
        {
          name: "lab-m1",
          machine: 6,
          online: true,
          inMaintenance: false,
          cores: 4,
          cpusGiven: 6,
          load: 0.25,
          memory: 8 * GiB,
          memoryGiven: 6 * GiB,
          memoryUsed: 7 * GiB,
        },
        {
          name: "lab-m2",
          machine: 7,
          online: true,
          inMaintenance: false,
          cores: 4,
          cpusGiven: 2,
          load: 0.75,
          memory: 8 * GiB,
          memoryGiven: 2 * GiB,
          memoryUsed: 3 * GiB,
        },
      ],
      reckoning: {
        member: "lab-m1",
        holds: false,
        why: "web-1 (lab-m2: it has 6 GiB not given to running guests, less than the 8 GiB web-1 is given)",
        at: "2026-12-10T10:00:00Z",
      },
    },
    {
      id: 1,
      name: "lab-pve",
      members: [
        {
          name: "lab-pve",
          machine: 4,
          online: true,
          inMaintenance: false,
          cores: 2,
          cpusGiven: 1,
          load: 0.1,
          memory: 4 * GiB,
          memoryGiven: GiB / 2,
          memoryUsed: 2 * GiB,
        },
      ],
    },
  ],
  pools: [
    {
      cluster: 2,
      clusterName: "office",
      member: "lab-m1",
      name: "tank",
      kind: "zfs",
      size: 100 * GiB,
      used: 92 * GiB,
    },
    {
      cluster: 1,
      clusterName: "lab-pve",
      member: "lab-pve",
      name: "pve/data",
      kind: "lvm-thin",
      size: 8 * GiB,
      used: 2 * GiB,
      metadataSize: 100 * 2 ** 20,
      metadataUsed: 85 * 2 ** 20,
    },
  ],
  storage: [
    {
      cluster: 2,
      clusterName: "office",
      name: "nas",
      kind: "nfs",
      size: 100 * GiB,
      used: 95 * GiB,
    },
  ],
  datastores: [
    {
      server: 4,
      serverName: "lab-pve",
      name: "lab-pve",
      size: 2 * GiB,
      used: GiB,
    },
  ],
  subnets: [
    {
      id: 1,
      network: "192.168.150.0/24",
      vlan: 150,
      hosts: 254,
      assigned: 200,
      reserved: 28,
      gateway: true,
      used: 229,
      left: 25,
    },
  ],
};

describe("the capacity tab", () => {
  test("clusters show their members' figures and whether the others could hold the largest's guests", async () => {
    renderApp("/layers/capacity", [
      session,
      { method: "GET", path: "/capacity", status: 200, body: capacity },
    ]);
    const office = await screen.findByTestId("capacity-office");
    const rows = within(office).getAllByRole("row");
    expect(rows[1]?.textContent).toBe(
      "The cluster8 given on 8 cores, 1 to 1; 50% busy8 GiB of 16 GiB given to running guests; 10 GiB used now",
    );
    expect(rows[2]?.textContent).toBe(
      "lab-m16 given on 4 cores, 1.5 to 1; 25% busy6 GiB of 8 GiB given to running guests; 7 GiB used now",
    );
    expect(
      within(office).getByRole("link", { name: "lab-m1" }).getAttribute("href"),
    ).toBe("/machines/6");
    expect(screen.getByTestId("reckoning-office").textContent).toContain(
      "If lab-m1, its largest member, went down, the others could not hold every guest: web-1 (lab-m2: it has 6 GiB not given to running guests, less than the 8 GiB web-1 is given).",
    );
    expect(screen.getByTestId("reckoning-lab-pve").textContent).toBe(
      "A cluster of one: its guests have no other member to go to.",
    );
    // The section and its thresholds.
    const rail = screen.getByRole("navigation", { name: "Sections" });
    expect(
      within(rail)
        .getByRole("link", { name: "Layers" })
        .getAttribute("aria-current"),
    ).not.toBeNull();
    expect(
      screen.getByRole("region", { name: "Clusters" }).textContent,
    ).toContain("every 5 minutes and after each change");
  });

  test("pools and datastores show their use against 80% and 90%, apart from the other storage", async () => {
    renderApp("/layers/capacity", [
      session,
      { method: "GET", path: "/capacity", status: 200, body: capacity },
    ]);
    const pools = await screen.findByTestId("pools");
    const rows = within(pools).getAllByRole("row").slice(1);
    expect(rows.map((r) => r.textContent)).toEqual([
      "ZFS pool tanklab-m1, of office92 GiB of 100 GiB, 92%",
      "LVM thin pool pve/datalab-pve, of lab-pve2 GiB of 8 GiB, 25%; metadata 85 MiB of 100 MiB, 85%",
      "Datastore lab-pvelab-pve1 GiB of 2 GiB, 50%",
    ]);
    // The color follows the thresholds, beside the figure.
    expect(rows[0]?.querySelector(".bar")?.className).toBe("bar now");
    expect(rows[2]?.querySelector(".bar")?.className).toBe("bar ok");
    expect(
      screen.getByRole("region", { name: "Pools and backup datastores" })
        .textContent,
    ).toContain("80% full for attention");
    const storage = screen.getByTestId("storage");
    expect(within(storage).getAllByRole("row")[1]?.textContent).toBe(
      "nas, nfsshared by office95 GiB of 100 GiB, 95%",
    );
    // The other storage is not judged by the thresholds.
    expect(storage.querySelector(".bar")?.className).toBe("bar ok");
  });

  test("subnets count what Lanvoy can no longer hand out, flagged at 90%", async () => {
    renderApp("/layers/capacity", [
      session,
      { method: "GET", path: "/capacity", status: 200, body: capacity },
    ]);
    const row = await screen.findByTestId("subnet-192.168.150.0/24");
    expect(row.textContent).toBe(
      "192.168.150.0/24, VLAN 150229 of 254 used: 200 assigned, 28 reserved, the gateway; 25 left to hand out",
    );
    expect(row.querySelector(".bar")?.className).toBe("bar attn");
  });

  test("with nothing connected, each group says so", async () => {
    renderApp("/layers/capacity", [
      session,
      {
        method: "GET",
        path: "/capacity",
        status: 200,
        body: {
          clusters: [],
          pools: [],
          storage: [],
          datastores: [],
          subnets: [],
        },
      },
    ]);
    expect(await screen.findByText("No cluster is connected.")).toBeDefined();
    expect(screen.getByText("No pool or backup datastore.")).toBeDefined();
    expect(screen.getByText("The address plan has no subnet.")).toBeDefined();
  });
});
