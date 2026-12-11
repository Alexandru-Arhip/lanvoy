import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";

import type { Schemas } from "../api/client";
import { renderApp, session } from "../test-app";

const services: Schemas["LayerGroup"][] = [
  {
    thing: "kubernetes:1",
    name: "Kubernetes cluster lab",
    rows: [
      {
        thing: "workload:1:shop:Deployment:web",
        name: "shop/web",
        kind: "deployment",
        state: "1 of 2 ready",
        level: "attention",
        on: { thing: "kubernetes:1", name: "lab" },
        details: ["2 pods"],
        noted: true,
      },
    ],
  },
  {
    thing: "cluster:2",
    name: "Proxmox VE cluster office",
    rows: [
      {
        thing: "service:6:nginx.service",
        name: "nginx.service",
        kind: "system service",
        state: "failed",
        level: "act now",
        on: { thing: "machine:6", name: "k3s-node" },
        details: ["A web server"],
        noted: false,
      },
      {
        thing: "service:6:ssh.service",
        name: "ssh.service",
        kind: "system service",
        state: "running",
        level: "ok",
        on: { thing: "machine:6", name: "k3s-node" },
        details: ["OpenBSD Secure Shell server"],
        noted: false,
      },
    ],
  },
];

const trace: Schemas["Trace"] = {
  thing: { thing: "pod:1:shop:web-1", name: "web-1" },
  tiers: [
    {
      name: "Services",
      this: false,
      boxes: [
        {
          thing: "workload:1:shop:Deployment:web",
          name: "shop/web",
          kind: "deployment on lab",
          state: "1 of 2 ready",
          level: "attention",
          details: [],
          noted: false,
        },
      ],
    },
    {
      name: "This",
      this: true,
      boxes: [
        {
          thing: "pod:1:shop:web-1",
          name: "web-1",
          kind: "pod",
          state: "ready",
          level: "ok",
          details: ["node k3s-node"],
          noted: false,
        },
      ],
    },
    {
      name: "Nodes",
      this: false,
      boxes: [
        {
          thing: "machine:6",
          name: "k3s-node",
          kind: "node k3s-node, virtual machine",
          state: "answering",
          level: "ok",
          details: ["debian 13"],
          noted: false,
        },
      ],
    },
    {
      name: "Hardware",
      this: false,
      boxes: [
        {
          thing: "asset:4",
          name: "SRV-0012",
          kind: "asset of lab-m1",
          state: "in use",
          level: "attention",
          details: ["Bucharest / Room 2 / Rack A3", "warranty ends soon"],
          noted: false,
        },
      ],
    },
  ],
};

describe("the layers view", () => {
  test("a tab groups its things by cluster, each opening its page or its trace", async () => {
    renderApp("/layers/services", [
      session,
      { method: "GET", path: "/layers/services", status: 200, body: services },
    ]);
    const office = await screen.findByRole("region", {
      name: "Proxmox VE cluster office",
    });
    const rows = within(office).getAllByRole("row").slice(1);
    expect(rows.map((r) => r.textContent)).toEqual([
      "nginx.servicesystem service failedk3s-nodeA web server",
      "ssh.servicesystem service runningk3s-nodeOpenBSD Secure Shell server",
    ]);
    expect(rows[0]?.querySelector(".dot")?.className).toBe("dot now");
    // A thing with a note is marked, and only it.
    expect(
      screen
        .getAllByRole("img", { name: /has a note/ })
        .map((i) => i.getAttribute("aria-label")),
    ).toEqual(["shop/web has a note"]);
    // A thing without a page opens its trace; where it runs, its page.
    expect(
      within(office)
        .getByRole("link", { name: "nginx.service" })
        .getAttribute("href"),
    ).toBe("/trace?thing=service%3A6%3Anginx.service");
    expect(
      within(office)
        .getAllByRole("link", { name: "k3s-node" })[0]
        ?.getAttribute("href"),
    ).toBe("/machines/6");
    expect(
      screen
        .getByRole("link", { name: "Kubernetes cluster lab" })
        .getAttribute("href"),
    ).toBe("/kubernetes/1");
    // The section's tabs, from the top layer down, then Capacity.
    const tabs = screen.getByRole("navigation", { name: "Layers" });
    expect(
      within(tabs)
        .getAllByRole("link")
        .map((l) => l.textContent),
    ).toEqual([
      "Services",
      "Containers",
      "Guests",
      "Operating systems",
      "Bare metal",
      "Network",
      "Capacity",
    ]);
    // The filter narrows each group.
    fireEvent.change(screen.getByRole("searchbox", { name: "Filter" }), {
      target: { value: "SECURE" },
    });
    expect(within(office).getAllByRole("row")).toHaveLength(2);
    expect(
      screen.queryByRole("region", { name: "Kubernetes cluster lab" }),
    ).toBeNull();
  });

  test("a row of a thing with a page links to its trace", async () => {
    renderApp("/layers/guests", [
      session,
      {
        method: "GET",
        path: "/layers/guests",
        status: 200,
        body: [
          {
            thing: "cluster:2",
            name: "Proxmox VE cluster office",
            rows: [
              {
                thing: "machine:6",
                name: "k3s-node",
                kind: "virtual machine",
                state: "running",
                level: "ok",
                on: { thing: "machine:3", name: "lab-m1" },
                details: ["VM 104"],
                noted: false,
              },
            ],
          },
        ],
      },
    ]);
    expect(
      (
        await screen.findByRole("link", { name: "Trace k3s-node" })
      ).getAttribute("href"),
    ).toBe("/trace?thing=machine%3A6");
  });
});

