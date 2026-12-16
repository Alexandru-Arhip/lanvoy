import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { afterEach, describe, expect, test } from "vitest";

import type { Schemas } from "../api/client";
import { type Answer, renderApp, session } from "../test-app";

const machine = (
  id: number,
  hostName: string,
  more: Partial<Schemas["Machine"]> = {},
): Schemas["Machine"] => ({
  id,
  systemUuid: `00000000-0000-0000-0000-00000000000${String(id)}`,
  serialNumber: "",
  address: `192.168.150.${String(10 + id)}`,
  state: "adopted",
  connectedAt: "2026-12-01T10:00:00Z",
  osReached: true,
  hostName,
  distribution: "debian",
  version: "13",
  kernel: "6.12.57+deb13-amd64",
  timeZone: "Etc/UTC",
  products: [],
  approvalForEveryChange: false,
  localUsers: [],
  reachable: true,
  missedReads: 0,
  readError: "",
  maker: "QEMU",
  model: "Standard PC",
  virtualization: "kvm",
  physical: false,
  ...more,
});

const member = (name: string, machine?: number) => ({
  name,
  address: "192.168.150.21",
  online: true,
  cpus: 4,
  cpuUsed: 0.1,
  memory: 8 * 2 ** 30,
  memoryUsed: 2 ** 30,
  disk: 20 * 2 ** 30,
  diskUsed: 2 ** 30,
  machine,
});

const office: Schemas["Cluster"] = {
  id: 4,
  platformId: "mhnvtcwukmwyjjsbshvv",
  name: "office",
  connectedAt: "2026-12-01T10:00:00Z",
  reachable: true,
  missedReads: 0,
  readError: "",
  status: {
    standalone: false,
    majority: false,
    version: "9.1.2",
    members: [member("lab-m1", 5), member("lab-m2")],
    storage: [],
    pools: [],
    volumeGroups: [],
    thinPools: [],
    storageReads: [],
  },
};

const lab: Schemas["KubernetesClusterSummary"] = {
  id: 2,
  name: "lab",
  server: "https://192.168.150.11:6443",
  version: "v1.37.3+k3s1",
  nodes: 2,
  readyNodes: 1,
  workloads: 5,
  reachable: true,
};

/** The lists the tree reads, as the core would answer them. */
const infrastructure: Answer[] = [
  { method: "GET", path: "/clusters", status: 200, body: [office] },
  {
    method: "GET",
    path: "/machines",
    status: 200,
    body: [
      machine(1, "lab-1"),
      machine(3, "lab-3", { reachable: false }),
      machine(5, "lab-m1"),
    ],
  },
  { method: "GET", path: "/kubernetes-clusters", status: 200, body: [lab] },
  {
    method: "GET",
    path: "/plan",
    status: 200,
    body: {
      vlans: [],
      suggestions: [],
      subnets: [
        {
          id: 1,
          network: "10.20.0.0/24",
          vlan: { id: 1, vlanId: 20, name: "servers" },
          gateway: "",
          dnsServers: [],
          domain: "",
          purpose: "",
          reserved: [],
          assignments: [],
          nextFree: "10.20.0.1",
          scanning: false,
          unknown: [],
        },
      ],
    },
  },
];

const tree = () =>
  screen.findByRole("complementary", { name: "Infrastructure tree" });

afterEach(() => {
  localStorage.clear();
  delete document.documentElement.dataset.theme;
});

