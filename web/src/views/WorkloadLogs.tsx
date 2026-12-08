import { useEffect, useState } from "react";

import { $api, message } from "../api/client";

/** At most this many lines of a workload's logs stay on the page. */
const keptLines = 2000;

/** What a reading of logs follows: a system service, or a container. */
export interface Workload {
  kind: "service" | "container";
  name: string;
}

/** The path of a workload's logs, under a machine. */
function logsPath(
  machine: number,
  kind: Workload["kind"],
  name: string,
): string {
  const where = kind === "service" ? "services" : "containers";
  return `/api/v1/machines/${String(machine)}/${where}/${encodeURIComponent(name)}/logs`;
}

/** A workload's logs as they come: its latest lines, then each new one. */
function LogStream({
  machine,
  kind,
  name,
}: {
  machine: number;
  kind: Workload["kind"];
  name: string;
}) {
  const [lines, setLines] = useState<string[]>([]);
  const [state, setState] = useState("opening");

  useEffect(() => {
    const scheme = window.location.protocol === "https:" ? "wss" : "ws";
    const socket = new WebSocket(
      `${scheme}://${window.location.host}${logsPath(machine, kind, name)}`,
    );
    socket.binaryType = "arraybuffer";
    const decoder = new TextDecoder();
    let partial = "";
    socket.onopen = () => {
      setState("open");
    };
    socket.onmessage = (event: MessageEvent<ArrayBuffer>) => {
      const parts = (
        partial + decoder.decode(new Uint8Array(event.data), { stream: true })
      ).split("\n");
      partial = parts.pop() ?? "";
      if (parts.length > 0) {
        setLines((before) => [...before, ...parts].slice(-keptLines));
      }
    };
    socket.onclose = (event) => {
      setState(event.reason ? `closed: ${event.reason}` : "closed");
    };
    return () => {
      socket.close();
    };
  }, [machine, kind, name]);

  return (
    <>
      <p data-testid="logs-state">
        The logs of {name} are {state}.
      </p>
      <pre className="logs" data-testid="logs">
        {lines.join("\n")}
      </pre>
    </>
  );
}

/** Whether one may read a service's logs now. */
function useServiceCheck(machine: number, unit: string, enabled: boolean) {
  return $api.useQuery(
    "get",
    "/machines/{machine}/services/{unit}/logs/check",
    { params: { path: { machine, unit } } },
    { enabled },
  );
}

/** Whether one may read a container's logs now. */
function useContainerCheck(
  machine: number,
  container: string,
  enabled: boolean,
) {
  return $api.useQuery(
    "get",
    "/machines/{machine}/containers/{container}/logs/check",
    { params: { path: { machine, container } } },
    { enabled },
  );
}

/** A workload's logs, once one may read them, or why one may not. */
export function WorkloadLogs({
  machine,
  workload,
}: {
  machine: number;
  workload: Workload;
}) {
  const service = useServiceCheck(
    machine,
    workload.name,
    workload.kind === "service",
  );
  const container = useContainerCheck(
    machine,
    workload.name,
    workload.kind === "container",
  );
  const check = workload.kind === "service" ? service : container;
  if (check.isError) {
    return <p role="alert">{message(check.error)}</p>;
  }
  if (check.data?.state === "not allowed") {
    return <p data-testid="logs-state">{check.data.reason}.</p>;
  }
  if (check.data?.state !== "allowed") {
    return <p>Checking…</p>;
  }
  return (
    <LogStream machine={machine} kind={workload.kind} name={workload.name} />
  );
}
