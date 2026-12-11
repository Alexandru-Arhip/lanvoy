import type { Schemas } from "./api/client";

/** A level as the state dot's class names it. */
export function dotLevel(
  level: Schemas["ThingLevel"],
): "ok" | "attn" | "now" | "off" {
  switch (level) {
    case "act now":
      return "now";
    case "attention":
      return "attn";
    case "off":
      return "off";
    case "ok":
      return "ok";
  }
}

/** Whether a thing has a page of its own, or opens its trace. */
export function hasPage(thing: string): boolean {
  return ["machine", "cluster", "kubernetes", "asset", "subnet"].includes(
    thing.split(":")[0] ?? "",
  );
}
