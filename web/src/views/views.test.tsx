import {
  act,
  cleanup,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { describe, expect, test, vi } from "vitest";

import type { Schemas } from "../api/client";
import { when } from "../format";
import { renderApp, session } from "../test-app";

const report = {
  change: 7,
  requestedBy: { id: 1, name: "Grace Example" },
  state: "previewed",
  undoes: 0,
  approvalReasons: ["it changes access", "step 1 cannot be undone"],
  runs: [],
  steps: [
    {
      position: 1,
      name: "Register the company's emergency keys",
      stops: [],
      destroys: [],
      undoable: false,
      result: "not run",
      reason: "",
    },
  ],
};

describe("signing in", () => {
  test("a refusal shows the reason the core gives", async () => {
    const requests = renderApp("/sign-in", [
      {
        method: "POST",
        path: "/session",
        status: 401,
        body: { message: "the user name, password or code is wrong" },
      },
    ]);
    fireEvent.change(await screen.findByLabelText("User name"), {
      target: { value: "grace" },
    });
    fireEvent.change(screen.getByLabelText("Password"), {
      target: { value: "wrong horse battery" },
    });
    fireEvent.change(screen.getByLabelText(/Code/), {
      target: { value: "123456" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));

    expect((await screen.findByRole("alert")).textContent).toBe(
      "the user name, password or code is wrong",
    );
    expect(requests).toContainEqual({
      method: "POST",
      path: "/api/v1/session",
      body: {
        username: "grace",
        password: "wrong horse battery",
        code: "123456",
      },
    });
  });
});

describe("a change", () => {
  test("waiting for approval shows why, the approval form, and no start", async () => {
    renderApp("/changes/7", [
      session,
      { method: "GET", path: "/changes/7", status: 200, body: report },
    ]);

    expect(await screen.findByText("it changes access")).toBeDefined();
    expect(
      screen.getByLabelText(/Code from the authenticator app/),
    ).toBeDefined();
    expect(screen.queryByRole("button", { name: "Start" })).toBeNull();
    expect(screen.getByTestId("state").textContent).toBe("previewed");
  });

  test("once approved, starts on request", async () => {
    const approved = {
      ...report,
      approval: {
        approvedBy: { id: 2, name: "Ada Example" },
        approvedAt: "2026-11-25T09:05:00Z",
        selfApproval: false,
        reason: "",
      },
    };
    const requests = renderApp("/changes/7", [
      session,
      { method: "GET", path: "/changes/7", status: 200, body: approved },
      { method: "POST", path: "/changes/7/start", status: 202 },
    ]);

    fireEvent.click(await screen.findByRole("button", { name: "Start" }));
    await waitFor(() => {
      expect(
        requests.some(
          (r) => r.method === "POST" && r.path === "/api/v1/changes/7/start",
        ),
      ).toBe(true);
    });
    expect(
      screen.queryByLabelText(/Code from the authenticator app/),
    ).toBeNull();
    expect(screen.getByText(/Approved by Ada Example/)).toBeDefined();
  });

  test("a running step says where it stands", async () => {
    renderApp("/changes/7", [
      session,
      {
        method: "GET",
        path: "/changes/7",
        status: 200,
        body: {
          ...report,
          state: "running",
          steps: [
            {
              ...report.steps[0],
              result: "running",
              progress: "nvme0n1: sanitize, crypto erase, running, 40%",
            },
          ],
        },
      },
    ]);
    expect((await screen.findByTestId("progress-1")).textContent).toBe(
      ": nvme0n1: sanitize, crypto erase, running, 40%",
    );
  });
});

describe("notices", () => {
  test("a recovery is shown after sign-in until dismissed", async () => {
    const requests = renderApp("/", [
      {
        ...session,
        body: {
          ...session.body,
          notices: [
            {
              id: 3,
              at: "2026-11-25T10:00:00Z",
              kind: "created",
              person: { id: 2, name: "Ada Example" },
            },
          ],
        },
      },
      { method: "GET", path: "/machines", status: 200, body: [] },
      { method: "DELETE", path: "/session/notices/3", status: 204 },
    ]);
    const notice = await screen.findByRole("status", { name: "Notices" });
    expect(notice.textContent).toContain(
      "Ada Example was created as a new admin.",
    );
    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    await waitFor(() => {
      expect(
        requests.some(
          (r) =>
            r.method === "DELETE" && r.path === "/api/v1/session/notices/3",
        ),
      ).toBe(true);
    });
  });
});

describe("the certificate", () => {
  test("a replacement is previewed with the certificate and its key", async () => {
    const requests = renderApp("/certificate", [
      session,
      {
        method: "GET",
        path: "/certificate",
        status: 200,
        body: {
          fingerprint: "9A:1E",
          names: ["lab-2", "192.168.150.12"],
          issuer: "O=Lanvoy,CN=lab-2",
          notBefore: "2026-11-25T09:00:00Z",
          notAfter: "2027-11-25T09:00:00Z",
        },
      },
      {
        method: "POST",
        path: "/certificate",
        status: 422,
        body: { message: "the certificate expired on 2026-01-01" },
      },
    ]);
    expect((await screen.findByTestId("fingerprint")).textContent).toBe(
      "9A:1E",
    );
    fireEvent.change(screen.getByLabelText(/New certificate/), {
      target: { value: "-----BEGIN CERTIFICATE-----" },
    });
    fireEvent.change(screen.getByLabelText(/private key/), {
      target: { value: "-----BEGIN PRIVATE KEY-----" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Preview replacing" }));
    expect((await screen.findByRole("alert")).textContent).toBe(
      "the certificate expired on 2026-01-01",
    );
    expect(requests.find((r) => r.method === "POST")?.body).toEqual({
      certificate: "-----BEGIN CERTIFICATE-----",
      key: "-----BEGIN PRIVATE KEY-----",
    });
  });
});

describe("backups", () => {
  test("the destination, the latest backups and the flag's count are shown, and a backup starts", async () => {
    const requests = renderApp("/backups", [
      session,
      {
        method: "GET",
        path: "/flags",
        status: 200,
        body: [
          {
            subject: "backups",
            kind: "backups",
            level: "act now",
            message: "No backup has succeeded since 2026-11-24T02:00:00Z.",
            raisedAt: "2026-11-25T04:00:00Z",
          },
        ],
      },
      {
        method: "GET",
        path: "/backups",
        status: 200,
        body: {
          destination: {
            endpoint: "https://s3.example.com",
            bucket: "lanvoy",
            prefix: "lanvoy/",
            accessKey: "lanvoy",
            hasAuthority: false,
          },
          backups: [
            {
              at: "2026-11-25T02:00:00Z",
              endpoint: "https://s3.example.com",
              bucket: "lanvoy",
              object: "lanvoy/lanvoy-2026-11-25T02-00-00Z.tar.age",
              succeeded: false,
              reason: "connection refused",
            },
          ],
        },
      },
      { method: "POST", path: "/backups", status: 202 },
    ]);
    expect((await screen.findByTestId("destination")).textContent).toContain(
      "the bucket lanvoy, under lanvoy/, at https://s3.example.com",
    );
    expect(screen.getByText(/failed: connection refused/)).toBeDefined();
    // The flag counts in the top bar; the Flags page lists it.
    expect(
      (await screen.findByRole("link", { name: "1 act now" })).getAttribute(
        "href",
      ),
    ).toBe("/flags?level=now");
    fireEvent.click(screen.getByRole("button", { name: "Back up now" }));
    await waitFor(() => {
      expect(
        requests.some(
          (r) => r.method === "POST" && r.path === "/api/v1/backups",
        ),
      ).toBe(true);
    });
  });
});

const updatesState = {
  installed: "0.1.1",
  newest: "0.2.0",
  kind: "feature",
  checkedAt: "2026-11-26T10:00:00Z",
  updating: false,
  window: { days: ["saturday", "sunday"], startHour: 22 },
  updates: [
    {
      at: "2026-11-26T03:10:00Z",
      from: "0.1.1",
      to: "0.1.2",
      kind: "fix",
      outcome: "failed",
      reason: "apt-get full-upgrade failed",
    },
    {
      at: "2026-11-25T03:05:00Z",
      startedBy: "Grace Example",
      from: "0.1.0",
      to: "0.1.1",
      kind: "fix",
      outcome: "succeeded",
    },
  ],
};

describe("updates", () => {
  test("the versions, the window and the latest updates are shown, and an update is applied once confirmed", async () => {
    const requests = renderApp("/updates", [
      session,
      { method: "GET", path: "/updates", status: 200, body: updatesState },
      { method: "POST", path: "/updates/apply", status: 202 },
    ]);
    expect((await screen.findByTestId("versions")).textContent).toContain(
      "Lanvoy 0.1.1 is installed; 0.2.0 is a feature update, which waits for an admin.",
    );
    expect(screen.getByTestId("window").textContent).toBe(
      "Fixes install themselves Saturday, Sunday, from 22:00 to 00:00 UTC.",
    );
    expect(
      screen.getByText("failed and undone: apt-get full-upgrade failed"),
    ).toBeDefined();
    expect(screen.getByText("Lanvoy, within the window")).toBeDefined();
    expect(
      within(screen.getByRole("main")).getByText("Grace Example"),
    ).toBeDefined();

    // Nothing is applied before the admin confirms.
    fireEvent.click(screen.getByRole("button", { name: "Apply 0.2.0 now" }));
    expect(screen.getByText(/should the update fail/)).toBeDefined();
    expect(requests.some((r) => r.path === "/api/v1/updates/apply")).toBe(
      false,
    );
    fireEvent.click(screen.getByRole("button", { name: "Apply 0.2.0" }));
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/updates/apply")?.body,
      ).toEqual({ version: "0.2.0" });
    });
  });

  test("a new window is previewed as a change", async () => {
    const requests = renderApp("/updates", [
      session,
      { method: "GET", path: "/updates", status: 200, body: updatesState },
      {
        method: "POST",
        path: "/updates/window",
        status: 201,
        body: { ...report, change: 9 },
      },
      { method: "GET", path: "/changes/9", status: 200, body: report },
    ]);
    fireEvent.click(await screen.findByRole("checkbox", { name: "Monday" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Sunday" }));
    fireEvent.change(screen.getByRole("combobox", { name: /From, in UTC/ }), {
      target: { value: "3" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/updates/window")?.body,
      ).toEqual({ days: ["monday", "saturday"], startHour: 3 });
    });
    expect(
      await screen.findByText("Register the company's emergency keys"),
    ).toBeDefined();
  });

  test("an update that runs is shown, and offers nothing to apply", async () => {
    renderApp("/updates", [
      session,
      {
        method: "GET",
        path: "/updates",
        status: 200,
        body: { ...updatesState, updating: true },
      },
    ]);
    expect((await screen.findByTestId("updating")).textContent).toContain(
      "An update runs",
    );
    expect(screen.queryByRole("button", { name: /Apply/ })).toBeNull();
  });

  test("a check that fails says why", async () => {
    renderApp("/updates", [
      session,
      { method: "GET", path: "/updates", status: 200, body: updatesState },
      {
        method: "POST",
        path: "/updates/check",
        status: 409,
        body: { message: "reach the update helper: connection refused" },
      },
    ]);
    fireEvent.click(await screen.findByRole("button", { name: "Check now" }));
    expect((await screen.findByRole("alert")).textContent).toContain(
      "reach the update helper: connection refused",
    );
  });
});

describe("a machine", () => {
  test("its system shows the products it runs beside its distribution", async () => {
    renderApp("/machines/3", [
      session,
      {
        method: "GET",
        path: "/machines/3",
        status: 200,
        body: {
          id: 3,
          systemUuid: "8d81009b-2d94-4d01-bfd9-f92ebd3808c6",
          serialNumber: "",
          osReached: true,
          address: "192.168.150.14",
          state: "adopted",
          connectedAt: "2026-11-26T10:00:00Z",
          readAt: "2026-11-26T10:05:00Z",
          hostName: "lab-pve",
          distribution: "debian",
          version: "13",
          kernel: "6.14.11-4-pve",
          startedAt: "2026-11-26T09:00:00Z",
          timeZone: "Etc/UTC",
          products: [
            { name: "Proxmox VE", version: "9.0.11" },
            { name: "Proxmox Backup Server", version: "4.0.15" },
          ],
          approvalForEveryChange: false,
          localUsers: [],
          reachable: true,
          missedReads: 0,
          readError: "",
        },
      },
    ]);
    expect((await screen.findByTestId("system")).textContent).toBe(
      "debian 13 · Proxmox VE 9.0.11 · Proxmox Backup Server 4.0.15, kernel 6.14.11-4-pve",
    );
  });

  const metal = {
    id: 5,
    systemUuid: "4c4c4544-0042-3510-8051-b4c04f4e3132",
    serialNumber: "B51QN12",
    osReached: false,
    address: "",
    state: "observed",
    connectedAt: "2026-11-28T10:00:00Z",
    hostName: "B51QN12",
    distribution: "",
    version: "",
    kernel: "",
    timeZone: "",
    products: [],
    approvalForEveryChange: false,
    localUsers: [],
    reachable: true,
    missedReads: 0,
    readError: "",
    managementInterface: {
      protocol: "redfish",
      address: "10.0.10.21",
      certificate: "AB:CD",
      uuid: "4c4c4544-0042-3510-8051-b4c04f4e3132",
      serialNumber: "B51QN12",
      connectedAt: "2026-11-28T10:00:00Z",
      readAt: "2026-11-28T10:05:00Z",
      power: "Off",
      health: "Warning",
      reachable: true,
      missedReads: 0,
      readError: "",
      hardwareReadAt: "2026-11-28T10:01:00Z",
      hardwareError: "",
      console: {
        address: "",
        note: "the interface's serial console is not reached over IPMI",
      },
      hardware: {
        manufacturer: "Dell Inc.",
        model: "PowerEdge R650",
        processors: [
          {
            name: "CPU.Socket.1",
            model: "Intel Xeon Gold 6338",
            cores: 32,
            threads: 64,
            health: "OK",
          },
        ],
        memoryGiB: 64,
        memory: [],
        disks: [
          {
            name: "Disk 0",
            model: "MZ7L3480",
            serialNumber: "S6KMNA0",
            capacityBytes: 480103981056,
            media: "SSD",
            health: "Warning",
          },
          {
            name: "Disk 1",
            model: "Samsung SSD 870 EVO 1TB",
            serialNumber: "S6PUNX0",
            capacityBytes: 1000204886016,
            media: "SSD",
            health: "OK",
          },
        ],
        networkCards: [],
        firmware: [
          { name: "BIOS", version: "1.10.2" },
          { name: "iDRAC", version: "7.00.30.00" },
        ],
        sensors: [
          {
            kind: "fan",
            name: "Fan 1",
            reading: "8400 RPM",
            health: "OK",
          },
        ],
      },
    },
  };

  test("one known through its management interface shows its power and hardware, and no system", async () => {
    const requests = renderApp("/machines/5", [
      session,
      { method: "GET", path: "/machines/5", status: 200, body: metal },
      { method: "GET", path: "/history", status: 200, body: [] },
    ]);
    expect((await screen.findByTestId("power")).textContent).toBe("off");
    // Its trace and its history, the history asked by thing.
    expect(
      screen.getByRole("link", { name: /^Trace / }).getAttribute("href"),
    ).toBe("/trace?thing=machine%3A5");
    expect(
      screen
        .getByRole("link", { name: /^The history of / })
        .getAttribute("href"),
    ).toBe("/history?thing=machine%3A5");
    expect(
      screen
        .getByRole("link", { name: /^The documentation of / })
        .getAttribute("href"),
    ).toBe("/documentation/machine-5");
    expect(requests.find((r) => r.path === "/api/v1/history")?.query).toBe(
      "?thing=machine%3A5&limit=50",
    );
    expect(screen.getByTestId("health").textContent).toBe("Warning");
    expect(screen.getByTestId("model").textContent).toBe(
      "Dell Inc. PowerEdge R650",
    );
    expect(screen.getByTestId("disks").textContent).toBe(
      "Disk 0 (MZ7L3480), 480 GB, warning; Disk 1 (Samsung SSD 870 EVO 1TB)",
    );
    expect(screen.getByTestId("console").textContent).toBe(
      "Not offered: the interface's serial console is not reached over IPMI.",
    );
    expect(screen.getByTestId("firmware").textContent).toBe(
      "BIOS 1.10.2iDRAC 7.00.30.00",
    );
    expect(
      screen.getByText(/knows this machine through its management interface/),
    ).toBeDefined();
    expect(screen.queryByTestId("system")).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Preview adopting" }),
    ).toBeNull();
  });

  test("powering it on is previewed as a change", async () => {
    const requests = renderApp("/machines/5", [
      session,
      { method: "GET", path: "/machines/5", status: 200, body: metal },
      { method: "GET", path: "/history", status: 200, body: [] },
      { method: "POST", path: "/power-on", status: 201, body: { change: 9 } },
      { method: "GET", path: "/changes/9", status: 200, body: report },
    ]);
    fireEvent.click(
      await screen.findByRole("button", { name: "Preview powering on" }),
    );
    await waitFor(() => {
      expect(requests).toContainEqual({
        method: "POST",
        path: "/api/v1/power-on",
        body: { machines: [5] },
      });
    });
  });

  test("a machine without a system is removed from Lanvoy through an access change", async () => {
    const requests = renderApp("/machines/5", [
      session,
      { method: "GET", path: "/machines/5", status: 200, body: metal },
      { method: "GET", path: "/history", status: 200, body: [] },
      {
        method: "POST",
        path: "/machines/5/remove",
        status: 201,
        body: { change: 12 },
      },
      { method: "GET", path: "/changes/12", status: 200, body: report },
    ]);
    const removal = await screen.findByTestId("removal");
    expect(removal.textContent).toContain(
      "Lanvoy stops reading its management interface and forgets its credentials there, leaving its own account on it.",
    );
    fireEvent.click(
      within(removal).getByRole("button", {
        name: "Preview removing it from Lanvoy",
      }),
    );
    await waitFor(() => {
      expect(requests).toContainEqual({
        method: "POST",
        path: "/api/v1/machines/5/remove",
      });
    });
    cleanup();

    // A machine read from a USB stick has no interface to stop reading.
    const read = { ...metal, managementInterface: undefined };
    renderApp("/machines/5", [
      session,
      { method: "GET", path: "/machines/5", status: 200, body: read },
      { method: "GET", path: "/history", status: 200, body: [] },
    ]);
    const fromStick = await screen.findByTestId("removal");
    expect(fromStick.textContent).not.toContain("management interface");
    cleanup();

    // Gone, it says why, and offers no removal.
    renderApp("/machines/5", [
      session,
      {
        method: "GET",
        path: "/machines/5",
        status: 200,
        body: {
          ...read,
          goneAt: "2026-12-19T10:00:00Z",
          goneWhy: "removed from Lanvoy by change 12",
        },
      },
      { method: "GET", path: "/history", status: 200, body: [] },
    ]);
    const left = await screen.findByText(/left the model on/);
    expect(left.textContent).toContain(
      ": removed from Lanvoy by change 12. Its history stays; started from a USB stick or connected again, it comes back.",
    );
    expect(screen.queryByTestId("removal")).toBeNull();
  });

  test("a machine whose system Lanvoy reaches is not offered removal", async () => {
    renderApp("/machines/5", [
      session,
      {
        method: "GET",
        path: "/machines/5",
        status: 200,
        body: { ...metal, osReached: true, address: "10.0.10.31" },
      },
      { method: "GET", path: "/history", status: 200, body: [] },
    ]);
    await screen.findByRole("heading", { name: "B51QN12" });
    expect(screen.queryByTestId("removal")).toBeNull();
  });

  describe("inspecting and installing", () => {
    const disk = (
      name: string,
      model: string,
      sizeBytes: number,
      kind: string,
      empty: boolean,
    ) => ({
      name,
      model,
      serialNumber: name === "nvme0n1" ? "PN0001" : "",
      sizeBytes,
      kind,
      transport: kind === "NVMe" ? "nvme" : "sas",
      empty,
    });
    const inspected = {
      ...metal,
      managementInterface: { ...metal.managementInterface, virtualMedia: true },
      inspection: {
        inspectedAt: "2026-11-29T10:00:00Z",
        uuid: metal.systemUuid,
        serialNumber: "B51QN12",
        manufacturer: "Dell Inc.",
        model: "PowerEdge R650",
        reached: "eno1",
        networkCards: [
          { name: "eno1", mac: "b4:96:91:aa:bb:01" },
          { name: "eno2", mac: "b4:96:91:aa:bb:02" },
        ],
        disks: [
          disk("nvme0n1", "Dell Ent NVMe", 960197124096, "NVMe", true),
          disk("sdb", "ST4000NM000A", 4000787030016, "HDD", false),
        ],
      },
    };
    const plan = {
      vlans: [],
      subnets: [
        {
          id: 8,
          network: "192.168.150.0/24",
          gateway: "192.168.150.1",
          dnsServers: [],
          domain: "lab.example",
          purpose: "lab",
          reserved: [],
          assignments: [],
          nextFree: "192.168.150.20",
          scanning: false,
          unknown: [],
        },
      ],
      suggestions: [],
    };
    const release = (id: string, name: string) => ({
      id,
      name,
      until: "2028-08-09",
      offered: true,
      state: "checked",
      file: "",
      size: 0,
      reason: "",
    });
    const catalog = {
      proxy: "",
      releases: [
        release("debian-13", "Debian 13"),
        release("proxmox-ve-9", "Proxmox VE 9"),
      ],
    };
    const routes = (machine: object) => [
      session,
      { method: "GET", path: "/machines/5", status: 200, body: machine },
      { method: "GET", path: "/history", status: 200, body: [] },
      { method: "GET", path: "/plan", status: 200, body: plan },
      { method: "GET", path: "/catalog", status: 200, body: catalog },
      {
        method: "POST",
        path: "/machines/5/inspect",
        status: 201,
        body: { change: 30 },
      },
      {
        method: "POST",
        path: "/machines/5/install",
        status: 201,
        body: { change: 31 },
      },
      {
        method: "POST",
        path: "/machines/5/wipe",
        status: 201,
        body: { change: 32 },
      },
      { method: "GET", path: "/changes/30", status: 200, body: report },
      { method: "GET", path: "/changes/31", status: 200, body: report },
      { method: "GET", path: "/changes/32", status: 200, body: report },
    ];

    test("a machine is wiped as virtual media, in the subnet chosen", async () => {
      const requests = renderApp("/machines/5", routes(inspected));
      expect((await screen.findByTestId("wipe")).textContent).toContain(
        "It cannot be undone, so it always needs approval.",
      );
      expect(screen.queryByTestId("wiped")).toBeNull();
      await screen.findAllByRole("option", { name: "192.168.150.0/24, lab" });
      fireEvent.click(screen.getByRole("button", { name: "Preview wiping" }));
      await waitFor(() => {
        expect(requests).toContainEqual({
          method: "POST",
          path: "/api/v1/machines/5/wipe",
          body: { subnet: 8 },
        });
      });
    });

    test("an inspected machine shows its disks, and inspecting it again is previewed", async () => {
      const requests = renderApp("/machines/5", routes(inspected));
      expect((await screen.findByTestId("inspected-disks")).textContent).toBe(
        "nvme0n1 (Dell Ent NVMe, 960 GB NVMe, serial number PN0001), empty; sdb (ST4000NM000A, 4001 GB HDD), holds data",
      );
      expect(screen.getByTestId("inspected-cards").textContent).toBe(
        "eno1 b4:96:91:aa:bb:01, reaches the gateway; eno2 b4:96:91:aa:bb:02",
      );
      await screen.findAllByRole("option", { name: "192.168.150.0/24, lab" });
      fireEvent.click(
        screen.getByRole("button", { name: "Preview inspecting" }),
      );
      await waitFor(() => {
        expect(requests).toContainEqual({
          method: "POST",
          path: "/api/v1/machines/5/inspect",
          body: { subnet: 8 },
        });
      });
    });

    test("installing on a chosen disk is previewed as a change", async () => {
      const requests = renderApp("/machines/5", routes(inspected));
      await screen.findByRole("option", { name: "Debian 13" });
      fireEvent.change(screen.getByLabelText("Disk"), {
        target: { value: "sdb" },
      });
      fireEvent.change(screen.getByLabelText("Name"), {
        target: { value: "web-1" },
      });
      fireEvent.click(
        screen.getByRole("button", { name: "Preview installing" }),
      );
      await waitFor(() => {
        expect(requests).toContainEqual({
          method: "POST",
          path: "/api/v1/machines/5/install",
          body: { release: "debian-13", disk: "sdb", name: "web-1", subnet: 8 },
        });
      });
    });

    test("installing Proxmox asks which repository the company takes", async () => {
      const requests = renderApp("/machines/5", routes(inspected));
      await screen.findByRole("option", { name: "Proxmox VE 9" });
      expect(screen.queryByLabelText("Proxmox repository")).toBeNull();
      fireEvent.change(screen.getByLabelText("System"), {
        target: { value: "proxmox-ve-9" },
      });
      fireEvent.change(screen.getByLabelText("Proxmox repository"), {
        target: { value: "no-subscription" },
      });
      fireEvent.change(screen.getByLabelText("Name"), {
        target: { value: "pve-1" },
      });
      expect(
        screen
          .getAllByRole("option")
          .filter((o) => o.closest("label")?.textContent.startsWith("Mirror"))
          .map((o) => o.getAttribute("value")),
      ).toEqual(["", "sdb"]);
      fireEvent.change(screen.getByLabelText("Mirror"), {
        target: { value: "sdb" },
      });
      fireEvent.click(
        screen.getByRole("button", { name: "Preview installing" }),
      );
      await waitFor(() => {
        expect(requests).toContainEqual({
          method: "POST",
          path: "/api/v1/machines/5/install",
          body: {
            release: "proxmox-ve-9",
            disk: "nvme0n1",
            mirror: "sdb",
            name: "pve-1",
            subnet: 8,
            repository: "no-subscription",
          },
        });
      });
    });

    test("an interface without virtual media says why nothing installs", async () => {
      renderApp(
        "/machines/5",
        routes({
          ...metal,
          managementInterface: {
            ...metal.managementInterface,
            virtualMedia: false,
          },
        }),
      );
      const install = (await screen.findByTestId("install")).textContent;
      expect(install).toContain(
        "offers no CD as virtual media, which some vendors sell as a license, so this machine installs from a USB stick",
      );
      expect(install).toContain("start this machine from it once");
      expect(
        screen.queryByRole("button", { name: "Preview inspecting" }),
      ).toBeNull();
    });

    const stick = {
      id: 3,
      madeBy: 1,
      madeByName: "Grace Example",
      madeAt: "2026-11-30T10:00:00Z",
      expiresAt: "2026-12-01T10:00:00Z",
      subnet: 8,
      address: "192.168.150.41",
      machine: 5,
      machineName: "B51QN12",
      startedAt: "2026-11-30T10:20:00Z",
    };

    test("a machine a USB stick waits on installs over it, at the address it carries", async () => {
      const requests = renderApp(
        "/machines/5",
        routes({
          ...inspected,
          managementInterface: {
            ...metal.managementInterface,
            virtualMedia: false,
          },
          waitingStick: stick,
        }),
      );
      expect((await screen.findByTestId("waiting-stick")).textContent).toBe(
        `USB stick 3, made by Grace Example, waits on this machine at 192.168.150.41, valid until ${when(stick.expiresAt)}. The installation writes the installer over it.`,
      );
      expect(screen.getByTestId("inspected-disks").textContent).toContain(
        "nvme0n1 (Dell Ent NVMe, 960 GB NVMe, serial number PN0001), empty",
      );
      expect(screen.queryByLabelText("Subnet")).toBeNull();
      expect(screen.getByTestId("install").textContent).toContain(
        "at 192.168.150.41, which the stick carries",
      );
      await screen.findByRole("option", { name: "Debian 13" });
      fireEvent.change(screen.getByLabelText("Name"), {
        target: { value: "web-1" },
      });
      fireEvent.click(
        screen.getByRole("button", { name: "Preview installing" }),
      );
      await waitFor(() => {
        expect(requests).toContainEqual({
          method: "POST",
          path: "/api/v1/machines/5/install",
          body: {
            release: "debian-13",
            disk: "nvme0n1",
            name: "web-1",
            subnet: 8,
          },
        });
      });
    });

    test("a wiped machine says when, and wipes again through a waiting stick", async () => {
      const requests = renderApp(
        "/machines/5",
        routes({
          ...inspected,
          managementInterface: {
            ...metal.managementInterface,
            virtualMedia: false,
          },
          waitingStick: stick,
          wipedAt: "2026-11-30T09:00:00Z",
          wipedBy: 33,
        }),
      );
      expect((await screen.findByTestId("wiped")).textContent).toBe(
        `Wiped on ${when("2026-11-30T09:00:00Z")} by change 33.`,
      );
      expect(screen.getByTestId("wipe").textContent).toContain(
        "through USB stick 3, at 192.168.150.41",
      );
      fireEvent.click(screen.getByRole("button", { name: "Preview wiping" }));
      await waitFor(() => {
        expect(requests).toContainEqual({
          method: "POST",
          path: "/api/v1/machines/5/wipe",
          body: { subnet: 8 },
        });
      });
    });

    test("a machine a USB stick brought in, without an interface, installs too", async () => {
      renderApp(
        "/machines/5",
        routes({
          ...inspected,
          managementInterface: undefined,
          waitingStick: stick,
        }),
      );
      expect((await screen.findByTestId("install")).textContent).toContain(
        "This machine has no management interface Lanvoy reaches, so it installs from a USB stick.",
      );
      expect(
        await screen.findByRole("button", { name: "Preview installing" }),
      ).toBeDefined();
    });
  });

  test("the list makes USB sticks in untagged subnets and lists those waiting", async () => {
    const waiting = (id: number, madeBy: number, madeByName: string) => ({
      id,
      madeBy,
      madeByName,
      madeAt: "2026-11-30T10:00:00Z",
      expiresAt: "2026-12-01T10:00:00Z",
      subnet: 8,
      address: `192.168.150.${String(40 + id)}`,
    });
    const subnet = (id: number, network: string, vlan?: object) => ({
      id,
      network,
      gateway: "",
      dnsServers: [],
      domain: "",
      purpose: "",
      reserved: [],
      assignments: [],
      nextFree: "",
      scanning: false,
      unknown: [],
      ...(vlan ? { vlan } : {}),
    });
    const requests = renderApp("/", [
      session,
      { method: "GET", path: "/machines", status: 200, body: [metal] },
      {
        method: "GET",
        path: "/plan",
        status: 200,
        body: {
          vlans: [],
          subnets: [
            subnet(7, "10.20.0.0/24", { id: 1, vlanId: 20, name: "data" }),
            subnet(8, "192.168.150.0/24"),
          ],
          suggestions: [],
        },
      },
      {
        method: "GET",
        path: "/sticks",
        status: 200,
        body: [
          {
            ...waiting(4, 1, "Grace Example"),
            machine: 5,
            machineName: "B51QN12",
          },
          waiting(3, 2, "Ada Example"),
        ],
      },
      {
        method: "POST",
        path: "/sticks",
        status: 201,
        body: waiting(5, 1, "Grace Example"),
      },
    ]);
    const mine = await screen.findByTestId("stick-4");
    expect(mine.textContent).toContain("192.168.150.44");
    expect(mine.textContent).toContain("B51QN12");
    expect(
      screen.getByRole("link", { name: "Download" }).getAttribute("href"),
    ).toBe("/api/v1/sticks/4/image");
    expect(screen.getByTestId("stick-3").textContent).toContain(
      "not started yet",
    );
    expect(screen.getByTestId("stick-3").textContent).toContain(
      "Ada Example's to download",
    );
    expect(screen.queryByRole("option", { name: "10.20.0.0/24" })).toBeNull();
    await screen.findByRole("option", { name: "192.168.150.0/24" });
    fireEvent.click(screen.getByRole("button", { name: "Make a USB stick" }));
    await waitFor(() => {
      expect(requests).toContainEqual({
        method: "POST",
        path: "/api/v1/sticks",
        body: { subnet: 8 },
      });
    });
  });

  test("the list says it answers through its management interface", async () => {
    renderApp("/", [
      session,
      { method: "GET", path: "/machines", status: 200, body: [metal] },
    ]);
    const row = await screen.findByTestId("machine-5");
    expect(row.textContent).toContain("through its management interface");
    expect(row.textContent).not.toContain("wiped");
    expect(row.textContent).toContain("no operating system reached yet");
    expect(row.textContent).toContain("off");
  });

  test("connecting a management interface keeps the credentials apart", async () => {
    const requests = renderApp("/connect-interface", [
      session,
      {
        method: "POST",
        path: "/credentials",
        status: 201,
        body: { handle: "h-1" },
      },
      {
        method: "POST",
        path: "/machines/connect-interface",
        status: 201,
        body: { change: 9 },
      },
      { method: "GET", path: "/changes/9", status: 200, body: report },
    ]);
    fireEvent.change(await screen.findByLabelText(/Interface address/), {
      target: { value: "10.0.10.21" },
    });
    fireEvent.change(screen.getByLabelText("User name on the interface"), {
      target: { value: "root" },
    });
    fireEvent.change(screen.getByLabelText("Password on the interface"), {
      target: { value: "calvin" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview connecting the interface" }),
    );
    await waitFor(() => {
      expect(requests).toContainEqual({
        method: "POST",
        path: "/api/v1/machines/connect-interface",
        body: {
          protocol: "redfish",
          address: "10.0.10.21",
          credentials: "h-1",
        },
      });
    });
    expect(requests).toContainEqual({
      method: "POST",
      path: "/api/v1/credentials",
      body: { username: "root", password: "calvin" },
    });
  });

  test("an IPMI interface is connected by choosing its protocol", async () => {
    const requests = renderApp("/connect-interface", [
      session,
      {
        method: "POST",
        path: "/credentials",
        status: 201,
        body: { handle: "h-2" },
      },
      {
        method: "POST",
        path: "/machines/connect-interface",
        status: 201,
        body: { change: 9 },
      },
      { method: "GET", path: "/changes/9", status: 200, body: report },
    ]);
    fireEvent.change(await screen.findByLabelText("Protocol"), {
      target: { value: "ipmi" },
    });
    expect(
      screen.getByLabelText("Interface address, with its port when not 623"),
    ).toBeDefined();
    fireEvent.change(screen.getByLabelText(/Interface address/), {
      target: { value: "10.0.10.22" },
    });
    fireEvent.change(screen.getByLabelText("User name on the interface"), {
      target: { value: "ADMIN" },
    });
    fireEvent.change(screen.getByLabelText("Password on the interface"), {
      target: { value: "secret" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview connecting the interface" }),
    );
    await waitFor(() => {
      expect(requests).toContainEqual({
        method: "POST",
        path: "/api/v1/machines/connect-interface",
        body: { protocol: "ipmi", address: "10.0.10.22", credentials: "h-2" },
      });
    });
  });

  test("one known through IPMI shows its cipher suite and sensors, and says IPMI reports no parts", async () => {
    const overIPMI = {
      ...metal,
      managementInterface: {
        ...metal.managementInterface,
        protocol: "ipmi",
        address: "10.0.10.22",
        certificate: "",
        cipherSuite: 17,
        console: { address: "10.0.10.22", note: "" },
        health: "Critical",
        hardware: {
          manufacturer: "Supermicro",
          model: "X11DPi",
          processors: [],
          memoryGiB: 0,
          memory: [],
          disks: [],
          networkCards: [],
          firmware: [{ name: "Management interface", version: "1.73" }],
          sensors: [
            {
              kind: "temperature",
              name: "CPU Temp",
              reading: "95 °C",
              health: "Critical",
            },
          ],
        },
      },
    };
    renderApp("/machines/5", [
      session,
      { method: "GET", path: "/machines/5", status: 200, body: overIPMI },
      { method: "GET", path: "/history", status: 200, body: [] },
    ]);
    expect((await screen.findByTestId("interface")).textContent).toBe(
      "IPMI at 10.0.10.22",
    );
    expect(
      screen.getByText(/Cipher suite 17, which signs and encrypts/),
    ).toBeDefined();
    expect(screen.queryByText(/Certificate trusted/)).toBeNull();
    expect(screen.getByTestId("parts").textContent).toBe(
      "IPMI does not report them.",
    );
    expect(
      screen
        .getByRole("link", { name: "Open the console" })
        .getAttribute("href"),
    ).toBe("/machines/5/console");
    expect(screen.queryByTestId("disks")).toBeNull();
    expect(screen.getByTestId("sensors").textContent).toContain(
      "temperature CPU Temp95 °CCritical",
    );
  });
});

const peopleList = [
  {
    person: 1,
    name: "Grace Example",
    username: "grace",
    role: "admin",
    state: "active",
    replaced: false,
    createdAt: "2026-11-20T10:00:00Z",
    scopes: [{ machine: 3, hostName: "lab-1", level: "whole" }],
    keys: [
      {
        fingerprint: "SHA256:grace",
        comment: "grace@laptop",
        addedAt: "2026-11-20T10:00:00Z",
      },
    ],
  },
  {
    person: 2,
    name: "Ada Example",
    username: "ada",
    role: "engineer",
    state: "pending",
    replaced: false,
    createdAt: "2026-11-26T10:00:00Z",
    scopes: [],
    keys: [],
  },
];

describe("people", () => {
  test("everyone is listed, and a pending account gets a setup link shown once", async () => {
    renderApp("/people", [
      session,
      { method: "GET", path: "/people", status: 200, body: peopleList },
      {
        method: "POST",
        path: "/people/2/setup-code",
        status: 201,
        body: { code: "abcdefgh", expiresAt: "2026-11-29T10:00:00Z" },
      },
    ]);
    const ada = await screen.findByTestId("person-ada");
    expect(ada.textContent).toContain("waits for its setup");
    expect(screen.getByTestId("scopes-grace").textContent).toContain(
      "lab-1, whole",
    );
    expect(screen.getByTestId("scopes-ada").textContent).toBe("none");
    expect(screen.getByTestId("keys-grace").textContent).toContain(
      "grace@laptop",
    );
    expect(screen.getByTestId("person-grace").textContent).not.toContain(
      "Make a setup",
    );
    fireEvent.click(screen.getByRole("button", { name: "Make a setup code" }));
    expect((await screen.findByTestId("setup-code")).textContent).toContain(
      `${window.location.origin}/setup#abcdefgh`,
    );
  });

  test("a disabled person's name gives way to the label offered, or another", async () => {
    const list = [
      peopleList[0],
      {
        ...peopleList[1],
        state: "disabled",
        suggestedLabel: "former engineer 2",
      },
      {
        person: 3,
        name: "former engineer 3",
        username: "former3",
        role: "engineer",
        state: "disabled",
        replaced: true,
        createdAt: "2026-11-21T10:00:00Z",
        scopes: [],
        keys: [],
      },
    ];
    const requests = renderApp("/people", [
      session,
      { method: "GET", path: "/people", status: 200, body: list },
      {
        method: "POST",
        path: "/people/2/replace-name",
        status: 201,
        body: { ...report, change: 12 },
      },
      { method: "GET", path: "/changes/12", status: 200, body: report },
    ]);
    const replaced = await screen.findByTestId("person-former3");
    expect(replaced.textContent).toContain(
      "disabled for good, its name replaced",
    );
    expect(within(replaced).queryAllByRole("button")).toHaveLength(0);
    expect(screen.getByTestId("person-grace").textContent).not.toContain(
      "Replace the name",
    );
    fireEvent.click(screen.getByRole("button", { name: "Replace the name" }));
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByTestId("replace-name")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Replace the name" }));
    expect(screen.getByTestId("replace-name").textContent).toContain(
      "It cannot be undone",
    );
    const label = screen.getByRole("textbox", { name: "Label" });
    expect((label as HTMLInputElement).value).toBe("former engineer 2");
    fireEvent.change(label, { target: { value: "former engineer A" } });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview the replacement" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/people/2/replace-name")?.body,
      ).toEqual({ label: "former engineer A" });
    });
    expect(
      await screen.findByText("Register the company's emergency keys"),
    ).toBeDefined();
  });

  test("a new account is previewed as a change", async () => {
    const requests = renderApp("/people", [
      session,
      { method: "GET", path: "/people", status: 200, body: peopleList },
      {
        method: "POST",
        path: "/people",
        status: 201,
        body: { ...report, change: 11 },
      },
      { method: "GET", path: "/changes/11", status: 200, body: report },
    ]);
    fireEvent.change(await screen.findByRole("textbox", { name: "Name" }), {
      target: { value: "Bob Example" },
    });
    fireEvent.change(screen.getByRole("textbox", { name: /User name/ }), {
      target: { value: "bob" },
    });
    fireEvent.change(screen.getByRole("combobox", { name: "Role" }), {
      target: { value: "admin" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => {
      expect(
        requests.find((r) => r.method === "POST" && r.path === "/api/v1/people")
          ?.body,
      ).toEqual({
        name: "Bob Example",
        username: "bob",
        role: "admin",
      });
    });
    expect(
      await screen.findByText("Register the company's emergency keys"),
    ).toBeDefined();
  });
});

describe("setting up an account", () => {
  test("a password, then a code from the app, sets the account up, and a wrong code stays on the page", async () => {
    window.location.hash = "#abcdefgh";
    const requests = renderApp("/setup", [
      {
        method: "POST",
        path: "/setup/start",
        status: 200,
        body: {
          username: "ada",
          uri: "otpauth://totp/Lanvoy:ada?secret=AAAA",
          text: "AAAA BBBB",
        },
      },
      {
        method: "POST",
        path: "/setup/finish",
        status: 401,
        body: { message: "the code from the app is wrong" },
      },
    ]);
    fireEvent.change(await screen.findByLabelText("Password"), {
      target: { value: "a long enough password" },
    });
    fireEvent.change(screen.getByLabelText("The password again"), {
      target: { value: "a long enough passworD" },
    });
    expect((await screen.findByRole("alert")).textContent).toBe(
      "The two passwords differ.",
    );
    fireEvent.change(screen.getByLabelText("The password again"), {
      target: { value: "a long enough password" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(
      (await screen.findByTestId("authenticator-secret")).textContent,
    ).toBe("AAAA BBBB");
    expect(
      requests.find((r) => r.path === "/api/v1/setup/start")?.body,
    ).toEqual({
      code: "abcdefgh",
      password: "a long enough password",
    });
    fireEvent.change(screen.getByLabelText("Code from the app"), {
      target: { value: "123456" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Finish" }));
    expect((await screen.findByRole("alert")).textContent).toContain(
      "the code from the app is wrong",
    );
    expect(
      screen.getByRole("heading", { name: "Set up your account" }),
    ).toBeDefined();
    window.location.hash = "";
  });
});

describe("scopes", () => {
  test("a scope is given through a previewed change", async () => {
    const requests = renderApp("/people", [
      session,
      { method: "GET", path: "/people", status: 200, body: peopleList },
      {
        method: "GET",
        path: "/machines",
        status: 200,
        body: [{ id: 3, hostName: "lab-1" }],
      },
      {
        method: "POST",
        path: "/people/2/scopes",
        status: 201,
        body: { ...report, change: 12 },
      },
      { method: "GET", path: "/changes/12", status: 200, body: report },
    ]);
    await screen.findByTestId("person-ada");
    fireEvent.change(screen.getByRole("combobox", { name: "Person" }), {
      target: { value: "2" },
    });
    fireEvent.change(screen.getByRole("combobox", { name: "On" }), {
      target: { value: "machine:3" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview giving the scope" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/people/2/scopes")?.body,
      ).toEqual({ machine: 3, level: "whole" });
    });
  });

  test("a cluster's guests scope is given, and a cluster's scope removed", async () => {
    const requests = renderApp("/people", [
      session,
      {
        method: "GET",
        path: "/people",
        status: 200,
        body: peopleList.map((p) =>
          p.person === 2
            ? {
                ...p,
                scopes: [{ cluster: 4, clusterName: "office", level: "whole" }],
              }
            : p,
        ),
      },
      { method: "GET", path: "/machines", status: 200, body: [] },
      {
        method: "GET",
        path: "/clusters",
        status: 200,
        body: [{ id: 4, name: "office" }],
      },
      {
        method: "POST",
        path: "/people/2/scopes",
        status: 201,
        body: { ...report, change: 12 },
      },
      { method: "GET", path: "/changes/12", status: 200, body: report },
    ]);
    expect((await screen.findByTestId("scopes-ada")).textContent).toContain(
      "the cluster office, whole",
    );
    fireEvent.change(screen.getByRole("combobox", { name: "Person" }), {
      target: { value: "2" },
    });
    fireEvent.change(screen.getByRole("combobox", { name: "On" }), {
      target: { value: "cluster:4" },
    });
    fireEvent.change(screen.getByRole("combobox", { name: "Level" }), {
      target: { value: "guests" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview giving the scope" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/people/2/scopes")?.body,
      ).toEqual({ cluster: 4, level: "guests" });
    });
  });

  test("a Kubernetes cluster's scope is given and removed through its own path", async () => {
    const requests = renderApp("/people", [
      session,
      {
        method: "GET",
        path: "/people",
        status: 200,
        body: peopleList.map((p) =>
          p.person === 2
            ? {
                ...p,
                scopes: [
                  { kubernetes: 6, kubernetesName: "lab", level: "workloads" },
                ],
              }
            : p,
        ),
      },
      { method: "GET", path: "/machines", status: 200, body: [] },
      { method: "GET", path: "/clusters", status: 200, body: [] },
      {
        method: "GET",
        path: "/kubernetes-clusters",
        status: 200,
        body: [
          {
            id: 6,
            name: "lab",
            server: "https://192.168.150.11:6443",
            version: "",
            nodes: 0,
            readyNodes: 0,
            workloads: 0,
            reachable: true,
          },
        ],
      },
      {
        method: "POST",
        path: "/people/2/scopes",
        status: 201,
        body: { ...report, change: 14 },
      },
      {
        method: "POST",
        path: "/people/2/kubernetes-scopes/6/remove",
        status: 201,
        body: { ...report, change: 15 },
      },
      { method: "GET", path: "/changes/14", status: 200, body: report },
      { method: "GET", path: "/changes/15", status: 200, body: report },
    ]);
    expect((await screen.findByTestId("scopes-ada")).textContent).toContain(
      "the Kubernetes cluster lab, workloads",
    );
    fireEvent.change(screen.getByRole("combobox", { name: "Person" }), {
      target: { value: "2" },
    });
    fireEvent.change(await screen.findByRole("combobox", { name: "On" }), {
      target: { value: "kubernetes:6" },
    });
    fireEvent.change(screen.getByRole("combobox", { name: "Level" }), {
      target: { value: "whole" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview giving the scope" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/people/2/scopes")?.body,
      ).toEqual({ kubernetes: 6, level: "whole" });
    });
  });

  test("a Kubernetes cluster's scope is removed through its own path", async () => {
    const requests = renderApp("/people", [
      session,
      {
        method: "GET",
        path: "/people",
        status: 200,
        body: peopleList.map((p) =>
          p.person === 2
            ? {
                ...p,
                scopes: [
                  { kubernetes: 6, kubernetesName: "lab", level: "workloads" },
                ],
              }
            : p,
        ),
      },
      { method: "GET", path: "/machines", status: 200, body: [] },
      { method: "GET", path: "/clusters", status: 200, body: [] },
      { method: "GET", path: "/kubernetes-clusters", status: 200, body: [] },
      {
        method: "POST",
        path: "/people/2/kubernetes-scopes/6/remove",
        status: 201,
        body: { ...report, change: 15 },
      },
      { method: "GET", path: "/changes/15", status: 200, body: report },
    ]);
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Remove the scope of Ada Example on the Kubernetes cluster lab",
      }),
    );
    await waitFor(() => {
      expect(requests.map((r) => r.path)).toContain(
        "/api/v1/people/2/kubernetes-scopes/6/remove",
      );
    });
  });

  test("a cluster's scope is removed through its own path", async () => {
    const requests = renderApp("/people", [
      session,
      {
        method: "GET",
        path: "/people",
        status: 200,
        body: peopleList.map((p) =>
          p.person === 2
            ? {
                ...p,
                scopes: [{ cluster: 4, clusterName: "office", level: "whole" }],
              }
            : p,
        ),
      },
      { method: "GET", path: "/machines", status: 200, body: [] },
      { method: "GET", path: "/clusters", status: 200, body: [] },
      {
        method: "POST",
        path: "/people/2/cluster-scopes/4/remove",
        status: 201,
        body: { ...report, change: 13 },
      },
      { method: "GET", path: "/changes/13", status: 200, body: report },
    ]);
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Remove the scope of Ada Example on the cluster office",
      }),
    );
    await waitFor(() => {
      expect(requests.map((r) => r.path)).toContain(
        "/api/v1/people/2/cluster-scopes/4/remove",
      );
    });
  });

  test("a machine is marked as needing approval for every change", async () => {
    const requests = renderApp("/machines/3", [
      session,
      {
        method: "GET",
        path: "/machines/3",
        status: 200,
        body: {
          id: 3,
          systemUuid: "8d81009b-2d94-4d01-bfd9-f92ebd3808c6",
          serialNumber: "",
          osReached: true,
          address: "192.168.150.11",
          state: "adopted",
          connectedAt: "2026-11-26T10:00:00Z",
          readAt: "2026-11-26T10:05:00Z",
          hostName: "lab-1",
          distribution: "debian",
          version: "13",
          kernel: "6.12.118",
          startedAt: "2026-11-26T09:00:00Z",
          timeZone: "Etc/UTC",
          products: [],
          approvalForEveryChange: false,
          localUsers: [
            {
              name: "ada",
              comment: "Ada Example (Lanvoy)",
              lanvoy: true,
              expired: false,
              keys: ["SHA256:ada"],
              local: false,
            },
            {
              name: "debian",
              comment: "",
              lanvoy: false,
              expired: false,
              keys: [],
              local: false,
            },
            {
              name: "svc",
              comment: "Nightly backups (Lanvoy)",
              lanvoy: true,
              expired: false,
              keys: ["SHA256:svc"],
              local: true,
            },
          ],
          reachable: true,
          missedReads: 0,
          readError: "",
          settings: {
            timeDaemon: "timesyncd",
            timeServers: ["192.168.150.1"],
            lanvoyTimeServers: ["192.168.150.1"],
            console: "on from the next restart, by Lanvoy",
            consoleOn: true,
            consoleByLanvoy: true,
            consoleBoot: "grub",
            resolvers: ["192.168.150.1", "9.9.9.9"],
            lanvoyResolvers: ["192.168.150.1", "9.9.9.9"],
          },
          packages: {
            chosen: [
              { name: "docker-ce", origin: "other" },
              { name: "htop", origin: "official" },
            ],
            proxmox: ["pve-no-subscription"],
          },
          updates: {
            pending: [
              {
                name: "libssl3t64",
                from: "3.5.1-1",
                to: "3.5.1-1+deb13u1",
                security: true,
                official: true,
              },
              {
                name: "linux-image-6.12.120",
                from: "",
                to: "6.12.120-1",
                security: true,
                official: true,
              },
            ],
            securityCount: 2,
            restartNeeded: true,
            updatesItself: true,
            workedOut: true,
            error: "",
          },
          network: {
            tool: "netplan",
            interfaces: [
              {
                name: "enp1s0",
                kind: "ethernet",
                mac: "52:54:00:4c:41:01",
                up: true,
                carrier: true,
                master: "",
                parent: "",
                vlanId: 0,
                addresses: ["192.168.150.11/24"],
                switch: "",
              },
              {
                name: "enp6s0.42",
                kind: "vlan",
                mac: "52:54:00:4c:42:01",
                up: true,
                carrier: false,
                master: "",
                parent: "enp6s0",
                vlanId: 42,
                addresses: [],
                switch: "sw-1 Gi1/0/12",
              },
            ],
            routes: [
              {
                destination: "default",
                gateway: "192.168.150.1",
                interface: "enp1s0",
                protocol: "dhcp",
              },
            ],
            neighbors: [
              {
                address: "192.168.150.1",
                mac: "52:54:00:78:3d:6e",
                interface: "enp1s0",
                state: "reachable",
              },
            ],
          },
        },
      },
      {
        method: "POST",
        path: "/machines/3/approval",
        status: 201,
        body: { ...report, change: 13 },
      },
      { method: "GET", path: "/changes/13", status: 200, body: report },
    ]);
    expect((await screen.findByTestId("approval")).textContent).toContain(
      "risky changes need approval",
    );
    expect(screen.getByTestId("user-ada").textContent).toContain(
      "Lanvoy, for a person",
    );
    expect(screen.getByTestId("user-debian").textContent).toContain(
      "the machine",
    );
    expect(screen.getByTestId("user-svc").textContent).toContain(
      "Lanvoy, as a local user",
    );
    expect(screen.getByTestId("time-servers").textContent).toBe(
      "192.168.150.1, set by Lanvoy",
    );
    expect(screen.getByTestId("console").textContent).toBe(
      "on from the next restart, by Lanvoy",
    );
    expect(screen.getByTestId("packages").textContent).toBe(
      "docker-ce, from another repositoryhtop",
    );
    expect(screen.getByTestId("proxmox-repositories").textContent).toContain(
      "pve-no-subscription",
    );
    expect(screen.getByTestId("network").textContent).toContain(
      "Set up with netplan.",
    );
    expect(screen.getByTestId("interface-enp1s0").textContent).toBe(
      "enp1s0ethernetup192.168.150.11/24not reported",
    );
    expect(screen.getByTestId("interface-enp6s0.42").textContent).toBe(
      "enp6s0.42vlan 42 on enp6s0up, no linksw-1 Gi1/0/12",
    );
    expect(screen.getByTestId("routes").textContent).toBe(
      "Routes: default via 192.168.150.1 on enp1s0",
    );
    const updates = screen.getByTestId("updates").textContent;
    expect(updates).toContain("2 waiting, 2 of them security updates.");
    expect(updates).toContain("libssl3t64 3.5.1-1 → 3.5.1-1+deb13u1, security");
    expect(updates).toContain("linux-image-6.12.120 new, 6.12.120-1");
    expect(updates).toContain("A restart is needed");
    expect(updates).toContain("unattended-upgrades");
    fireEvent.click(
      screen.getByRole("button", { name: "Make every change need approval" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/machines/3/approval")?.body,
      ).toEqual({ required: true });
    });
  });
});

describe("one's SSH keys", () => {
  test("a key is added with a fresh code, as a previewed change", async () => {
    const requests = renderApp("/profile", [
      session,
      { method: "GET", path: "/profile/keys", status: 200, body: [] },
      {
        method: "POST",
        path: "/profile/keys",
        status: 201,
        body: { ...report, change: 14 },
      },
      { method: "GET", path: "/changes/14", status: 200, body: report },
    ]);
    expect(
      await screen.findByText("Your profile holds no keys."),
    ).toBeDefined();
    fireEvent.change(screen.getByRole("textbox", { name: /Public key/ }), {
      target: { value: "ssh-ed25519 AAAA ada@laptop" },
    });
    fireEvent.change(
      screen.getByRole("textbox", { name: "Code from the authenticator app" }),
      { target: { value: "123456" } },
    );
    fireEvent.click(screen.getByRole("button", { name: "Preview adding it" }));
    await waitFor(() => {
      expect(
        requests.find(
          (r) => r.method === "POST" && r.path === "/api/v1/profile/keys",
        )?.body,
      ).toEqual({ key: "ssh-ed25519 AAAA ada@laptop", code: "123456" });
    });
  });
});

describe("the terminal", () => {
  test("a machine where every change needs approval asks for a grant first", async () => {
    const requests = renderApp("/machines/3/terminal", [
      session,
      {
        method: "GET",
        path: "/machines/3",
        status: 200,
        body: { id: 3, hostName: "lab-1" },
      },
      {
        method: "GET",
        path: "/machines/3/terminal/check",
        status: 200,
        body: {
          state: "needs grant",
          reason:
            "every change on this machine needs approval: ask for a terminal first",
        },
      },
      {
        method: "POST",
        path: "/machines/3/terminal/grant",
        status: 201,
        body: { ...report, change: 15 },
      },
      { method: "GET", path: "/changes/15", status: 200, body: report },
    ]);
    expect((await screen.findByTestId("terminal-state")).textContent).toContain(
      "ask for a terminal first",
    );
    fireEvent.click(screen.getByRole("button", { name: "Ask for a terminal" }));
    await waitFor(() => {
      expect(
        requests.some(
          (r) =>
            r.method === "POST" &&
            r.path === "/api/v1/machines/3/terminal/grant",
        ),
      ).toBe(true);
    });
  });

  test("a terminal that may not open says why", async () => {
    renderApp("/machines/3/terminal", [
      session,
      {
        method: "GET",
        path: "/machines/3",
        status: 200,
        body: { id: 3, hostName: "lab-1" },
      },
      {
        method: "GET",
        path: "/machines/3/terminal/check",
        status: 200,
        body: {
          state: "not allowed",
          reason:
            "no terminal may open there: your scopes do not cover the whole of lab-1 or its guests",
        },
      },
    ]);
    expect((await screen.findByRole("alert")).textContent).toContain(
      "your scopes do not cover",
    );
    expect(screen.queryByTestId("terminal")).toBeNull();
  });
});

describe("a machine's services", () => {
  const lab1 = {
    id: 3,
    systemUuid: "8d81009b-2d94-4d01-bfd9-f92ebd3808c6",
    serialNumber: "",
    osReached: true,
    address: "192.168.150.11",
    state: "adopted",
    connectedAt: "2026-11-26T10:00:00Z",
    readAt: "2026-11-26T10:05:00Z",
    hostName: "lab-1",
    distribution: "debian",
    version: "13",
    kernel: "6.12.57+deb13-amd64",
    startedAt: "2026-11-26T09:00:00Z",
    timeZone: "Etc/UTC",
    products: [],
    approvalForEveryChange: false,
    localUsers: [],
    reachable: true,
    missedReads: 0,
    readError: "",
    services: {
      state: "degraded",
      units: [
        {
          unit: "chrony.service",
          description: "chrony, an NTP client/server",
          state: "failed",
          atBoot: "yes",
          daemon: true,
          restartable: true,
          result: "exit-code",
        },
        {
          unit: "systemd-networkd-wait-online.service",
          description: "Wait for Network to be Configured",
          state: "failed",
          atBoot: "yes",
          daemon: false,
          restartable: true,
          result: "timeout",
        },
        {
          unit: "cloud-init-main.service",
          description: "Cloud-init: Single Process",
          state: "ended",
          atBoot: "yes",
          daemon: true,
          restartable: true,
          result: "success",
        },
        {
          unit: "smartmontools.service",
          description:
            "Self Monitoring and Reporting Technology (SMART) Daemon",
          state: "skipped",
          atBoot: "yes",
          daemon: true,
          restartable: false,
          result: "success",
        },
        {
          unit: "ssh.service",
          description: "OpenBSD Secure Shell server",
          state: "running",
          atBoot: "yes",
          daemon: true,
          restartable: true,
          result: "success",
        },
      ],
    },
  };
  const machine = {
    method: "GET",
    path: "/machines/3",
    status: 200,
    body: lab1,
  };

  test("each shows its state, and a restart where Lanvoy offers one", async () => {
    const requests = renderApp("/machines/3", [
      session,
      machine,
      {
        method: "POST",
        path: "/machines/3/services/chrony.service/restart",
        status: 201,
        body: { ...report, change: 21 },
      },
      { method: "GET", path: "/changes/21", status: 200, body: report },
    ]);
    const rows = within(await screen.findByTestId("services")).getAllByRole(
      "row",
    );
    expect(rows.slice(1).map((r) => r.textContent)).toEqual([
      "chrony.servicechrony, an NTP client/serverfailed (exit-code)yesLogs Restart",
      "systemd-networkd-wait-online.serviceWait for Network to be Configuredfailed (timeout)yesLogs Run again",
      "cloud-init-main.serviceCloud-init: Single Processended on its ownyesLogs Restart",
      "smartmontools.serviceSelf Monitoring and Reporting Technology (SMART) Daemonskipped: its conditions are not metyesLogs ",
      "ssh.serviceOpenBSD Secure Shell serverrunningyesLogs Restart",
    ]);
    fireEvent.click(
      screen.getByRole("button", { name: "Preview restarting chrony.service" }),
    );
    await waitFor(() => {
      expect(
        requests.some(
          (r) =>
            r.method === "POST" &&
            r.path === "/api/v1/machines/3/services/chrony.service/restart",
        ),
      ).toBe(true);
    });
  });

  test("a machine not read yet says so", async () => {
    renderApp("/machines/3", [
      session,
      { ...machine, body: { ...lab1, services: undefined } },
    ]);
    expect(
      (await screen.findByRole("heading", { name: "Services" }))
        .nextElementSibling?.textContent,
    ).toBe("Not read yet.");
  });

  test("logs that may not open say why", async () => {
    renderApp("/machines/3", [
      session,
      machine,
      {
        method: "GET",
        path: "/machines/3/services/ssh.service/logs/check",
        status: 200,
        body: {
          state: "not allowed",
          reason: "no logs may open there: your scopes do not cover lab-1",
        },
      },
    ]);
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Read the logs of ssh.service",
      }),
    );
    expect((await screen.findByTestId("logs-state")).textContent).toBe(
      "no logs may open there: your scopes do not cover lab-1.",
    );
  });

  test("logs show their lines as they come, until closed", async () => {
    const sockets: {
      url: string;
      closed: boolean;
      onopen: (() => void) | null;
      onmessage: ((e: { data: ArrayBuffer }) => void) | null;
      onclose: ((e: { reason: string }) => void) | null;
    }[] = [];
    vi.stubGlobal(
      "WebSocket",
      class {
        url: string;
        closed = false;
        binaryType = "";
        readyState = 0;
        onopen: (() => void) | null = null;
        onmessage: ((e: { data: ArrayBuffer }) => void) | null = null;
        onclose: ((e: { reason: string }) => void) | null = null;
        constructor(url: string) {
          this.url = url;
          sockets.push(this);
        }
        close() {
          this.closed = true;
        }
      },
    );
    renderApp("/machines/3", [
      session,
      machine,
      {
        method: "GET",
        path: "/machines/3/services/ssh.service/logs/check",
        status: 200,
        body: { state: "allowed", reason: "" },
      },
    ]);
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Read the logs of ssh.service",
      }),
    );
    await waitFor(() => {
      expect(
        sockets.some((s) =>
          s.url.endsWith("/api/v1/machines/3/services/ssh.service/logs"),
        ),
      ).toBe(true);
    });
    const socket = sockets.find((s) => s.url.endsWith("/logs"));
    const encoder = new TextEncoder();
    act(() => {
      socket?.onopen?.();
      socket?.onmessage?.({
        data: encoder.encode(
          "sshd started\nAccepted publickey for ada\nDisconn",
        ).buffer,
      });
      socket?.onmessage?.({
        data: encoder.encode("ected from ada\n").buffer,
      });
    });
    expect(screen.getByTestId("logs-state").textContent).toBe(
      "The logs of ssh.service are open.",
    );
    expect(screen.getByTestId("logs").textContent).toBe(
      "sshd started\nAccepted publickey for ada\nDisconnected from ada",
    );
    fireEvent.click(screen.getByRole("button", { name: "Close the logs" }));
    expect(screen.queryByTestId("service-logs")).toBeNull();
    expect(socket?.closed).toBe(true);
  });
});

