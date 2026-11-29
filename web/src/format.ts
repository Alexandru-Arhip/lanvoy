import type { Schemas } from "./api/client";

/** A date and time as the reader's locale writes it; "not yet" for none. */
export function when(iso: string | undefined): string {
  return iso ? new Date(iso).toLocaleString() : "not yet";
}

/** What a machine runs: its distribution, then its products, as "debian 13 · Proxmox VE 9.0.11". */
export function system(m: Schemas["Machine"]): string {
  if (!m.osReached) {
    return "no operating system reached yet";
  }
  return [
    `${m.distribution} ${m.version}`,
    ...m.products.map((p) => `${p.name} ${p.version}`),
  ].join(" · ");
}

/** A management interface's power state as people say it. */
export function powerText(i: Schemas["ManagementInterface"]): string {
  return i.power === "" ? "not read yet" : i.power.toLowerCase();
}

/** Whether a machine answers, through its operating system or else its management interface. */
export function answers(m: Schemas["Machine"]): string {
  if (m.osReached) {
    return m.reachable ? "yes" : "no: unreachable";
  }
  return m.managementInterface?.reachable
    ? "through its management interface"
    : "no: its management interface is unreachable";
}
