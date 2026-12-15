import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { describe, expect, onTestFinished, test, vi } from "vitest";

import type { Schemas } from "../api/client";
import { renderApp, session } from "../test-app";
import { NoteText } from "./NoteText";

const web = "workload:1:shop:Deployment:web";

const trace: Schemas["Trace"] = {
  thing: { thing: web, name: "shop/web" },
  tiers: [
    {
      name: "This",
      this: true,
      boxes: [
        {
          thing: web,
          name: "shop/web",
          kind: "deployment on lab",
          state: "2 of 2 ready",
          level: "ok",
          details: [],
          noted: true,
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
          details: [],
          noted: true,
        },
      ],
    },
  ],
};

const note: Schemas["Note"] = {
  thing: web,
  name: "shop/web",
  kind: "deployment on lab",
  text: "Two replicas.\n- the second crashes on **Mondays**",
  version: 1,
  editedBy: "Grace Example",
  editedAt: "2026-12-10T10:00:00Z",
};

function traceAnswers(put: { status: number; body: unknown }) {
  return [
    session,
    { method: "GET", path: "/trace", status: 200, body: trace },
    { method: "GET", path: "/note", status: 200, body: note },
    { method: "PUT", path: "/note", ...put },
  ];
}

async function edit(text: string) {
  fireEvent.click(await screen.findByRole("button", { name: "Edit the note" }));
  fireEvent.change(screen.getByLabelText("Note on shop/web"), {
    target: { value: text },
  });
}