describe("the trace", () => {
  test("the chain runs from what runs on the thing down to its hardware, each box opening its thing", async () => {
    const requests = renderApp("/trace?thing=pod%3A1%3Ashop%3Aweb-1", [
      session,
      { method: "GET", path: "/trace", status: 200, body: trace },
    ]);
    const chain = await screen.findByRole("list", {
      name: "The trace of web-1",
    });
    expect(
      within(chain)
        .getAllByRole("listitem")
        .filter((li) => li.classList.contains("tier"))
        .map((li) => li.getAttribute("aria-label")),
    ).toEqual(["Services", "This", "Nodes", "Hardware"]);
    expect(requests.find((r) => r.path === "/api/v1/trace")?.query).toBe(
      "?thing=pod%3A1%3Ashop%3Aweb-1",
    );
    expect(
      screen.getByRole("link", { name: "k3s-node" }).getAttribute("href"),
    ).toBe("/machines/6");
    expect(
      screen.getByRole("link", { name: "SRV-0012" }).getAttribute("href"),
    ).toBe("/inventory/4");
    expect(
      screen.getByRole("link", { name: "shop/web" }).getAttribute("href"),
    ).toBe("/trace?thing=workload%3A1%3Ashop%3ADeployment%3Aweb");
    // The thing itself, marked, opens nothing; trouble lower down shows.
    const thisTier = within(chain).getByRole("listitem", { name: "This" });
    expect(thisTier.className).toBe("tier this");
    expect(within(thisTier).queryByRole("link")).toBeNull();
    const hardware = within(chain).getByRole("listitem", { name: "Hardware" });
    expect(hardware.querySelector(".box")?.className).toBe("box attn");
    expect(hardware.textContent).toContain("warranty ends soon");
  });
});

const found: Schemas["SearchResults"] = {
  groups: [
    {
      name: "Machines",
      results: [
        {
          thing: "machine:6",
          name: "lab-1",
          kind: "virtual machine",
          detail: "192.168.150.11",
        },
      ],
    },
    {
      name: "Workloads",
      results: [
        {
          thing: "workload:1:shop:Deployment:web",
          name: "shop/web",
          kind: "deployment on lab",
        },
      ],
    },
  ],
  history: [
    {
      at: "2026-12-10T10:00:00Z",
      kind: "change",
      who: "Grace Example",
      summary: "Set the time zone of lab-1",
      change: 12,
    },
  ],
};