describe("the rail and the section tabs", () => {
  test("a section's page is marked in the rail, with its section's pages as tabs", async () => {
    renderApp("/", [session]);

    const rail = await screen.findByRole("navigation", { name: "Sections" });
    expect(
      within(rail)
        .getAllByRole("link")
        .map((l) => l.getAttribute("aria-label")),
    ).toEqual([
      "Flags",
      "Infrastructure",
      "Layers",
      "Records",
      "History",
      "Lanvoy",
    ]);
    expect(
      within(rail)
        .getByRole("link", { name: "Infrastructure" })
        .getAttribute("aria-current"),
    ).not.toBeNull();

    const tabs = screen.getByRole("navigation", { name: "Infrastructure" });
    expect(
      within(tabs)
        .getByRole("link", { name: "Machines" })
        .getAttribute("aria-current"),
    ).toBe("page");
    expect(
      within(tabs).getByRole("link", { name: "Address plan" }),
    ).toBeDefined();
  });

  test("a section in the rail opens its first page, with that section's tabs", async () => {
    renderApp("/", [session]);

    fireEvent.click(await screen.findByRole("link", { name: "Records" }));

    const tabs = await screen.findByRole("navigation", { name: "Records" });
    expect(
      within(tabs)
        .getAllByRole("link")
        .map((l) => l.textContent),
    ).toEqual(["Inventory", "Places", "Notes", "Documentation"]);
    expect(
      within(tabs)
        .getByRole("link", { name: "Inventory" })
        .getAttribute("aria-current"),
    ).toBe("page");
    expect(
      screen.queryByRole("navigation", { name: "Infrastructure" }),
    ).toBeNull();
  });

  test("a section of one page has no tabs", async () => {
    renderApp("/history", [session]);

    const rail = await screen.findByRole("navigation", { name: "Sections" });
    expect(
      within(rail)
        .getByRole("link", { name: "History" })
        .getAttribute("aria-current"),
    ).not.toBeNull();
    // The machine list's link is "/", which every path starts with.
    expect(
      within(rail)
        .getByRole("link", { name: "Infrastructure" })
        .getAttribute("aria-current"),
    ).toBeNull();
    expect(screen.queryByRole("navigation", { name: "History" })).toBeNull();
  });

  test("a thing's page belongs to its section, without the section's tabs", async () => {
    renderApp("/machines/3", [session]);

    const rail = await screen.findByRole("navigation", { name: "Sections" });
    expect(
      within(rail)
        .getByRole("link", { name: "Infrastructure" })
        .getAttribute("aria-current"),
    ).not.toBeNull();
    expect(
      screen.queryByRole("navigation", { name: "Infrastructure" }),
    ).toBeNull();
  });
});

describe("the tree", () => {
  test("it shows clusters, Kubernetes clusters, machines in no cluster and subnets, each state in words", async () => {
    renderApp("/", [session, ...infrastructure]);

    const proxmox = await within(await tree()).findByRole("tree", {
      name: "Proxmox VE clusters",
    });
    const officeItem = within(proxmox).getByRole("treeitem", {
      name: /office/,
    });
    expect(officeItem.getAttribute("aria-expanded")).toBe("false");
    expect(within(officeItem).getByRole("img").getAttribute("aria-label")).toBe(
      "no majority",
    );

    const kubernetes = within(await tree()).getByRole("tree", {
      name: "Kubernetes clusters",
    });
    expect(within(kubernetes).getByRole("img").getAttribute("aria-label")).toBe(
      "1 of 2 nodes ready",
    );

    // lab-m1 is a member of office, so it shows there and not among machines.
    const machines = within(await tree()).getByRole("tree", {
      name: "Machines",
    });
    expect(
      within(machines)
        .getAllByRole("treeitem")
        .map((i) => i.querySelector(".name")?.textContent),
    ).toEqual(["lab-1", "lab-3"]);
    const lab3Dot = within(machines)
      .getByRole("treeitem", { name: /lab-3/ })
      .querySelector('[role="img"]');
    expect(lab3Dot?.getAttribute("aria-label")).toBe("not answering");
    expect(lab3Dot?.classList.contains("now")).toBe(true);

    const network = within(await tree()).getByRole("tree", { name: "Network" });
    expect(within(network).getByRole("treeitem").textContent).toBe(
      "10.20.0.0/24VLAN 20",
    );
  });

  test("a cluster opens on a member's page, and arrow keys open, close and move", async () => {
    renderApp("/machines/5", [session, ...infrastructure]);

    const officeItem = await within(await tree()).findByRole("treeitem", {
      name: /office/,
    });
    expect(officeItem.getAttribute("aria-expanded")).not.toBeNull();
    const m1 = within(await tree()).getByRole("treeitem", { name: /lab-m1/ });
    expect(m1.getAttribute("aria-current")).toBe("page");
    // A member Lanvoy does not reach is listed, with no page to open.
    expect(
      within(await tree()).getByRole("treeitem", { name: /lab-m2/ }).tagName,
    ).toBe("SPAN");

    // The page in view is the tree's one tab stop.
    await waitFor(() => {
      expect(m1.tabIndex).toBe(0);
    });
    expect(officeItem.tabIndex).toBe(-1);

    m1.focus();
    fireEvent.keyDown(m1, { key: "ArrowUp" });
    expect(document.activeElement).toBe(officeItem);
    fireEvent.keyDown(officeItem, { key: "ArrowLeft" });
    expect(officeItem.getAttribute("aria-expanded")).toBe("false");
    expect(
      within(await tree()).queryByRole("treeitem", { name: /lab-m1/ }),
    ).toBeNull();
    fireEvent.keyDown(officeItem, { key: "ArrowDown" });
    expect(document.activeElement?.querySelector(".name")?.textContent).toBe(
      "lab",
    );
    fireEvent.keyDown(officeItem, { key: "ArrowRight" });
    expect(officeItem.getAttribute("aria-expanded")).not.toBeNull();
  });

  test("the filter keeps what matches, members inside their open cluster", async () => {
    renderApp("/", [session, ...infrastructure]);
    await within(await tree()).findByRole("treeitem", { name: /office/ });

    fireEvent.change(within(await tree()).getByLabelText("Filter the tree"), {
      target: { value: "M2" },
    });

    expect(
      within(await tree())
        .getAllByRole("treeitem")
        .map((i) => i.querySelector(".name")?.textContent),
    ).toEqual(["office", "lab-m2"]);
    expect(
      within(await tree()).queryByRole("tree", { name: "Machines" }),
    ).toBeNull();
  });
});

