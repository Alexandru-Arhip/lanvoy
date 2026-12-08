import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { WorkloadLogs } from "./WorkloadLogs";

type Container = Schemas["DockerContainer"];

/** A container's state, as people say it. */
function stateText(c: Container): string {
  switch (c.state) {
    case "exited":
      return `exited (code ${String(c.exitCode)})`;
    case "restarting":
      return `restarting (exit code ${String(c.exitCode)})`;
    case "running":
      return c.health ? `running, ${c.health}` : "running";
    default:
      return c.state;
  }
}

/** When something happened, as people read it. */
function sinceText(at: string): string {
  return new Date(at).toLocaleString();
}

/** The rows of containers, each with its logs and restart. */
function ContainerRows({
  containers,
  onLogs,
  onRestart,
  restarting,
}: {
  containers: Container[];
  onLogs: (name: string) => void;
  onRestart: (name: string) => void;
  restarting: boolean;
}) {
  return (
    <>
      {containers.map((c) => (
        <tr key={c.name} data-testid={`container-${c.name}`}>
          <td>{c.service ? `${c.name} (${c.service})` : c.name}</td>
          <td>
            {c.image}{" "}
            <small>{c.imageId.replace(/^sha256:/, "").slice(0, 12)}</small>
          </td>
          <td>{stateText(c)}</td>
          <td>{sinceText(c.since)}</td>
          <td>
            {c.restartPolicy}, {String(c.restartCount)} restarts
          </td>
          <td>
            <button
              type="button"
              aria-label={`Read the logs of ${c.name}`}
              onClick={() => {
                onLogs(c.name);
              }}
            >
              Logs
            </button>{" "}
            {c.restartable && (
              <button
                type="button"
                aria-label={`Preview restarting ${c.name}`}
                disabled={restarting}
                onClick={() => {
                  onRestart(c.name);
                }}
              >
                Restart
              </button>
            )}
          </td>
        </tr>
      ))}
    </>
  );
}

/** The head of a table of containers. */
function ContainerHead() {
  return (
    <thead>
      <tr>
        <th>Container</th>
        <th>Image</th>
        <th>State</th>
        <th>Since</th>
        <th>Restarts</th>
        <th>Actions</th>
      </tr>
    </thead>
  );
}

/**
 * A machine's Docker containers, as its last read found them: its Compose
 * stacks with their containers, then those outside any stack, each with its
 * logs and a restart. Nothing shows on a machine without Docker Engine.
 */
export function MachineContainers({
  machine,
  docker,
}: {
  machine: number;
  docker: Schemas["MachineDocker"] | undefined;
}) {
  const navigate = useNavigate();
  const restartContainer = $api.useMutation(
    "post",
    "/machines/{machine}/containers/{container}/restart",
    {
      onSuccess: (p) =>
        navigate({ to: "/changes/$change", params: { change: p.change } }),
    },
  );
  const restartStack = $api.useMutation(
    "post",
    "/machines/{machine}/stacks/{stack}/restart",
    {
      onSuccess: (p) =>
        navigate({ to: "/changes/$change", params: { change: p.change } }),
    },
  );
  const [reading, setReading] = useState<string | undefined>();

  if (!docker) {
    return null;
  }
  const pending = restartContainer.isPending || restartStack.isPending;
  const restart = (container: string) => {
    restartContainer.mutate({ params: { path: { machine, container } } });
  };

  return (
    <>
      <h2>Containers</h2>
      {docker.state === "stopped" ? (
        <p data-testid="docker" role="alert">
          Docker is installed, but its daemon does not run, so none of its
          containers run.
        </p>
      ) : (
        <section data-testid="docker">
          <p>
            Docker Engine {docker.version}. Those that need attention come
            first. Restarting a container is a change, which needs approval only
            when containers of its stack depend on it; restarting a stack
            restarts its containers one after the other, in the order Compose
            starts them.
          </p>
          {docker.stacks.length === 0 && docker.containers.length === 0 && (
            <p>Docker runs no containers.</p>
          )}
          {docker.stacks.map((s) => (
            <section key={s.project} data-testid={`stack-${s.project}`}>
              <h3>
                The stack {s.project}, {s.state}
              </h3>
              <p>
                Run by Compose from {s.folder || "an unknown folder"}.{" "}
                {s.restartable && (
                  <button
                    type="button"
                    aria-label={`Preview restarting the stack ${s.project}`}
                    disabled={pending}
                    onClick={() => {
                      restartStack.mutate({
                        params: { path: { machine, stack: s.project } },
                      });
                    }}
                  >
                    Restart the stack
                  </button>
                )}
              </p>
              <table>
                <ContainerHead />
                <tbody>
                  <ContainerRows
                    containers={s.containers}
                    onLogs={setReading}
                    onRestart={restart}
                    restarting={pending}
                  />
                </tbody>
              </table>
            </section>
          ))}
          {docker.containers.length > 0 && (
            <>
              {docker.stacks.length > 0 && <h3>Outside any stack</h3>}
              <table data-testid="containers">
                <ContainerHead />
                <tbody>
                  <ContainerRows
                    containers={docker.containers}
                    onLogs={setReading}
                    onRestart={restart}
                    restarting={pending}
                  />
                </tbody>
              </table>
            </>
          )}
          {restartContainer.isError && (
            <p role="alert">{message(restartContainer.error)}</p>
          )}
          {restartStack.isError && (
            <p role="alert">{message(restartStack.error)}</p>
          )}
        </section>
      )}
      {reading && (
        <section data-testid="container-logs">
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
            workload={{ kind: "container", name: reading }}
          />
        </section>
      )}
    </>
  );
}