describe("a machine's containers", () => {
  const container = (over: Record<string, unknown>) => ({
    name: "lone",
    image: "lanvoy-lab/busybox:1",
    imageId: "sha256:75db9ca6fd5a81e488a0bb0257ee99d2",
    state: "running",
    exitCode: 0,
    health: "",
    since: "2026-11-26T09:00:00Z",
    restartCount: 0,
    restartPolicy: "unless-stopped",
    service: "",
    attention: false,
    restartable: true,
    ...over,
  });
  const lab1 = {
    id: 3,
    systemUuid: "8d81009b-2d94-4d01-bfd9-f92ebd3808c6",
    serialNumber: "",
    osReached: true,
    address: "192.168.150.11",
    state: "adopted",
    connectedAt: "2026-11-26T10:00:00Z",
    readAt: "2026-11-26T10:05:00Z",
    hostName: "lab-1",
    distribution: "debian",
    version: "13",
    kernel: "6.12.57+deb13-amd64",
    startedAt: "2026-11-26T09:00:00Z",
    timeZone: "Etc/UTC",
    products: [],
    approvalForEveryChange: false,
    localUsers: [],
    reachable: true,
    missedReads: 0,
    readError: "",
    docker: {
      state: "running",
      version: "26.1.5+dfsg1",
      stacks: [
        {
          project: "shop",
          folder: "/srv/shop",
          state: "running",
          restartable: true,
          containers: [
            container({
              name: "shop-db-1",
              service: "db",
              health: "healthy",
            }),
            container({
              name: "shop-web-1",
              service: "web",
              restartPolicy: "always",
            }),
          ],
        },
      ],
      containers: [
        container({
          name: "crash",
          state: "restarting",
          exitCode: 3,
          restartCount: 8,
          restartPolicy: "always",
          attention: true,
        }),
        container({
          name: "byhand",
          state: "stopped by hand",
          exitCode: 137,
          restartPolicy: "always",
        }),
        container({
          name: "gone",
          state: "dead",
          restartable: false,
          attention: true,
        }),
        container({ name: "lone" }),
      ],
    },
  };
  const machine = {
    method: "GET",
    path: "/machines/3",
    status: 200,
    body: lab1,
  };

  test("stacks show their containers in order, then those alone, each with a restart where Lanvoy offers one", async () => {
    const requests = renderApp("/machines/3", [
      session,
      machine,
      {
        method: "POST",
        path: "/machines/3/stacks/shop/restart",
        status: 201,
        body: { ...report, change: 22 },
      },
      { method: "GET", path: "/changes/22", status: 200, body: report },
    ]);
    const stack = await screen.findByTestId("stack-shop");
    expect(within(stack).getByRole("heading").textContent).toBe(
      "The stack shop, running",
    );
    const cells = (row: HTMLElement) =>
      within(row)
        .getAllByRole("cell")
        .map((c) => c.textContent);
    const inStack = within(stack).getAllByRole("row").slice(1).map(cells);
    expect(inStack.map((c) => [c[0], c[1], c[2], c[4], c[5]])).toEqual([
      [
        "shop-db-1 (db)",
        "lanvoy-lab/busybox:1 75db9ca6fd5a",
        "running, healthy",
        "unless-stopped, 0 restarts",
        "Logs Restart",
      ],
      [
        "shop-web-1 (web)",
        "lanvoy-lab/busybox:1 75db9ca6fd5a",
        "running",
        "always, 0 restarts",
        "Logs Restart",
      ],
    ]);
    const alone = within(screen.getByTestId("containers"))
      .getAllByRole("row")
      .slice(1)
      .map(cells);
    expect(alone.map((c) => [c[0], c[2], c[5]])).toEqual([
      ["crash", "restarting (exit code 3)", "Logs Restart"],
      ["byhand", "stopped by hand", "Logs Restart"],
      ["gone", "dead", "Logs "],
      ["lone", "running", "Logs Restart"],
    ]);
    fireEvent.click(
      screen.getByRole("button", { name: "Preview restarting the stack shop" }),
    );
    await waitFor(() => {
      expect(
        requests.some(
          (r) =>
            r.method === "POST" &&
            r.path === "/api/v1/machines/3/stacks/shop/restart",
        ),
      ).toBe(true);
    });
  });

  test("a restart of a container is previewed", async () => {
    const requests = renderApp("/machines/3", [
      session,
      machine,
      {
        method: "POST",
        path: "/machines/3/containers/crash/restart",
        status: 201,
        body: { ...report, change: 23 },
      },
      { method: "GET", path: "/changes/23", status: 200, body: report },
    ]);
    fireEvent.click(
      await screen.findByRole("button", { name: "Preview restarting crash" }),
    );
    await waitFor(() => {
      expect(
        requests.some(
          (r) =>
            r.method === "POST" &&
            r.path === "/api/v1/machines/3/containers/crash/restart",
        ),
      ).toBe(true);
    });
  });

  test("a stopped daemon says so, and a machine without Docker shows no containers", async () => {
    renderApp("/machines/3", [
      session,
      {
        ...machine,
        body: {
          ...lab1,
          docker: { state: "stopped", version: "", stacks: [], containers: [] },
        },
      },
    ]);
    expect((await screen.findByTestId("docker")).textContent).toBe(
      "Docker is installed, but its daemon does not run, so none of its containers run.",
    );
    cleanup();
    renderApp("/machines/3", [
      session,
      { ...machine, body: { ...lab1, docker: undefined } },
    ]);
    await screen.findByRole("heading", { name: "Services" });
    expect(screen.queryByRole("heading", { name: "Containers" })).toBeNull();
  });

  test("a container's logs open once allowed, on its own path, and stay open as lines come", async () => {
    const sockets: {
      url: string;
      closed: boolean;
      onopen: (() => void) | null;
      onmessage: ((e: { data: ArrayBuffer }) => void) | null;
    }[] = [];
    vi.stubGlobal(
      "WebSocket",
      class {
        url: string;
        closed = false;
        binaryType = "";
        onopen: (() => void) | null = null;
        onmessage: ((e: { data: ArrayBuffer }) => void) | null = null;
        onclose: ((e: { reason: string }) => void) | null = null;
        constructor(url: string) {
          this.url = url;
          sockets.push(this);
        }
        close() {
          this.closed = true;
        }
      },
    );
    renderApp("/machines/3", [
      session,
      machine,
      {
        method: "GET",
        path: "/machines/3/containers/shop-web-1/logs/check",
        status: 200,
        body: { state: "allowed", reason: "" },
      },
    ]);
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Read the logs of shop-web-1",
      }),
    );
    // The page's live events have a socket of their own.
    const readings = () => sockets.filter((r) => r.url.endsWith("/logs"));
    await waitFor(() => {
      expect(readings().length).toBe(1);
    });
    const [reading] = readings();
    if (!reading) {
      throw new Error("no reading opened");
    }
    expect(reading.url).toMatch(
      /\/api\/v1\/machines\/3\/containers\/shop-web-1\/logs$/,
    );
    act(() => {
      reading.onopen?.();
      reading.onmessage?.({
        data: new TextEncoder().encode("GET /cart 200\n").buffer,
      });
    });
    expect(screen.getByTestId("logs").textContent).toBe("GET /cart 200");
    // Lines that come do not open the reading again.
    expect(readings().length).toBe(1);
    expect(reading.closed).toBe(false);
  });
});

