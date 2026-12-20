import { afterEach, describe, expect, test, vi } from "vitest";

import type { S } from "./data";
import { createApi } from "./api";
import { layer, trace } from "./derive";

// Every read the interface's pages make, with things the sample holds.
const reads = [
  "/session",
  "/machines",
  "/machines/1",
  "/machines/15/backup-server",
  "/machines/15/backup-server/pools",
  "/machines/7/terminal/check",
  "/machines/1/console/check",
  "/machines/8/services/postgresql@17-main.service/logs/check",
  "/machines/7/containers/shop-app-1/logs/check",
  "/machines/7/migration",
  "/clusters",
  "/clusters/1",
  "/clusters/1/backups",
  "/clusters/2/backups",
  "/clusters/1/backups/guests/8",
  "/clusters/1/members/3/disks",
  "/clusters/1/room?kind=qemu&memory=8589934592&disk=40&storage=local-zfs&bridge=vmbr0",
  "/kubernetes-clusters",
  "/kubernetes-clusters/1",
  "/kubernetes-clusters/1/pods/shop/worker-6d4f8c7b5-tn5kw/logs/check",
  "/capacity",
  "/catalog",
  "/certificate",
  "/emergency-keys",
  "/mail",
  "/documentation-export",
  "/updates",
  "/backups",
  "/profile/keys",
  "/flags",
  "/history?thing=cluster:1&limit=50",
  "/inventory/assets?kind=server",
  "/inventory/assets/7",
  "/inventory/places",
  "/layers/services",
  "/layers/containers",
  "/layers/guests",
  "/layers/systems",
  "/layers/metal",
  "/layers/network",
  "/trace?thing=machine:7",
  "/search?q=pve",
  "/local-users",
  "/note?thing=cluster:1",
  "/note?thing=machine:2",
  "/notes",
  "/note-versions/1",
  "/people",
  "/plan",
  "/sticks",
  "/documentation",
  "/changes/104",
];

function get(api: ReturnType<typeof createApi>, path: string) {
  const [p = "", q = ""] = path.split("?");
  return api.answer("GET", p, new URLSearchParams(q), {});
}

describe("the sample API", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  test.each(reads)("answers GET %s", (path) => {
    expect(
      get(
        createApi(() => undefined),
        path,
      ).status,
    ).toBe(200);
  });

  test("names what it lacks", () => {
    const answer = get(
      createApi(() => undefined),
      "/nothing/here",
    );
    expect(answer.status).toBe(404);
    expect(answer.unknown).toBe(true);
  });

  test("previews a change, runs it, and tells the page", () => {
    vi.useFakeTimers();
    const events: S["Event"][] = [];
    const api = createApi((e) => events.push(e));
    const preview = api.answer("POST", "/restart", new URLSearchParams(), {
      machines: [7],
    });
    expect(preview.status).toBe(201);
    const { change } = preview.body as S["Preview"];
    const report = () =>
      get(api, `/changes/${String(change)}`).body as S["Report"];
    expect(report().state).toBe("previewed");
    expect(report().steps[0]?.name).toBe("Restart web-1");

    expect(
      api.answer(
        "POST",
        `/changes/${String(change)}/start`,
        new URLSearchParams(),
        {},
      ).status,
    ).toBe(202);
    vi.advanceTimersByTime(10_000);
    expect(report().state).toBe("succeeded");
    expect(events).toContainEqual({ kind: "change", id: change });
  });

  test("holds a change that needs approval until it has it", () => {
    const api = createApi(() => undefined);
    const start = () =>
      api.answer("POST", "/changes/104/start", new URLSearchParams(), {})
        .status;
    expect(start()).toBe(409);
    api.answer("POST", "/changes/104/approval", new URLSearchParams(), {
      code: "123456",
    });
    expect(start()).toBe(202);
    api.stop();
  });

  test("opens the note version a history entry names", () => {
    const api = createApi(() => undefined);
    for (const { entry, things } of api.sample.history) {
      if (entry.noteVersion !== undefined) {
        const version = get(api, `/note-versions/${String(entry.noteVersion)}`)
          .body as S["NoteVersion"];
        expect(things).toContain(version.thing);
      }
    }
  });

  test("keeps the layers and traces consistent with the machines", () => {
    const api = createApi(() => undefined);
    const guests = layer(api.sample, "guests") ?? [];
    expect(guests.flatMap((g) => g.rows.map((r) => r.name))).toContain(
      "staging-web",
    );
    const tiers = trace(api.sample, "machine:7")?.tiers ?? [];
    expect(tiers.find((t) => t.this)?.boxes[0]?.name).toBe("web-1");
    expect(tiers.find((t) => t.name === "Members")?.boxes[0]?.name).toBe(
      "pve1",
    );
  });
});
