import { fireEvent, screen, waitFor } from "@testing-library/react";
import { describe, expect, test } from "vitest";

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
  test("the destination, the latest backups and a flag are shown, and a backup starts", async () => {
    const requests = renderApp("/backups", [
      session,
      {
        method: "GET",
        path: "/flags",
        status: 200,
        body: [
          {
            subject: "backups",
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
    expect((await screen.findByRole("alert")).textContent).toContain(
      "No backup has succeeded since",
    );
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