describe("Kubernetes clusters", () => {
  const summary = {
    id: 4,
    name: "lab",
    server: "https://192.168.150.11:6443",
    version: "v1.34.2+k3s1",
    nodes: 2,
    readyNodes: 1,
    workloads: 3,
    reachable: true,
    readAt: "2026-11-26T10:05:00Z",
  };
  const node = (over: Record<string, unknown>) => ({
    name: "k3s-server",
    ready: "True",
    unschedulable: false,
    roles: ["control-plane"],
    address: "192.168.150.11",
    kubelet: "v1.34.2+k3s1",
    osImage: "Debian GNU/Linux 13 (trixie)",
    milliCpus: 2000,
    memory: 2 * 2 ** 30,
    pods: 110,
    ...over,
  });
  const cluster = {
    id: 4,
    name: "lab",
    server: "https://192.168.150.11:6443",
    authorityFingerprint: "AB:CD",
    connectedAt: "2026-11-26T10:00:00Z",
    readAt: "2026-11-26T10:05:00Z",
    reachable: true,
    readError: "",
    version: "v1.34.2+k3s1",
    namespaces: ["default", "kube-system", "shop"],
    nodes: [
      node({
        machine: 3,
        machineName: "lab-1",
        physical: 3,
        physicalName: "lab-1",
      }),
      node({
        name: "worker-a",
        roles: [],
        machine: 9,
        machineName: "kube-worker-vm",
        physical: 7,
        physicalName: "lab-pve",
      }),
      node({ name: "k3s-agent", ready: "False", roles: [] }),
    ],
    workloads: [
      {
        kind: "Deployment",
        namespace: "shop",
        name: "web",
        desired: 2,
        ready: 1,
        failed: 0,
        restartable: true,
        pace: "starting up to 1 pod before stopping old ones, so none stops before its replacement is ready",
        pods: [
          {
            name: "web-a",
            node: "k3s-server",
            phase: "Running",
            ready: true,
            restarts: 0,
            containers: ["web", "sidecar"],
            default: "web",
          },
          {
            name: "web-b",
            node: "",
            phase: "Pending",
            ready: false,
            restarts: 3,
            containers: ["web"],
            default: "web",
            waiting: "CrashLoopBackOff",
          },
        ],
      },
      {
        kind: "Job",
        namespace: "shop",
        name: "migrate",
        desired: 1,
        ready: 1,
        failed: 0,
        restartable: false,
        refusal:
          "the job shop/migrate runs once; Lanvoy does not restart a job",
        pace: "",
        pods: [],
      },
    ],
  };

  test("the Clusters page lists them, and connects one from a kubeconfig", async () => {
    const requests = renderApp("/clusters", [
      session,
      { method: "GET", path: "/clusters", status: 200, body: [] },
      {
        method: "GET",
        path: "/kubernetes-clusters",
        status: 200,
        body: [summary],
      },
      {
        method: "POST",
        path: "/kubernetes-clusters/contexts",
        status: 200,
        body: [
          { name: "lab", cluster: "lab", current: true },
          { name: "prod", cluster: "prod", current: false },
        ],
      },
      {
        method: "POST",
        path: "/kubernetes-clusters/connect",
        status: 201,
        body: { ...report, change: 24 },
      },
      { method: "GET", path: "/changes/24", status: 200, body: report },
    ]);
    const rows = within(await screen.findByTestId("kubernetes-clusters"))
      .getAllByRole("row")
      .slice(1);
    expect(rows.map((r) => r.textContent)).toEqual([
      `lab1 of 2 ready3v1.34.2+k3s1${when("2026-11-26T10:05:00Z")}`,
    ]);
    fireEvent.change(screen.getByLabelText("Kubeconfig"), {
      target: { value: "apiVersion: v1" },
    });
    fireEvent.change(await screen.findByRole("combobox", { name: "Context" }), {
      target: { value: "prod" },
    });
    fireEvent.change(screen.getByLabelText(/Name, if not/), {
      target: { value: "production" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Preview connecting" }));
    await waitFor(() => {
      const sent = requests.find(
        (r) =>
          r.method === "POST" &&
          r.path === "/api/v1/kubernetes-clusters/connect",
      );
      expect(sent?.body).toEqual({
        kubeconfig: "apiVersion: v1",
        context: "prod",
        name: "production",
      });
    });
  });

  test("a cluster's page traces its nodes to their machines, and shows its workloads with their pods", async () => {
    renderApp("/kubernetes/4", [
      session,
      {
        method: "GET",
        path: "/kubernetes-clusters/4",
        status: 200,
        body: cluster,
      },
    ]);
    const nodes = within(await screen.findByTestId("kubernetes-nodes"))
      .getAllByRole("row")
      .slice(1);
    expect(nodes.map((r) => r.textContent)).toEqual([
      "k3s-serverreadycontrol-plane2 CPUs, 2.0 GiB, 110 podslab-1",
      "worker-aready2 CPUs, 2.0 GiB, 110 podskube-worker-vm, on lab-pve",
      "k3s-agentnot ready2 CPUs, 2.0 GiB, 110 podsnot traced",
    ]);
    expect(
      within(screen.getByTestId("node-worker-a")).getByRole("link", {
        name: "lab-pve",
      }),
    ).toBeTruthy();
    expect(screen.getByTestId("workload-web").textContent).toBe(
      "web (Deployment)1 of 2web-a on k3s-server, running, ready Logsweb-b on no node yet, crashloopbackoff, 3 restarts LogsRestart",
    );
    expect(screen.getByTestId("workload-migrate").textContent).toBe(
      "migrate (Job)1 of 1the job shop/migrate runs once; Lanvoy does not restart a job",
    );
  });

  test("a machine that is a node links to its cluster", async () => {
    renderApp("/machines/3", [
      session,
      {
        method: "GET",
        path: "/machines/3",
        status: 200,
        body: {
          id: 3,
          systemUuid: "8d81009b-2d94-4d01-bfd9-f92ebd3808c6",
          serialNumber: "",
          osReached: true,
          address: "192.168.150.11",
          state: "adopted",
          connectedAt: "2026-11-26T10:00:00Z",
          hostName: "lab-1",
          distribution: "debian",
          version: "13",
          kernel: "6.12",
          timeZone: "Etc/UTC",
          products: [],
          approvalForEveryChange: false,
          localUsers: [],
          reachable: true,
          missedReads: 0,
          readError: "",
          kubernetesNode: {
            cluster: 4,
            clusterName: "lab",
            node: "k3s-server",
          },
        },
      },
    ]);
    const line = await screen.findByTestId("kubernetes-node");
    expect(line.textContent).toBe(
      "A node of the Kubernetes cluster lab, as k3s-server.",
    );
    expect(
      within(line).getByRole("link", { name: "lab" }).getAttribute("href"),
    ).toBe("/kubernetes/4");
  });

  test("a workload's restart is previewed, and a pod's logs open with its container and run", async () => {
    const sockets: { url: string }[] = [];
    vi.stubGlobal(
      "WebSocket",
      class {
        url: string;
        binaryType = "";
        onopen: (() => void) | null = null;
        onmessage: ((e: { data: ArrayBuffer }) => void) | null = null;
        onclose: ((e: { reason: string }) => void) | null = null;
        constructor(url: string) {
          this.url = url;
          sockets.push(this);
        }
        close() {
          // Nothing to close.
        }
      },
    );
    const requests = renderApp("/kubernetes/4", [
      session,
      {
        method: "GET",
        path: "/kubernetes-clusters/4",
        status: 200,
        body: cluster,
      },
      {
        method: "GET",
        path: "/kubernetes-clusters/4/pods/shop/web-a/logs/check",
        status: 200,
        body: { state: "allowed", reason: "" },
      },
      {
        method: "POST",
        path: "/kubernetes-clusters/4/workloads/shop/Deployment/web/restart",
        status: 201,
        body: { ...report, change: 25 },
      },
      { method: "GET", path: "/changes/25", status: 200, body: report },
    ]);
    fireEvent.click(
      await screen.findByRole("button", { name: "Read the logs of web-a" }),
    );
    await waitFor(() => {
      expect(
        sockets.some((x) =>
          x.url.endsWith(
            "/api/v1/kubernetes-clusters/4/pods/shop/web-a/logs?container=web",
          ),
        ),
      ).toBe(true);
    });
    fireEvent.change(screen.getByRole("combobox", { name: "Container" }), {
      target: { value: "sidecar" },
    });
    await waitFor(() => {
      expect(
        sockets.some((x) => x.url.endsWith("/logs?container=sidecar")),
      ).toBe(true);
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview restarting web" }),
    );
    await waitFor(() => {
      expect(
        requests.some(
          (r) =>
            r.method === "POST" &&
            r.path ===
              "/api/v1/kubernetes-clusters/4/workloads/shop/Deployment/web/restart",
        ),
      ).toBe(true);
    });
  });

  test("a pod that restarted offers the logs of its run before", async () => {
    const sockets: { url: string }[] = [];
    vi.stubGlobal(
      "WebSocket",
      class {
        url: string;
        binaryType = "";
        onopen: (() => void) | null = null;
        onmessage: ((e: { data: ArrayBuffer }) => void) | null = null;
        onclose: ((e: { reason: string }) => void) | null = null;
        constructor(url: string) {
          this.url = url;
          sockets.push(this);
        }
        close() {
          // Nothing to close.
        }
      },
    );
    renderApp("/kubernetes/4", [
      session,
      {
        method: "GET",
        path: "/kubernetes-clusters/4",
        status: 200,
        body: cluster,
      },
      {
        method: "GET",
        path: "/kubernetes-clusters/4/pods/shop/web-b/logs/check",
        status: 200,
        body: { state: "allowed", reason: "" },
      },
    ]);
    fireEvent.click(
      await screen.findByRole("button", { name: "Read the logs of web-b" }),
    );
    expect(screen.queryByRole("combobox", { name: "Container" })).toBeNull();
    fireEvent.click(
      await screen.findByLabelText("Its run before the current one"),
    );
    await waitFor(() => {
      expect(
        sockets.some((x) =>
          x.url.endsWith("/logs?container=web&previous=true"),
        ),
      ).toBe(true);
    });
  });

  test("an unreachable cluster says so, with what it read last", async () => {
    renderApp("/kubernetes/4", [
      session,
      {
        method: "GET",
        path: "/kubernetes-clusters/4",
        status: 200,
        body: {
          ...cluster,
          reachable: false,
          readError: "dial tcp: connection refused",
        },
      },
    ]);
    expect(
      (await screen.findByTestId("kubernetes-summary")).textContent,
    ).toContain(
      "Unreachable since " +
        when("2026-11-26T10:05:00Z") +
        ": dial tcp: connection refused. What shows is what was last read.",
    );
  });
});

describe("the console", () => {
  test("a machine where every change needs approval asks for a console grant first", async () => {
    const requests = renderApp("/machines/5/console", [
      session,
      {
        method: "GET",
        path: "/machines/5",
        status: 200,
        body: { id: 5, hostName: "lab-metal" },
      },
      {
        method: "GET",
        path: "/machines/5/console/check",
        status: 200,
        body: {
          state: "needs grant",
          reason:
            "every change on this machine needs approval: ask for a console first",
        },
      },
      {
        method: "POST",
        path: "/machines/5/console/grant",
        status: 201,
        body: { ...report, change: 16 },
      },
      { method: "GET", path: "/changes/16", status: 200, body: report },
    ]);
    expect(
      await screen.findByRole("heading", { name: "Console of lab-metal" }),
    ).toBeDefined();
    expect(screen.getByTestId("terminal-state").textContent).toContain(
      "ask for a console first",
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Ask for the console" }),
    );
    await waitFor(() => {
      expect(
        requests.some(
          (r) =>
            r.method === "POST" &&
            r.path === "/api/v1/machines/5/console/grant",
        ),
      ).toBe(true);
    });
  });

  test("a console someone holds says who", async () => {
    renderApp("/machines/5/console", [
      session,
      {
        method: "GET",
        path: "/machines/5",
        status: 200,
        body: { id: 5, hostName: "lab-metal" },
      },
      {
        method: "GET",
        path: "/machines/5/console/check",
        status: 200,
        body: {
          state: "not allowed",
          reason:
            "no console may open there: Ada Example has had lab-metal's console open since 10:42 UTC",
        },
      },
    ]);
    expect((await screen.findByRole("alert")).textContent).toContain(
      "Ada Example has had lab-metal's console open since 10:42 UTC",
    );
    expect(screen.queryByTestId("terminal")).toBeNull();
  });
});

describe("local users", () => {
  const svc = {
    name: "svc",
    comment: "Nightly backups",
    machines: [
      {
        machine: 3,
        hostName: "lab-1",
        keys: [{ fingerprint: "SHA256:svc", comment: "backup@vault" }],
        present: true,
      },
      { machine: 4, hostName: "lab-2", keys: [], present: false },
    ],
  };

  test("a local user is created on the machines chosen", async () => {
    const requests = renderApp("/local-users", [
      session,
      { method: "GET", path: "/local-users", status: 200, body: [] },
      {
        method: "GET",
        path: "/machines",
        status: 200,
        body: [
          { id: 3, hostName: "lab-1", state: "adopted" },
          { id: 4, hostName: "lab-2", state: "adopted" },
          { id: 5, hostName: "lab-9", state: "observed" },
        ],
      },
      {
        method: "POST",
        path: "/local-users",
        status: 201,
        body: { ...report, change: 16 },
      },
      { method: "GET", path: "/changes/16", status: 200, body: report },
    ]);
    expect(
      await screen.findByText("Lanvoy has created no local user yet."),
    ).toBeDefined();
    fireEvent.change(screen.getByRole("textbox", { name: "User name" }), {
      target: { value: "svc" },
    });
    fireEvent.change(screen.getByRole("textbox", { name: "What it is for" }), {
      target: { value: "Nightly backups" },
    });
    fireEvent.change(screen.getByRole("textbox", { name: /SSH public keys/ }), {
      target: { value: "ssh-ed25519 AAAA backup@vault\n\n" },
    });
    expect(screen.queryByRole("checkbox", { name: "lab-9" })).toBeNull();
    fireEvent.click(await screen.findByRole("checkbox", { name: "lab-2" }));
    fireEvent.click(screen.getByRole("button", { name: "Preview creating" }));
    await waitFor(() => {
      expect(
        requests.find(
          (r) => r.method === "POST" && r.path === "/api/v1/local-users",
        )?.body,
      ).toEqual({
        name: "svc",
        comment: "Nightly backups",
        keys: ["ssh-ed25519 AAAA backup@vault"],
        machines: [4],
      });
    });
  });

  test("a local user is removed from the machines left ticked", async () => {
    const requests = renderApp("/local-users", [
      session,
      { method: "GET", path: "/local-users", status: 200, body: [svc] },
      { method: "GET", path: "/machines", status: 200, body: [] },
      {
        method: "POST",
        path: "/local-users/svc/remove",
        status: 201,
        body: { ...report, change: 17 },
      },
      { method: "GET", path: "/changes/17", status: 200, body: report },
    ]);
    const user = await screen.findByTestId("local-user-svc");
    expect(user.textContent).toContain("SHA256:svc backup@vault");
    expect(user.textContent).toContain("missing at the last read");
    fireEvent.click(screen.getByRole("checkbox", { name: "lab-2" }));
    fireEvent.click(
      screen.getByRole("button", { name: "Preview removing it and its files" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/local-users/svc/remove")?.body,
      ).toEqual({ machines: [3] });
    });
  });
});

describe("time servers and console", () => {
  const machines = [
    {
      id: 3,
      hostName: "lab-1",
      state: "adopted",
      settings: {
        timeDaemon: "timesyncd",
        timeServers: ["0.debian.pool.ntp.org"],
        lanvoyTimeServers: [],
        console: "on",
        consoleOn: true,
        consoleByLanvoy: false,
        consoleBoot: "grub",
        resolvers: ["192.168.150.1"],
        lanvoyResolvers: [],
      },
    },
    { id: 4, hostName: "lab-2", state: "adopted" },
  ];

  test("time servers are set on the machines chosen", async () => {
    const requests = renderApp("/settings", [
      session,
      { method: "GET", path: "/machines", status: 200, body: machines },
      {
        method: "POST",
        path: "/time-servers",
        status: 201,
        body: { ...report, change: 18 },
      },
      { method: "GET", path: "/changes/18", status: 200, body: report },
    ]);
    expect((await screen.findByTestId("settings-lab-1")).textContent).toContain(
      "0.debian.pool.ntp.org",
    );
    expect(screen.getByTestId("settings-lab-2").textContent).toContain(
      "not read yet",
    );
    fireEvent.click(screen.getByRole("checkbox", { name: "lab-1" }));
    expect(
      screen.getByRole("button", {
        name: "Preview giving back the distribution's time servers",
      }),
    ).toBeDefined();
    fireEvent.change(screen.getByRole("textbox", { name: /Time servers/ }), {
      target: { value: "192.168.150.1\n\nntp.example.org" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview setting the time servers" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/time-servers")?.body,
      ).toEqual({
        servers: ["192.168.150.1", "ntp.example.org"],
        machines: [3],
      });
    });
  });

  test("the console goes to serial on the machines chosen", async () => {
    const requests = renderApp("/settings", [
      session,
      { method: "GET", path: "/machines", status: 200, body: machines },
      {
        method: "POST",
        path: "/console",
        status: 201,
        body: { ...report, change: 19 },
      },
      { method: "GET", path: "/changes/19", status: 200, body: report },
    ]);
    fireEvent.click(await screen.findByRole("checkbox", { name: "lab-2" }));
    fireEvent.click(
      screen.getByRole("button", {
        name: "Preview sending the console to serial",
      }),
    );
    await waitFor(() => {
      expect(requests.find((r) => r.path === "/api/v1/console")?.body).toEqual({
        on: true,
        machines: [4],
      });
    });
  });

  test("the machines chosen take their subnet's DNS servers, or their own back", async () => {
    const requests = renderApp("/settings", [
      session,
      { method: "GET", path: "/machines", status: 200, body: machines },
      {
        method: "POST",
        path: "/resolvers",
        status: 201,
        body: { ...report, change: 23 },
      },
      { method: "GET", path: "/changes/23", status: 200, body: report },
    ]);
    expect((await screen.findByTestId("resolvers-lab-1")).textContent).toBe(
      "192.168.150.1",
    );
    fireEvent.click(screen.getByRole("checkbox", { name: "lab-1" }));
    fireEvent.click(
      screen.getByRole("button", {
        name: "Preview giving them their subnet's DNS servers",
      }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/resolvers")?.body,
      ).toEqual({ on: true, machines: [3] });
    });
  });
});

describe("packages", () => {
  test("packages are installed on the machines chosen", async () => {
    const requests = renderApp("/packages", [
      session,
      {
        method: "GET",
        path: "/machines",
        status: 200,
        body: [
          { id: 3, hostName: "lab-1", state: "adopted" },
          { id: 9, hostName: "lab-9", state: "observed" },
        ],
      },
      {
        method: "POST",
        path: "/packages/install",
        status: 201,
        body: { ...report, change: 20 },
      },
      { method: "GET", path: "/changes/20", status: 200, body: report },
    ]);
    fireEvent.click(await screen.findByRole("checkbox", { name: "lab-1" }));
    expect(screen.queryByRole("checkbox", { name: "lab-9" })).toBeNull();
    fireEvent.change(screen.getByRole("textbox", { name: /Package names/ }), {
      target: { value: " htop  tree " },
    });
    fireEvent.click(screen.getByRole("button", { name: "Preview installing" }));
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/packages/install")?.body,
      ).toEqual({ packages: ["htop", "tree"], machines: [3] });
    });
  });
});

