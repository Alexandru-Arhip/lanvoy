import {
  createRootRoute,
  createRoute,
  createRouter,
  lazyRouteComponent,
  Outlet,
} from "@tanstack/react-router";

import { whenUnauthorized } from "./api/client";
import { Capacity } from "./views/Capacity";
import { Layer } from "./views/Layer";
import { Trace } from "./views/Trace";
import { Change } from "./views/Change";
import { Connect } from "./views/Connect";
import { ConnectInterface } from "./views/ConnectInterface";
import { Backups } from "./views/Backups";
import { Certificate } from "./views/Certificate";
import { Email } from "./views/Email";
import { EmergencyKeys } from "./views/EmergencyKeys";
import { Flags } from "./views/Flags";
import { History } from "./views/History";
import { ImportAssets } from "./views/ImportAssets";
import { Inventory } from "./views/Inventory";
import { Layout } from "./views/Layout";
import { Machine } from "./views/Machine";
import { Machines } from "./views/Machines";
import { Cluster } from "./views/Cluster";
import { Clusters } from "./views/Clusters";
import { KubernetesCluster } from "./views/Kubernetes";
import { AddressPlan } from "./views/AddressPlan";
import { Asset } from "./views/Asset";
import { Catalog } from "./views/Catalog";
import { LocalUsers } from "./views/LocalUsers";
import { MachineUpdates } from "./views/MachineUpdates";
import { Packages } from "./views/Packages";
import { Settings } from "./views/Settings";
import { People } from "./views/People";
import { Documentation, DocumentationPage } from "./views/Documentation";
import { DocumentationExport } from "./views/DocumentationExport";
import { Notes, NoteVersion } from "./views/Notes";
import { Places } from "./views/Places";
import { Profile } from "./views/Profile";
import { Setup } from "./views/Setup";
import { SignIn } from "./views/SignIn";
import { Updates } from "./views/Updates";

const id = {
  parse: (value: string) => Number(value),
  stringify: (value: number) => String(value),
};

const rootRoute = createRootRoute({ component: Outlet });

const signInRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/sign-in",
  component: SignIn,
});

const setupRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/setup",
  component: Setup,
});

/** Every view that needs a session shares the layout and live state. */
const appRoute = createRoute({
  getParentRoute: () => rootRoute,
  id: "app",
  component: Layout,
});

const machinesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/",
  component: Machines,
});

export const machineRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/machines/$machine",
  params: {
    parse: (p) => ({ machine: id.parse(p.machine) }),
    stringify: (p) => ({ machine: id.stringify(p.machine) }),
  },
  component: Machine,
});

const clustersRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/clusters",
  component: Clusters,
});

export const clusterRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/clusters/$cluster",
  params: {
    parse: (p) => ({ cluster: id.parse(p.cluster) }),
    stringify: (p) => ({ cluster: id.stringify(p.cluster) }),
  },
  component: Cluster,
});

export const kubernetesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/kubernetes/$cluster",
  params: {
    parse: (p) => ({ cluster: id.parse(p.cluster) }),
    stringify: (p) => ({ cluster: id.stringify(p.cluster) }),
  },
  component: KubernetesCluster,
});

const connectRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/connect",
  component: Connect,
});

const connectInterfaceRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/connect-interface",
  component: ConnectInterface,
});

const keysRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/emergency-keys",
  component: EmergencyKeys,
});

const backupsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/backups",
  component: Backups,
});

const updatesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/updates",
  component: Updates,
});

const profileRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/profile",
  component: Profile,
});

const planRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/plan",
  component: AddressPlan,
});

const catalogRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/catalog",
  component: Catalog,
});

const inventoryRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/inventory",
  component: Inventory,
});

const importAssetsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/inventory/import",
  component: ImportAssets,
});

export const assetRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/inventory/$asset",
  params: {
    parse: (p) => ({ asset: id.parse(p.asset) }),
    stringify: (p) => ({ asset: id.stringify(p.asset) }),
  },
  component: Asset,
});

const placesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/places",
  component: Places,
});

const documentationRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/documentation",
  component: () => <Documentation page="overview" />,
});

export const documentationPageRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/documentation/$page",
  component: DocumentationPage,
});

const notesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/notes",
  component: Notes,
});

export const noteVersionRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/notes/versions/$version",
  params: {
    parse: (p) => ({ version: id.parse(p.version) }),
    stringify: (p) => ({ version: id.stringify(p.version) }),
  },
  component: NoteVersion,
});

const machineUpdatesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/machine-updates",
  component: MachineUpdates,
});

const packagesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/packages",
  component: Packages,
});

const settingsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/settings",
  component: Settings,
});

const localUsersRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/local-users",
  component: LocalUsers,
});

const peopleRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/people",
  component: People,
});

const certificateRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/certificate",
  component: Certificate,
});

export const terminalRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/machines/$machine/terminal",
  params: {
    parse: (p) => ({ machine: id.parse(p.machine) }),
    stringify: (p) => ({ machine: id.stringify(p.machine) }),
  },
  // xterm.js weighs as much as the rest; only this page loads it.
  component: lazyRouteComponent(() => import("./views/Terminal"), "Terminal"),
});

export const consoleRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/machines/$machine/console",
  params: {
    parse: (p) => ({ machine: id.parse(p.machine) }),
    stringify: (p) => ({ machine: id.stringify(p.machine) }),
  },
  component: lazyRouteComponent(() => import("./views/Terminal"), "Console"),
});

export const changeRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/changes/$change",
  params: {
    parse: (p) => ({ change: id.parse(p.change) }),
    stringify: (p) => ({ change: id.stringify(p.change) }),
  },
  component: Change,
});

/** The history's filters live in the address, so a filtered view can be shared. */
export interface HistorySearch {
  thing?: string;
  kind?: string[];
  person?: number;
  from?: string;
  to?: string;
}

const number = (value: unknown) =>
  (typeof value === "number" || typeof value === "string") &&
  value !== "" &&
  !Number.isNaN(Number(value))
    ? Number(value)
    : undefined;
const text = (value: unknown) =>
  typeof value === "string" && value !== "" ? value : undefined;

export const historyRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/history",
  validateSearch: (search: Record<string, unknown>): HistorySearch => ({
    thing: text(search.thing),
    kind: Array.isArray(search.kind)
      ? search.kind.filter((k): k is string => typeof k === "string")
      : typeof search.kind === "string"
        ? [search.kind]
        : undefined,
    person: number(search.person),
    from: text(search.from),
    to: text(search.to),
  }),
  component: History,
});

/** The Flags page's filters, kept in its address. */
export interface FlagsSearch {
  level?: "now" | "attention";
  kind?: string;
  thing?: string;
  q?: string;
}

export const flagsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/flags",
  validateSearch: (search: Record<string, unknown>): FlagsSearch => ({
    level:
      search.level === "now" || search.level === "attention"
        ? search.level
        : undefined,
    kind: text(search.kind),
    thing: text(search.thing),
    q: text(search.q),
  }),
  component: Flags,
});

/** The tabs of the layers view, before Capacity. */
export type LayerName =
  "services" | "containers" | "guests" | "systems" | "metal" | "network";

const servicesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/layers/services",
  component: () => <Layer layer="services" />,
});

const containersRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/layers/containers",
  component: () => <Layer layer="containers" />,
});

const guestsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/layers/guests",
  component: () => <Layer layer="guests" />,
});

const systemsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/layers/systems",
  component: () => <Layer layer="systems" />,
});

const metalRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/layers/metal",
  component: () => <Layer layer="metal" />,
});

const networkRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/layers/network",
  component: () => <Layer layer="network" />,
});

export const traceRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/trace",
  validateSearch: (search: Record<string, unknown>): { thing?: string } => ({
    thing: text(search.thing),
  }),
  component: Trace,
});

const capacityRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/layers/capacity",
  component: Capacity,
});

const documentationExportRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/documentation-export",
  component: DocumentationExport,
});

const emailRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/email",
  component: Email,
});

export const routeTree = rootRoute.addChildren([
  signInRoute,
  setupRoute,
  appRoute.addChildren([
    machinesRoute,
    machineRoute,
    clustersRoute,
    clusterRoute,
    kubernetesRoute,
    connectRoute,
    connectInterfaceRoute,
    keysRoute,
    certificateRoute,
    backupsRoute,
    updatesRoute,
    planRoute,
    catalogRoute,
    inventoryRoute,
    importAssetsRoute,
    assetRoute,
    placesRoute,
    notesRoute,
    noteVersionRoute,
    documentationRoute,
    documentationPageRoute,
    machineUpdatesRoute,
    packagesRoute,
    settingsRoute,
    localUsersRoute,
    peopleRoute,
    profileRoute,
    terminalRoute,
    consoleRoute,
    changeRoute,
    historyRoute,
    flagsRoute,
    emailRoute,
    documentationExportRoute,
    capacityRoute,
    servicesRoute,
    containersRoute,
    guestsRoute,
    systemsRoute,
    metalRoute,
    networkRoute,
    traceRoute,
  ]),
]);

export const router = createRouter({ routeTree });

whenUnauthorized(() => {
  void router.navigate({ to: "/sign-in" });
});

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
}
