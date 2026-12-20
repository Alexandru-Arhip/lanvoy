/*
 * The stand-in for Lanvoy's API in demo mode: each request the interface
 * makes is answered from the sample, as the core would answer it. A request
 * that changes something changes the sample, so the page shows it; a change
 * is previewed, approved and run in a few seconds; what the sample cannot do
 * is refused with a reason that says so.
 */
import {
  ago,
  clusterBackups,
  documentationGroups,
  guestBackups,
  sam,
  sample,
  type S,
  type Sample,
} from "./data";
import {
  capacity,
  describe,
  layer,
  memberDisks,
  noteListing,
  room,
  search,
  trace,
} from "./derive";

export interface Answer {
  status: number;
  body?: unknown;
  headers?: Record<string, string>;
  // No route answers it: the sample lacks it.
  unknown?: boolean;
}

type Params = Record<string, string>;
type Handler = (p: Params, query: URLSearchParams, body: Body) => Answer;
type Body = Record<string, unknown>;

/** The reason given for what the sample cannot do. */
export const refusal =
  "This is sample data: Lanvoy's core is not running, so this cannot be done here.";

const ok = (body?: unknown, status = 200): Answer => ({ status, body });
const done: Answer = { status: 204 };
const notFound = (what: string): Answer => ({
  status: 404,
  body: { message: `The sample has no ${what}.` },
});
const refused = (message = refusal): Answer => ({
  status: 409,
  body: { message },
});

const num = (v: unknown) => (typeof v === "number" ? v : Number(v));
const text = (v: unknown, fallback = "") =>
  typeof v === "string" ? v : typeof v === "number" ? String(v) : fallback;
const list = (v: unknown): number[] => (Array.isArray(v) ? v.map(num) : []);

/** Each note's versions, oldest first, numbered across notes. */
function noteVersions(notes: S["Note"][]): S["NoteVersion"][] {
  const out: S["NoteVersion"][] = [];
  for (const n of notes) {
    const lines = n.text.split("\n");
    let previous = "";
    for (let v = 1; v <= n.version; v++) {
      const shown = lines
        .slice(0, Math.ceil((lines.length * v) / n.version))
        .join("\n");
      out.push({
        id: out.length + 1,
        thing: n.thing,
        thingName: n.name,
        text: shown,
        previous,
        version: v,
        who: n.editedBy ?? sam.name,
        at:
          v === n.version
            ? (n.editedAt ?? ago(60))
            : ago((n.version - v) * 60 * 24 * 20 + 60 * 24 * 12),
        warned: false,
        current: v === n.version,
      });
      previous = shown;
    }
  }
  return out;
}

/** Friendly words for the changes most often previewed. */
function changeName(s: Sample, path: string, p: Params, body: Body): string {
  const host = (id: unknown) =>
    s.machines.find((m) => m.id === num(id))?.hostName ?? `machine ${text(id)}`;
  const hosts = () => list(body.machines).map(host).join(", ");
  const cluster =
    s.clusters.find((c) => c.id === num(p.cluster))?.name ?? "the cluster";
  const m = host(p.machine);
  const words: [RegExp, () => string][] = [
    [/^\/restart$/, () => `Restart ${hosts()}`],
    [/^\/shut-down$/, () => `Shut ${hosts()} down`],
    [/^\/power-on$/, () => `Power ${hosts()} on`],
    [/^\/force-off$/, () => `Force ${hosts()} off`],
    [
      /^\/console$/,
      () => `Turn the serial console ${body.on ? "on" : "off"} on ${hosts()}`,
    ],
    [
      /^\/machines\/connect$/,
      () => `Connect the machine at ${text(body.address)}`,
    ],
    [
      /^\/machines\/connect-interface$/,
      () => `Connect the management interface at ${text(body.address)}`,
    ],
    [
      /\/adopt$/,
      () => `Adopt ${m}: Lanvoy keeps its users, settings and updates`,
    ],
    [/\/name$/, () => `Rename ${m} to ${text(body.name)}`],
    [/\/time-zone$/, () => `Set the time zone of ${m} to ${text(body.zone)}`],
    [/\/approval$/, () => `Ask for approval of every change to ${m}`],
    [/\/install$/, () => `Install a system on ${m}`],
    [
      /\/inspect$/,
      () => `Start ${m} from the inspection image and read its hardware`,
    ],
    [/\/wipe$/, () => `Wipe the disks of ${m}`],
    [/\/migrate$/, () => `Move ${m} to another member`],
    [/\/snapshots$/, () => `Take a snapshot of ${m}`],
    [/\/rollback$/, () => `Roll ${m} back to its snapshot ${text(p.snapshot)}`],
    [/\/resources$/, () => `Change the processors and memory of ${m}`],
    [/\/clone$/, () => `Clone ${m}`],
    [/\/terminal\/grant$/, () => `Grant a terminal on ${m}`],
    [/\/console\/grant$/, () => `Grant the console of ${m}`],
    [
      /\/restart$/,
      () =>
        `Restart ${text(p.unit ?? p.container ?? p.stack ?? p.name)} on ${m}`,
    ],
    [
      /\/clusters\/\{cluster\}\/update$/,
      () => `Update the members of ${cluster}, one at a time`,
    ],
    [
      /\/clusters\/\{cluster\}\/guests$/,
      () => `Create the guest ${text(body.name)} on ${cluster}`,
    ],
    [
      /\/clusters\/\{cluster\}\/members$/,
      () => `Add ${host(body.machine)} to ${cluster} as ${text(body.name)}`,
    ],
    [/\/maintenance$/, () => `Put ${m} in maintenance, moving its guests away`],
    [/\/backups\/jobs/, () => `Change the backup jobs of ${cluster}`],
    [/\/pools/, () => `Change the storage pools of ${cluster}`],
    [
      /^\/local-users/,
      () => `Change the local user ${text(body.name, p.username ?? "")}`,
    ],
    [
      /^\/people/,
      () =>
        `Change the account of ${s.people.find((a) => a.person === num(p.person))?.name ?? text(body.name, "a person")}`,
    ],
    [/^\/packages\/install$/, () => `Install ${text(body.name, "a package")}`],
    [/^\/packages\/remove$/, () => `Remove ${text(body.name, "a package")}`],
    [/^\/machine-updates$/, () => "Install the updates waiting"],
  ];
  return (
    words.find(([re]) => re.test(path))?.[1]() ??
    `Carry out ${path.replaceAll(/[/{}-]+/g, " ").trim()}`
  );
}