describe("a note", () => {
  test("renders its subset of Markdown as page elements, never as HTML", () => {
    const { container } = render(
      <NoteText
        text={[
          "# Restarting",
          "## Before",
          "Ask **Grace**, or *Ada*, then run `systemctl restart web`.",
          "Second line, same paragraph: see https://wiki.lab/web.",
          "",
          "- one",
          "- [the runbook](https://wiki.lab/runbook)",
          "",
          "3. three",
          "4. four",
          "",
          "```",
          "sudo systemctl restart web",
          "```",
          "[a trap](javascript:alert(1)) <b>not bold</b>",
        ].join("\n")}
      />,
    );
    expect(screen.getByRole("heading", { level: 3 }).textContent).toBe(
      "Restarting",
    );
    expect(screen.getByRole("heading", { level: 4 }).textContent).toBe(
      "Before",
    );
    expect(container.querySelector("strong")?.textContent).toBe("Grace");
    expect(container.querySelector("em")?.textContent).toBe("Ada");
    expect(container.querySelector("p code")?.textContent).toBe(
      "systemctl restart web",
    );
    expect(container.querySelector("p br")).not.toBeNull();
    expect(
      screen
        .getByRole("link", { name: "https://wiki.lab/web" })
        .getAttribute("href"),
    ).toBe("https://wiki.lab/web");
    expect(
      screen.getByRole("link", { name: "the runbook" }).getAttribute("href"),
    ).toBe("https://wiki.lab/runbook");
    expect(container.querySelector("ul")?.children).toHaveLength(2);
    expect(container.querySelector("ol")?.getAttribute("start")).toBe("3");
    expect(container.querySelector("pre code")?.textContent).toBe(
      "sudo systemctl restart web",
    );
    // Other links and HTML stay as written.
    expect(screen.queryByRole("link", { name: "a trap" })).toBeNull();
    expect(container.querySelector("b")).toBeNull();
    expect(container.textContent).toContain(
      "[a trap](javascript:alert(1)) <b>not bold</b>",
    );
  });

  test("shows on its thing's trace, marked on the boxes of things with notes, and saves an edit from its version", async () => {
    const requests = renderApp(
      `/trace?thing=${encodeURIComponent(web)}`,
      traceAnswers({ status: 200, body: { ...note, version: 2 } }),
    );
    const box = await screen.findByRole("region", { name: "Note" });
    expect(within(box).getByText("Mondays").tagName).toBe("STRONG");
    expect(box.textContent).toContain("Version 1, saved by Grace Example");
    expect(
      screen.getByRole("img", { name: "k3s-node has a note" }),
    ).toBeTruthy();
    await edit("Two replicas.\n\n# Restart\nAsk Grace.");
    fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    expect(
      within(screen.getByLabelText("Preview")).getByRole("heading", {
        name: "Restart",
      }),
    ).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Save the note" }));
    await waitFor(() => {
      expect(requests.find((r) => r.method === "PUT")).toBeDefined();
    });
    const put = requests.find((r) => r.method === "PUT");
    expect(put?.query).toBe(`?thing=${encodeURIComponent(web)}`);
    expect(put?.body).toEqual({
      text: "Two replicas.\n\n# Restart\nAsk Grace.",
      from: 1,
      confirmed: false,
    });
    expect(
      await screen.findByRole("button", { name: "Edit the note" }),
    ).toBeTruthy();
  });

  test("that looks like it holds a secret says what, and that the history keeps it, before Save anyway", async () => {
    const requests = renderApp(
      `/trace?thing=${encodeURIComponent(web)}`,
      traceAnswers({
        status: 422,
        body: {
          message: "the note looks like it holds a secret",
          findings: [{ line: 2, what: "a value given to “password”" }],
        },
      }),
    );
    await edit("Two replicas.\nroot password=Summer2026");
    fireEvent.click(screen.getByRole("button", { name: "Save the note" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain(
      "the history keeps every version: only an admin can redact one later",
    );
    expect(alert.textContent).toContain("Line 2: a value given to “password”");
    fireEvent.click(within(alert).getByRole("button", { name: "Save anyway" }));
    await waitFor(() => {
      expect(requests.filter((r) => r.method === "PUT")).toHaveLength(2);
    });
    expect(requests.filter((r) => r.method === "PUT")[1]?.body).toEqual({
      text: "Two replicas.\nroot password=Summer2026",
      from: 1,
      confirmed: true,
    });
  });

  test("saved by someone else since shows their version, keeping the person's own text", async () => {
    const requests = renderApp(
      `/trace?thing=${encodeURIComponent(web)}`,
      traceAnswers({
        status: 409,
        body: {
          message: "Ada Example saved this note since, as version 2",
          current: { ...note, text: "Three replicas now.", version: 2 },
        },
      }),
    );
    await edit("Mine.");
    fireEvent.click(screen.getByRole("button", { name: "Save the note" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain(
      "Ada Example saved this note since, as version 2.",
    );
    expect(within(alert).getByLabelText("Version 2").textContent).toBe(
      "Three replicas now.",
    );
    expect(
      screen.getByLabelText<HTMLTextAreaElement>("Note on shop/web").value,
    ).toBe("Mine.");
    expect(
      screen.getByRole<HTMLButtonElement>("button", { name: "Save the note" })
        .disabled,
    ).toBe(true);
    fireEvent.click(
      within(alert).getByRole("button", {
        name: "Keep my text, over version 2",
      }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Save the note" }));
    await waitFor(() => {
      expect(requests.filter((r) => r.method === "PUT")).toHaveLength(2);
    });
    expect(requests.filter((r) => r.method === "PUT")[1]?.body).toEqual({
      text: "Mine.",
      from: 2,
      confirmed: false,
    });
  });
});

describe("the Notes page", () => {
  test("shows the company's note first, then every note, with a filter", async () => {
    renderApp("/notes", [
      session,
      {
        method: "GET",
        path: "/notes",
        status: 200,
        body: [
          {
            ...note,
            thing: "company",
            name: "the company",
            kind: "company",
            text: "Escalate to Grace.",
            level: "ok",
          },
          { ...note, level: "attention" },
          {
            ...note,
            thing: "vlan:2",
            name: "VLAN 20, servers",
            kind: "VLAN",
            text: "Trunked to the core switch.",
            level: "ok",
          },
        ],
      },
    ]);
    expect(
      await screen.findByRole("region", { name: "The company's note" }),
    ).toBeTruthy();
    expect(
      (await screen.findAllByRole("article")).map((a) =>
        a.getAttribute("aria-label"),
      ),
    ).toEqual(["The note on shop/web", "The note on VLAN 20, servers"]);
    fireEvent.change(screen.getByLabelText("Filter"), {
      target: { value: "TRUNKED" },
    });
    expect(
      screen.getAllByRole("article").map((a) => a.getAttribute("aria-label")),
    ).toEqual(["The note on VLAN 20, servers"]);
    expect(
      screen
        .getByRole("link", { name: "VLAN 20, servers" })
        .getAttribute("href"),
    ).toBe("/trace?thing=vlan%3A2");
  });

  test("opens a version from the history, with the one before", async () => {
    renderApp("/history", [
      session,
      {
        method: "GET",
        path: "/history",
        status: 200,
        body: [
          {
            at: "2026-12-10T10:00:00Z",
            kind: "note edit",
            who: "Ada Example",
            noteVersion: 7,
            summary: "Edited the note on lab-1: 2 lines, was 1",
          },
        ],
      },
      { method: "GET", path: "/people", status: 200, body: [] },
      {
        method: "GET",
        path: "/note-versions/7",
        status: 200,
        body: {
          id: 7,
          thing: "machine:3",
          thingName: "lab-1",
          text: "Runs the shop.\nAsk Grace.",
          previous: "Runs the shop.",
          version: 2,
          who: "Ada Example",
          at: "2026-12-10T10:00:00Z",
          warned: true,
        },
      },
    ]);
    fireEvent.click(await screen.findByRole("link", { name: "note edit" }));
    expect(
      await screen.findByRole("heading", {
        name: "Version 2 of the note on lab-1",
      }),
    ).toBeTruthy();
    expect(screen.getByText(/Saved past a warning/)).toBeTruthy();
    expect(screen.getByText("The version before")).toBeTruthy();
    expect(
      screen.getByRole("link", { name: "Open lab-1" }).getAttribute("href"),
    ).toBe("/machines/3");
  });
});

describe("a note's version", () => {
  const version = {
    id: 7,
    thing: "machine:3",
    thingName: "lab-1",
    text: "Runs the shop.\nroot password=Summer2026",
    previous: "Runs the shop.",
    version: 2,
    who: "Ada Example",
    at: "2026-12-10T10:00:00Z",
    warned: true,
    current: false,
  };
  const change = {
    change: 12,
    requestedBy: { id: 1, name: "Grace Example" },
    state: "previewed",
    undoes: 0,
    approvalReasons: ["it changes access"],
    runs: [],
    steps: [
      {
        position: 1,
        name: "Redact version 2 of the note on lab-1",
        stops: [],
        destroys: [],
        undoable: false,
        result: "not run",
        reason: "",
      },
    ],
  };

  test("an earlier one an admin redacts, previewed as a change", async () => {
    const requests = renderApp("/notes/versions/7", [
      session,
      { method: "GET", path: "/note-versions/7", status: 200, body: version },
      {
        method: "POST",
        path: "/note-versions/7/redact",
        status: 201,
        body: change,
      },
      { method: "GET", path: "/changes/12", status: 200, body: change },
    ]);
    expect((await screen.findByTestId("redact")).textContent).toContain(
      "must still be changed wherever it is used",
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Preview the redaction" }),
    );
    await waitFor(() => {
      expect(
        requests.some(
          (r) =>
            r.method === "POST" && r.path === "/api/v1/note-versions/7/redact",
        ),
      ).toBe(true);
    });
    expect(
      await screen.findByText("Redact version 2 of the note on lab-1"),
    ).toBeTruthy();
  });

  test("redacted shows the change in place of its text, and offers nothing", async () => {
    renderApp("/notes/versions/7", [
      session,
      {
        method: "GET",
        path: "/note-versions/7",
        status: 200,
        body: { ...version, text: "", redactedBy: 12 },
      },
    ]);
    const line = await screen.findByTestId("redacted");
    expect(line.textContent).toBe("Redacted, as change 12 records.");
    expect(
      screen.getByRole("link", { name: "change 12" }).getAttribute("href"),
    ).toBe("/changes/12");
    expect(document.body.textContent).not.toContain("Summer2026");
    expect(screen.queryByTestId("redact")).toBeNull();
  });

  test("open as a redaction runs, shows it once the note's event comes", async () => {
    const sockets: { onmessage: ((e: { data: string }) => void) | null }[] = [];
    vi.stubGlobal(
      "WebSocket",
      class {
        onopen: (() => void) | null = null;
        onmessage: ((e: { data: string }) => void) | null = null;
        onclose: (() => void) | null = null;
        constructor() {
          sockets.push(this);
        }
        close() {
          // Nothing to end.
        }
      },
    );
    const answer = {
      method: "GET",
      path: "/note-versions/7",
      status: 200,
      body: version as object,
    };
    renderApp("/notes/versions/7", [session, answer]);
    await screen.findByText(/root password=Summer2026/);
    answer.body = { ...version, text: "", redactedBy: 12 };
    act(() => {
      for (const s of sockets) {
        s.onmessage?.({ data: JSON.stringify({ kind: "note", id: 0 }) });
      }
    });
    expect((await screen.findByTestId("redacted")).textContent).toContain(
      "change 12",
    );
  });

  test("the current one offers no redaction", async () => {
    renderApp("/notes/versions/7", [
      session,
      {
        method: "GET",
        path: "/note-versions/7",
        status: 200,
        body: { ...version, current: true },
      },
    ]);
    await screen.findByRole("heading", {
      name: "Version 2 of the note on lab-1",
    });
    expect(screen.queryByTestId("redact")).toBeNull();
  });

  test("after a redacted one shows the change as the version before, and offers an engineer nothing", async () => {
    renderApp("/notes/versions/8", [
      { ...session, body: { ...session.body, role: "engineer" } },
      {
        method: "GET",
        path: "/note-versions/8",
        status: 200,
        body: {
          ...version,
          id: 8,
          version: 3,
          previous: "",
          previousRedactedBy: 12,
          text: "Runs the shop.",
          warned: false,
        },
      },
    ]);
    fireEvent.click(await screen.findByText("The version before"));
    expect(screen.getByTestId("redacted").textContent).toContain("change 12");
    expect(screen.queryByTestId("redact")).toBeNull();
  });
});

describe("the documentation", () => {
  test("lists its pages beside the one read, framed without scripts, in Lanvoy's theme", async () => {
    window.localStorage.setItem("lanvoy-theme", "dark");
    renderApp("/documentation/machine-3", [
      session,
      {
        method: "GET",
        path: "/documentation",
        status: 200,
        body: [
          {
            name: "Company",
            pages: [
              { page: "overview", title: "Overview" },
              { page: "plan", title: "Address plan" },
            ],
          },
          {
            name: "Machines in no cluster",
            pages: [
              { page: "machine-3", title: "lab-1", kind: "virtual machine" },
            ],
          },
        ],
      },
    ]);
    const index = await screen.findByRole("navigation", {
      name: "The documentation's pages",
    });
    expect(
      (await within(index).findAllByRole("region")).map((r) =>
        r.getAttribute("aria-label"),
      ),
    ).toEqual(["Company", "Machines in no cluster"]);
    const current = within(index).getByRole("link", { name: "lab-1" });
    expect(current.getAttribute("aria-current")).toBe("page");
    expect(
      within(index)
        .getByRole("link", { name: "Address plan" })
        .getAttribute("href"),
    ).toBe("/documentation/plan");
    const frame = await screen.findByTitle("The documentation's page: lab-1");
    expect(frame.getAttribute("src")).toBe(
      "/api/v1/documentation/machine-3?theme=dark",
    );
    expect(frame.getAttribute("sandbox")).toBe(
      "allow-top-navigation-by-user-activation",
    );
    window.localStorage.removeItem("lanvoy-theme");
  });
});

describe("the documentation's export", () => {
  const index = {
    method: "GET",
    path: "/documentation",
    status: 200,
    body: [
      { name: "Company", pages: [{ page: "overview", title: "Overview" }] },
    ],
  };

  test("downloads the whole documentation, or says why an export is refused", async () => {
    const saved: string[] = [];
    const real = {
      create: Object.getOwnPropertyDescriptor(URL, "createObjectURL"),
      revoke: Object.getOwnPropertyDescriptor(URL, "revokeObjectURL"),
    };
    const click = vi
      .spyOn(HTMLAnchorElement.prototype, "click")
      .mockImplementation(function (this: HTMLAnchorElement) {
        saved.push(this.download);
      });
    onTestFinished(() => {
      click.mockRestore();
      for (const [name, descriptor] of Object.entries({
        createObjectURL: real.create,
        revokeObjectURL: real.revoke,
      })) {
        if (descriptor) {
          Object.defineProperty(URL, name, descriptor);
        } else {
          Reflect.deleteProperty(URL, name);
        }
      }
    });
    Object.defineProperty(URL, "createObjectURL", {
      configurable: true,
      value: () => "blob:lanvoy",
    });
    Object.defineProperty(URL, "revokeObjectURL", {
      configurable: true,
      value: () => undefined,
    });
    const requests = renderApp("/documentation/overview", [
      session,
      index,
      {
        method: "GET",
        path: "/documentation/archive/html",
        status: 200,
        body: "zip",
        headers: {
          "Content-Disposition":
            'attachment; filename="lanvoy-documentation-2026-12-13.zip"',
        },
      },
      {
        method: "GET",
        path: "/documentation/overview/download/markdown",
        status: 422,
        body: {
          message:
            "the export is refused: overview.md holds a mail server's password Lanvoy keeps",
        },
      },
    ]);
    fireEvent.click(
      await screen.findByRole("button", { name: "Download as HTML" }),
    );
    await waitFor(() => {
      expect(saved).toEqual(["lanvoy-documentation-2026-12-13.zip"]);
    });
    expect(
      requests.some((r) => r.path === "/api/v1/documentation/archive/html"),
    ).toBe(true);
    fireEvent.click(
      screen.getByRole("button", { name: "This page as Markdown" }),
    );
    expect((await screen.findByRole("alert")).textContent).toBe(
      "the export is refused: overview.md holds a mail server's password Lanvoy keeps",
    );
  });

  test("is set up by an admin, the file server's host key confirmed before the preview", async () => {
    const requests = renderApp("/documentation-export", [
      session,
      {
        method: "GET",
        path: "/documentation-export",
        status: 200,
        body: {
          publicKey: "ssh-ed25519 AAAAexport lanvoy-documentation-export",
          keepDays: 14,
          state: {},
        },
      },
      {
        method: "POST",
        path: "/documentation-export/host-key",
        status: 200,
        body: { hostKey: "ssh-ed25519 AAAAhost", fingerprint: "SHA256:host" },
      },
      {
        method: "POST",
        path: "/documentation-export",
        status: 201,
        body: { change: 9 },
      },
    ]);
    expect(
      await screen.findByText("The daily export is not set up."),
    ).toBeTruthy();
    expect(
      screen
        .getByRole("navigation", { name: "Lanvoy" })
        .querySelector('a[href="/documentation-export"]')?.textContent,
    ).toBe("Documentation export");
    expect(screen.getByTestId("export-key").textContent).toBe(
      "ssh-ed25519 AAAAexport lanvoy-documentation-export",
    );
    fireEvent.change(
      screen.getByLabelText("File server, such as files.example.com"),
      {
        target: { value: "lab-1" },
      },
    );
    fireEvent.change(screen.getByLabelText("User"), {
      target: { value: "docs" },
    });
    const previewButton = screen.getByRole<HTMLButtonElement>("button", {
      name: "Preview",
    });
    expect(previewButton.disabled).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Read the host key" }));
    expect((await screen.findByTestId("export-host-key")).textContent).toBe(
      "SHA256:host",
    );
    fireEvent.click(screen.getByLabelText(/lab-1's host key is/));
    expect(previewButton.disabled).toBe(false);
    fireEvent.click(previewButton);
    await waitFor(() => {
      expect(
        requests.find(
          (r) =>
            r.method === "POST" && r.path === "/api/v1/documentation-export",
        )?.body,
      ).toEqual({
        enabled: true,
        at: "02:30",
        kind: "sftp",
        host: "lab-1",
        port: 22,
        username: "docs",
        folder: "",
        hostKey: "ssh-ed25519 AAAAhost",
      });
    });
  });
});