describe("machine updates", () => {
  test("security updates are applied, with a restart, on the machines chosen", async () => {
    const requests = renderApp("/machine-updates", [
      session,
      {
        method: "GET",
        path: "/machines",
        status: 200,
        body: [
          {
            id: 3,
            hostName: "lab-1",
            state: "adopted",
            updates: {
              pending: [],
              securityCount: 0,
              restartNeeded: false,
              updatesItself: true,
              workedOut: false,
              error: "lab-1 cannot fetch its package lists",
            },
          },
        ],
      },
      {
        method: "POST",
        path: "/machine-updates",
        status: 201,
        body: { ...report, change: 21 },
      },
      { method: "GET", path: "/changes/21", status: 200, body: report },
    ]);
    expect((await screen.findByTestId("updates-lab-1")).textContent).toContain(
      "cannot fetch its package lists",
    );
    fireEvent.click(screen.getByRole("checkbox", { name: "lab-1" }));
    fireEvent.click(
      screen.getByRole("checkbox", { name: /Restart each machine/ }),
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Preview the updates" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/machine-updates")?.body,
      ).toEqual({ machines: [3], securityOnly: true, restart: true });
    });
  });
});

describe("the address plan", () => {
  const plan = {
    vlans: [{ id: 1, vlanId: 150, name: "Lab" }],
    subnets: [
      {
        id: 4,
        network: "192.168.150.0/24",
        vlan: { id: 1, vlanId: 150, name: "Lab" },
        gateway: "192.168.150.1",
        dnsServers: ["192.168.150.1"],
        purpose: "The lab",
        reserved: [
          {
            id: 7,
            first: "192.168.150.100",
            last: "192.168.150.199",
            purpose: "DHCP",
          },
        ],
        assignments: [
          {
            id: 9,
            address: "192.168.150.11",
            machine: 3,
            hostName: "lab-1",
            interface: "eth0",
            device: "",
            note: "",
          },
        ],
        nextFree: "192.168.150.2",
        scanning: false,
        unknown: [],
      },
    ],
    suggestions: [],
  };

  test("an address goes to a device, the next free one by default", async () => {
    const requests = renderApp("/plan", [
      session,
      { method: "GET", path: "/plan", status: 200, body: plan },
      {
        method: "GET",
        path: "/machines",
        status: 200,
        body: [{ id: 3, hostName: "lab-1" }],
      },
      {
        method: "POST",
        path: "/plan/assignments",
        status: 201,
        body: { id: 10 },
      },
      {
        method: "DELETE",
        path: "/plan/subnets/4",
        status: 409,
        body: {
          message:
            "it is in use: 192.168.150.0/24 holds 1 assignments; move them first",
        },
      },
    ]);
    const subnet = await screen.findByTestId("subnet-192.168.150.0/24");
    expect(subnet.textContent).toContain(
      "VLAN 150; gateway 192.168.150.1; DNS 192.168.150.1; The lab",
    );
    expect(subnet.textContent).toContain("192.168.150.11: lab-1 eth0");
    expect(screen.getByTestId("next-free").textContent).toBe(
      "Next free address: 192.168.150.2",
    );
    fireEvent.change(screen.getByRole("textbox", { name: "Device" }), {
      target: { value: "Office printer" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Assign the address" }));
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/plan/assignments")?.body,
      ).toEqual({
        address: "192.168.150.2",
        machine: 0,
        interface: "",
        device: "Office printer",
        note: "",
      });
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Remove 192.168.150.0/24" }),
    );
    expect((await screen.findByRole("alert")).textContent).toContain(
      "move them first",
    );
  });

  test("a machine's page lists the addresses the plan assigns it", async () => {
    renderApp("/machines/3", [
      session,
      {
        method: "GET",
        path: "/machines/3",
        status: 200,
        body: {
          id: 3,
          hostName: "lab-1",
          state: "adopted",
          osReached: true,
          products: [],
          localUsers: [],
        },
      },
      { method: "GET", path: "/plan", status: 200, body: plan },
      { method: "GET", path: "/history", status: 200, body: [] },
    ]);
    expect((await screen.findByTestId("assignments")).textContent).toBe(
      "192.168.150.11 on eth0",
    );
  });
});

describe("unknown addresses", () => {
  test("a suggested subnet, an unknown address and the admin's switch", async () => {
    const requests = renderApp("/plan", [
      session,
      {
        method: "GET",
        path: "/plan",
        status: 200,
        body: {
          vlans: [],
          subnets: [
            {
              id: 4,
              network: "192.168.150.0/24",
              gateway: "192.168.150.1",
              dnsServers: [],
              purpose: "",
              reserved: [],
              assignments: [],
              nextFree: "192.168.150.2",
              scanning: false,
              unknown: [
                {
                  address: "192.168.150.12",
                  mac: "52:54:00:4c:41:02",
                  seenBy: "lab-1",
                  lastSeen: "2026-11-27T10:00:00Z",
                  conflict: "",
                },
              ],
            },
          ],
          suggestions: [
            { network: "10.99.0.0/24", on: ["lab-1 enp6s0"], gateway: "" },
          ],
        },
      },
      { method: "GET", path: "/machines", status: 200, body: [] },
      { method: "PUT", path: "/plan/subnets/4/scanning", status: 204 },
      { method: "POST", path: "/plan/suggestions/dismiss", status: 204 },
    ]);
    expect((await screen.findByTestId("unknown")).textContent).toContain(
      "192.168.150.12 from 52:54:00:4c:41:02, seen by lab-1",
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Assign 192.168.150.12" }),
    );
    expect(
      screen.getByRole<HTMLInputElement>("textbox", { name: "Address" }).value,
    ).toBe("192.168.150.12");
    expect(screen.getByTestId("suggestion-10.99.0.0/24").textContent).toContain(
      "10.99.0.0/24, on lab-1 enp6s0",
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Dismiss 10.99.0.0/24" }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Switch scanning on" }));
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/plan/suggestions/dismiss")
          ?.body,
      ).toEqual({
        network: "10.99.0.0/24",
      });
      expect(
        requests.find((r) => r.path === "/api/v1/plan/subnets/4/scanning")
          ?.body,
      ).toEqual({
        on: true,
      });
    });
  });
});

