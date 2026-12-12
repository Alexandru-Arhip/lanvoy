import type { LinkProps } from "@tanstack/react-router";

type To = NonNullable<LinkProps["to"]>;

/** A page a section lists in its tabs. */
export interface Page {
  label: string;
  to: To;
}

/** One entry of the rail, with the pages it holds. */
export interface Section {
  label:
    "Flags" | "Infrastructure" | "Layers" | "Records" | "History" | "Lanvoy";
  /** Its pages; the rail opens the first. */
  pages: [Page, ...Page[]];
  /** Paths below these prefixes belong to the section, such as a machine's page. */
  prefixes: string[];
}

/**
 * The rail's sections, in the order the interface concept gives. Overview
 * joins them with the page that fills it.
 */
export const sections: Section[] = [
  {
    label: "Flags",
    pages: [{ label: "Flags", to: "/flags" }],
    prefixes: [],
  },
  {
    label: "Infrastructure",
    pages: [
      { label: "Machines", to: "/" },
      { label: "Clusters", to: "/clusters" },
      { label: "Machine updates", to: "/machine-updates" },
      { label: "Packages", to: "/packages" },
      { label: "Local users", to: "/local-users" },
      { label: "Catalog", to: "/catalog" },
      { label: "Address plan", to: "/plan" },
      { label: "Connect a machine", to: "/connect" },
      { label: "Connect a management interface", to: "/connect-interface" },
    ],
    prefixes: ["/machines/", "/clusters/", "/kubernetes/"],
  },
  {
    label: "Layers",
    pages: [
      { label: "Services", to: "/layers/services" },
      { label: "Containers", to: "/layers/containers" },
      { label: "Guests", to: "/layers/guests" },
      { label: "Operating systems", to: "/layers/systems" },
      { label: "Bare metal", to: "/layers/metal" },
      { label: "Network", to: "/layers/network" },
      { label: "Capacity", to: "/layers/capacity" },
    ],
    prefixes: ["/layers/"],
  },
  {
    label: "Records",
    pages: [
      { label: "Inventory", to: "/inventory" },
      { label: "Places", to: "/places" },
      { label: "Notes", to: "/notes" },
      { label: "Documentation", to: "/documentation" },
    ],
    prefixes: ["/inventory/", "/notes/", "/documentation/"],
  },
  {
    label: "History",
    pages: [{ label: "History", to: "/history" }],
    prefixes: ["/changes/"],
  },
  {
    label: "Lanvoy",
    pages: [
      { label: "People", to: "/people" },
      { label: "Your SSH keys", to: "/profile" },
      { label: "Emergency keys", to: "/emergency-keys" },
      { label: "Time servers, console and DNS servers", to: "/settings" },
      { label: "Email", to: "/email" },
      { label: "Documentation export", to: "/documentation-export" },
      { label: "Certificate", to: "/certificate" },
      { label: "Updates", to: "/updates" },
      { label: "Backups", to: "/backups" },
    ],
    prefixes: [],
  },
];

/** The section a path belongs to, if any. */
export function sectionOf(path: string): Section | undefined {
  return sections.find(
    (s) =>
      s.pages.some((p) => p.to === path) ||
      s.prefixes.some((prefix) => path.startsWith(prefix)),
  );
}

/** The page of its section a path is, if it is one of the listed pages. */
export function pageOf(path: string): Page | undefined {
  return sectionOf(path)?.pages.find((p) => p.to === path);
}