describe("the top bar", () => {
  test("it shows the logo beside Lanvoy's name, opening the dashboard", async () => {
    renderApp("/flags", [session]);
    const home = within(await screen.findByRole("banner")).getByRole("link", {
      name: "Lanvoy",
    });
    expect(home.getAttribute("href")).toBe("/");
    const mark = home.querySelector("img");
    expect(mark?.getAttribute("src")).toMatch(/logo.*\.svg/);
    expect(mark?.getAttribute("alt")).toBe("");
  });

  test("the interface's logo is the one the repository shows", () => {
    expect(readFileSync("src/logo.svg", "utf8")).toBe(
      readFileSync("../assets/logo.svg", "utf8"),
    );
  });

  test("it counts the new flags of each level, each count opening the Flags page at its level", async () => {
    renderApp("/", [
      session,
      {
        method: "GET",
        path: "/flags",
        status: 200,
        body: [
          {
            subject: "pool:4:tank:lab-m1",
            level: "act now",
            message: "The pool tank is degraded.",
            raisedAt: "2026-12-10T10:35:00Z",
          },
          {
            subject: "machine:1",
            level: "attention",
            message: "9 security updates wait.",
            raisedAt: "2026-12-10T08:00:00Z",
          },
          {
            subject: "subnet:1",
            level: "attention",
            message: "10.20.0.0/24 is 91% used.",
            raisedAt: "2026-12-10T08:00:00Z",
          },
          {
            subject: "warranty:2",
            level: "act now",
            message: "The warranty of r1 ended.",
            raisedAt: "2026-12-10T08:00:00Z",
            acknowledgment: {
              person: 1,
              name: "Grace Example",
              at: "2026-12-10T09:00:00Z",
              note: "Renewal signed.",
              level: "act now",
            },
          },
        ],
      },
    ]);

    // Acknowledged flags wait apart, and are not counted.
    const top = await screen.findByRole("banner");
    expect(
      (
        await within(top).findByRole("link", { name: "1 act now" })
      ).getAttribute("href"),
    ).toBe("/flags?level=now");
    expect(
      within(top)
        .getByRole("link", { name: "2 attention" })
        .getAttribute("href"),
    ).toBe("/flags?level=attention");
  });

  test("the theme follows the system until someone picks one, which the browser keeps", async () => {
    renderApp("/", [session]);

    const toggle = await screen.findByRole("button", {
      name: "Use the dark theme",
    });
    expect(document.documentElement.dataset.theme).toBe("light");

    fireEvent.click(toggle);

    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(localStorage.getItem("lanvoy-theme")).toBe("dark");
    expect(
      screen.getByRole("button", { name: "Use the light theme" }),
    ).toBeDefined();
  });

  test("the person's menu names their role and signs them out", async () => {
    const requests = renderApp("/", [
      session,
      { method: "DELETE", path: "/session", status: 204 },
    ]);

    const top = await screen.findByRole("banner");
    fireEvent.click(await within(top).findByText("Grace Example"));
    expect(within(top).getByText("Grace Example, admin")).toBeDefined();
    fireEvent.click(within(top).getByRole("button", { name: "Sign out" }));

    await waitFor(() => {
      expect(requests).toContainEqual({
        method: "DELETE",
        path: "/api/v1/session",
        body: undefined,
      });
    });
  });
});