describe("machine networks", () => {
  const card = (name: string, extra: object = {}) => ({
    name,
    kind: "ethernet",
    mac: "52:54:00:4c:41:01",
    up: true,
    carrier: true,
    master: "",
    parent: "",
    vlanId: 0,
    addresses: [],
    switch: "",
    ...extra,
  });
  const machine = {
    id: 3,
    systemUuid: "8d81009b-2d94-4d01-bfd9-f92ebd3808c6",
    serialNumber: "",
    osReached: true,
    address: "192.168.150.11",
    state: "adopted",
    connectedAt: "2026-11-26T10:00:00Z",
    readAt: "2026-11-26T10:05:00Z",
    hostName: "lab-1",
    distribution: "debian",
    version: "13",
    kernel: "6.12.118",
    startedAt: "2026-11-26T09:00:00Z",
    timeZone: "Etc/UTC",
    products: [],
    approvalForEveryChange: false,
    localUsers: [],
    reachable: true,
    missedReads: 0,
    readError: "",
    network: {
      tool: "netplan",
      interfaces: [
        card("enp1s0", { addresses: ["192.168.150.11/24"] }),
        card("enp6s0", { master: "bond0" }),
        card("enp7s0", { master: "bond0" }),
        card("enp8s0"),
        card("bond0", { kind: "bond", master: "br0" }),
        card("br0", { kind: "bridge" }),
        card("br0.20", {
          kind: "vlan",
          parent: "br0",
          vlanId: 20,
          addresses: ["10.20.0.5/24"],
        }),
      ],
      routes: [],
      neighbors: [],
      lanvoy: [
        {
          kind: "bond",
          name: "bond0",
          cards: ["enp6s0", "enp7s0"],
          mode: "active-backup",
          port: "",
          parent: "",
          vlan: 0,
          address: "",
          movedFrom: "",
        },
        {
          kind: "bridge",
          name: "br0",
          cards: [],
          mode: "",
          port: "bond0",
          parent: "",
          vlan: 0,
          address: "",
          movedFrom: "",
        },
        {
          kind: "vlan",
          name: "br0.20",
          cards: [],
          mode: "",
          port: "",
          parent: "br0",
          vlan: 20,
          address: "10.20.0.5/24",
          movedFrom: "",
        },
      ],
    },
  };
  const subnet = (id: number, network: string, vlan?: object) => ({
    id,
    network,
    vlan,
    gateway: "",
    dnsServers: [],
    purpose: "",
    reserved: [],
    assignments: [],
    nextFree: "",
    scanning: false,
    unknown: [],
  });
  const plan = {
    vlans: [{ id: 1, vlanId: 20, name: "lab data" }],
    subnets: [
      subnet(7, "10.20.0.0/24", { id: 1, vlanId: 20, name: "lab data" }),
      subnet(8, "192.168.150.0/24"),
    ],
    suggestions: [],
  };

  test("an interface Lanvoy set up goes with those built on it", async () => {
    const requests = renderApp("/machines/3", [
      session,
      { method: "GET", path: "/machines/3", status: 200, body: machine },
      { method: "GET", path: "/plan", status: 200, body: plan },
      {
        method: "POST",
        path: "/machines/3/network/remove",
        status: 201,
        body: { ...report, change: 21 },
      },
      { method: "GET", path: "/changes/21", status: 200, body: report },
    ]);
    expect(
      (await screen.findByTestId("lanvoy-interfaces")).textContent,
    ).toContain("br0.20: VLAN 20 on br0, 10.20.0.5/24");
    fireEvent.click(screen.getByRole("button", { name: "Remove bond0" }));
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/machines/3/network/remove")
          ?.body,
      ).toEqual({ names: ["br0.20", "br0", "bond0"] });
    });
  });

  test("a bond and a VLAN interface on it are previewed together", async () => {
    const requests = renderApp("/machines/3", [
      session,
      { method: "GET", path: "/machines/3", status: 200, body: machine },
      { method: "GET", path: "/plan", status: 200, body: plan },
      {
        method: "POST",
        path: "/machines/3/network",
        status: 201,
        body: { ...report, change: 22 },
      },
      { method: "GET", path: "/changes/22", status: 200, body: report },
    ]);
    fireEvent.click(await screen.findByRole("button", { name: "Add a bond" }));
    expect(
      screen.getByRole<HTMLInputElement>("textbox", {
        name: "Name of interface 1",
      }).value,
    ).toBe("bond1");
    fireEvent.click(
      screen.getByRole("checkbox", { name: "Card enp8s0 in interface 1" }),
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Add a VLAN interface" }),
    );
    fireEvent.change(
      screen.getByRole("combobox", { name: "Parent of interface 2" }),
      { target: { value: "bond1" } },
    );
    fireEvent.change(
      screen.getByRole("spinbutton", { name: "VLAN of interface 2" }),
      { target: { value: "20" } },
    );
    expect(
      screen.getByRole<HTMLInputElement>("textbox", {
        name: "Name of interface 2",
      }).value,
    ).toBe("bond1.20");
    const address = screen.getByRole("combobox", {
      name: "Address of interface 2",
    });
    expect(address.textContent).toBe("nonethe next free one of 10.20.0.0/24");
    fireEvent.change(address, { target: { value: "7" } });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview setting them up" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/machines/3/network")?.body,
      ).toEqual({
        interfaces: [
          {
            kind: "bond",
            name: "bond1",
            cards: ["enp8s0"],
            mode: "active-backup",
          },
          {
            kind: "vlan",
            name: "bond1.20",
            parent: "bond1",
            vlan: 20,
            subnet: 7,
          },
        ],
      });
    });
  });

  test("a machine NetworkManager sets up is offered no network changes", async () => {
    renderApp("/machines/3", [
      session,
      {
        method: "GET",
        path: "/machines/3",
        status: 200,
        body: {
          ...machine,
          network: { ...machine.network, tool: "NetworkManager", lanvoy: [] },
        },
      },
      { method: "GET", path: "/plan", status: 200, body: plan },
    ]);
    expect(
      (await screen.findByTestId("network-changes")).textContent,
    ).toContain(
      "Lanvoy changes networks set up with netplan or ifupdown2; this machine uses NetworkManager.",
    );
    expect(screen.queryByRole("button", { name: "Add a bond" })).toBeNull();
  });

  test("its DNS servers show how they stand to its subnet's", async () => {
    renderApp("/machines/3", [
      session,
      {
        method: "GET",
        path: "/machines/3",
        status: 200,
        body: {
          ...machine,
          settings: {
            timeDaemon: "timesyncd",
            timeServers: [],
            lanvoyTimeServers: [],
            console: "off",
            consoleOn: false,
            consoleByLanvoy: false,
            consoleBoot: "grub",
            resolvers: ["192.168.150.1", "9.9.9.9"],
            lanvoyResolvers: ["192.168.150.1", "9.9.9.9"],
          },
        },
      },
      {
        method: "GET",
        path: "/plan",
        status: 200,
        body: {
          ...plan,
          subnets: [
            {
              ...subnet(8, "192.168.150.0/24"),
              dnsServers: ["192.168.150.1"],
              domain: "lab",
            },
          ],
        },
      },
    ]);
    expect((await screen.findByTestId("resolvers")).textContent).toBe(
      "192.168.150.1, 9.9.9.9, set by Lanvoy; the plan gives 192.168.150.0/24 192.168.150.1",
    );
  });
});

describe("DNS domains", () => {
  test("a subnet's DNS domain is entered and shown", async () => {
    const requests = renderApp("/plan", [
      session,
      {
        method: "GET",
        path: "/plan",
        status: 200,
        body: {
          vlans: [],
          subnets: [
            {
              id: 4,
              network: "192.168.150.0/24",
              gateway: "192.168.150.1",
              dnsServers: ["192.168.150.1"],
              domain: "lab",
              purpose: "",
              reserved: [],
              assignments: [],
              nextFree: "192.168.150.2",
              scanning: false,
              unknown: [],
            },
          ],
          suggestions: [],
        },
      },
      { method: "GET", path: "/machines", status: 200, body: [] },
      { method: "POST", path: "/plan/subnets", status: 201, body: { id: 5 } },
    ]);
    expect(
      (await screen.findByTestId("subnet-192.168.150.0/24")).textContent,
    ).toContain("gateway 192.168.150.1; DNS 192.168.150.1; domain lab");
    fireEvent.change(screen.getByRole("textbox", { name: "Range" }), {
      target: { value: "10.20.0.0/24" },
    });
    // The subnet's edit form has the field too; only the new subnet's is sent.
    for (const field of screen.getAllByRole("textbox", {
      name: "DNS domain",
    })) {
      fireEvent.change(field, { target: { value: "data.lab" } });
    }
    fireEvent.click(screen.getByRole("button", { name: "Add the subnet" }));
    await waitFor(() => {
      expect(
        requests.find(
          (r) => r.path === "/api/v1/plan/subnets" && r.method === "POST",
        )?.body,
      ).toMatchObject({ network: "10.20.0.0/24", domain: "data.lab" });
    });
  });
});

describe("the catalog", () => {
  const release = (id: string, name: string, extra: object = {}) => ({
    id,
    name,
    until: "2028-08-09",
    offered: true,
    state: "not downloaded",
    file: "",
    size: 0,
    reason: "",
    ...extra,
  });
  const catalog = {
    proxy: "",
    releases: [
      release("debian-13", "Debian 13", {
        state: "checked",
        file: "debian-13.8.0-amd64-netinst.iso",
        size: 786432000,
        checkedAt: "2026-11-28T10:00:00Z",
        cloud: {
          id: "debian-13-cloud",
          state: "checked",
          file: "debian-13-genericcloud-amd64.qcow2",
          size: 346030080,
          reason: "",
        },
        template: {
          id: "debian-13-template",
          state: "not downloaded",
          file: "",
          size: 0,
          reason: "",
        },
      }),
      release("ubuntu-22.04", "Ubuntu 22.04 LTS", {
        until: "2027-06-01",
        state: "refused",
        reason: "its checksum is 00, and SHA256SUMS signs 11",
      }),
      release("proxmox-ve-9", "Proxmox VE 9"),
    ],
  };

  test("each version shows its support and its image, and one downloads on request", async () => {
    const requests = renderApp("/catalog", [
      session,
      { method: "GET", path: "/catalog", status: 200, body: catalog },
      {
        method: "POST",
        path: "/catalog/proxmox-ve-9/download",
        status: 202,
      },
      {
        method: "POST",
        path: "/catalog/debian-13-template/download",
        status: 202,
      },
    ]);
    expect((await screen.findByTestId("release-debian-13")).textContent).toBe(
      "Debian 132028-08-09checked: debian-13.8.0-amd64-netinst.iso, 750 MiBDownload Debian 13 now",
    );
    expect(screen.getByTestId("image-debian-13-cloud").textContent).toBe(
      "Debian 13 cloud imagechecked: debian-13-genericcloud-amd64.qcow2, 330 MiBDownload the Debian 13 cloud image now",
    );
    expect(screen.queryByTestId("image-ubuntu-22.04-template")).toBeNull();
    fireEvent.click(
      screen.getByRole("button", {
        name: "Download the Debian 13 template now",
      }),
    );
    await waitFor(() => {
      expect(
        requests.some(
          (r) => r.path === "/api/v1/catalog/debian-13-template/download",
        ),
      ).toBe(true);
    });
    expect(screen.getByTestId("release-ubuntu-22.04").textContent).toContain(
      "refused: its checksum is 00, and SHA256SUMS signs 11",
    );
    expect(screen.getByTestId("proxy").textContent).toBe(
      "Lanvoy downloads directly from the publishers.",
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Download Proxmox VE 9 now" }),
    );
    await waitFor(() => {
      expect(
        requests.some(
          (r) => r.path === "/api/v1/catalog/proxmox-ve-9/download",
        ),
      ).toBe(true);
    });
  });

  test("a download shows how far it has come, and what waits behind it", async () => {
    const downloading = {
      ...catalog,
      releases: [
        release("debian-13", "Debian 13", {
          state: "downloading",
          received: 432013312,
          total: 1717986918,
          cloud: {
            id: "debian-13-cloud",
            state: "waiting",
            file: "",
            size: 0,
            reason: "",
          },
          template: {
            id: "debian-13-template",
            state: "checking",
            file: "",
            size: 0,
            reason: "",
          },
        }),
        release("proxmox-ve-9", "Proxmox VE 9", {
          state: "downloading",
          received: 104857600,
        }),
      ],
    };
    renderApp("/catalog", [
      session,
      { method: "GET", path: "/catalog", status: 200, body: downloading },
    ]);
    const debian = await screen.findByTestId("release-debian-13");
    expect(debian.textContent).toBe(
      "Debian 132028-08-09downloading: 412 MiB of 1.6 GiB, 25%",
    );
    const bar = within(debian).getByRole("progressbar", { name: "Downloaded" });
    expect(bar.getAttribute("value")).toBe("432013312");
    expect(bar.getAttribute("max")).toBe("1717986918");
    expect(screen.getByTestId("image-debian-13-cloud").textContent).toBe(
      "Debian 13 cloud imagewaiting for another download to end",
    );
    expect(screen.getByTestId("image-debian-13-template").textContent).toBe(
      "Debian 13 templatechecking",
    );
    // Its publisher has not said how large it is.
    expect(screen.getByTestId("release-proxmox-ve-9").textContent).toBe(
      "Proxmox VE 92028-08-09downloading: 100 MiB so far",
    );
    expect(screen.queryByRole("button", { name: /^Download / })).toBeNull();
  });

  test("an admin previews the company's proxy", async () => {
    const requests = renderApp("/catalog", [
      session,
      { method: "GET", path: "/catalog", status: 200, body: catalog },
      {
        method: "POST",
        path: "/catalog/proxy",
        status: 201,
        body: { ...report, change: 24 },
      },
      { method: "GET", path: "/changes/24", status: 200, body: report },
    ]);
    fireEvent.change(
      await screen.findByRole("textbox", {
        name: "The company's HTTPS proxy, empty for none",
      }),
      { target: { value: "http://proxy.example.com:3128" } },
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Preview setting the proxy" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/catalog/proxy")?.body,
      ).toEqual({ proxy: "http://proxy.example.com:3128" });
    });
  });
});