/** The routes that answer with a preview of a change. */
const previewed = [
  "/backups/destination",
  "/catalog/proxy",
  "/certificate",
  "/clusters/connect",
  "/clusters/form",
  "/clusters/{cluster}/backups/guests/{machine}/restore",
  "/clusters/{cluster}/backups/jobs",
  "/clusters/{cluster}/backups/jobs/{job}",
  "/clusters/{cluster}/backups/jobs/{job}/delete",
  "/clusters/{cluster}/backups/jobs/{job}/run",
  "/clusters/{cluster}/backups/retention",
  "/clusters/{cluster}/guests",
  "/clusters/{cluster}/members",
  "/clusters/{cluster}/members/{machine}/maintenance",
  "/clusters/{cluster}/members/{machine}/remove",
  "/clusters/{cluster}/members/{machine}/return",
  "/clusters/{cluster}/pools",
  "/clusters/{cluster}/pools/{machine}/{pool}/destroy",
  "/clusters/{cluster}/pools/{machine}/{pool}/replace",
  "/clusters/{cluster}/pools/{machine}/{pool}/storage",
  "/clusters/{cluster}/update",
  "/console",
  "/documentation-export",
  "/emergency-keys",
  "/force-off",
  "/kubernetes-clusters/connect",
  "/kubernetes-clusters/{kubernetesCluster}/workloads/{namespace}/{kind}/{name}/restart",
  "/local-users",
  "/local-users/{username}/keys",
  "/local-users/{username}/remove",
  "/machine-updates",
  "/machines/connect",
  "/machines/connect-interface",
  "/machines/{machine}/adopt",
  "/machines/{machine}/approval",
  "/machines/{machine}/backup-server",
  "/machines/{machine}/backup-server/attachments",
  "/machines/{machine}/clone",
  "/machines/{machine}/console/grant",
  "/machines/{machine}/containers/{container}/restart",
  "/machines/{machine}/delete",
  "/machines/{machine}/inspect",
  "/machines/{machine}/install",
  "/machines/{machine}/migrate",
  "/machines/{machine}/name",
  "/machines/{machine}/network",
  "/machines/{machine}/network/remove",
  "/machines/{machine}/remove",
  "/machines/{machine}/resources",
  "/machines/{machine}/services/{unit}/restart",
  "/machines/{machine}/snapshots",
  "/machines/{machine}/snapshots/{snapshot}/delete",
  "/machines/{machine}/snapshots/{snapshot}/rollback",
  "/machines/{machine}/stacks/{stack}/restart",
  "/machines/{machine}/terminal/grant",
  "/machines/{machine}/time-zone",
  "/machines/{machine}/wipe",
  "/mail",
  "/note-versions/{version}/redact",
  "/packages/install",
  "/packages/remove",
  "/people",
  "/people/{person}/cluster-scopes/{cluster}/remove",
  "/people/{person}/disable",
  "/people/{person}/enable",
  "/people/{person}/keys/remove",
  "/people/{person}/kubernetes-scopes/{kubernetesCluster}/remove",
  "/people/{person}/replace-name",
  "/people/{person}/role",
  "/people/{person}/scopes",
  "/people/{person}/scopes/{machine}/remove",
  "/plan/subnets/{subnet}/scan",
  "/power-on",
  "/profile/keys",
  "/profile/keys/remove",
  "/resolvers",
  "/restart",
  "/shut-down",
  "/time-servers",
  "/updates/window",
];

/** What a change's path destroys, if anything. */
const destroying = /\/(wipe|delete|remove|destroy|force-off)$/;

