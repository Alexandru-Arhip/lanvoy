import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";

import type { Schemas } from "../api/client";
import { type Answer, renderApp, session } from "../test-app";

const minutesAgo = (n: number) =>
  new Date(Date.now() - n * 60_000).toISOString();

const pool: Schemas["Flag"] = {
  subject: "pool health:4:pve1:tank",
  kind: "pool health",
  level: "act now",
  message: "The pool tank is degraded: /dev/vdc is REMOVED.",
  raisedAt: minutesAgo(10),
  thing: { kind: "cluster", id: 4, name: "office" },
};
const updates: Schemas["Flag"] = {
  subject: "security updates:1",
  kind: "security updates",
  level: "attention",
  message: "9 security updates wait.",
  raisedAt: minutesAgo(120),
  thing: { kind: "machine", id: 1, name: "lab-1" },
};
const backups: Schemas["Flag"] = {
  subject: "backups",
  kind: "backups",
  level: "act now",
  message: "Lanvoy is not backed up: no backup destination is set.",
  raisedAt: minutesAgo(30),
  thing: { kind: "backups", name: "Lanvoy's backups" },
};
const warranty: Schemas["Flag"] = {
  subject: "warranty:7",
  kind: "warranty",
  level: "attention",
  message: "The warranty of sw-core ends on 2027-01-15.",
  raisedAt: minutesAgo(3 * 24 * 60),
  thing: { kind: "asset", id: 7, name: "sw-core" },
  acknowledgment: {
    person: 2,
    name: "Ada Example",
    at: minutesAgo(60),
    note: "Renewal ordered.",
    level: "attention",
  },
};
const mine: Schemas["Flag"] = {
  subject: "unknown addresses:3",
  kind: "unknown addresses",
  level: "attention",
  message: "An address in use outside the address plan: 192.168.150.77.",
  raisedAt: minutesAgo(26 * 60),
  thing: { kind: "subnet", id: 3, name: "192.168.150.0/24" },
  acknowledgment: {
    person: 1,
    name: "Grace Example",
    at: minutesAgo(5),
    note: "A test laptop, gone by Monday.",
    level: "attention",
  },
};

const flagsAnswer = (body: Schemas["Flag"][]): Answer => ({
  method: "GET",
  path: "/flags",
  status: 200,
  body,
});

const engineer = {
  ...session,
  body: { ...session.body, person: 3, name: "Alan Example", role: "engineer" },
};

/** The flags' messages in a section, in order. */
function messages(section: HTMLElement): string[] {
  return within(section)
    .getAllByRole("listitem")
    .map((li) => li.querySelector(".what")?.firstChild?.textContent ?? "");
}