describe("the inventory", () => {
  const places = [
    {
      id: 1,
      parent: 0,
      name: "Bucharest",
      rack: false,
      height: 0,
      path: "Bucharest",
    },
    {
      id: 2,
      parent: 1,
      name: "Room 2",
      rack: false,
      height: 0,
      path: "Bucharest / Room 2",
    },
    {
      id: 3,
      parent: 2,
      name: "Rack A3",
      rack: true,
      height: 42,
      path: "Bucharest / Room 2 / Rack A3",
    },
  ];
  const coreSwitch = {
    id: 5,
    tag: "IT-0042",
    name: "Core switch",
    kind: "switch",
    maker: "Example",
    model: "X-48",
    serialNumber: "FOC1234X0AB",
    state: "in use",
    place: 3,
    placePath: "Bucharest / Room 2 / Rack A3",
    rackUnit: 40,
    rackUnits: 2,
    owner: "",
    supplier: "Example Supply",
    purchasedOn: "2024-02-01",
    price: "1299.50",
    currency: "EUR",
    orderReference: "",
    warrantyEnds: "2027-01-10",
    warrantyProvider: "",
    notes: "",
    warranty: "ends soon",
  };

  test("assets are listed with their place and warranty, and one is added at a rack position", async () => {
    const requests = renderApp("/inventory", [
      session,
      { method: "GET", path: "/inventory/places", status: 200, body: places },
      {
        method: "GET",
        path: "/inventory/assets",
        status: 200,
        body: [coreSwitch],
      },
      {
        method: "POST",
        path: "/inventory/assets",
        status: 201,
        body: { id: 6 },
      },
    ]);
    const row = await screen.findByTestId("asset-5");
    expect(row.textContent).toContain(
      "Bucharest / Room 2 / Rack A3, units 40 to 41",
    );
    expect(row.textContent).toContain("ends 2027-01-10, soon");
    fireEvent.change(screen.getByRole("textbox", { name: "Name" }), {
      target: { value: "db-1" },
    });
    // A rack position is asked only once the place is a rack.
    expect(
      screen.queryByRole("textbox", { name: "Lowest rack unit" }),
    ).toBeNull();
    fireEvent.change(screen.getByRole("combobox", { name: "Place" }), {
      target: { value: "3" },
    });
    fireEvent.change(
      screen.getByRole("textbox", { name: "Lowest rack unit" }),
      {
        target: { value: "10" },
      },
    );
    fireEvent.change(
      screen.getByRole("textbox", { name: "Rack units taken" }),
      {
        target: { value: "2" },
      },
    );
    fireEvent.click(screen.getByRole("button", { name: "Add the asset" }));
    await waitFor(() => {
      expect(
        requests.find(
          (r) => r.method === "POST" && r.path === "/api/v1/inventory/assets",
        )?.body,
      ).toMatchObject({
        name: "db-1",
        kind: "server",
        state: "in use",
        place: 3,
        rackUnit: 10,
        rackUnits: 2,
      });
    });
  });

  test("an asset is retired on its page, which lists its edits, and deleted only once confirmed", async () => {
    const requests = renderApp("/inventory/5", [
      session,
      { method: "GET", path: "/inventory/places", status: 200, body: places },
      {
        method: "GET",
        path: "/inventory/assets/5",
        status: 200,
        body: {
          asset: coreSwitch,
          edits: [
            {
              at: "2026-11-30T10:00:00Z",
              who: "Ada Example",
              part: "asset Core switch (IT-0042)",
              before: "none",
              after: "switch, in use",
            },
          ],
        },
      },
      { method: "PUT", path: "/inventory/assets/5", status: 204 },
      { method: "DELETE", path: "/inventory/assets/5", status: 204 },
    ]);
    expect((await screen.findByTestId("asset-summary")).textContent).toBe(
      "switch; in use; Bucharest / Room 2 / Rack A3, units 40 to 41; warranty ends 2027-01-10, soon",
    );
    expect(
      screen.getByText(
        /Ada Example: asset Core switch \(IT-0042\): none → switch, in use/,
      ),
    ).toBeTruthy();
    fireEvent.change(screen.getByRole("combobox", { name: "State" }), {
      target: { value: "retired" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save the asset" }));
    await waitFor(() => {
      expect(requests.find((r) => r.method === "PUT")?.body).toMatchObject({
        state: "retired",
        tag: "IT-0042",
        place: 3,
        rackUnit: 40,
        rackUnits: 2,
        price: "1299.50",
      });
    });
    fireEvent.click(screen.getByRole("button", { name: "Delete this asset" }));
    expect(requests.some((r) => r.method === "DELETE")).toBe(false);
    fireEvent.click(
      screen.getByRole("button", { name: "Delete Core switch for good" }),
    );
    await waitFor(() => {
      expect(
        requests.some(
          (r) =>
            r.method === "DELETE" && r.path === "/api/v1/inventory/assets/5",
        ),
      ).toBe(true);
    });
  });

  test("admins add a rack in a room, and a refusal shows why", async () => {
    const requests = renderApp("/places", [
      session,
      { method: "GET", path: "/inventory/places", status: 200, body: places },
      {
        method: "POST",
        path: "/inventory/places",
        status: 201,
        body: { id: 4 },
      },
      {
        method: "DELETE",
        path: "/inventory/places/3",
        status: 409,
        body: {
          message: "it is in use: Bucharest / Room 2 / Rack A3 holds 1 assets",
        },
      },
    ]);
    expect(
      (await screen.findByTestId("place-Bucharest / Room 2 / Rack A3"))
        .textContent,
    ).toContain("Rack A3, a rack of 42 units");
    fireEvent.change(screen.getByRole("combobox", { name: "In" }), {
      target: { value: "2" },
    });
    fireEvent.change(screen.getByRole("textbox", { name: "Name" }), {
      target: { value: "Rack A4" },
    });
    fireEvent.click(screen.getByRole("checkbox", { name: "A rack" }));
    fireEvent.change(screen.getByRole("textbox", { name: "Height in units" }), {
      target: { value: "24" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Add the place" }));
    await waitFor(() => {
      expect(requests.find((r) => r.method === "POST")?.body).toEqual({
        parent: 2,
        name: "Rack A4",
        rack: true,
        height: 24,
      });
    });
    fireEvent.click(
      screen.getByRole("button", {
        name: "Remove Bucharest / Room 2 / Rack A3",
      }),
    );
    expect((await screen.findByRole("alert")).textContent).toContain(
      "holds 1 assets",
    );
  });

  test("a place goes nowhere within itself, whatever its name holds", async () => {
    renderApp("/places", [
      session,
      {
        method: "GET",
        path: "/inventory/places",
        status: 200,
        body: [
          {
            id: 4,
            parent: 0,
            name: "Other",
            rack: false,
            height: 0,
            path: "Other",
          },
          {
            id: 5,
            parent: 0,
            name: "Site A",
            rack: false,
            height: 0,
            path: "Site A",
          },
          {
            id: 1,
            parent: 0,
            name: "Site A / B",
            rack: false,
            height: 0,
            path: "Site A / B",
          },
          {
            id: 2,
            parent: 1,
            name: "Room",
            rack: false,
            height: 0,
            path: "Site A / B / Room",
          },
        ],
      },
    ]);
    const site = await screen.findByTestId("place-Site A / B");
    expect(site.style.marginLeft).toBe("0em");
    expect(screen.getByTestId("place-Site A / B / Room").style.marginLeft).toBe(
      "1.5em",
    );
    const offered = (place: string) => {
      fireEvent.click(screen.getByRole("button", { name: `Edit ${place}` }));
      const form = screen.getByRole("form", { name: `Edit ${place}` });
      return Array.from(
        form.querySelectorAll("select[name=parent] option"),
      ).map((o) => o.textContent);
    };
    expect(offered("Site A / B")).toEqual(["The top", "Other", "Site A"]);
    // Site A holds nothing: every other place is offered.
    expect(offered("Site A")).toEqual([
      "The top",
      "Other",
      "Site A / B",
      "Site A / B / Room",
    ]);
  });

  test("an engineer sees the places, and no way to change them", async () => {
    renderApp("/places", [
      { ...session, body: { ...session.body, role: "engineer" } },
      { method: "GET", path: "/inventory/places", status: 200, body: places },
    ]);
    await screen.findByTestId("place-Bucharest");
    expect(screen.getByText(/Only admins define places/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Add the place" })).toBeNull();
    expect(screen.queryByRole("button", { name: /Remove/ })).toBeNull();
  });
});

describe("machines' assets", () => {
  const machine = {
    id: 5,
    systemUuid: "4c4c4544-0042-3510-8051-b4c04f4e3132",
    serialNumber: "B51QN12",
    osReached: false,
    address: "",
    state: "observed",
    connectedAt: "2026-11-28T10:00:00Z",
    hostName: "B51QN12",
    distribution: "",
    version: "",
    kernel: "",
    timeZone: "",
    products: [],
    approvalForEveryChange: false,
    localUsers: [],
    reachable: true,
    missedReads: 0,
    readError: "",
    maker: "Dell Inc.",
    model: "PowerEdge R650",
    virtualization: "",
    physical: true,
  };
  const hardware = {
    manufacturer: "Dell Inc.",
    model: "PowerEdge R650",
    uuid: "",
    serialNumber: "B51QN12",
    hostName: "",
    name: "",
    processors: [
      {
        name: "CPU 1",
        model: "Intel Xeon Gold 6338",
        cores: 32,
        threads: 64,
        health: "",
      },
    ],
    memoryGiB: 64,
    memory: [],
    disks: [],
    networkCards: [],
    firmware: [],
    sensors: [],
  };

  test("a physical machine links to its asset, and one answering with another identity is confirmed as the same", async () => {
    const requests = renderApp("/machines/5", [
      session,
      {
        method: "GET",
        path: "/machines/5",
        status: 200,
        body: {
          ...machine,
          asset: 9,
          answeredIdentity: {
            uuid: "7e1c3a52-7d2f-4b8e-9a01-5c3d2e1f0a9c",
            serialNumber: "C61RN23",
            through: "its system",
          },
        },
      },
      { method: "GET", path: "/history", status: 200, body: [] },
      { method: "POST", path: "/machines/5/identity", status: 204 },
    ]);
    const link = await screen.findByRole("link", {
      name: "Its asset in the inventory",
    });
    expect(link.getAttribute("href")).toBe("/inventory/9");
    expect(screen.getByTestId("maker-model").textContent).toBe(
      "Dell Inc., PowerEdge R650",
    );
    expect(screen.getByTestId("identity-question").textContent).toContain(
      "answers through Lanvoy's own account at its system, with system UUID 7e1c3a52-7d2f-4b8e-9a01-5c3d2e1f0a9c and serial number C61RN23, not 4c4c4544-0042-3510-8051-b4c04f4e3132",
    );
    fireEvent.click(
      screen.getByRole("button", { name: "It is the same machine" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/machines/5/identity")?.body,
      ).toEqual({ uuid: "7e1c3a52-7d2f-4b8e-9a01-5c3d2e1f0a9c" });
    });
  });

  test("a guest has no asset, a physical machine without an interface shows the hardware its system reads, and one gone says so", async () => {
    renderApp("/machines/5", [
      session,
      {
        method: "GET",
        path: "/machines/5",
        status: 200,
        body: { ...machine, physical: false, virtualization: "kvm" },
      },
      { method: "GET", path: "/history", status: 200, body: [] },
    ]);
    expect((await screen.findByTestId("machine-asset")).textContent).toBe(
      "none: its system runs on kvm",
    );
    expect(screen.queryByTestId("system-hardware")).toBeNull();
    cleanup();

    renderApp("/machines/5", [
      session,
      {
        method: "GET",
        path: "/machines/5",
        status: 200,
        body: {
          ...machine,
          virtualization: "none",
          asset: 9,
          systemHardware: hardware,
          goneAt: "2026-11-30T12:00:00Z",
        },
      },
      { method: "GET", path: "/history", status: 200, body: [] },
    ]);
    expect((await screen.findByTestId("processors")).textContent).toBe(
      "CPU 1: Intel Xeon Gold 6338, 32 cores",
    );
    expect(screen.getByText(/left the model on/)).toBeTruthy();
  });

  test("a machine's asset shows its machine and hardware, and is never deleted", async () => {
    renderApp("/inventory/9", [
      session,
      { method: "GET", path: "/inventory/places", status: 200, body: [] },
      {
        method: "GET",
        path: "/inventory/assets/9",
        status: 200,
        body: {
          asset: {
            id: 9,
            tag: "",
            name: "B51QN12",
            kind: "server",
            maker: "Dell Inc.",
            model: "PowerEdge R650",
            serialNumber: "B51QN12",
            state: "in use",
            place: 0,
            placePath: "",
            rackUnit: 0,
            rackUnits: 0,
            owner: "",
            supplier: "",
            purchasedOn: "",
            price: "",
            currency: "",
            orderReference: "",
            warrantyEnds: "",
            warrantyProvider: "",
            notes: "",
            warranty: "",
            machine: 5,
            machineName: "B51QN12",
          },
          hardware,
          edits: [
            {
              at: "2026-11-30T10:00:00Z",
              who: "Lanvoy",
              part: "asset B51QN12",
              before: "none",
              after: "server, in use",
            },
          ],
        },
      },
    ]);
    const link = await screen.findByRole("link", { name: "B51QN12" });
    expect(link.getAttribute("href")).toBe("/machines/5");
    expect(screen.getByTestId("memory").textContent).toBe("64 GiB");
    expect(
      screen.getByText(/Lanvoy: asset B51QN12: none → server/),
    ).toBeTruthy();
    expect(
      screen.getByText(/Every physical machine keeps its asset/),
    ).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Delete this asset" }),
    ).toBeNull();
  });
});

describe("spreadsheets of assets", () => {
  const newRow: Schemas["AssetImportRow"] = {
    line: 2,
    status: "new",
    name: "web-2",
    changes: [
      { field: "name", before: "", after: "web-2" },
      { field: "kind", before: "", after: "server" },
    ],
  };
  const preview: Schemas["AssetImport"] = {
    fingerprint: "f1",
    written: false,
    rows: [
      newRow,
      {
        line: 3,
        status: "update",
        asset: 4,
        name: "Old laptop (IT-1)",
        changes: [{ field: "state", before: "in use", after: "retired" }],
      },
      {
        line: 4,
        status: "conflict",
        name: "Copy",
        changes: [],
        reason: "the serial number cz2049 is Storage's already",
      },
    ],
  };
  const choose = (bytes: BlobPart) => {
    fireEvent.change(screen.getByLabelText("Spreadsheet"), {
      target: {
        files: [new File([bytes], "assets.csv", { type: "text/csv" })],
      },
    });
  };
  const text = "name,kind\nweb-2,server\n";

  test("an import is shown row by row, and written once confirmed", async () => {
    const answers = [
      session,
      {
        method: "POST",
        path: "/inventory/imports",
        status: 200,
        body: preview,
      },
    ];
    const requests = renderApp("/inventory/import", answers);
    expect(
      (
        await screen.findByRole("link", { name: "empty spreadsheet" })
      ).getAttribute("href"),
    ).toBe("/api/v1/inventory/template.csv");
    choose(text);
    expect((await screen.findByTestId("import-counts")).textContent).toBe(
      "1 new, 1 updated, 0 unchanged, 1 in conflict.",
    );
    const imports = () =>
      requests.filter((r) => r.path === "/api/v1/inventory/imports");
    expect(imports().map((r) => r.body)).toEqual([{ spreadsheet: text }]);
    expect(screen.getByTestId("import-line-2").textContent).toContain(
      "name: web-2; kind: server",
    );
    expect(screen.getByTestId("import-line-3").textContent).toContain(
      "state: in use → retired",
    );
    expect(screen.getByTestId("import-line-4").textContent).toContain(
      "conflict, not writtenthe serial number cz2049 is Storage's already",
    );

    answers[1] = {
      method: "POST",
      path: "/inventory/imports",
      status: 200,
      body: {
        ...preview,
        written: true,
        rows: [{ ...newRow, asset: 7 }, ...preview.rows.slice(1)],
      },
    };
    fireEvent.click(screen.getByRole("button", { name: "Write 2 rows" }));
    await waitFor(() => {
      expect(screen.getByTestId("import-counts").textContent).toBe(
        "Written: 1 new, 1 updated, 0 unchanged, 1 in conflict.",
      );
    });
    expect(imports().at(-1)?.body).toEqual({
      spreadsheet: text,
      fingerprint: "f1",
    });
    expect(
      screen.getByRole("link", { name: "web-2" }).getAttribute("href"),
    ).toBe("/inventory/7");
    expect(screen.queryByRole("button", { name: /^Write/ })).toBeNull();
  });

  test("a confirmation refused shows what the import does now", async () => {
    const answers = [
      session,
      {
        method: "POST",
        path: "/inventory/imports",
        status: 200,
        body: preview,
      },
    ];
    renderApp("/inventory/import", answers);
    await screen.findByLabelText("Spreadsheet");
    choose(text);
    await screen.findByTestId("import-counts");
    answers[1] = {
      method: "POST",
      path: "/inventory/imports",
      status: 409,
      body: {
        fingerprint: "f2",
        written: false,
        rows: [
          {
            ...newRow,
            status: "conflict",
            changes: [],
            reason: "the tag IT-10 is web-2's already",
          },
        ],
      },
    };
    fireEvent.click(screen.getByRole("button", { name: "Write 2 rows" }));
    expect((await screen.findByRole("alert")).textContent).toContain(
      "The inventory changed since the preview, so nothing was written.",
    );
    expect(screen.getByTestId("import-counts").textContent).toBe(
      "0 new, 0 updated, 0 unchanged, 1 in conflict.",
    );
    expect(
      screen
        .getByRole("button", { name: "Write 0 rows" })
        .hasAttribute("disabled"),
    ).toBe(true);
  });

  test("a spreadsheet not in UTF-8 is not sent", async () => {
    const requests = renderApp("/inventory/import", [session]);
    await screen.findByLabelText("Spreadsheet");
    choose(new Uint8Array([0x4d, 0xfc, 0x6c, 0x6c, 0x65, 0x72]));
    expect((await screen.findByRole("alert")).textContent).toBe(
      "The spreadsheet is not in UTF-8; save it as CSV UTF-8 and choose it again.",
    );
    expect(requests.some((r) => r.path === "/api/v1/inventory/imports")).toBe(
      false,
    );
  });

  test("the inventory exports what it lists", async () => {
    renderApp("/inventory", [
      session,
      { method: "GET", path: "/inventory/places", status: 200, body: [] },
      { method: "GET", path: "/inventory/assets", status: 200, body: [] },
    ]);
    const exported = await screen.findByRole("link", { name: "Export these" });
    expect(exported.getAttribute("href")).toBe("/api/v1/inventory/assets.csv");
    fireEvent.change(screen.getByRole("combobox", { name: "Show state" }), {
      target: { value: "retired" },
    });
    fireEvent.change(screen.getByRole("combobox", { name: "Show kind" }), {
      target: { value: "laptop" },
    });
    expect(exported.getAttribute("href")).toBe(
      "/api/v1/inventory/assets.csv?kind=laptop&state=retired",
    );
    expect(
      screen
        .getByRole("link", { name: "import a spreadsheet" })
        .getAttribute("href"),
    ).toBe("/inventory/import");
  });
});

describe("clusters", () => {
  const office: Schemas["Cluster"] = {
    id: 4,
    platformId: "mhnvtcwukmwyjjsbshvv",
    name: "office",
    connectedAt: "2026-12-01T10:00:00Z",
    readAt: "2026-12-01T10:05:00Z",
    reachable: true,
    missedReads: 0,
    readError: "",
    status: {
      standalone: false,
      majority: false,
      version: "9.3.1",
      members: [
        {
          name: "pve-1",
          address: "192.168.150.21",
          online: true,
          cpus: 8,
          cpuUsed: 0.25,
          memory: 16 * 2 ** 30,
          memoryUsed: 4 * 2 ** 30,
          disk: 100 * 2 ** 30,
          diskUsed: 25 * 2 ** 30,
          machine: 3,
        },
        {
          name: "pve-2",
          address: "192.168.150.22",
          online: false,
          cpus: 8,
          cpuUsed: 0,
          memory: 16 * 2 ** 30,
          memoryUsed: 0,
          disk: 100 * 2 ** 30,
          diskUsed: 0,
        },
      ],
      storage: [
        {
          name: "local-lvm",
          type: "lvmthin",
          backing: "pve/data",
          shared: false,
          disabled: false,
          content: ["images", "rootdir"],
          members: [
            {
              member: "pve-1",
              state: "available",
              size: 100 * 2 ** 30,
              used: 40 * 2 ** 30,
            },
            { member: "pve-2", state: "unavailable", size: 0, used: 0 },
          ],
          guests: [{ machine: 9, name: "db", node: "pve-1" }],
        },
        {
          name: "nas",
          type: "nfs",
          backing: "192.168.150.30:/srv/nas",
          shared: true,
          disabled: false,
          content: ["images"],
          members: [
            {
              member: "pve-1",
              state: "available",
              size: 200 * 2 ** 30,
              used: 50 * 2 ** 30,
            },
            { member: "pve-2", state: "unknown", size: 0, used: 0 },
          ],
          guests: [],
        },
      ],
      pools: [
        {
          member: "pve-1",
          name: "tank",
          health: "DEGRADED",
          size: 2 * 2 ** 30,
          used: 2 ** 30,
          free: 2 ** 30,
          status: "One or more devices has been removed by the administrator.",
          action: "Online the device using zpool online.",
          errors: "No known data errors",
          scan: "scrub repaired 0B in 00:00:01 with 0 errors on Sat Dec  5 10:49:40 2026",
          lastCheck: {
            kind: "scrub",
            inProgress: false,
            canceled: false,
            at: "2026-12-05T10:49:40Z",
            repaired: "0B",
            errors: 0,
          },
          disks: [
            {
              name: "/dev/vdb",
              group: "mirror-0",
              state: "ONLINE",
              read: 0,
              write: 0,
              checksum: 3,
            },
            {
              name: "/dev/vdc",
              group: "mirror-0",
              state: "REMOVED",
              read: 0,
              write: 0,
              checksum: 0,
            },
          ],
          storage: ["tank"],
          guests: [{ machine: 9, name: "db", node: "pve-1" }],
          readAt: "2026-12-05T10:50:00Z",
        },
      ],
      volumeGroups: [
        { member: "pve-1", name: "pve", size: 20 * 2 ** 30, free: 4 * 2 ** 30 },
      ],
      thinPools: [
        {
          member: "pve-1",
          name: "data",
          volumeGroup: "pve",
          size: 8 * 2 ** 30,
          used: 2 * 2 ** 30,
          metadataSize: 2 ** 20,
          metadataUsed: 2 ** 18,
        },
      ],
      storageReads: [
        { member: "pve-1", readAt: "2026-12-05T10:50:00Z" },
        { member: "pve-2", error: "it is offline" },
      ],
      ceph: {
        health: "HEALTH_WARN",
        checks: ["1 osds down"],
        readAt: "2026-12-05T10:50:00Z",
      },
    },
  };
  const guest: Schemas["Guest"] = {
    kind: "qemu",
    id: 100,
    name: "db",
    node: "pve-1",
    state: "running",
    template: false,
    cpus: 2,
    memory: 2 * 2 ** 30,
    disks: [
      {
        name: "scsi0",
        storage: "local-lvm",
        volume: "vm-100-disk-0",
        size: 32 * 2 ** 30,
      },
    ],
    cards: [
      { name: "net0", mac: "bc:24:11:00:00:01", bridge: "vmbr0", vlan: 20 },
    ],
    snapshots: [],
    interfaces: [
      {
        name: "eth0",
        mac: "bc:24:11:00:00:01",
        addresses: ["192.168.20.5/24"],
      },
    ],
    readAt: "2026-12-01T10:05:00Z",
  };
  const guestMachine = {
    id: 9,
    systemUuid: "6f1c2a9e-0000-4000-8000-000000000100",
    serialNumber: "",
    osReached: false,
    address: "",
    state: "observed",
    connectedAt: "2026-12-01T10:00:00Z",
    hostName: "db",
    distribution: "",
    version: "",
    kernel: "",
    timeZone: "",
    products: [],
    approvalForEveryChange: false,
    localUsers: [],
    reachable: true,
    missedReads: 0,
    readError: "",
    maker: "",
    model: "",
    virtualization: "",
    physical: false,
    cluster: { id: 4, name: "office", guest, host: 3, majority: false },
  };

  test("the list shows each cluster's members and majority, and one connects through a member Lanvoy reaches", async () => {
    const requests = renderApp("/clusters", [
      session,
      { method: "GET", path: "/clusters", status: 200, body: [office] },
      {
        method: "POST",
        path: "/clusters/connect",
        status: 201,
        body: { ...report, change: 21 },
      },
      { method: "GET", path: "/changes/21", status: 200, body: report },
    ]);
    const row = await screen.findByTestId("cluster-4");
    expect(row.textContent).toContain("1 of 2 members online");
    expect(row.textContent).toContain("lost");
    fireEvent.change(screen.getByLabelText("Address of a member"), {
      target: { value: "192.168.150.14" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview connecting the cluster" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/clusters/connect")?.body,
      ).toEqual({ address: "192.168.150.14" });
    });
    expect(requests.some((r) => r.path === "/api/v1/credentials")).toBe(false);
  });

  test("an account for the members Lanvoy does not reach is kept apart first", async () => {
    const requests = renderApp("/clusters", [
      session,
      { method: "GET", path: "/clusters", status: 200, body: [] },
      {
        method: "POST",
        path: "/credentials",
        status: 201,
        body: { handle: "h-1" },
      },
      {
        method: "POST",
        path: "/clusters/connect",
        status: 201,
        body: { ...report, change: 21 },
      },
      { method: "GET", path: "/changes/21", status: 200, body: report },
    ]);
    fireEvent.change(await screen.findByLabelText("Address of a member"), {
      target: { value: "192.168.150.21" },
    });
    fireEvent.change(screen.getByLabelText(/^User name for the members/), {
      target: { value: "root" },
    });
    fireEvent.change(screen.getByLabelText("Password"), {
      target: { value: "correct horse battery" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview connecting the cluster" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/clusters/connect")?.body,
      ).toEqual({ address: "192.168.150.21", credentials: "h-1" });
    });
    expect(
      requests.find((r) => r.path === "/api/v1/credentials")?.body,
    ).toEqual({ username: "root", password: "correct horse battery" });
  });

  test("a cluster's page shows its members, capacity, storage and guests, and that it lost its majority", async () => {
    renderApp("/clusters/4", [
      session,
      { method: "GET", path: "/clusters/4", status: 200, body: office },
      { method: "GET", path: "/machines", status: 200, body: [guestMachine] },
      {
        method: "GET",
        path: "/capacity",
        status: 200,
        body: {
          clusters: [
            {
              id: 4,
              name: "office",
              members: [
                {
                  name: "pve-1",
                  machine: 1,
                  online: true,
                  inMaintenance: false,
                  cores: 8,
                  cpusGiven: 4,
                  load: 0.1,
                  memory: 16 * 2 ** 30,
                  memoryGiven: 2 * 2 ** 30,
                  memoryUsed: 4 * 2 ** 30,
                },
                {
                  name: "pve-2",
                  online: false,
                  inMaintenance: false,
                  cores: 8,
                  cpusGiven: 0,
                  load: 0,
                  memory: 16 * 2 ** 30,
                  memoryGiven: 0,
                  memoryUsed: 0,
                },
              ],
              reckoning: {
                member: "pve-1",
                holds: true,
                at: "2026-12-10T10:00:00Z",
              },
            },
          ],
          pools: [],
          storage: [],
          datastores: [],
          subnets: [],
        },
      },
      {
        method: "GET",
        path: "/clusters/4/backups",
        status: 200,
        body: {
          retention: [],
          jobs: [],
          runs: [],
          unprotected: [],
          outsideJobs: [],
          guests: [],
        },
      },
    ]);
    expect((await screen.findByTestId("majority")).textContent).toBe("lost");
    expect((await screen.findByTestId("cluster-backups")).textContent).toBe(
      "BackupsNo backup server is attached to office. Attach one from its machine's page.",
    );
    expect(screen.getByRole("alert").textContent).toContain(
      "office has lost its majority",
    );
    expect(screen.getByTestId("member-pve-1").textContent).toContain(
      "4 GiB of 16 GiB",
    );
    expect(screen.getByTestId("member-pve-2").textContent).toContain(
      "pve-2, which Lanvoy does not reach",
    );
    const capacity = await screen.findByTestId("capacity-office");
    expect(within(capacity).getAllByRole("row")[1]?.textContent).toBe(
      "The cluster4 given on 16 cores, 0.3 to 1; 5% busy2 GiB of 32 GiB given to running guests; 4 GiB used now",
    );
    expect(screen.getByTestId("reckoning-office").textContent).toContain(
      "If pve-1, its largest member, went down, the others could hold its guests.",
    );
    const row = await screen.findByTestId("guest-100");
    expect(row.textContent).toContain("virtual machine");
    expect(row.textContent).toContain("192.168.20.5/24");
    // Its storage: what backs each, where it stands, its space and guests.
    const lvm = screen.getByTestId("storage-local-lvm");
    expect(lvm.textContent).toContain("pve/data");
    expect(lvm.textContent).toContain("pve-1: available, pve-2: unavailable");
    expect(lvm.textContent).toContain("pve-1: 40 GiB of 100 GiB");
    expect(
      within(lvm).getByRole("link", { name: "db" }).getAttribute("href"),
    ).toBe("/machines/9");
    const nas = screen.getByTestId("storage-nas");
    expect(nas.textContent).toContain("nfs, shared");
    // A shared storage's space shows once.
    expect(within(nas).getAllByRole("cell").at(4)?.textContent).toBe(
      "50 GiB of 200 GiB",
    );
    expect(nas.textContent).toContain("none");
    // Its pools, with their disks and last check.
    const tank = screen.getByTestId("pool-pve-1-tank");
    expect(tank.textContent).toContain(
      "DEGRADED: One or more devices has been removed by the administrator. ZFS advises: Online the device using zpool online.",
    );
    expect(tank.textContent).toContain(
      "mirror-0: /dev/vdb ONLINE, errors: 3 checksum",
    );
    expect(tank.textContent).toContain("mirror-0: /dev/vdc REMOVED");
    expect(tank.textContent).toContain("repaired 0B, 0 errors left");
    expect(tank.textContent).toContain("1 GiB of 2 GiB, 1 GiB free");
    // Its LVM, its Ceph, and a member whose storage is not current.
    expect(screen.getByTestId("vg-pve-1-pve").textContent).toContain(
      "16 GiB of 20 GiB",
    );
    expect(screen.getByTestId("thin-pve-1-pve-data").textContent).toContain(
      "data 2 GiB of 8 GiB, metadata 25% of 1 MiB",
    );
    expect(screen.getByTestId("ceph").textContent).toBe(
      "Ceph: HEALTH_WARN: 1 osds down.",
    );
    expect(screen.getByTestId("storage-read-pve-2").textContent).toBe(
      "The storage of pve-2 is not current: it is offline. It was never read.",
    );
    expect(screen.queryByTestId("storage-read-pve-1")).toBe(null);
  });

  test("a guest's page shows what its cluster reads of it, and how to connect its system", async () => {
    renderApp("/machines/9", [
      session,
      { method: "GET", path: "/machines/9", status: 200, body: guestMachine },
      { method: "GET", path: "/history", status: 200, body: [] },
    ]);
    expect((await screen.findByTestId("guest-state")).textContent).toBe(
      "running",
    );
    const section = screen.getByTestId("machine-cluster");
    expect(section.textContent).toContain(
      "A virtual machine of the cluster office, ID 100",
    );
    expect(section.textContent).toContain(
      "net0 bc:24:11:00:00:01 on vmbr0, VLAN 20",
    );
    expect(screen.getByTestId("guest-addresses").textContent).toBe(
      "192.168.20.5/24",
    );
    expect(
      screen.getByText(/Lanvoy knows this guest through its cluster alone/),
    ).toBeDefined();
    expect(screen.queryByText(/through its management interface alone/)).toBe(
      null,
    );
  });
});

describe("forming clusters", () => {
  const subnet = (id: number, network: string, purpose: string) => ({
    id,
    network,
    gateway: "",
    dnsServers: [],
    domain: "lab",
    purpose,
    reserved: [],
    assignments: [],
    nextFree: "",
    scanning: false,
    unknown: [],
  });
  const plan = {
    vlans: [],
    suggestions: [],
    subnets: [
      subnet(1, "192.168.150.0/24", "the lab"),
      subnet(2, "10.150.30.0/24", "cluster traffic"),
    ],
  };
  const blank = {
    id: 21,
    systemUuid: "7ed7eb64-d8c2-45d8-9ee3-5eddad3fa601",
    serialNumber: "7ED7EB64D8C245D89EE35EDDAD3FA601",
    osReached: false,
    address: "",
    state: "observed",
    connectedAt: "2026-12-02T10:00:00Z",
    hostName: "7ED7EB64D8C245D89EE35EDDAD3FA601",
    distribution: "",
    version: "",
    kernel: "",
    timeZone: "",
    products: [],
    approvalForEveryChange: false,
    localUsers: [],
    reachable: true,
    missedReads: 0,
    readError: "",
    maker: "QEMU",
    model: "",
    virtualization: "",
    physical: true,
    managementInterface: {
      protocol: "redfish",
      address: "192.168.150.1:8017",
      reachable: true,
      virtualMedia: true,
    },
    inspection: {
      inspectedAt: "2026-12-02T10:05:00Z",
      uuid: "",
      serialNumber: "",
      manufacturer: "QEMU",
      model: "",
      reached: "enp1s0",
      networkCards: [
        { name: "enp1s0", mac: "52:54:00:4c:41:07" },
        { name: "enp2s0", mac: "52:54:00:4c:42:07" },
      ],
      disks: [
        {
          name: "vda",
          model: "",
          serialNumber: "",
          sizeBytes: 21474836480,
          kind: "HDD",
          transport: "virtio",
          empty: true,
        },
      ],
    },
  };

  test("a cluster is formed of the machines inspected, on the subnet Lanvoy suggests, over the cards chosen", async () => {
    const requests = renderApp("/clusters", [
      session,
      { method: "GET", path: "/clusters", status: 200, body: [] },
      { method: "GET", path: "/machines", status: 200, body: [blank] },
      { method: "GET", path: "/plan", status: 200, body: plan },
      {
        method: "POST",
        path: "/clusters/form",
        status: 201,
        body: { ...report, change: 31 },
      },
      { method: "GET", path: "/changes/31", status: 200, body: report },
    ]);
    fireEvent.change(await screen.findByLabelText("Cluster name"), {
      target: { value: "lab" },
    });
    fireEvent.click(screen.getByRole("checkbox", { name: blank.hostName }));
    fireEvent.change(screen.getByLabelText(`Host name of ${blank.hostName}`), {
      target: { value: "lab-m1" },
    });
    expect(
      screen.getByLabelText<HTMLSelectElement>(
        "Subnet of the cluster's traffic",
      ).value,
    ).toBe("2");
    fireEvent.click(
      screen.getByRole("button", { name: "Preview forming the cluster" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/clusters/form")?.body,
      ).toEqual({
        name: "lab",
        subnet: 1,
        clusterSubnet: 2,
        repository: "no-subscription",
        members: [{ machine: 21, disk: "vda", name: "lab-m1", card: "enp2s0" }],
      });
    });
  });

  test("a member is added and removed from the cluster's page", async () => {
    const office = {
      id: 4,
      platformId: "mhnvtcwukmwyjjsbshvv",
      name: "lab",
      connectedAt: "2026-12-02T10:00:00Z",
      readAt: "2026-12-02T10:05:00Z",
      reachable: true,
      missedReads: 0,
      readError: "",
      clusterSubnet: 2,
      status: {
        standalone: false,
        majority: true,
        version: "9.3.1",
        members: [
          {
            name: "lab-m2",
            address: "192.168.150.42",
            online: true,
            cpus: 2,
            cpuUsed: 0.1,
            memory: 4 * 2 ** 30,
            memoryUsed: 2 ** 30,
            disk: 20 * 2 ** 30,
            diskUsed: 2 ** 30,
            machine: 22,
          },
        ],
        storage: [],
        pools: [],
        volumeGroups: [],
        thinPools: [],
        storageReads: [],
      },
    };
    // Its system goes on a mirror of its two disks.
    const twoDisks = {
      ...blank,
      inspection: {
        ...blank.inspection,
        disks: [
          ...blank.inspection.disks,
          { ...blank.inspection.disks[0], name: "vdb", serialNumber: "sys-b" },
        ],
      },
    };
    const requests = renderApp("/clusters/4", [
      session,
      { method: "GET", path: "/clusters/4", status: 200, body: office },
      { method: "GET", path: "/machines", status: 200, body: [twoDisks] },
      { method: "GET", path: "/plan", status: 200, body: plan },
      {
        method: "POST",
        path: "/clusters/4/members",
        status: 201,
        body: { ...report, change: 32 },
      },
      { method: "GET", path: "/changes/32", status: 200, body: report },
    ]);
    fireEvent.change(
      await screen.findByLabelText(`Host name of ${blank.hostName}`),
      { target: { value: "lab-m1" } },
    );
    fireEvent.change(screen.getByLabelText(`Mirror of ${blank.hostName}`), {
      target: { value: "vdb" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview adding the member" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/clusters/4/members")?.body,
      ).toEqual({
        machine: 21,
        disk: "vda",
        mirror: "vdb",
        name: "lab-m1",
        subnet: 1,
        repository: "no-subscription",
        card: "enp2s0",
      });
    });
    cleanup();
    const removing = renderApp("/clusters/4", [
      session,
      { method: "GET", path: "/clusters/4", status: 200, body: office },
      { method: "GET", path: "/machines", status: 200, body: [] },
      { method: "GET", path: "/plan", status: 200, body: plan },
      {
        method: "POST",
        path: "/clusters/4/members/22/remove",
        status: 201,
        body: { ...report, change: 33 },
      },
      { method: "GET", path: "/changes/33", status: 200, body: report },
    ]);
    fireEvent.click(
      await screen.findByRole("button", { name: "Preview removing lab-m2" }),
    );
    await waitFor(() => {
      expect(removing.map((r) => r.path)).toContain(
        "/api/v1/clusters/4/members/22/remove",
      );
    });
  });

  test("a pool is created, added, its disk replaced and destroyed from the cluster's page", async () => {
    const tank = {
      member: "lab-m2",
      name: "tank",
      health: "DEGRADED",
      size: 2 * 2 ** 30,
      used: 2 ** 30,
      free: 2 ** 30,
      errors: "No known data errors",
      disks: [
        {
          name: "/dev/vdb1",
          group: "mirror-0",
          state: "ONLINE",
          read: 0,
          write: 0,
          checksum: 0,
        },
        {
          name: "/dev/vdc1",
          group: "mirror-0",
          state: "FAULTED",
          read: 0,
          write: 9,
          checksum: 0,
          message: "too many errors",
        },
      ],
      storage: [],
      guests: [],
      readAt: "2026-12-02T10:05:00Z",
    };
    const lab = {
      id: 4,
      platformId: "mhnvtcwukmwyjjsbshvv",
      name: "lab",
      connectedAt: "2026-12-02T10:00:00Z",
      readAt: "2026-12-02T10:05:00Z",
      reachable: true,
      missedReads: 0,
      readError: "",
      status: {
        standalone: false,
        majority: true,
        version: "9.3.1",
        members: [
          {
            name: "lab-m2",
            address: "192.168.150.42",
            online: true,
            cpus: 2,
            cpuUsed: 0.1,
            memory: 4 * 2 ** 30,
            memoryUsed: 2 ** 30,
            disk: 20 * 2 ** 30,
            diskUsed: 2 ** 30,
            machine: 22,
          },
        ],
        storage: [],
        pools: [tank],
        volumeGroups: [],
        thinPools: [],
        storageReads: [],
      },
    };
    const disks = {
      mirrorReason: "Mirrors serve random access quickly.",
      raidzNote: "RAIDZ keeps more of the disks' space.",
      disks: [
        {
          path: "/dev/vda",
          size: 20e9,
          text: "/dev/vda (20 GB HDD)",
          use: "in-use",
          why: "its partition /dev/vda1 is mounted",
        },
        {
          path: "/dev/vdd",
          size: 2e9,
          text: "/dev/vdd (2 GB HDD)",
          use: "empty",
        },
        {
          path: "/dev/vde",
          size: 2e9,
          text: "/dev/vde (2 GB HDD)",
          use: "holds-data",
          holds: "a partition: ext4",
        },
      ],
    };
    const routes = [
      session,
      { method: "GET", path: "/clusters/4", status: 200, body: lab },
      { method: "GET", path: "/machines", status: 200, body: [] },
      { method: "GET", path: "/plan", status: 200, body: plan },
      {
        method: "GET",
        path: "/clusters/4/members/22/disks",
        status: 200,
        body: disks,
      },
      { method: "GET", path: "/changes/40", status: 200, body: report },
    ];
    const previewed = { status: 201, body: { ...report, change: 40 } };
    const requests = renderApp("/clusters/4", [
      ...routes,
      { method: "POST", path: "/clusters/4/pools", ...previewed },
    ]);
    const system = await screen.findByLabelText(
      "/dev/vda (20 GB HDD): its partition /dev/vda1 is mounted",
    );
    expect((system as HTMLInputElement).disabled).toBe(true);
    expect(screen.getByTestId("layout-reason").textContent).toBe(
      "Mirrors serve random access quickly.",
    );
    fireEvent.change(screen.getByLabelText("Layout"), {
      target: { value: "raidz" },
    });
    expect(screen.getByTestId("layout-reason").textContent).toBe(
      "RAIDZ keeps more of the disks' space.",
    );
    fireEvent.change(screen.getByLabelText("Layout"), {
      target: { value: "" },
    });
    fireEvent.click(screen.getByLabelText("/dev/vdd (2 GB HDD), empty"));
    fireEvent.click(
      screen.getByLabelText(
        "/dev/vde (2 GB HDD), holds a partition: ext4: wiped once its loss is approved",
      ),
    );
    fireEvent.change(screen.getByLabelText("Pool name"), {
      target: { value: "fast" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview creating the pool" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/clusters/4/pools")?.body,
      ).toEqual({
        machine: 22,
        name: "fast",
        disks: ["/dev/vdd", "/dev/vde"],
        add: true,
      });
    });
    cleanup();

    const acting = renderApp("/clusters/4", [
      ...routes,
      {
        method: "POST",
        path: "/clusters/4/pools/22/tank/replace",
        ...previewed,
      },
    ]);
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Preview replacing a disk of tank on lab-m2",
      }),
    );
    fireEvent.click(
      await screen.findByRole("button", { name: "Preview the replacement" }),
    );
    await waitFor(() => {
      expect(
        acting.find(
          (r) => r.path === "/api/v1/clusters/4/pools/22/tank/replace",
        )?.body,
      ).toEqual({ old: "/dev/vdc1", new: "/dev/vdd" });
    });
    cleanup();

    for (const [button, path] of [
      ["Preview adding tank on lab-m2 to the cluster", "storage"],
      ["Preview destroying tank on lab-m2", "destroy"],
    ] as const) {
      const sent = renderApp("/clusters/4", [
        ...routes,
        {
          method: "POST",
          path: `/clusters/4/pools/22/tank/${path}`,
          ...previewed,
        },
      ]);
      fireEvent.click(await screen.findByRole("button", { name: button }));
      await waitFor(() => {
        expect(sent.map((r) => r.path)).toContain(
          `/api/v1/clusters/4/pools/22/tank/${path}`,
        );
      });
      cleanup();
    }
  });

  test("a member goes into maintenance and returns, and the cluster updates, from the cluster's page", async () => {
    const member = (name: string, machine: number) => ({
      name,
      address: `192.168.150.${String(machine + 20)}`,
      online: true,
      cpus: 2,
      cpuUsed: 0.1,
      memory: 4 * 2 ** 30,
      memoryUsed: 2 ** 30,
      disk: 20 * 2 ** 30,
      diskUsed: 2 ** 30,
      machine,
    });
    const office = {
      id: 4,
      platformId: "mhnvtcwukmwyjjsbshvv",
      name: "lab",
      connectedAt: "2026-12-02T10:00:00Z",
      readAt: "2026-12-02T10:05:00Z",
      reachable: true,
      missedReads: 0,
      readError: "",
      status: {
        standalone: false,
        majority: true,
        version: "9.3.1",
        members: [
          member("lab-m2", 22),
          {
            ...member("lab-m3", 23),
            maintenance: {
              since: "2026-12-03T09:00:00Z",
              guests: [
                {
                  machine: 30,
                  name: "app",
                  movedTo: "lab-m2",
                  shutDown: false,
                  node: "lab-m2",
                },
                { machine: 31, name: "db", shutDown: true, node: "lab-m3" },
              ],
            },
          },
        ],
        storage: [],
        pools: [],
        volumeGroups: [],
        thinPools: [],
        storageReads: [],
      },
    };
    const page = (path: string, change: number) => [
      session,
      { method: "GET", path: "/clusters/4", status: 200, body: office },
      { method: "GET", path: "/machines", status: 200, body: [] },
      { method: "GET", path: "/plan", status: 200, body: plan },
      {
        method: "POST",
        path,
        status: 201,
        body: { ...report, change },
      },
      {
        method: "GET",
        path: `/changes/${String(change)}`,
        status: 200,
        body: report,
      },
    ];
    const sent = renderApp(
      "/clusters/4",
      page("/clusters/4/members/22/maintenance", 34),
    );
    const marked = within(await screen.findByTestId("maintenance-lab-m3"));
    expect(marked.getByText(/In maintenance since/)).toBeTruthy();
    expect(marked.getByText("app went to lab-m2, still there")).toBeTruthy();
    expect(
      marked.getByText("db stayed, shut down by the maintenance"),
    ).toBeTruthy();
    const free = within(screen.getByTestId("maintenance-lab-m2"));
    fireEvent.click(
      free.getByLabelText("Shut down the guests that cannot move"),
    );
    fireEvent.click(
      free.getByRole("button", { name: "Preview maintenance of lab-m2" }),
    );
    await waitFor(() => {
      expect(
        sent.find((r) => r.path === "/api/v1/clusters/4/members/22/maintenance")
          ?.body,
      ).toEqual({ shutDown: true });
    });
    cleanup();
    const returned = renderApp(
      "/clusters/4",
      page("/clusters/4/members/23/return", 35),
    );
    const back = within(await screen.findByTestId("maintenance-lab-m3"));
    fireEvent.click(back.getByLabelText("Move the guests back"));
    fireEvent.click(
      back.getByRole("button", { name: "Preview returning lab-m3" }),
    );
    await waitFor(() => {
      expect(
        returned.find((r) => r.path === "/api/v1/clusters/4/members/23/return")
          ?.body,
      ).toEqual({ moveBack: true });
    });
    cleanup();
    const updated = renderApp("/clusters/4", page("/clusters/4/update", 36));
    const update = within(await screen.findByTestId("update-cluster"));
    fireEvent.click(
      update.getByLabelText("Shut down the guests that cannot move"),
    );
    fireEvent.click(
      update.getByRole("button", { name: "Preview updating the cluster" }),
    );
    await waitFor(() => {
      expect(
        updated.find((r) => r.path === "/api/v1/clusters/4/update")?.body,
      ).toEqual({ shutDown: true });
    });
  });
});

