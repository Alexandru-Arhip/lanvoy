import type { Schemas } from "../api/client";
import { sizeNamed } from "../format";

/** size writes a number of bytes in gigabytes, as disks are sold. */
function size(bytes: number): string {
  return `${String(Math.round(bytes / 1e9))} GB`;
}

/** health writes a part's health, or nothing when it is fine or unknown. */
function health(h: string): string {
  return h === "" || h === "OK" ? "" : `, ${h.toLowerCase()}`;
}

/**
 * The rows of a table showing a machine's processors, memory, disks and
 * network cards, as its management interface or its system reads them.
 */
export function HardwareParts({ hw }: { hw: Schemas["Hardware"] }) {
  return (
    <>
      <tr>
        <th>Processors</th>
        <td data-testid="processors">
          {hw.processors
            .map(
              (p) =>
                `${p.name}${p.model ? `: ${p.model}` : ""}, ${String(p.cores)} cores${health(p.health)}`,
            )
            .join("; ") || "none reported"}
        </td>
      </tr>
      <tr>
        <th>Memory</th>
        <td data-testid="memory">
          {String(hw.memoryGiB)} GiB
          {hw.memory.length > 0 &&
            `: ${hw.memory
              .map(
                (m) =>
                  `${m.name} ${String(m.capacityMiB / 1024)} GiB${m.type ? ` ${m.type}` : ""}${health(m.health)}`,
              )
              .join("; ")}`}
        </td>
      </tr>
      <tr>
        <th>Disks</th>
        <td data-testid="disks">
          {hw.disks
            .map(
              (d) =>
                `${d.name}${d.model ? ` (${d.model})` : ""}${sizeNamed(d.model, d.capacityBytes) ? "" : `, ${size(d.capacityBytes)}`}${health(d.health)}`,
            )
            .join("; ") || "none reported"}
        </td>
      </tr>
      <tr>
        <th>Network cards</th>
        <td data-testid="network-cards">
          {hw.networkCards
            .map(
              (n) =>
                `${n.name}${n.mac && n.mac !== n.name.toLowerCase() ? ` ${n.mac}` : ""}${n.link ? `, ${n.link}` : ""}${health(n.health)}`,
            )
            .join("; ") || "none reported"}
        </td>
      </tr>
    </>
  );
}
