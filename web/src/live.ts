import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";

import type { Schemas } from "./api/client";

/** The API paths whose data each kind of event makes stale. */
const stale: Record<Schemas["Event"]["kind"], string[]> = {
  machine: [
    "/capacity",
    "/machines",
    "/machines/{machine}",
    "/machines/{machine}/backup-server",
    "/local-users",
    "/sticks",
    "/inventory/assets",
    "/inventory/assets/{asset}",
    "/history",
  ],
  cluster: [
    "/capacity",
    "/clusters",
    "/clusters/{cluster}",
    "/clusters/{cluster}/backups",
    "/clusters/{cluster}/backups/guests/{machine}",
    "/history",
  ],
  kubernetes: [
    "/kubernetes-clusters",
    "/kubernetes-clusters/{kubernetesCluster}",
    "/machines/{machine}",
  ],
  backup: ["/backups", "/history"],
  update: ["/updates", "/history"],
  flag: ["/flags", "/history"],
  plan: ["/capacity", "/plan", "/sticks", "/history"],
  catalog: ["/catalog"],
  inventory: [
    "/inventory/places",
    "/inventory/assets",
    "/inventory/assets/{asset}",
    "/machines/{machine}",
    "/note",
    "/notes",
    "/history",
  ],
  note: [
    "/note",
    "/notes",
    "/note-versions/{version}",
    "/layers/{layer}",
    "/trace",
    "/history",
  ],
  export: ["/documentation-export", "/flags"],
  change: [
    "/catalog",
    "/changes/{change}",
    "/history",
    "/machines",
    "/machines/{machine}",
    "/machines/{machine}/backup-server",
    "/clusters",
    "/clusters/{cluster}",
    "/clusters/{cluster}/backups",
    "/clusters/{cluster}/backups/guests/{machine}",
    "/kubernetes-clusters",
    "/kubernetes-clusters/{kubernetesCluster}",
    "/sticks",
    "/emergency-keys",
    "/certificate",
    "/backups",
    "/mail",
    "/updates",
    "/people",
    "/profile/keys",
    "/local-users",
  ],
};

function invalidate(client: QueryClient, paths: string[]) {
  void client.invalidateQueries({
    predicate: (query) => paths.includes(String(query.queryKey[1])),
  });
}

/**
 * Keeps what is on screen current: the core sends an event whenever
 * something changes, and the data it names is fetched again. After a lost
 * connection, everything is.
 */
export function useLiveState() {
  const client = useQueryClient();
  useEffect(() => {
    let socket: WebSocket | undefined;
    let retry: number | undefined;
    let stopped = false;
    const connect = () => {
      const scheme = window.location.protocol === "https:" ? "wss" : "ws";
      socket = new WebSocket(
        `${scheme}://${window.location.host}/api/v1/events`,
      );
      socket.onopen = () => void client.invalidateQueries();
      socket.onmessage = (message: MessageEvent<string>) => {
        const event = JSON.parse(message.data) as Schemas["Event"];
        invalidate(client, stale[event.kind]);
      };
      socket.onclose = () => {
        if (!stopped) {
          retry = window.setTimeout(connect, 2000);
        }
      };
    };
    connect();
    return () => {
      stopped = true;
      window.clearTimeout(retry);
      socket?.close();
    };
  }, [client]);
}