describe("the flags page", () => {
  test("new flags come first, act now above attention, then the acknowledged ones with their notes", async () => {
    renderApp("/flags", [
      session,
      flagsAnswer([pool, backups, updates, warranty, mine]),
    ]);

    const fresh = await screen.findByRole("region", { name: "New" });
    expect(messages(fresh)).toEqual([
      pool.message,
      backups.message,
      updates.message,
    ]);
    const first = within(fresh).getAllByRole("listitem")[0];
    expect(first?.textContent).toContain("Act now");
    expect(first?.textContent).toContain("10 minutes ago");
    expect(
      within(fresh).getByRole("link", { name: "office" }).getAttribute("href"),
    ).toBe("/clusters/4");
    expect(
      within(fresh).getByRole("link", { name: "lab-1" }).getAttribute("href"),
    ).toBe("/machines/1");
    expect(
      within(fresh)
        .getByRole("link", { name: "Lanvoy's backups" })
        .getAttribute("href"),
    ).toBe("/backups");

    const acknowledged = screen.getByRole("region", {
      name: "Acknowledged, until their condition ends",
    });
    expect(messages(acknowledged)).toEqual([warranty.message, mine.message]);
    expect(acknowledged.textContent).toContain(
      "Acknowledged by Ada Example 1 hour ago: “Renewal ordered.”",
    );
    expect(
      within(acknowledged)
        .getByRole("link", { name: "sw-core" })
        .getAttribute("href"),
    ).toBe("/inventory/7");
    expect(
      screen.getByText(
        /2 new act-now flags · 1 new attention flag · 2 acknowledged/,
      ),
    ).toBeDefined();

    // The top bar counts new flags only.
    const top = screen.getByRole("banner");
    expect(within(top).getByRole("link", { name: "2 act now" })).toBeDefined();
    expect(
      within(top)
        .getByRole("link", { name: "1 attention" })
        .getAttribute("href"),
    ).toBe("/flags?level=attention");
  });

  test("the filters narrow the list and stay in the page's address", async () => {
    const requests = renderApp("/flags?level=attention", [
      session,
      flagsAnswer([pool, backups, updates, warranty, mine]),
    ]);

    const fresh = await screen.findByRole("region", { name: "New" });
    expect(messages(fresh)).toEqual([updates.message]);
    const filters = screen.getByRole("search", { name: "Filter the flags" });
    expect(
      within(filters).getByLabelText<HTMLSelectElement>("Level").value,
    ).toBe("attention");

    fireEvent.change(within(filters).getByLabelText("Level"), {
      target: { value: "" },
    });
    fireEvent.change(within(filters).getByLabelText("Kind"), {
      target: { value: "warranty" },
    });
    await waitFor(() => {
      expect(requests.router.state.location.search).toEqual({
        kind: "warranty",
      });
    });
    expect(screen.queryByRole("region", { name: "New" })).toBeNull();
    expect(
      messages(
        screen.getByRole("region", {
          name: "Acknowledged, until their condition ends",
        }),
      ),
    ).toEqual([warranty.message]);

    fireEvent.change(within(filters).getByLabelText("Kind"), {
      target: { value: "" },
    });
    fireEvent.change(within(filters).getByLabelText("Search"), {
      target: { value: "LAPTOP" },
    });
    await waitFor(() => {
      expect(requests.router.state.location.search).toEqual({ q: "LAPTOP" });
    });
    expect(screen.queryByRole("region", { name: "New" })).toBeNull();
    expect(screen.getByText(mine.message)).toBeDefined();

    fireEvent.change(within(filters).getByLabelText("Thing"), {
      target: { value: "office" },
    });
    expect(
      await screen.findByText("No flag matches these filters."),
    ).toBeDefined();
  });

  test("acknowledging opens the side panel, which asks for the note", async () => {
    const requests = renderApp("/flags", [
      session,
      flagsAnswer([pool]),
      { method: "POST", path: "/flags/acknowledgments", status: 204 },
    ]);

    const open = await screen.findByRole("button", { name: "Acknowledge" });
    open.focus();
    fireEvent.click(open);
    let panel = screen.getByRole("dialog", { name: pool.message });
    const note = within(panel).getByRole("textbox", { name: /Note/ });
    expect(document.activeElement).toBe(note);
    expect(panel.textContent).toContain(
      "Act now on office, raised 10 minutes ago.",
    );
    expect(panel.textContent).toContain(
      "no longer counts as new, and is not emailed",
    );

    // Escape closes it, and focus goes back to the button.
    fireEvent.keyDown(note, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(open);

    fireEvent.click(open);
    panel = screen.getByRole("dialog", { name: pool.message });
    // The keyboard stays inside the panel.
    const submit = within(panel).getByRole("button", { name: "Acknowledge" });
    submit.focus();
    fireEvent.keyDown(submit, { key: "Tab" });
    expect(document.activeElement).toBe(
      within(panel).getByRole("textbox", { name: /Note/ }),
    );
    fireEvent.keyDown(document.activeElement as HTMLElement, {
      key: "Tab",
      shiftKey: true,
    });
    expect(document.activeElement).toBe(submit);

    fireEvent.change(within(panel).getByRole("textbox", { name: /Note/ }), {
      target: { value: "The disk is ordered, arrives Friday." },
    });
    fireEvent.click(submit);
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).toBeNull();
    });
    expect(
      requests.find(
        (r) =>
          r.method === "POST" && r.path === "/api/v1/flags/acknowledgments",
      )?.body,
    ).toEqual({
      subject: pool.subject,
      note: "The disk is ordered, arrives Friday.",
    });
  });

  test("a refused acknowledgment keeps the panel open with the reason", async () => {
    renderApp("/flags", [
      session,
      flagsAnswer([pool]),
      {
        method: "POST",
        path: "/flags/acknowledgments",
        status: 404,
        body: { message: "this flag has cleared" },
      },
    ]);
    fireEvent.click(await screen.findByRole("button", { name: "Acknowledge" }));
    const panel = screen.getByRole("dialog");
    fireEvent.change(within(panel).getByRole("textbox", { name: /Note/ }), {
      target: { value: "Ordered." },
    });
    fireEvent.click(within(panel).getByRole("button", { name: "Acknowledge" }));
    expect((await within(panel).findByRole("alert")).textContent).toBe(
      "this flag has cleared",
    );
  });

  test("whoever acknowledged a flag, or an admin, withdraws it", async () => {
    const requests = renderApp("/flags", [
      session,
      flagsAnswer([warranty, mine]),
      { method: "DELETE", path: "/flags/acknowledgments", status: 204 },
    ]);
    const acknowledged = await screen.findByRole("region", {
      name: "Acknowledged, until their condition ends",
    });
    const [withdraw, other] = within(acknowledged).getAllByRole("button", {
      name: "Withdraw",
    });
    expect(withdraw).toBeDefined();
    expect(other).toBeDefined();
    expect(
      screen.getByRole("link", { name: "Email settings" }).getAttribute("href"),
    ).toBe("/email");
    fireEvent.click(withdraw ?? acknowledged);
    await waitFor(() => {
      expect(
        requests.find(
          (r) =>
            r.method === "DELETE" && r.path === "/api/v1/flags/acknowledgments",
        )?.query,
      ).toBe("?subject=warranty%3A7");
    });
  });

  test("an engineer withdraws only their own acknowledgments, and sees no email settings", async () => {
    renderApp("/flags", [
      engineer,
      flagsAnswer([
        warranty,
        {
          ...mine,
          acknowledgment: {
            person: 3,
            name: "Alan Example",
            at: minutesAgo(5),
            note: "A test laptop, gone by Monday.",
            level: "attention",
          },
        },
      ]),
    ]);
    const acknowledged = await screen.findByRole("region", {
      name: "Acknowledged, until their condition ends",
    });
    expect(
      within(acknowledged).getAllByRole("button", { name: "Withdraw" }),
    ).toHaveLength(1);
    expect(screen.queryByRole("link", { name: "Email settings" })).toBeNull();
  });

  test("one on the Lanvoy machine names it, with no page to open", async () => {
    renderApp("/flags", [
      session,
      flagsAnswer([
        {
          ...backups,
          subject: "lanvoy machine",
          kind: "lanvoy machine",
          level: "attention",
          message:
            "The Lanvoy machine falls short of its production requirements. 4 GB of memory; production needs 8 GB. An evaluation can leave this flag.",
          thing: { kind: "Lanvoy machine", name: "the Lanvoy machine" },
        },
      ]),
    ]);
    const item = await screen.findByText(
      /4 GB of memory; production needs 8 GB/,
    );
    const flag = item.closest("li");
    expect(flag?.textContent).toContain("the Lanvoy machine");
    expect(
      within(flag as HTMLElement).queryByRole("link", {
        name: "the Lanvoy machine",
      }),
    ).toBeNull();
  });

  test("with no flags, the page says nothing needs someone", async () => {
    renderApp("/flags", [session, flagsAnswer([])]);
    expect(
      await screen.findByText("No flags: nothing needs someone now."),
    ).toBeDefined();
  });
});