describe("guests", () => {
  const lab = {
    id: 4,
    platformId: "mhnvtcwukmwyjjsbshvv",
    name: "lab",
    connectedAt: "2026-12-02T10:00:00Z",
    readAt: "2026-12-02T10:05:00Z",
    reachable: true,
    missedReads: 0,
    readError: "",
    status: {
      standalone: false,
      majority: true,
      version: "9.3.1",
      members: ["lab-m1", "lab-m2"].map((name, i) => ({
        name,
        address: `192.168.150.4${String(i)}`,
        online: true,
        cpus: 2,
        cpuUsed: 0.1,
        memory: 4 * 2 ** 30,
        memoryUsed: 2 ** 30,
        disk: 20 * 2 ** 30,
        diskUsed: 2 ** 30,
        machine: 21 + i,
      })),
      storage: [
        {
          name: "local",
          type: "dir",
          backing: "/var/lib/vz",
          shared: false,
          disabled: false,
          content: ["iso", "vztmpl", "backup"],
          members: ["lab-m1", "lab-m2"].map((member) => ({
            member,
            state: "available" as const,
            size: 20 * 2 ** 30,
            used: 6 * 2 ** 30,
          })),
          guests: [],
        },
        {
          name: "local-lvm",
          type: "lvmthin",
          backing: "pve/data",
          shared: false,
          disabled: false,
          content: ["images", "rootdir"],
          members: ["lab-m1", "lab-m2"].map((member) => ({
            member,
            state: "available" as const,
            size: 100 * 2 ** 30,
            used: 10 * 2 ** 30,
          })),
          guests: [],
        },
      ],
      pools: [],
      volumeGroups: [],
      thinPools: [],
      storageReads: [],
    },
  };
  const image = (id: string) => ({
    id,
    state: "checked",
    file: `${id}.img`,
    size: 2 ** 30,
    reason: "",
  });
  const catalog = {
    proxy: "",
    releases: [
      {
        id: "debian-13",
        name: "Debian 13",
        until: "2028-08-09",
        offered: true,
        state: "not downloaded",
        file: "",
        size: 0,
        reason: "",
        cloud: image("debian-13-cloud"),
        template: image("debian-13-template"),
      },
      {
        id: "ubuntu-22.04",
        name: "Ubuntu 22.04 LTS",
        until: "2027-06-01",
        offered: true,
        state: "not downloaded",
        file: "",
        size: 0,
        reason: "",
        cloud: image("ubuntu-22.04-cloud"),
      },
    ],
  };
  const plan = {
    subnets: [
      {
        id: 3,
        network: "10.150.20.0/24",
        vlan: { vlanId: 20 },
        gateway: "10.150.20.1",
        dnsServers: [],
        domain: "lab",
        purpose: "servers",
        reserved: [],
        assignments: [],
        nextFree: "10.150.20.5",
        scanning: false,
        unknown: [],
      },
    ],
    vlans: [],
    domains: [],
  };
  const room = {
    members: [
      {
        member: "lab-m2",
        machine: 22,
        free: 3 * 2 ** 30,
        holds: true,
        short: false,
      },
      {
        member: "lab-m1",
        machine: 21,
        free: 0,
        holds: false,
        short: false,
        why: "it has no bridge vmbr0",
      },
    ],
    suggested: "lab-m2",
    reason: "only member that can hold it: 3 GiB not given to running guests",
  };

  test("a container is created on the member Lanvoy suggests, from a system with a template", async () => {
    const requests = renderApp("/clusters/4", [
      session,
      { method: "GET", path: "/clusters/4", status: 200, body: lab },
      { method: "GET", path: "/machines", status: 200, body: [] },
      { method: "GET", path: "/plan", status: 200, body: plan },
      { method: "GET", path: "/catalog", status: 200, body: catalog },
      { method: "GET", path: "/clusters/4/room", status: 200, body: room },
      {
        method: "POST",
        path: "/clusters/4/guests",
        status: 201,
        body: { ...report, change: 41 },
      },
      { method: "GET", path: "/changes/41", status: 200, body: report },
    ]);
    fireEvent.change(await screen.findByLabelText("Kind"), {
      target: { value: "lxc" },
    });
    const systems = (await screen.findByLabelText("System")).textContent;
    expect(systems).toBe("Debian 13");
    fireEvent.change(screen.getByLabelText("Guest name"), {
      target: { value: "cache" },
    });
    fireEvent.change(screen.getByLabelText("Memory, in MiB"), {
      target: { value: "512" },
    });
    const shown = await screen.findByTestId("guest-room");
    expect(shown.textContent).toContain(
      "Lanvoy suggests lab-m2, with the only member that can hold it",
    );
    expect(shown.textContent).toContain(
      "lab-m1: cannot hold it, since it has no bridge vmbr0",
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Preview creating the guest" }),
    );
    await waitFor(() => {
      expect(
        requests.find((r) => r.path === "/api/v1/clusters/4/guests")?.body,
      ).toEqual({
        kind: "lxc",
        release: "debian-13",
        name: "cache",
        cpus: 1,
        memory: 512,
        disk: 8,
        storage: "local-lvm",
        bridge: "vmbr0",
        subnet: 3,
      });
    });
  });

  test("a guest is started, given more memory and a larger disk, and deleted from its page", async () => {
    const app = {
      id: 30,
      systemUuid: "6f1c2a9e-0000-4000-8000-000000000102",
      serialNumber: "",
      osReached: true,
      address: "10.150.20.5",
      state: "built",
      connectedAt: "2026-12-02T10:00:00Z",
      hostName: "app",
      distribution: "debian",
      version: "13",
      kernel: "6.12",
      timeZone: "Etc/UTC",
      products: [],
      approvalForEveryChange: false,
      localUsers: [],
      reachable: true,
      missedReads: 0,
      readError: "",
      maker: "",
      model: "",
      virtualization: "kvm",
      physical: false,
      cluster: {
        id: 4,
        name: "lab",
        host: 22,
        majority: true,
        guest: {
          kind: "qemu",
          id: 102,
          name: "app",
          node: "lab-m2",
          state: "stopped",
          template: false,
          cpus: 1,
          memory: 512 * 2 ** 20,
          disks: [
            {
              name: "scsi0",
              storage: "local-lvm",
              volume: "vm-102-disk-0",
              size: 4 * 2 ** 30,
            },
          ],
          cards: [],
          snapshots: [],
          interfaces: [],
          readAt: "2026-12-02T10:05:00Z",
        },
      },
    };
    const requests = renderApp("/machines/30", [
      session,
      { method: "GET", path: "/machines/30", status: 200, body: app },
      { method: "GET", path: "/history", status: 200, body: [] },
      { method: "POST", path: "/power-on", status: 201, body: { change: 42 } },
      {
        method: "POST",
        path: "/machines/30/resources",
        status: 201,
        body: { change: 43 },
      },
      {
        method: "POST",
        path: "/machines/30/delete",
        status: 201,
        body: { change: 44 },
      },
    ]);
    fireEvent.click(
      await screen.findByRole("button", { name: "Preview starting" }),
    );
    await waitFor(() => {
      expect(requests.find((r) => r.path === "/api/v1/power-on")?.body).toEqual(
        { machines: [30] },
      );
    });
    cleanup();
    const changing = renderApp("/machines/30", [
      session,
      { method: "GET", path: "/machines/30", status: 200, body: app },
      { method: "GET", path: "/history", status: 200, body: [] },
      {
        method: "POST",
        path: "/machines/30/resources",
        status: 201,
        body: { change: 43 },
      },
      {
        method: "POST",
        path: "/machines/30/delete",
        status: 201,
        body: { change: 44 },
      },
    ]);
    fireEvent.change(await screen.findByLabelText("Memory, in MiB"), {
      target: { value: "1024" },
    });
    fireEvent.change(
      screen.getByLabelText("Disk scsi0, in GiB, which only grows"),
      { target: { value: "8" } },
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Preview changing what it is given" }),
    );
    await waitFor(() => {
      expect(
        changing.find((r) => r.path === "/api/v1/machines/30/resources")?.body,
      ).toEqual({ cpus: 1, memory: 1024, disk: 8 });
    });
    cleanup();
    const deleting = renderApp("/machines/30", [
      session,
      { method: "GET", path: "/machines/30", status: 200, body: app },
      { method: "GET", path: "/history", status: 200, body: [] },
      {
        method: "POST",
        path: "/machines/30/delete",
        status: 201,
        body: { change: 44 },
      },
    ]);
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Preview deleting app with its disks",
      }),
    );
    await waitFor(() => {
      expect(deleting.map((r) => r.path)).toContain(
        "/api/v1/machines/30/delete",
      );
    });
  });

  test("a guest is copied, snapshotted, rolled back and moved from its page", async () => {
    const app = {
      id: 30,
      systemUuid: "6f1c2a9e-0000-4000-8000-000000000102",
      serialNumber: "",
      osReached: true,
      address: "10.150.20.5",
      state: "built",
      connectedAt: "2026-12-02T10:00:00Z",
      hostName: "app",
      distribution: "debian",
      version: "13",
      kernel: "6.12",
      timeZone: "Etc/UTC",
      products: [],
      approvalForEveryChange: false,
      localUsers: [],
      reachable: true,
      missedReads: 0,
      readError: "",
      maker: "",
      model: "",
      virtualization: "kvm",
      physical: false,
      cluster: {
        id: 4,
        name: "lab",
        host: 22,
        majority: true,
        guest: {
          kind: "qemu",
          id: 102,
          name: "app",
          node: "lab-m2",
          state: "running",
          template: false,
          cpus: 1,
          memory: 512 * 2 ** 20,
          disks: [
            {
              name: "scsi0",
              storage: "local-lvm",
              volume: "vm-102-disk-0",
              size: 4 * 2 ** 30,
            },
          ],
          cards: [],
          snapshots: [
            {
              name: "before",
              taken: "2026-12-02T09:00:00Z",
              description: "the first",
            },
          ],
          interfaces: [],
          readAt: "2026-12-02T10:05:00Z",
        },
      },
    };
    // The guest's own subnet comes second, so the copy's is not the first by chance.
    const twoSubnets = {
      ...plan,
      subnets: [
        {
          ...plan.subnets[0],
          id: 2,
          network: "10.150.10.0/24",
          vlan: { vlanId: 10 },
          purpose: "office",
        },
        ...plan.subnets,
      ],
    };
    const migration = {
      members: [
        {
          member: "lab-m1",
          machine: 21,
          free: 3 * 2 ** 30,
          holds: true,
          short: false,
        },
      ],
      suggested: "lab-m1",
      reason: "only member that can hold it: 3 GiB not given to running guests",
    };
    // The previews are left unanswered, so the page stays while each is sent.
    const requests = renderApp("/machines/30", [
      session,
      { method: "GET", path: "/machines/30", status: 200, body: app },
      { method: "GET", path: "/history", status: 200, body: [] },
      { method: "GET", path: "/plan", status: 200, body: twoSubnets },
      {
        method: "GET",
        path: "/machines/30/migration",
        status: 200,
        body: migration,
      },
    ]);
    const sent = (path: string) =>
      requests.find((r) => r.method === "POST" && r.path === `/api/v1${path}`);
    const snapshots = await screen.findByTestId("guest-snapshots");
    expect(snapshots.textContent).toContain("before");
    expect(snapshots.textContent).toContain(": the first");
    fireEvent.click(
      screen.getByRole("button", { name: "Preview rolling back to before" }),
    );
    fireEvent.click(
      screen.getByRole("button", {
        name: "Preview deleting the snapshot before",
      }),
    );
    fireEvent.change(screen.getByLabelText("Snapshot name"), {
      target: { value: "second" },
    });
    fireEvent.change(screen.getByLabelText("Description"), {
      target: { value: "before the upgrade" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview taking a snapshot" }),
    );
    await waitFor(() => {
      expect(sent("/machines/30/snapshots")?.body).toEqual({
        name: "second",
        description: "before the upgrade",
      });
    });
    expect(sent("/machines/30/snapshots/before/rollback")).toBeDefined();
    expect(sent("/machines/30/snapshots/before/delete")).toBeDefined();

    fireEvent.change(screen.getByLabelText("Copy's name"), {
      target: { value: "app2" },
    });
    await waitFor(() => {
      expect(
        screen.getByLabelText<HTMLSelectElement>("Subnet of the copy's address")
          .value,
      ).toBe("3");
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Preview copying app" }),
    );
    await waitFor(() => {
      expect(sent("/machines/30/clone")?.body).toEqual({
        name: "app2",
        subnet: 3,
      });
    });

    const room = await screen.findByTestId("migration-room");
    expect(room.textContent).toContain(
      "Lanvoy suggests lab-m1, with the only member that can hold it",
    );
    fireEvent.change(screen.getByLabelText("Member to move it to"), {
      target: { value: "lab-m1" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Preview moving app" }));
    await waitFor(() => {
      expect(sent("/machines/30/migrate")?.body).toEqual({ member: "lab-m1" });
    });
  });
});

describe("a backup server", () => {
  const metal = {
    id: 13,
    systemUuid: "1a2b3c4d-0000-4000-8000-000000000013",
    serialNumber: "",
    osReached: true,
    address: "192.168.150.13",
    state: "built",
    connectedAt: "2026-12-06T10:00:00Z",
    readAt: "2026-12-06T10:05:00Z",
    hostName: "lab-metal",
    distribution: "debian",
    version: "13",
    kernel: "6.17.2-1-pve",
    startedAt: "2026-12-06T09:00:00Z",
    timeZone: "Etc/UTC",
    products: [{ name: "Proxmox Backup Server", version: "4.2.15-1" }],
    approvalForEveryChange: false,
    localUsers: [],
    reachable: true,
    missedReads: 0,
    readError: "",
  };
  const machineAnswer = {
    method: "GET",
    path: "/machines/13",
    status: 200,
    body: metal,
  };
  const attachment: Schemas["BackupAttachment"] = {
    cluster: 2,
    clusterName: "office",
    datastore: "office",
    storage: "lab-metal",
    keyFingerprint: "09:1e:cf:ae",
    keyCreatedAt: "2026-12-06T10:10:00Z",
    keyFor: "Grace Example",
    attached: true,
    keyWaiting: true,
    keyYours: true,
  };
  const server: Schemas["BackupServer"] = {
    machine: 13,
    name: "lab-metal",
    fingerprint: "41:ef:d4",
    connectedAt: "2026-12-06T10:00:00Z",
    readAt: "2026-12-06T10:15:00Z",
    missedReads: 0,
    datastores: [
      {
        name: "office",
        path: "/mnt/datastore/office",
        total: 100 * 2 ** 30,
        used: 85 * 2 ** 30,
        available: 15 * 2 ** 30,
        cluster: "office",
      },
      {
        name: "archive",
        path: "/mnt/datastore/archive",
        total: 0,
        used: 0,
        available: 0,
        error: "unable to open chunk store",
      },
    ],
    attachments: [attachment],
  };

  test("a machine running Proxmox Backup Server offers connecting it as one", async () => {
    const requests = renderApp("/machines/13", [
      session,
      machineAnswer,
      {
        method: "POST",
        path: "/machines/13/backup-server",
        status: 201,
        body: report,
      },
      { method: "GET", path: "/changes/7", status: 200, body: report },
    ]);
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Preview connecting it as a backup server",
      }),
    );
    await waitFor(() => {
      expect(
        requests.some(
          (r) =>
            r.method === "POST" &&
            r.path === "/api/v1/machines/13/backup-server",
        ),
      ).toBe(true);
    });
  });

  test("a connected one shows its datastores and attachments, and attaches to another cluster", async () => {
    const requests = renderApp("/machines/13", [
      session,
      machineAnswer,
      {
        method: "GET",
        path: "/machines/13/backup-server",
        status: 200,
        body: server,
      },
      {
        method: "GET",
        path: "/clusters",
        status: 200,
        body: [
          { id: 2, name: "office" },
          { id: 3, name: "lab" },
        ],
      },
      {
        method: "GET",
        path: "/machines/13/backup-server/pools",
        status: 200,
        body: { pools: ["rpool", "tank"], default: "rpool" },
      },
      {
        method: "POST",
        path: "/machines/13/backup-server/attachments",
        status: 201,
        body: report,
      },
      { method: "GET", path: "/changes/7", status: 200, body: report },
    ]);
    const section = await screen.findByTestId("backup-server");
    const rows = within(section).getAllByRole("row");
    expect(rows[1]?.textContent).toBe(
      "office/mnt/datastore/office85 GiB of 100 GiB used, 85% fullthe cluster office",
    );
    expect(rows[2]?.textContent).toContain(
      "not known: unable to open chunk store",
    );
    expect(screen.getByTestId("backup-attachment").textContent).toContain(
      "Attached to the cluster office as the storage lab-metal, in the datastore office, encrypted with the key 09:1e:cf:ae: its printable copy waits for Grace Example to open it, once.",
    );
    // The clusters it is attached to are not offered again.
    const form = await screen.findByTestId("attach-backup-server");
    await waitFor(() => {
      expect(
        within(form)
          .getAllByRole("option")
          .map((o) => o.textContent),
      ).toEqual(["lab", "rpool, which it runs from", "tank"]);
    });
    fireEvent.change(screen.getByLabelText("ZFS pool for the datastore"), {
      target: { value: "tank" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Preview attaching" }));
    await waitFor(() => {
      expect(
        requests.find(
          (r) =>
            r.method === "POST" &&
            r.path === "/api/v1/machines/13/backup-server/attachments",
        )?.body,
      ).toEqual({
        cluster: 3,
        pool: "tank",
        keepDaily: 7,
        keepWeekly: 4,
        keepMonthly: 6,
      });
    });
  });

  test("the key's printable copy opens once, with its QR code, for the person who attached it", async () => {
    const rows = Array.from({ length: 21 }, (_, y) =>
      "1".repeat(7).padEnd(21, y % 2 === 0 ? "01" : "10"),
    );
    const requests = renderApp("/machines/13", [
      session,
      machineAnswer,
      {
        method: "GET",
        path: "/machines/13/backup-server",
        status: 200,
        body: server,
      },
      { method: "GET", path: "/clusters", status: 200, body: [] },
      {
        method: "POST",
        path: "/machines/13/backup-server/attachments/2/key",
        status: 200,
        body: {
          server: "lab-metal",
          cluster: "office",
          datastore: "office",
          storage: "lab-metal",
          fingerprint: "09:1e:cf:ae",
          createdAt: "2026-12-06T10:10:00Z",
          text: '{\n  "kdf": null,\n  "data": "87mC"\n}',
          qr: rows,
        },
      },
    ]);
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Open the printable copy of the key",
      }),
    );
    const copy = await screen.findByTestId("key-copy");
    expect(within(copy).getByRole("alert").textContent).toContain(
      "This is the only time anyone sees this key.",
    );
    expect(screen.getByTestId("key-fingerprint").textContent).toBe(
      "09:1e:cf:ae",
    );
    expect(screen.getByTestId("key-text").textContent).toBe(
      '{\n  "kdf": null,\n  "data": "87mC"\n}',
    );
    expect(
      within(copy).getByRole("img", { name: "The key as a QR code" }),
    ).toBeTruthy();
    expect(
      requests.filter((r) => r.path.endsWith("/attachments/2/key")).length,
    ).toBe(1);
    fireEvent.click(screen.getByRole("button", { name: "I have kept it" }));
    expect(await screen.findByTestId("backup-server")).toBeTruthy();
    expect(screen.queryByTestId("key-copy")).toBeNull();
  });

  test("a copy opened already says no one sees the key again", async () => {
    renderApp("/machines/13", [
      session,
      machineAnswer,
      {
        method: "GET",
        path: "/machines/13/backup-server",
        status: 200,
        body: server,
      },
      { method: "GET", path: "/clusters", status: 200, body: [] },
      {
        method: "POST",
        path: "/machines/13/backup-server/attachments/2/key",
        status: 410,
        body: {
          message:
            "the printable copy of this key was opened already; no one sees the key again",
        },
      },
    ]);
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Open the printable copy of the key",
      }),
    );
    expect((await screen.findByRole("alert")).textContent).toBe(
      "the printable copy of this key was opened already; no one sees the key again",
    );
  });
});

