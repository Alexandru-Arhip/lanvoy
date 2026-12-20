/*
 * What demo mode's development server answers itself: the documentation's
 * pages, which the interface shows in a frame that runs no script, and the
 * files its links download. vite.config.ts serves them, from a fresh sample.
 */
import { sample } from "./data";
import { describe, trace } from "./derive";

export interface File {
  status: number;
  type: string;
  body: string;
  name?: string;
}

const escape = (text: string) =>
  text
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;");

function page(
  title: string,
  kind: string,
  body: string,
  dark: boolean,
): string {
  const [bg, fg, muted, line] = dark
    ? ["#12151a", "#e6e9ee", "#a3abb7", "#2a3038"]
    : ["#ffffff", "#1b1f24", "#5a6372", "#e2e5ea"];
  return `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>${escape(title)}</title><style>
body{margin:0;padding:24px 28px;font:13px/1.5 system-ui,sans-serif;background:${bg};color:${fg}}
h1{margin:0 0 2px;font-size:21px}h2{margin:22px 0 6px;font-size:15px}
.kind,.muted{color:${muted}}.sample{margin:12px 0 0;padding:8px 10px;border:1px dashed ${line};border-radius:8px;color:${muted}}
table{border-collapse:collapse;width:100%}td,th{padding:5px 8px;border-bottom:1px solid ${line};text-align:left;vertical-align:top}
</style></head><body><h1>${escape(title)}</h1><p class="kind">${escape(kind)}</p>${body}
<p class="sample">This is sample data: Lanvoy writes this page from its model, and here the model is made up.</p></body></html>`;
}

function rows(cells: string[][]): string {
  return `<table>${cells.map((r) => `<tr>${r.map((c) => `<td>${escape(c)}</td>`).join("")}</tr>`).join("")}</table>`;
}

function documentation(name: string, dark: boolean): File {
  const s = sample();
  let body: string;
  let title: string;
  let kind: string;
  switch (name) {
    case "overview":
      title = "Overview";
      kind = "the company's infrastructure";
      body = `<h2>In figures</h2>${rows([
        ["Machines", String(s.machines.length)],
        ["Proxmox VE clusters", String(s.clusters.length)],
        ["Kubernetes clusters", String(s.kubernetes.length)],
        ["Subnets", String(s.plan.subnets.length)],
        ["Assets", String(s.assets.length)],
      ])}<h2>Flags</h2>${rows(s.flags.map((f) => [f.level, f.thing?.name ?? "", f.message]))}`;
      break;
    case "plan":
      title = "Address plan";
      kind = "subnets and VLANs";
      body = rows(
        s.plan.subnets.map((x) => [
          x.network,
          x.vlan ? `VLAN ${String(x.vlan.vlanId)}` : "no VLAN",
          x.purpose,
          x.gateway,
        ]),
      );
      break;
    case "clusters":
      title = "Clusters";
      kind = "Proxmox VE and Kubernetes";
      body = rows([
        ...s.clusters.map((c) => [
          c.name,
          "Proxmox VE cluster",
          `${String(c.status?.members.length ?? 0)} members`,
        ]),
        ...s.kubernetes.map((k) => [
          k.name,
          "Kubernetes cluster",
          `${String(k.nodes.length)} nodes`,
        ]),
      ]);
      break;
    case "locations":
      title = "Locations";
      kind = "places and what stands in them";
      body = rows(
        s.places.map((p) => [
          p.path,
          p.rack ? `rack, ${String(p.height)} units` : "",
          s.assets
            .filter((a) => a.place === p.id)
            .map((a) => a.name)
            .join(", "),
        ]),
      );
      break;
    case "flags":
      title = "Flags";
      kind = "what needs someone";
      body = rows(
        s.flags.map((f) => [
          f.level,
          f.message,
          f.acknowledgment ? `acknowledged by ${f.acknowledgment.name}` : "",
        ]),
      );
      break;
    default: {
      const thing = name.replace("-", ":");
      const t = trace(s, thing);
      if (!t) {
        return {
          status: 404,
          type: "text/plain",
          body: `The sample has no page ${name}.`,
        };
      }
      ({ name: title, kind } = describe(s, thing));
      const note = s.notes.find((n) => n.thing === thing);
      body =
        (note
          ? `<h2>Note</h2><p>${escape(note.text).replaceAll("\n", "<br>")}</p>`
          : "") +
        t.tiers
          .map(
            (tier) =>
              `<h2>${escape(tier.name)}</h2>${rows(tier.boxes.map((b) => [b.name, b.kind, b.state, b.details.join(", ")]))}`,
          )
          .join("");
    }
  }
  return {
    status: 200,
    type: "text/html; charset=utf-8",
    body: page(title, kind, body, dark),
  };
}

function csv(cells: (string | number)[][]): string {
  return cells
    .map((r) =>
      r
        .map((c) =>
          /[",\n]/.test(String(c))
            ? `"${String(c).replaceAll('"', '""')}"`
            : String(c),
        )
        .join(","),
    )
    .join("\n");
}

const assetColumns = [
  "tag",
  "name",
  "kind",
  "maker",
  "model",
  "serial number",
  "state",
  "place",
  "rack unit",
  "rack units",
  "owner",
  "supplier",
  "purchased on",
  "price",
  "currency",
  "order reference",
  "warranty ends",
  "warranty provider",
];

/** The file for a request to the API that no fetch makes, or none. */
export function apiFile(url: URL): File | undefined {
  const path = url.pathname.replace(/^\/api\/v1/, "");
  const docs = /^\/documentation\/([^/]+)$/.exec(path);
  if (docs?.[1]) {
    return documentation(
      decodeURIComponent(docs[1]),
      url.searchParams.get("theme") === "dark",
    );
  }
  if (path === "/inventory/template.csv") {
    return {
      status: 200,
      type: "text/csv",
      body: csv([assetColumns]),
      name: "inventory-template.csv",
    };
  }
  if (path === "/inventory/assets.csv") {
    const s = sample();
    return {
      status: 200,
      type: "text/csv",
      name: "inventory.csv",
      body: csv([
        assetColumns,
        ...s.assets.map((a) => [
          a.tag,
          a.name,
          a.kind,
          a.maker,
          a.model,
          a.serialNumber,
          a.state,
          a.placePath,
          a.rackUnit,
          a.rackUnits,
          a.owner,
          a.supplier,
          a.purchasedOn,
          a.price,
          a.currency,
          a.orderReference,
          a.warrantyEnds,
          a.warrantyProvider,
        ]),
      ]),
    };
  }
  return undefined;
}
