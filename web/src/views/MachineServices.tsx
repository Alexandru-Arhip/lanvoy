import { useNavigate } from "@tanstack/react-router";
import { useEffect, useState } from "react";

import { $api, message, type Schemas } from "../api/client";

/** At most this many lines of a service's logs stay on the page. */
const keptLines = 2000;

/** A service's state, as people say it. */
function stateText(u: Schemas["SystemService"]): string {
  switch (u.state) {
    case "failed":
      return `failed (${u.result})`;
    case "skipped":
      return "skipped: its conditions are not met";
    case "ended":
      return "ended on its own";
    default:
      return u.state;
  }
}

/** A service's logs as they come: its latest lines, then each new one. */
function LogStream({ machine, unit }: { machine: number; unit: string }) {
  const [lines, setLines] = useState<string[]>([]);
  const [state, setState] = useState("opening");

  useEffect(() => {
    const scheme = window.location.protocol === "https:" ? "wss" : "ws";
    const socket = new WebSocket(
      `${scheme}://${window.location.host}/api/v1/machines/${String(machine)}/services/${encodeURIComponent(unit)}/logs`,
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
  }, [machine, unit]);

  return (
    <>
      <p data-testid="logs-state">
        The logs of {unit} are {state}.
      </p>
      <pre className="logs" data-testid="logs">
        {lines.join("\n")}
      </pre>
    </>
  );
}

/** A service's logs, once one may read them, or why one may not. */
function ServiceLogs({ machine, unit }: { machine: number; unit: string }) {
  const check = $api.useQuery(
    "get",
    "/machines/{machine}/services/{unit}/logs/check",
    { params: { path: { machine, unit } } },
  );
  if (check.isError) {
    return <p role="alert">{message(check.error)}</p>;
  }
  if (check.data?.state === "not allowed") {
    return <p data-testid="logs-state">{check.data.reason}.</p>;
  }
  if (check.data?.state !== "allowed") {
    return <p>Checking…</p>;
  }
  return <LogStream machine={machine} unit={unit} />;
}

/**
 * A machine's system services: its daemons and every unit that failed, as
 * its last read found them, each with its logs and a restart.
 */
export function MachineServices({
  machine,
  services,
}: {
  machine: number;
  services: Schemas["MachineServices"] | undefined;
}) {
  const navigate = useNavigate();
  const restart = $api.useMutation(
    "post",
    "/machines/{machine}/services/{unit}/restart",
    {
      onSuccess: (p) =>
        navigate({ to: "/changes/$change", params: { change: p.change } }),
    },
  );
  const [reading, setReading] = useState<string | undefined>();

  return (
    <>
      <h2>Services</h2>
      {!services ? (
        <p>Not read yet.</p>
      ) : (
        <>
          <p>
            Its daemons and every unit that failed, those that need attention
            first. Restarting one is a change, which needs approval only when
            other running units restart along with it.
          </p>
          <table data-testid="services">
            <thead>
              <tr>
                <th>Service</th>
                <th>What it does</th>
                <th>State</th>
                <th>Starts at boot</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {services.units.map((u) => (
                <tr key={u.unit} data-testid={`service-${u.unit}`}>
                  <td>{u.unit}</td>
                  <td>{u.description}</td>
                  <td>{stateText(u)}</td>
                  <td>{u.atBoot}</td>
                  <td>
                    <button
                      type="button"
                      aria-label={`Read the logs of ${u.unit}`}
                      onClick={() => {
                        setReading(u.unit);
                      }}
                    >
                      Logs
                    </button>{" "}
                    {u.restartable && (
                      <button
                        type="button"
                        aria-label={
                          u.daemon
                            ? `Preview restarting ${u.unit}`
                            : `Preview running ${u.unit} again`
                        }
                        disabled={restart.isPending}
                        onClick={() => {
                          restart.mutate({
                            params: { path: { machine, unit: u.unit } },
                          });
                        }}
                      >
                        {u.daemon ? "Restart" : "Run again"}
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {restart.isError && <p role="alert">{message(restart.error)}</p>}
        </>
      )}
      {reading && (
        <section data-testid="service-logs">
          <h3>The logs of {reading}</h3>
          <button
            type="button"
            onClick={() => {
              setReading(undefined);
            }}
          >
            Close the logs
          </button>
          <ServiceLogs key={reading} machine={machine} unit={reading} />
        </section>
      )}
    </>
  );
}
