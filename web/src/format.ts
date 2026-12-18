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

/** A number of bytes in binary units, as memory and Proxmox VE's disks are given: "4 GiB", "512 MiB". */
export function binary(bytes: number): string {
  if (bytes >= 2 ** 30) {
    const gib = bytes / 2 ** 30;
    return `${Number.isInteger(gib) ? String(gib) : gib.toFixed(1)} GiB`;
  }
  return `${String(Math.round(bytes / 2 ** 20))} MiB`;
}

/** A guest's kind as people say it. */
export function guestKind(g: Schemas["Guest"]): string {
  return g.kind === "lxc" ? "container" : "virtual machine";
}

/** A guest's addresses, or why they are not known. */
export function addressesText(g: Schemas["Guest"]): string {
  const addresses = g.interfaces.flatMap((i) => i.addresses);
  if (addresses.length > 0) {
    return addresses.join(", ");
  }
  return g.addressesNote ? `not known: ${g.addressesNote}` : "none";
}

/** How long ago a time was, as people say it: "just now", "5 minutes ago", "3 days ago". */
export function ago(iso: string, now: Date = new Date()): string {
  const minutes = Math.floor(
    (now.getTime() - new Date(iso).getTime()) / 60_000,
  );
  const say = (n: number, unit: string) =>
    `${String(n)} ${unit}${n === 1 ? "" : "s"} ago`;
  if (minutes < 1) {
    return "just now";
  }
  if (minutes < 60) {
    return say(minutes, "minute");
  }
  const hours = Math.floor(minutes / 60);
  if (hours < 48) {
    return say(hours, "hour");
  }
  return say(Math.floor(hours / 24), "day");
}

/**
 * Whether a disk's model names its size, as "PC711 NVMe SK hynix 512GB" does:
 * a figure in gigabytes or terabytes within a tenth of what the disk holds,
 * so a model naming another size never hides the disk's own.
 */
export function sizeNamed(model: string | undefined, bytes: number): boolean {
  for (const m of (model ?? "").matchAll(/(\d+(?:\.\d+)?) ?([GT])B\b/gi)) {
    const unit = (m[2] ?? "").toUpperCase() === "T" ? 1e12 : 1e9;
    if (Math.abs(Number(m[1]) * unit - bytes) <= bytes / 10) {
      return true;
    }
  }
  return false;
}