/**
 * The stand-in API over a fresh sample. onEvent tells the interface what
 * changed, as the core's events do.
 */
export function createApi(onEvent: (e: S["Event"]) => void) {
  const s = sample();
  const versions = noteVersions(s.notes);
  let nextChange = Math.max(...s.changes.map((c) => c.change)) + 1;
  let nextId = 1000;
  const timers = new Set<number>();

  const find = <T>(
    items: T[],
    pick: (t: T) => boolean,
    what: string,
    f: (t: T) => Answer,
  ): Answer => {
    const item = items.find(pick);
    return item === undefined ? notFound(what) : f(item);
  };
  const machine = (p: Params) =>
    s.machines.find((m) => m.id === num(p.machine));
  const later = (ms: number, f: () => void) => {
    const id = window.setTimeout(() => {
      timers.delete(id);
      f();
    }, ms);
    timers.add(id);
  };

  /** Runs a change's steps one after another, a second and a half each. */
  function run(r: S["Report"]) {
    r.state = "running";
    r.runs.push({
      attempt: r.runs.length + 1,
      startedBy: sam,
      startedAt: new Date().toISOString(),
    });
    for (const step of r.steps) {
      if (step.result !== "succeeded" && step.result !== "already done") {
        step.result = "not run";
        step.reason = "";
      }
    }
    const next = () => {
      const step = r.steps.find(
        (x) => x.result === "not run" || x.result === "running",
      );
      if (!step) {
        r.state = "succeeded";
        onEvent({ kind: "change", id: r.change });
        return;
      }
      if (step.result === "running") {
        step.result = "succeeded";
        step.progress = undefined;
      } else {
        step.result = "running";
        step.progress = "under way";
      }
      onEvent({ kind: "change", id: r.change });
      later(1500, next);
    };
    next();
  }

  function preview(path: string, p: Params, body: Body): Answer {
    const name = changeName(s, path, p, body);
    const target = machine(p);
    const destroys = destroying.test(path);
    const reasons = [
      ...(destroys ? ["It destroys data, so it always needs approval."] : []),
      ...(target?.approvalForEveryChange
        ? [`${target.hostName} asks for approval of every change.`]
        : []),
    ];
    const r: S["Report"] = {
      change: nextChange++,
      requestedBy: sam,
      state: "previewed",
      undoes: 0,
      approvalReasons: reasons,
      runs: [],
      steps: [
        {
          position: 1,
          name,
          stops:
            /restart|shut-down|force-off|migrate|install|wipe/.test(path) &&
            target
              ? [target.hostName]
              : [],
          destroys: destroys ? [`what ${name.toLowerCase()} removes`] : [],
          undoable: !destroys,
          reverts: false,
          result: "not run",
          reason: "",
        },
        {
          position: 2,
          name: "Read the result back, so the model shows it",
          stops: [],
          destroys: [],
          undoable: false,
          reverts: false,
          result: "not run",
          reason: "",
        },
      ],
    };
    s.changes.push(r);
    s.history.unshift({
      entry: {
        at: new Date().toISOString(),
        kind: "change",
        who: sam.name,
        person: sam.id,
        change: r.change,
        summary: `Previewed change ${String(r.change)}: ${name.charAt(0).toLowerCase()}${name.slice(1)}.`,
      },
      things: target ? [`machine:${String(target.id)}`] : [],
    });
    const preview: S["Preview"] = {
      change: r.change,
      targets: target ? [target.hostName] : [],
      access: /grant|people|keys|scopes/.test(path),
      steps: r.steps.map((x) => ({
        position: x.position,
        name: x.name,
        stops: x.stops,
        destroys: x.destroys,
        undoable: x.undoable,
        reverts: x.reverts,
      })),
      approvalReasons: reasons,
      undoes: 0,
    };
    return ok(preview, 201);
  }

  const routes: [string, string, Handler][] = [
    // Reading
    ["GET", "/session", () => ok(s.session)],
    ["GET", "/machines", () => ok(s.machines)],
    [
      "GET",
      "/machines/{machine}",
      (p) =>
        find(
          s.machines,
          (m) => m.id === num(p.machine),
          `machine ${p.machine ?? ""}`,
          ok,
        ),
    ],
    [
      "GET",
      "/machines/{machine}/backup-server",
      (p) =>
        num(p.machine) === s.backupServer.machine
          ? ok(s.backupServer)
          : notFound("backup server on this machine"),
    ],
    [
      "GET",
      "/machines/{machine}/backup-server/pools",
      () =>
        ok({
          pools: ["datapool"],
          default: "datapool",
        } satisfies S["BackupServerPools"]),
    ],
    [
      "GET",
      "/machines/{machine}/terminal/check",
      (p) => {
        const m = machine(p);
        return ok(
          m?.osReached && m.reachable
            ? { state: "allowed", reason: "" }
            : {
                state: "not allowed",
                reason: `${m?.hostName ?? "The machine"} does not answer over SSH`,
              },
        );
      },
    ],
    [
      "GET",
      "/machines/{machine}/console/check",
      (p) => {
        const m = machine(p);
        return ok(
          m?.managementInterface
            ? {
                state: "needs grant",
                reason: `A console reaches ${m.hostName} below its system, so it needs a grant from an admin`,
              }
            : {
                state: "not allowed",
                reason: "The machine has no management interface",
              },
        );
      },
    ],
    [
      "GET",
      "/machines/{machine}/services/{unit}/logs/check",
      () => ok({ state: "allowed", reason: "" }),
    ],
    [
      "GET",
      "/machines/{machine}/containers/{container}/logs/check",
      () => ok({ state: "allowed", reason: "" }),
    ],
    [
      "GET",
      "/kubernetes-clusters/{kubernetesCluster}/pods/{namespace}/{pod}/logs/check",
      () => ok({ state: "allowed", reason: "" }),
    ],
    [
      "GET",
      "/machines/{machine}/migration",
      (p) => {
        const m = machine(p);
        return ok(room(s, m?.cluster?.id ?? 0, m?.cluster?.guest?.memory ?? 0));
      },
    ],
    ["GET", "/clusters", () => ok(s.clusters)],
    [
      "GET",
      "/clusters/{cluster}",
      (p) =>
        find(
          s.clusters,
          (c) => c.id === num(p.cluster),
          `cluster ${p.cluster ?? ""}`,
          ok,
        ),
    ],
    [
      "GET",
      "/clusters/{cluster}/backups",
      (p) => ok(clusterBackups(num(p.cluster))),
    ],
    [
      "GET",
      "/clusters/{cluster}/backups/guests/{machine}",
      (p) => ok(guestBackups(num(p.machine), machine(p)?.hostName ?? "")),
    ],
    [
      "GET",
      "/clusters/{cluster}/members/{machine}/disks",
      (p) => ok(memberDisks(s, num(p.machine))),
    ],
    [
      "GET",
      "/clusters/{cluster}/room",
      (p, q) => ok(room(s, num(p.cluster), num(q.get("memory") ?? 0))),
    ],
    [
      "GET",
      "/kubernetes-clusters",
      () =>
        ok(
          s.kubernetes.map((k): S["KubernetesClusterSummary"] => ({
            id: k.id,
            name: k.name,
            server: k.server,
            version: k.version,
            nodes: k.nodes.length,
            readyNodes: k.nodes.filter((n) => n.ready === "True").length,
            workloads: k.workloads.length,
            reachable: k.reachable,
            readAt: k.readAt,
          })),
        ),
    ],
    [
      "GET",
      "/kubernetes-clusters/{kubernetesCluster}",
      (p) =>
        find(
          s.kubernetes,
          (k) => k.id === num(p.kubernetesCluster),
          "Kubernetes cluster",
          ok,
        ),
    ],
    ["GET", "/capacity", () => ok(capacity(s))],
    ["GET", "/catalog", () => ok(s.catalog)],
    ["GET", "/certificate", () => ok(s.certificate)],
    ["GET", "/emergency-keys", () => ok(s.emergencyKeys)],
    ["GET", "/mail", () => ok(s.mail)],
    ["GET", "/documentation-export", () => ok(s.export)],
    ["GET", "/updates", () => ok(s.updates)],
    ["GET", "/backups", () => ok(s.backups)],
    ["GET", "/profile/keys", () => ok(s.ownKeys)],
    ["GET", "/flags", () => ok(s.flags)],
    [
      "GET",
      "/history",
      (_, q) => {
        const thing = q.get("thing");
        const kinds = q.getAll("kind");
        const person = q.get("person");
        let things = thing ? [thing] : [];
        if (thing?.startsWith("cluster:")) {
          const id = num(thing.slice(8));
          things = [
            thing,
            ...s.machines
              .filter((m) => m.cluster?.id === id)
              .map((m) => `machine:${String(m.id)}`),
          ];
        }
        if (thing?.startsWith("asset:")) {
          const a = s.assets.find((x) => `asset:${String(x.id)}` === thing);
          things = a?.machine
            ? [thing, `machine:${String(a.machine)}`]
            : things;
        }
        const offset = num(q.get("offset") ?? 0);
        const limit = num(q.get("limit") ?? 100);
        return ok(
          s.history
            .filter(
              (h) =>
                things.length === 0 || h.things.some((t) => things.includes(t)),
            )
            .filter((h) => kinds.length === 0 || kinds.includes(h.entry.kind))
            .filter(
              (h) =>
                !person ||
                h.entry.person === num(person) ||
                h.entry.about?.id === num(person),
            )
            .filter(
              (h) => !q.get("from") || h.entry.at >= (q.get("from") ?? ""),
            )
            .filter((h) => !q.get("to") || h.entry.at < (q.get("to") ?? ""))
            .slice(offset, offset + limit)
            .map((h) => h.entry),
        );
      },
    ],
    [
      "GET",
      "/inventory/assets",
      (_, q) => {
        const place = q.get("place")
          ? s.places.find((x) => x.id === num(q.get("place")))
          : undefined;
        return ok(
          s.assets.filter(
            (a) =>
              (!q.get("kind") || a.kind === q.get("kind")) &&
              (!q.get("state") || a.state === q.get("state")) &&
              (!place ||
                a.placePath === place.path ||
                a.placePath.startsWith(`${place.path} / `)),
          ),
        );
      },
    ],
    [
      "GET",
      "/inventory/assets/{asset}",
      (p) =>
        find(
          s.assets,
          (a) => a.id === num(p.asset),
          "asset",
          (asset) => {
            const m = s.machines.find((x) => x.id === asset.machine);
            return ok({
              asset,
              hardware: m?.systemHardware ?? m?.managementInterface?.hardware,
              edits: [
                {
                  at: ago(60 * 24 * 300),
                  who: sam.name,
                  part: "place",
                  before: "",
                  after: asset.placePath,
                },
                ...(asset.warranty === "ends soon"
                  ? [
                      {
                        at: ago(60 * 24 * 30),
                        who: sam.name,
                        part: "warranty provider",
                        before: "",
                        after: asset.warrantyProvider,
                      },
                    ]
                  : []),
              ],
            } satisfies S["AssetPage"]);
          },
        ),
    ],
    ["GET", "/inventory/places", () => ok(s.places)],
    [
      "GET",
      "/layers/{layer}",
      (p) => {
        const groups = layer(s, p.layer ?? "");
        return groups ? ok(groups) : notFound(`layer ${p.layer ?? ""}`);
      },
    ],
    [
      "GET",
      "/trace",
      (_, q) => {
        const t = trace(s, q.get("thing") ?? "");
        return t ? ok(t) : notFound(q.get("thing") ?? "thing");
      },
    ],
    ["GET", "/search", (_, q) => ok(search(s, q.get("q") ?? ""))],
    [
      "GET",
      "/local-users",
      () =>
        ok([
          {
            name: "scanner",
            comment: "The office scanner's uploads",
            machines: [
              {
                machine: 16,
                hostName: "files-1",
                keys: [
                  {
                    fingerprint:
                      "SHA256:c2Nhbm5lcnNjYW5uZXJzY2FubmVyc2Nhbm5lcnNjYW4",
                    comment: "scanner@office",
                  },
                ],
                present: true,
              },
            ],
          },
          {
            name: "deploy",
            comment: "Deployments of the shop",
            machines: [7, 9].map((id) => ({
              machine: id,
              hostName: s.machines.find((m) => m.id === id)?.hostName ?? "",
              keys: [
                {
                  fingerprint:
                    "SHA256:ZGVwbG95ZGVwbG95ZGVwbG95ZGVwbG95ZGVwbG95ZGVw",
                  comment: "ci@runner",
                },
              ],
              present: id === 7,
            })),
          },
        ] satisfies S["CreatedLocalUser"][]),
    ],
    [
      "GET",
      "/note",
      (_, q) => {
        const thing = q.get("thing") ?? "";
        const note = s.notes.find((n) => n.thing === thing);
        return ok(
          note ?? { thing, ...describe(s, thing), text: "", version: 0 },
        );
      },
    ],
    ["GET", "/notes", () => ok(noteListing(s))],
    [
      "GET",
      "/note-versions/{version}",
      (p) => find(versions, (v) => v.id === num(p.version), "note version", ok),
    ],
    ["GET", "/people", () => ok(s.people)],
    ["GET", "/plan", () => ok(s.plan)],
    ["GET", "/sticks", () => ok(s.sticks)],
    [
      "GET",
      "/documentation",
      () =>
        ok(
          documentationGroups(
            s.machines,
            s.clusters,
            s.kubernetes,
            s.assets,
            s.plan.subnets,
          ),
        ),
    ],
    [
      "GET",
      "/changes/{change}",
      (p) =>
        find(
          s.changes,
          (c) => c.change === num(p.change),
          `change ${p.change ?? ""}`,
          ok,
        ),
    ],

    // Changes
    [
      "POST",
      "/changes/{change}/approval",
      (p, _, body) =>
        find(
          s.changes,
          (c) => c.change === num(p.change),
          "change",
          (r) => {
            r.approval = {
              approvedBy: sam,
              approvedAt: new Date().toISOString(),
              selfApproval: r.requestedBy.id === sam.id,
              reason: text(body.reason),
            };
            onEvent({ kind: "change", id: r.change });
            return done;
          },
        ),
    ],
    [
      "POST",
      "/changes/{change}/start",
      (p) =>
        find(
          s.changes,
          (c) => c.change === num(p.change),
          "change",
          (r) => {
            if (r.approvalReasons.length > 0 && !r.approval) {
              return refused("The change needs approval before it starts.");
            }
            run(r);
            return { status: 202 };
          },
        ),
    ],
    [
      "POST",
      "/changes/{change}/retry",
      (p) =>
        find(
          s.changes,
          (c) => c.change === num(p.change),
          "change",
          (r) => {
            run(r);
            return { status: 202 };
          },
        ),
    ],
    [
      "POST",
      "/changes/{change}/undo",
      (p) =>
        find(
          s.changes,
          (c) => c.change === num(p.change),
          "change",
          (r) => {
            const answer = preview(`/changes/${String(r.change)}/undo`, p, {});
            const made = s.changes[s.changes.length - 1];
            if (made) {
              made.undoes = r.change;
              made.steps = r.steps
                .filter((x) => x.undoable)
                .map((x, i) => ({
                  ...x,
                  position: i + 1,
                  name: `Undo: ${x.name}`,
                  result: "not run",
                  reason: "",
                  reverts: true,
                  undoable: false,
                }));
            }
            return answer;
          },
        ),
    ],

    // Flags and notices
    [
      "POST",
      "/flags/acknowledgments",
      (_, __, body) =>
        find(
          s.flags,
          (f) => f.subject === text(body.subject),
          "flag",
          (f) => {
            f.acknowledgment = {
              person: sam.id,
              name: sam.name,
              at: new Date().toISOString(),
              note: text(body.note),
              level: f.level,
            };
            onEvent({ kind: "flag", id: 0 });
            return done;
          },
        ),
    ],
    [
      "DELETE",
      "/flags/acknowledgments",
      (_, q) =>
        find(
          s.flags,
          (f) => f.subject === q.get("subject"),
          "flag",
          (f) => {
            f.acknowledgment = undefined;
            onEvent({ kind: "flag", id: 0 });
            return done;
          },
        ),
    ],
    [
      "DELETE",
      "/session/notices/{notice}",
      (p) => {
        s.session.notices = s.session.notices.filter(
          (n) => n.id !== num(p.notice),
        );
        return done;
      },
    ],
    ["POST", "/session", () => done],
    ["DELETE", "/session", () => done],
    [
      "POST",
      "/machines/{machine}/identity",
      (p) => {
        const m = machine(p);
        if (m) {
          m.answeredIdentity = undefined;
        }
        return done;
      },
    ],

    // Notes
    [
      "PUT",
      "/note",
      (_, q, body) => {
        const thing = q.get("thing") ?? "";
        let note = s.notes.find((n) => n.thing === thing);
        if (!note) {
          note = { thing, ...describe(s, thing), text: "", version: 0 };
          s.notes.push(note);
        }
        const previous = note.text;
        note.text = text(body.text);
        note.version += 1;
        note.editedBy = sam.name;
        note.editedAt = new Date().toISOString();
        for (const v of versions) {
          if (v.thing === thing) {
            v.current = false;
          }
        }
        versions.push({
          id: versions.length + 1,
          thing,
          thingName: note.name,
          text: note.text,
          previous,
          version: note.version,
          who: sam.name,
          at: note.editedAt,
          warned: false,
          current: true,
        });
        onEvent({ kind: "note", id: 0 });
        return ok(note);
      },
    ],

    // Inventory
    [
      "POST",
      "/inventory/assets",
      (_, __, body) => {
        const place = s.places.find((x) => x.id === num(body.place));
        const asset: S["Asset"] = {
          id: nextId++,
          tag: text(body.tag),
          name: text(body.name),
          kind: text(body.kind, "other") as S["AssetKind"],
          maker: text(body.maker),
          model: text(body.model),
          serialNumber: text(body.serialNumber),
          state: text(body.state, "in use") as S["AssetState"],
          place: place?.id ?? 0,
          placePath: place?.path ?? "",
          rackUnit: num(body.rackUnit ?? 0),
          rackUnits: num(body.rackUnits ?? 0),
          owner: text(body.owner),
          supplier: text(body.supplier),
          purchasedOn: text(body.purchasedOn),
          price: text(body.price),
          currency: text(body.currency),
          orderReference: text(body.orderReference),
          warrantyEnds: text(body.warrantyEnds),
          warrantyProvider: text(body.warrantyProvider),
          warranty: "",
        };
        s.assets.push(asset);
        onEvent({ kind: "inventory", id: asset.id });
        return ok({ id: asset.id }, 201);
      },
    ],
    [
      "PUT",
      "/inventory/assets/{asset}",
      (p, _, body) =>
        find(
          s.assets,
          (a) => a.id === num(p.asset),
          "asset",
          (a) => {
            Object.assign(a, body);
            a.placePath = s.places.find((x) => x.id === a.place)?.path ?? "";
            onEvent({ kind: "inventory", id: a.id });
            return done;
          },
        ),
    ],
    [
      "DELETE",
      "/inventory/assets/{asset}",
      (p) => {
        s.assets = s.assets.filter((a) => a.id !== num(p.asset));
        onEvent({ kind: "inventory", id: 0 });
        return done;
      },
    ],
    [
      "POST",
      "/inventory/places",
      (_, __, body) => {
        const parent = s.places.find((x) => x.id === num(body.parent));
        const name = text(body.name);
        const place: S["Place"] = {
          id: nextId++,
          parent: parent?.id ?? 0,
          name,
          rack: body.rack === true,
          height: num(body.height ?? 0),
          path: parent ? `${parent.path} / ${name}` : name,
        };
        s.places.push(place);
        onEvent({ kind: "inventory", id: place.id });
        return ok({ id: place.id }, 201);
      },
    ],
    [
      "PATCH",
      "/inventory/places/{place}",
      (p, _, body) =>
        find(
          s.places,
          (x) => x.id === num(p.place),
          "place",
          (place) => {
            place.name = text(body.name, place.name);
            place.path = place.path.replace(/[^/]+$/, place.name).trim();
            onEvent({ kind: "inventory", id: place.id });
            return done;
          },
        ),
    ],
    [
      "DELETE",
      "/inventory/places/{place}",
      (p) => {
        s.places = s.places.filter((x) => x.id !== num(p.place));
        onEvent({ kind: "inventory", id: 0 });
        return done;
      },
    ],

    // The address plan
    [
      "POST",
      "/plan/vlans",
      (_, __, body) => {
        const vlan = {
          id: nextId++,
          vlanId: num(body.vlanId),
          name: text(body.name),
        };
        s.plan.vlans.push(vlan);
        onEvent({ kind: "plan", id: 0 });
        return ok({ id: vlan.id }, 201);
      },
    ],
    [
      "DELETE",
      "/plan/vlans/{vlan}",
      (p) => {
        s.plan.vlans = s.plan.vlans.filter((v) => v.id !== num(p.vlan));
        onEvent({ kind: "plan", id: 0 });
        return done;
      },
    ],
    [
      "POST",
      "/plan/subnets",
      (_, __, body) => {
        const subnet: S["PlanSubnet"] = {
          id: nextId++,
          network: text(body.network),
          vlan: s.plan.vlans.find((v) => v.id === num(body.vlan)),
          gateway: text(body.gateway),
          dnsServers: Array.isArray(body.dnsServers)
            ? body.dnsServers.map((d) => text(d))
            : [],
          domain: text(body.domain),
          purpose: text(body.purpose),
          reserved: [],
          assignments: [],
          nextFree: text(body.network).replace(/\.0\/\d+$/, ".10"),
          scanning: false,
          unknown: [],
        };
        s.plan.subnets.push(subnet);
        onEvent({ kind: "plan", id: 0 });
        return ok({ id: subnet.id }, 201);
      },
    ],
    [
      "PATCH",
      "/plan/subnets/{subnet}",
      (p, _, body) =>
        find(
          s.plan.subnets,
          (x) => x.id === num(p.subnet),
          "subnet",
          (subnet) => {
            subnet.purpose = text(body.purpose, subnet.purpose);
            subnet.gateway = text(body.gateway, subnet.gateway);
            subnet.domain = text(body.domain, subnet.domain);
            onEvent({ kind: "plan", id: 0 });
            return done;
          },
        ),
    ],
    [
      "DELETE",
      "/plan/subnets/{subnet}",
      (p) => {
        s.plan.subnets = s.plan.subnets.filter((x) => x.id !== num(p.subnet));
        onEvent({ kind: "plan", id: 0 });
        return done;
      },
    ],
    [
      "PUT",
      "/plan/subnets/{subnet}/scanning",
      (p, _, body) =>
        find(
          s.plan.subnets,
          (x) => x.id === num(p.subnet),
          "subnet",
          (subnet) => {
            subnet.scanning = body.on === true;
            onEvent({ kind: "plan", id: 0 });
            return done;
          },
        ),
    ],
    [
      "POST",
      "/plan/subnets/{subnet}/reserved",
      (p, _, body) =>
        find(
          s.plan.subnets,
          (x) => x.id === num(p.subnet),
          "subnet",
          (subnet) => {
            const range = {
              id: nextId++,
              first: text(body.first),
              last: text(body.last),
              purpose: text(body.purpose),
            };
            subnet.reserved.push(range);
            onEvent({ kind: "plan", id: 0 });
            return ok({ id: range.id }, 201);
          },
        ),
    ],
    [
      "DELETE",
      "/plan/reserved/{range}",
      (p) => {
        for (const subnet of s.plan.subnets) {
          subnet.reserved = subnet.reserved.filter(
            (r) => r.id !== num(p.range),
          );
        }
        onEvent({ kind: "plan", id: 0 });
        return done;
      },
    ],
    [
      "POST",
      "/plan/assignments",
      (_, __, body) => {
        const address = text(body.address);
        const subnet = s.plan.subnets.find((x) =>
          address.startsWith(x.network.replace(/\.0\/\d+$/, ".")),
        );
        if (!subnet) {
          return {
            status: 422,
            body: { message: `${address} is in no subnet of the plan.` },
          };
        }
        const m = s.machines.find((x) => x.id === num(body.machine));
        const a = {
          id: nextId++,
          address,
          machine: m?.id ?? 0,
          hostName: m?.hostName ?? "",
          interface: text(body.interface),
          device: text(body.device),
          note: text(body.note),
        };
        subnet.assignments.push(a);
        onEvent({ kind: "plan", id: 0 });
        return ok({ id: a.id }, 201);
      },
    ],
    [
      "DELETE",
      "/plan/assignments/{assignment}",
      (p) => {
        for (const subnet of s.plan.subnets) {
          subnet.assignments = subnet.assignments.filter(
            (a) => a.id !== num(p.assignment),
          );
        }
        onEvent({ kind: "plan", id: 0 });
        return done;
      },
    ],
    [
      "POST",
      "/plan/suggestions/dismiss",
      (_, __, body) => {
        s.plan.suggestions = s.plan.suggestions.filter(
          (x) => x.network !== text(body.network),
        );
        return done;
      },
    ],

    // The Lanvoy machine
    [
      "POST",
      "/sticks",
      (_, __, body) => {
        const subnet = s.plan.subnets.find((x) => x.id === num(body.subnet));
        const stick: S["Stick"] = {
          id: nextId++,
          madeBy: sam.id,
          madeByName: sam.name,
          madeAt: new Date().toISOString(),
          expiresAt: new Date(Date.now() + 7 * 24 * 3_600_000).toISOString(),
          subnet: subnet?.id ?? 0,
          address: subnet?.nextFree ?? "",
        };
        s.sticks.push(stick);
        onEvent({ kind: "plan", id: 0 });
        return ok(stick, 201);
      },
    ],
    [
      "POST",
      "/updates/check",
      () => {
        s.updates.checkedAt = new Date().toISOString();
        return ok(s.updates);
      },
    ],
    [
      "POST",
      "/updates/apply",
      () => {
        s.updates.updating = true;
        later(4000, () => {
          s.updates.updates.unshift({
            at: new Date().toISOString(),
            startedBy: sam.name,
            from: s.updates.installed,
            to: s.updates.newest ?? s.updates.installed,
            kind: "fix",
            outcome: "succeeded",
          });
          s.updates.installed = s.updates.newest ?? s.updates.installed;
          s.updates.newest = undefined;
          s.updates.updating = false;
          onEvent({ kind: "update", id: 0 });
        });
        return { status: 202 };
      },
    ],
    [
      "POST",
      "/backups",
      () => {
        later(2500, () => {
          s.backups.backups.unshift({
            at: new Date().toISOString(),
            startedBy: sam.name,
            endpoint: s.backups.destination?.endpoint ?? "",
            bucket: s.backups.destination?.bucket ?? "",
            object: `head-office/lanvoy-${new Date().toISOString().slice(0, 19)}.tar.age`,
            succeeded: true,
            size: 185 * 2 ** 20,
          });
          onEvent({ kind: "backup", id: 0 });
        });
        return { status: 202 };
      },
    ],
    [
      "POST",
      "/catalog/{image}/download",
      (p) => {
        const images = s.catalog.releases.flatMap((r) => [
          r,
          ...(r.cloud ? [r.cloud] : []),
          ...(r.template ? [r.template] : []),
        ]);
        return find(
          images,
          (i) => i.id === p.image,
          "image",
          (image) => {
            image.state = "downloading";
            image.total = 900 * 2 ** 20;
            image.received = 0;
            const step = () => {
              image.received = Math.min(
                image.total ?? 0,
                (image.received ?? 0) + 150 * 2 ** 20,
              );
              if (image.received >= (image.total ?? 0)) {
                image.state = "checked";
                image.file = `${image.id}.iso`;
                image.size = image.total ?? 0;
                image.checkedAt = new Date().toISOString();
              } else {
                later(1000, step);
              }
              onEvent({ kind: "catalog", id: 0 });
            };
            later(1000, step);
            onEvent({ kind: "catalog", id: 0 });
            return { status: 202 };
          },
        );
      },
    ],
    ["POST", "/mail/test", () => done],
    ["POST", "/documentation-export/run", () => done],
    ["POST", "/setup/finish", () => done],
  ];

  const compiled = [
    ...routes.map(([method, pattern, handler]) => ({
      method,
      pattern,
      handler,
    })),
    ...previewed.map((pattern) => ({
      method: "POST",
      pattern,
      handler: (p: Params, _: URLSearchParams, body: Body) =>
        preview(pattern, p, body),
    })),
  ].map((r) => ({
    ...r,
    regex: new RegExp(
      `^${r.pattern.replaceAll(/\{(\w+)\}/g, "(?<$1>[^/]+)")}$`,
    ),
  }));

  /** Answers a request to the API, at path below /api/v1. */
  function answer(
    method: string,
    path: string,
    query: URLSearchParams,
    body: Body,
  ): Answer {
    for (const r of compiled) {
      if (r.method !== method) {
        continue;
      }
      const match = r.regex.exec(path);
      if (match) {
        const params: Params = {};
        for (const [k, v] of Object.entries(match.groups ?? {})) {
          params[k] = decodeURIComponent(v);
        }
        return r.handler(params, query, body);
      }
    }
    return method === "GET"
      ? {
          status: 404,
          body: { message: `${refusal} (${path})` },
          unknown: true,
        }
      : { ...refused(), unknown: true };
  }

  return {
    answer,
    sample: s,
    stop: () => {
      for (const id of timers) {
        window.clearTimeout(id);
      }
    },
  };
}