describe("a cluster's backups", () => {
  const lab: Schemas["Cluster"] = {
    id: 5,
    platformId: "zqkfwcxmnvbydjhgrtsl",
    name: "lab",
    connectedAt: "2026-12-01T10:00:00Z",
    readAt: "2026-12-06T10:05:00Z",
    reachable: true,
    missedReads: 0,
    readError: "",
    status: {
      standalone: false,
      majority: true,
      version: "9.3.1",
      members: [
        {
          name: "lab-m1",
          address: "192.168.150.17",
          online: true,
          cpus: 2,
          cpuUsed: 0.1,
          memory: 4 * 2 ** 30,
          memoryUsed: 2 ** 30,
          disk: 20 * 2 ** 30,
          diskUsed: 5 * 2 ** 30,
          machine: 17,
        },
      ],
      storage: [],
      pools: [],
      volumeGroups: [],
      thinPools: [],
      storageReads: [],
    },
  };
  const guest = (id: number, name: string, guestId: number) => ({
    id,
    systemUuid: `6f1c2a9e-0000-4000-8000-0000000001${String(guestId).slice(-2)}`,
    serialNumber: "",
    osReached: true,
    address: "10.20.0.5",
    state: "built",
    connectedAt: "2026-12-02T10:00:00Z",
    hostName: name,
    distribution: "debian",
    version: "13",
    kernel: "6.12",
    timeZone: "Etc/UTC",
    products: [],
    approvalForEveryChange: false,
    localUsers: [],
    reachable: true,
    missedReads: 0,
    readError: "",
    cluster: {
      id: 5,
      name: "lab",
      host: 17,
      majority: true,
      guest: {
        kind: "qemu",
        id: guestId,
        name,
        node: "lab-m1",
        state: "running",
        template: false,
        cpus: 1,
        memory: 512 * 2 ** 20,
        disks: [],
        cards: [],
        snapshots: [],
        interfaces: [],
        readAt: "2026-12-06T10:05:00Z",
      },
    },
  });
  const backups: Schemas["ClusterBackups"] = {
    retention: [
      {
        server: 13,
        serverName: "lab-metal",
        storage: "metal-pbs",
        datastore: "lab",
        keepDaily: 7,
        keepWeekly: 4,
        keepMonthly: 6,
      },
    ],
    jobs: [
      {
        id: 3,
        name: "nightly",
        server: 13,
        serverName: "lab-metal",
        storage: "metal-pbs",
        days: ["mon", "tue", "wed", "thu", "fri"],
        at: "01:00",
        timeZone: "Etc/UTC",
        schedule: "on Monday to Friday at 01:00 (Etc/UTC)",
        covers: "all",
        guests: [],
        coverText: "every guest of lab",
        covered: ["lab-vm", "lab-ct"],
        nextRun: "2026-12-07T01:00:00Z",
        writtenAt: "2026-12-06T10:00:00Z",
        missedAt: "2026-12-04T01:00:00Z",
        missedWhy: "no member started it within an hour",
      },
    ],
    runs: [
      {
        id: 8,
        job: 3,
        jobName: "nightly",
        member: "lab-m1",
        byLanvoy: false,
        startedAt: "2026-12-05T01:00:00Z",
        endedAt: "2026-12-05T01:03:00Z",
        status: "job errors",
        guests: [
          { guestId: 100, machine: 21, name: "lab-vm", ok: true },
          {
            guestId: 101,
            machine: 22,
            name: "lab-ct",
            ok: false,
            reason: "guest is locked",
          },
        ],
      },
    ],
    unprotected: [
      { machine: 23, name: "scratch", outsideJobs: ["backup-7f3a"] },
    ],
    outsideJobs: [
      {
        id: "backup-7f3a",
        schedule: "sun 03:00",
        storage: "local",
        covers: "scratch",
        enabled: true,
      },
    ],
    guests: [
      {
        machine: 21,
        name: "lab-vm",
        kind: "qemu",
        exists: true,
        built: true,
        count: 2,
        latest: "2026-12-05T01:01:00Z",
        failedVerification: 0,
      },
      {
        machine: 24,
        name: "old-app",
        kind: "qemu",
        exists: false,
        built: true,
        count: 1,
        latest: "2026-11-30T01:01:00Z",
        failedVerification: 1,
      },
    ],
  };
  const vmBackups: Schemas["GuestBackup"][] = [
    {
      server: 13,
      serverName: "lab-metal",
      storage: "metal-pbs",
      kind: "qemu",
      guestId: 100,
      guestName: "lab-vm",
      built: true,
      takenAt: "2026-12-05T01:01:00Z",
      job: 3,
      jobName: "nightly",
      notes: "lab-vm, Lanvoy backup job 3",
      size: 3.2e9,
      encrypted: true,
      keyFingerprint: "09:1e:cf:ae",
      verified: "ok",
      verifiedAt: "2026-12-05T05:00:00Z",
    },
  ];
  const plan = {
    vlans: [],
    subnets: [
      {
        id: 7,
        network: "10.20.0.0/24",
        purpose: "Guests",
        dnsServers: [],
        reserved: [],
        assignments: [],
      },
    ],
  };
  const answers = [
    session,
    { method: "GET", path: "/clusters/5", status: 200, body: lab },
    {
      method: "GET",
      path: "/machines",
      status: 200,
      body: [guest(21, "lab-vm", 100), guest(22, "lab-ct", 101)],
    },
    { method: "GET", path: "/clusters/5/backups", status: 200, body: backups },
    { method: "GET", path: "/plan", status: 200, body: plan },
    {
      method: "POST",
      path: "/clusters/5/backups/jobs",
      status: 201,
      body: report,
    },
    {
      method: "POST",
      path: "/clusters/5/backups/jobs/3/run",
      status: 201,
      body: report,
    },
    {
      method: "POST",
      path: "/clusters/5/backups/jobs/3/delete",
      status: 201,
      body: report,
    },
    {
      method: "POST",
      path: "/clusters/5/backups/retention",
      status: 201,
      body: report,
    },
    { method: "GET", path: "/changes/7", status: 200, body: report },
  ];

  test("its retention, jobs, runs, guests in no job, outside jobs and guests with backups show", async () => {
    renderApp("/clusters/5", answers);
    const section = await screen.findByTestId("cluster-backups");
    expect(section.textContent).toContain(
      "keeps the cluster's backups in the datastore lab, as the storage metal-pbs: 7 daily, 4 weekly, 6 monthly backups of each guest.",
    );
    const job = await within(section).findByTestId("backup-job-nightly");
    expect(job.textContent).toContain(
      `nightly did not run at ${when("2026-12-04T01:00:00Z")}: no member started it within an hour`,
    );
    expect(job.textContent).toContain(
      "on Monday to Friday at 01:00 (Etc/UTC)every guest of lab: lab-vm, lab-ctmetal-pbs, on lab-metal",
    );
    expect(within(section).getByTestId("backup-runs").textContent).toContain(
      "nightlylab-m1its schedulelab-vm backed up; lab-ct failed: guest is locked",
    );
    expect(within(section).getByTestId("unprotected-guests").textContent).toBe(
      "scratch, backed up only by backup-7f3a, made outside Lanvoy",
    );
    expect(within(section).getByTestId("outside-jobs").textContent).toContain(
      "backup-7f3asun 03:00scratchlocalyes",
    );
    expect(
      within(section).getByTestId("backed-up-old-app").textContent,
    ).toContain("old-app, deleted1");
  });

  test("a job is set up, backed up at once and deleted, and the retention changed", async () => {
    const requests = renderApp("/clusters/5", answers);
    const form = await screen.findByTestId("set-up-job");
    fireEvent.change(within(form).getByLabelText("Name"), {
      target: { value: "web" },
    });
    fireEvent.click(within(form).getByLabelText("Saturday"));
    fireEvent.click(within(form).getByLabelText("Sunday"));
    fireEvent.change(within(form).getByLabelText(/^Time/), {
      target: { value: "02:30" },
    });
    fireEvent.change(within(form).getByLabelText("Guests"), {
      target: { value: "guests" },
    });
    fireEvent.click(await within(form).findByLabelText("lab-ct"));
    fireEvent.click(
      within(form).getByRole("button", { name: "Preview setting up" }),
    );
    await waitFor(() => {
      expect(
        requests.find(
          (r) =>
            r.method === "POST" && r.path === "/api/v1/clusters/5/backups/jobs",
        )?.body,
      ).toEqual({
        name: "web",
        server: 13,
        days: ["mon", "tue", "wed", "thu", "fri"],
        at: "02:30",
        covers: "guests",
        guests: [22],
      });
    });
    cleanup();

    const again = renderApp("/clusters/5", answers);
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Preview backing up nightly now",
      }),
    );
    await waitFor(() => {
      expect(
        again.some((r) => r.path === "/api/v1/clusters/5/backups/jobs/3/run"),
      ).toBe(true);
    });
    cleanup();

    const third = renderApp("/clusters/5", answers);
    fireEvent.click(
      await screen.findByRole("button", { name: "Preview deleting nightly" }),
    );
    await waitFor(() => {
      expect(
        third.some(
          (r) => r.path === "/api/v1/clusters/5/backups/jobs/3/delete",
        ),
      ).toBe(true);
    });
    cleanup();

    const fourth = renderApp("/clusters/5", answers);
    const retention = await screen.findByTestId("retention-lab-metal");
    fireEvent.change(within(retention).getByLabelText("Daily"), {
      target: { value: "14" },
    });
    fireEvent.click(
      within(retention).getByRole("button", {
        name: "Preview changing the retention",
      }),
    );
    await waitFor(() => {
      expect(
        fourth.find((r) => r.path === "/api/v1/clusters/5/backups/retention")
          ?.body,
      ).toEqual({ server: 13, keepDaily: 14, keepWeekly: 4, keepMonthly: 6 });
    });
  });

  test("a guest's backups restore over it from its page, or as a new guest", async () => {
    const requests = renderApp("/machines/21", [
      session,
      {
        method: "GET",
        path: "/machines/21",
        status: 200,
        body: guest(21, "lab-vm", 100),
      },
      { method: "GET", path: "/history", status: 200, body: [] },
      { method: "GET", path: "/plan", status: 200, body: plan },
      {
        method: "GET",
        path: "/clusters/5/backups/guests/21",
        status: 200,
        body: vmBackups,
      },
      {
        method: "POST",
        path: "/clusters/5/backups/guests/21/restore",
        status: 201,
        body: report,
      },
      { method: "GET", path: "/changes/7", status: 200, body: report },
    ]);
    const table = await screen.findByTestId("guest-backups-21");
    expect(within(table).getAllByRole("row")[1]?.textContent).toContain(
      `${when("2026-12-05T01:01:00Z")}metal-pbs, on lab-metalnightly3.2 GByesok, ${when("2026-12-05T05:00:00Z")}`,
    );
    fireEvent.click(
      within(table).getByRole("button", {
        name: `Preview restoring lab-vm over itself from ${when("2026-12-05T01:01:00Z")}`,
      }),
    );
    await waitFor(() => {
      expect(
        requests.find(
          (r) => r.path === "/api/v1/clusters/5/backups/guests/21/restore",
        )?.body,
      ).toEqual({ server: 13, takenAt: "2026-12-05T01:01:00Z" });
    });
    cleanup();

    const again = renderApp("/machines/21", [
      session,
      {
        method: "GET",
        path: "/machines/21",
        status: 200,
        body: guest(21, "lab-vm", 100),
      },
      { method: "GET", path: "/history", status: 200, body: [] },
      { method: "GET", path: "/plan", status: 200, body: plan },
      {
        method: "GET",
        path: "/clusters/5/backups/guests/21",
        status: 200,
        body: vmBackups,
      },
      {
        method: "POST",
        path: "/clusters/5/backups/guests/21/restore",
        status: 201,
        body: report,
      },
      { method: "GET", path: "/changes/7", status: 200, body: report },
    ]);
    fireEvent.click(
      await screen.findByRole("button", {
        name: `Restore lab-vm as a new guest from ${when("2026-12-05T01:01:00Z")}`,
      }),
    );
    const form = await screen.findByTestId("restore-as-new");
    fireEvent.change(within(form).getByLabelText("New guest's name"), {
      target: { value: "lab-vm2" },
    });
    await waitFor(() => {
      expect(within(form).getAllByRole("option")).toHaveLength(1);
    });
    fireEvent.click(
      within(form).getByRole("button", {
        name: "Preview restoring lab-vm as a new guest",
      }),
    );
    await waitFor(() => {
      expect(
        again.find(
          (r) => r.path === "/api/v1/clusters/5/backups/guests/21/restore",
        )?.body,
      ).toEqual({
        server: 13,
        takenAt: "2026-12-05T01:01:00Z",
        asNew: true,
        name: "lab-vm2",
        subnet: 7,
      });
    });
  });
});
