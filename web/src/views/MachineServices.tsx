import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { WorkloadLogs } from "./WorkloadLogs";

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
          <WorkloadLogs
            key={reading}
            machine={machine}
            workload={{ kind: "service", name: reading }}
          />
        </section>
      )}
    </>
  );
}