const mailSettings: Schemas["MailSettings"] = {
  host: "mail.example.com",
  port: 587,
  security: "starttls",
  hasAuthority: false,
  username: "lanvoy",
  sender: "lanvoy@example.com",
  recipients: ["ops@example.com", "grace@example.com"],
  link: "https://lanvoy.example.com",
};

describe("the email page", () => {
  test("an admin sets up email, the port following the connection chosen", async () => {
    const requests = renderApp("/email", [
      session,
      { method: "GET", path: "/mail", status: 200, body: {} },
      {
        method: "POST",
        path: "/mail",
        status: 201,
        body: { change: 12, steps: [], approvalReasons: [] },
      },
      {
        method: "GET",
        path: "/changes/12",
        status: 200,
        body: {},
      },
    ]);

    expect((await screen.findByTestId("mail-settings")).textContent).toBe(
      "Email is not set up.",
    );
    expect(
      screen.queryByRole("button", { name: "Send a test email" }),
    ).toBeNull();
    fireEvent.change(screen.getByLabelText(/Mail server/), {
      target: { value: "mail.example.com" },
    });
    expect(screen.getByLabelText<HTMLInputElement>("Port").value).toBe("587");
    fireEvent.click(screen.getByLabelText(/TLS from the start/));
    expect(screen.getByLabelText<HTMLInputElement>("Port").value).toBe("465");
    fireEvent.change(screen.getByLabelText(/User name/), {
      target: { value: "lanvoy" },
    });
    fireEvent.change(screen.getByLabelText("Its password"), {
      target: { value: "correct horse" },
    });
    fireEvent.change(screen.getByLabelText(/^From/), {
      target: { value: "lanvoy@example.com" },
    });
    fireEvent.change(screen.getByLabelText(/^To/), {
      target: { value: "ops@example.com\ngrace@example.com, " },
    });
    fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    await waitFor(() => {
      expect(requests.router.state.location.pathname).toBe("/changes/12");
    });
    expect(
      requests.find((r) => r.method === "POST" && r.path === "/api/v1/mail")
        ?.body,
    ).toEqual({
      host: "mail.example.com",
      port: 465,
      security: "tls",
      username: "lanvoy",
      password: "correct horse",
      sender: "lanvoy@example.com",
      recipients: ["ops@example.com", "grace@example.com"],
    });
  });

  test("no encryption sends no password, and says emails cross the network readable", async () => {
    const requests = renderApp("/email", [
      session,
      { method: "GET", path: "/mail", status: 200, body: {} },
      {
        method: "POST",
        path: "/mail",
        status: 422,
        body: { message: "the mail server does not answer" },
      },
    ]);
    await screen.findByTestId("mail-settings");
    fireEvent.change(screen.getByLabelText(/User name/), {
      target: { value: "lanvoy" },
    });
    fireEvent.change(screen.getByLabelText("Its password"), {
      target: { value: "correct horse" },
    });
    const none = screen.getByLabelText(/No encryption/);
    expect(none.parentElement?.textContent).toContain(
      "emails cross the network readable",
    );
    fireEvent.click(none);
    expect(screen.getByLabelText<HTMLInputElement>("Port").value).toBe("25");
    expect(screen.queryByLabelText("Its password")).toBeNull();
    fireEvent.change(screen.getByLabelText(/Mail server/), {
      target: { value: "relay.example.com" },
    });
    fireEvent.change(screen.getByLabelText(/^From/), {
      target: { value: "lanvoy@example.com" },
    });
    fireEvent.change(screen.getByLabelText(/^To/), {
      target: { value: "ops@example.com" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    expect((await screen.findByRole("alert")).textContent).toBe(
      "the mail server does not answer",
    );
    const body = requests.find(
      (r) => r.method === "POST" && r.path === "/api/v1/mail",
    )?.body as Record<string, unknown>;
    expect(body.security).toBe("none");
    expect(body.password).toBeUndefined();
    expect(body.username).toBeUndefined();
  });

  test("the settings show, and an admin sends a test email", async () => {
    const requests = renderApp("/email", [
      session,
      {
        method: "GET",
        path: "/mail",
        status: 200,
        body: { settings: mailSettings },
      },
      { method: "POST", path: "/mail/test", status: 204 },
    ]);
    expect((await screen.findByTestId("mail-settings")).textContent).toBe(
      "Emails go through mail.example.com:587 with STARTTLS, signed in as lanvoy, from lanvoy@example.com to ops@example.com, grace@example.com.",
    );
    expect(
      screen.getByRole("heading", { name: "Change how Lanvoy sends email" }),
    ).toBeDefined();
    fireEvent.click(screen.getByRole("button", { name: "Send a test email" }));
    expect(
      await screen.findByText(/The mail server took the test email./),
    ).toBeDefined();
    expect(
      requests.some(
        (r) => r.method === "POST" && r.path === "/api/v1/mail/test",
      ),
    ).toBe(true);
  });

  test("an engineer reads the settings, without the form or the test", async () => {
    renderApp("/email", [
      engineer,
      {
        method: "GET",
        path: "/mail",
        status: 200,
        body: { settings: mailSettings },
      },
    ]);
    expect(await screen.findByText("Only admins set up email.")).toBeDefined();
    expect(
      screen.queryByRole("button", { name: "Send a test email" }),
    ).toBeNull();
    expect(screen.queryByRole("button", { name: "Preview" })).toBeNull();
  });
});
