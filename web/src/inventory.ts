import type { components } from "./api/schema";

export type Asset = components["schemas"]["Asset"];
export type AssetFields = components["schemas"]["AssetFields"];
export type Place = components["schemas"]["Place"];

export const kinds: AssetFields["kind"][] = [
  "server",
  "switch",
  "disk",
  "laptop",
  "other",
];
export const states: NonNullable<AssetFields["state"]>[] = [
  "in use",
  "spare",
  "in repair",
  "retired",
];

/** Where an asset is: its place, with its rack units. */
export function whereText(a: Asset): string {
  if (!a.placePath) {
    return "";
  }
  if (!a.rackUnit) {
    return a.placePath;
  }
  const top = a.rackUnit + a.rackUnits - 1;
  return top === a.rackUnit
    ? `${a.placePath}, unit ${String(a.rackUnit)}`
    : `${a.placePath}, units ${String(a.rackUnit)} to ${String(top)}`;
}

/** An asset's warranty: when it ends, and whether it is flagged. */
export function warrantyText(a: Asset): string {
  if (!a.warrantyEnds) {
    return "";
  }
  switch (a.warranty) {
    case "ends soon":
      return `ends ${a.warrantyEnds}, soon`;
    case "ended":
      return `ended ${a.warrantyEnds}`;
    default:
      return a.state === "retired" && a.warrantyEnds < today()
        ? `ended ${a.warrantyEnds}`
        : `ends ${a.warrantyEnds}`;
  }
}

function today(): string {
  return new Date().toISOString().slice(0, 10);
}