describe("the command bar", () => {
  test("Ctrl K opens it from any page; the arrow keys and Enter open a result", async () => {
    const requests = renderApp("/flags", [
      session,
      { method: "GET", path: "/flags", status: 200, body: [] },
      { method: "GET", path: "/search", status: 200, body: found },
      {
        method: "GET",
        path: "/machines/6",
        status: 404,
        body: { message: "gone" },
      },
    ]);
    await screen.findByRole("button", { name: "Search, or press Ctrl K" });
    fireEvent.keyDown(window, { key: "k", ctrlKey: true });
    const bar = screen.getByRole("dialog", { name: "Search" });
    const field = within(bar).getByRole("combobox", {
      name: "Search the model and the history",
    });
    expect(document.activeElement).toBe(field);
    fireEvent.change(field, { target: { value: "lab" } });
    const options = await within(bar).findAllByRole("option");
    expect(
      within(bar)
        .getAllByRole("group")
        .map((g) => [
          g.getAttribute("aria-label"),
          within(g).getAllByRole("option").length,
        ]),
    ).toEqual([
      ["Machines", 1],
      ["Workloads", 1],
      ["History", 1],
    ]);
    expect(options.map((o) => o.textContent)).toEqual([
      "lab-1virtual machine, 192.168.150.11",
      "shop/webdeployment on lab",
      "Set the time zone of lab-1change, " +
        new Date("2026-12-10T10:00:00Z").toLocaleString(),
    ]);
    expect(requests.find((r) => r.path === "/api/v1/search")?.query).toBe(
      "?q=lab",
    );
    expect(options[0]?.getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(field, { key: "ArrowDown" });
    expect(
      within(bar).getAllByRole("option")[1]?.getAttribute("aria-selected"),
    ).toBe("true");
    fireEvent.keyDown(field, { key: "Enter" });
    await waitFor(() => {
      expect(requests.router.state.location.href).toBe(
        "/trace?thing=workload%3A1%3Ashop%3ADeployment%3Aweb",
      );
    });
    expect(screen.queryByRole("dialog", { name: "Search" })).toBeNull();
  });

  test("its field in the top bar opens it, and Escape closes it, giving focus back", async () => {
    renderApp("/flags", [
      session,
      { method: "GET", path: "/flags", status: 200, body: [] },
    ]);
    const open = await screen.findByRole("button", {
      name: "Search, or press Ctrl K",
    });
    fireEvent.click(open);
    const field = screen.getByRole("combobox", {
      name: "Search the model and the history",
    });
    fireEvent.change(field, { target: { value: "l" } });
    expect(
      within(screen.getByRole("dialog", { name: "Search" })).queryAllByRole(
        "option",
      ),
    ).toHaveLength(0);
    fireEvent.keyDown(field, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "Search" })).toBeNull();
    expect(document.activeElement).toBe(open);
  });
});

describe("the history's filters", () => {
  test("a thing's history opens filtered to it, by name; kinds and a person narrow it", async () => {
    const requests = renderApp("/history?thing=machine%3A6", [
      session,
      { method: "GET", path: "/history", status: 200, body: [] },
      {
        method: "GET",
        path: "/trace",
        status: 200,
        body: { thing: { thing: "machine:6", name: "lab-1" }, tiers: [] },
      },
      {
        method: "GET",
        path: "/people",
        status: 200,
        body: [
          {
            person: 1,
            name: "Grace Example",
            username: "grace",
            role: "admin",
            state: "active",
            createdAt: "2026-11-25T09:00:00Z",
            scopes: [],
            keys: [],
          },
        ],
      },
    ]);
    await waitFor(() => {
      expect(screen.getByTestId("history-thing").textContent).toContain(
        "lab-1",
      );
    });
    expect(requests.find((r) => r.path === "/api/v1/history")?.query).toBe(
      "?thing=machine%3A6&limit=200",
    );
    const kinds = screen.getByRole("listbox", { name: "Kinds" });
    for (const value of ["outside change", "run"]) {
      const option = within(kinds).getByRole("option", { name: value });
      (option as HTMLOptionElement).selected = true;
    }
    fireEvent.change(kinds);
    fireEvent.change(await screen.findByRole("combobox", { name: "Person" }), {
      target: { value: "1" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    await waitFor(() => {
      expect(requests.router.state.location.search).toEqual({
        thing: "machine:6",
        kind: ["run", "outside change"],
        person: 1,
      });
    });
  });

  test("a thing is picked by searching for it, among machines, clusters and assets", async () => {
    const requests = renderApp("/history", [
      session,
      { method: "GET", path: "/history", status: 200, body: [] },
      { method: "GET", path: "/people", status: 200, body: [] },
      { method: "GET", path: "/search", status: 200, body: found },
    ]);
    fireEvent.change(
      await screen.findByRole("searchbox", {
        name: "Find a machine, cluster or asset",
      }),
      { target: { value: "lab" } },
    );
    const things = await screen.findByRole("list", { name: "Things found" });
    // A workload is no thing the history filters by.
    expect(
      within(things)
        .getAllByRole("button")
        .map((b) => b.textContent),
    ).toEqual(["lab-1, virtual machine"]);
    fireEvent.click(within(things).getByRole("button"));
    expect(screen.getByTestId("history-thing").textContent).toContain("lab-1");
    fireEvent.click(screen.getByRole("button", { name: "Filter" }));
    await waitFor(() => {
      expect(requests.router.state.location.search).toEqual({
        thing: "machine:6",
      });
    });
  });
});
