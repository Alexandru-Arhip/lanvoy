import type { Schemas } from "./api/client";

/** A date and time as the reader's locale writes it. */
export function when(iso: string): string {
  return new Date(iso).toLocaleString();
}

/** What a machine runs: its distribution, then its products, as "debian 13 · Proxmox VE 9.0.11". */
export function system(m: Schemas["Machine"]): string {
  return [
    `${m.distribution} ${m.version}`,
    ...m.products.map((p) => `${p.name} ${p.version}`),
  ].join(" · ");
}
