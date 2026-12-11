import { Link, useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { LogStream } from "./WorkloadLogs";
import { NoteBox } from "./NoteBox";
import { ThingLinks } from "./things";
import { when } from "../format";
import { kubernetesRoute } from "../router";

/** Bytes as people read memory, in GiB. */
function gib(bytes: number): string {
  return `${(bytes / 2 ** 30).toFixed(1)} GiB`;
}

/** A node's state, as people say it. */
function nodeState(n: Schemas["KubernetesNode"]): string {
  const state =
    n.ready === "True"
      ? "ready"
      : n.ready === "False"
        ? "not ready"
        : "unknown";
  return n.unschedulable ? `${state}, cordoned` : state;
}

/** The Kubernetes clusters, with a form to connect one. */
export function KubernetesClusters() {
  const clusters = $api.useQuery("get", "/kubernetes-clusters");
  return (
    <>
      <h2>Kubernetes clusters</h2>
      {clusters.isError && <p role="alert">{message(clusters.error)}</p>}
      {clusters.data?.length === 0 && (
        <p>No Kubernetes cluster is connected yet.</p>
      )}
      {clusters.data && clusters.data.length > 0 && (
        <table data-testid="kubernetes-clusters">
          <thead>
            <tr>
              <th>Cluster</th>
              <th>Nodes</th>
              <th>Workloads</th>
              <th>Kubernetes</th>
              <th>Read</th>
            </tr>
          </thead>
          <tbody>
            {clusters.data.map((c) => (
              <tr key={c.id}>
                <td>
                  <Link to="/kubernetes/$cluster" params={{ cluster: c.id }}>
                    {c.name}
                  </Link>
                </td>
                <td>
                  {String(c.readyNodes)} of {String(c.nodes)} ready
                </td>
                <td>{String(c.workloads)}</td>
                <td>{c.version}</td>
                <td>
                  {c.reachable
                    ? when(c.readAt)
                    : `unreachable since ${when(c.readAt)}`}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <ConnectKubernetes />
    </>
  );
}

function ConnectKubernetes() {
  const navigate = useNavigate();
  const [kubeconfig, setKubeconfig] = useState("");
  const [context, setContext] = useState("");
  const [name, setName] = useState("");
  const contexts = $api.useMutation("post", "/kubernetes-clusters/contexts");
  const preview = $api.useMutation("post", "/kubernetes-clusters/connect", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });

  const read = (text: string) => {
    setKubeconfig(text);
    setContext("");
    if (text.trim()) {
      contexts.mutate({ body: { kubeconfig: text } });
    }
  };
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    preview.mutate({
      body: {
        kubeconfig,
        ...(context ? { context } : {}),
        ...(name ? { name } : {}),
      },
    });
  };

  return (
    <>
      <h3>Connect a Kubernetes cluster</h3>
      <p>
        Give a kubeconfig whose context signs in with a token or a client
        certificate allowed to create a service account. Lanvoy creates its own
        account there, which may read what Lanvoy shows, read pods&apos; logs
        and restart workloads, but neither secrets nor config maps, then forgets
        what you gave. Connecting is an access change, which an admin approves.
      </p>
      <form onSubmit={submit}>
        <label>
          Kubeconfig
          <textarea
            name="kubeconfig"
            rows={8}
            value={kubeconfig}
            onChange={(e) => {
              read(e.target.value);
            }}
            required
          />
        </label>
        <label>
          Or its file
          <input
            type="file"
            onChange={(e) => {
              void e.target.files?.[0]?.text().then(read);
            }}
          />
        </label>
        {contexts.isError && <p role="alert">{message(contexts.error)}</p>}
        {contexts.data && contexts.data.length > 1 && (
          <label>
            Context
            <select
              value={context}
              onChange={(e) => {
                setContext(e.target.value);
              }}
            >
              <option value="">The current one</option>
              {contexts.data.map((c) => (
                <option key={c.name} value={c.name}>
                  {c.name}
                  {c.current ? " (current)" : ""}
                </option>
              ))}
            </select>
          </label>
        )}
        <label>
          Name, if not the kubeconfig&apos;s own
          <input
            name="name"
            value={name}
            onChange={(e) => {
              setName(e.target.value);
            }}
          />
        </label>
        <button type="submit" disabled={preview.isPending}>
          Preview connecting
        </button>
      </form>
      {preview.isError && <p role="alert">{message(preview.error)}</p>}
    </>
  );
}

/** One Kubernetes cluster: its nodes traced to their machines, its workloads. */
export function KubernetesCluster() {
  const { cluster: id } = kubernetesRoute.useParams();
  const navigate = useNavigate();
  const [reading, setReading] = useState<PodReading | undefined>();
  const restart = $api.useMutation(
    "post",
    "/kubernetes-clusters/{kubernetesCluster}/workloads/{namespace}/{kind}/{name}/restart",
    {
      onSuccess: (p) =>
        navigate({ to: "/changes/$change", params: { change: p.change } }),
    },
  );
  const cluster = $api.useQuery(
    "get",
    "/kubernetes-clusters/{kubernetesCluster}",
    {
      params: { path: { kubernetesCluster: id } },
    },
  );
  if (cluster.isError) {
    return <p role="alert">{message(cluster.error)}</p>;
  }
  const c = cluster.data;
  if (!c) {
    return <p>Loading…</p>;
  }
  const namespaces = [...new Set(c.workloads.map((w) => w.namespace))];
  return (
    <>
      <h1>{c.name}</h1>
      <ThingLinks thing={`kubernetes:${String(c.id)}`} name={c.name} />
      <NoteBox thing={`kubernetes:${String(c.id)}`} />
      <p data-testid="kubernetes-summary">
        Kubernetes {c.version || "not read yet"} at {c.server}, trusting its
        certificate authority, SHA-256 {c.authorityFingerprint}.{" "}
        {c.reachable
          ? `Read ${when(c.readAt)}.`
          : `Unreachable since ${when(c.readAt)}: ${c.readError}. What shows is what was last read.`}
      </p>
      <h2>Nodes</h2>
      <table data-testid="kubernetes-nodes">
        <thead>
          <tr>
            <th>Node</th>
            <th>State</th>
            <th>Roles</th>
            <th>Resources</th>
            <th>Machine</th>
          </tr>
        </thead>
        <tbody>
          {c.nodes.map((n) => (
            <tr key={n.name} data-testid={`node-${n.name}`}>
              <td>{n.name}</td>
              <td>{nodeState(n)}</td>
              <td>{n.roles.join(", ")}</td>
              <td>
                {String(n.milliCpus / 1000)} CPUs, {gib(n.memory)},{" "}
                {String(n.pods)} pods
              </td>
              <td>
                {n.machine === undefined ? (
                  "not traced"
                ) : (
                  <>
                    <Link
                      to="/machines/$machine"
                      params={{ machine: n.machine }}
                    >
                      {n.machineName}
                    </Link>
                    {n.physical !== undefined && n.physical !== n.machine && (
                      <>
                        {", on "}
                        <Link
                          to="/machines/$machine"
                          params={{ machine: n.physical }}
                        >
                          {n.physicalName}
                        </Link>
                      </>
                    )}
                  </>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <h2>Workloads</h2>
      <p>Its namespaces: {c.namespaces.join(", ")}.</p>
      {namespaces.map((ns) => (
        <section key={ns} data-testid={`namespace-${ns}`}>
          <h3>{ns}</h3>
          <table>
            <thead>
              <tr>
                <th>Workload</th>
                <th>Ready</th>
                <th>Pods</th>
                <th>Restart</th>
              </tr>
            </thead>
            <tbody>
              {c.workloads
                .filter((w) => w.namespace === ns)
                .map((w) => (
                  <tr
                    key={`${w.kind}/${w.name}`}
                    data-testid={`workload-${w.name}`}
                  >
                    <td>
                      {w.name} ({w.kind})
                    </td>
                    <td>
                      {String(w.ready)} of {String(w.desired)}
                      {w.failed > 0 ? `, ${String(w.failed)} failed` : ""}
                    </td>
                    <td>
                      <ul>
                        {w.pods.map((p) => (
                          <li key={p.name} data-testid={`pod-${p.name}`}>
                            {`${p.name} on ${p.node || "no node yet"}, ${(p.waiting ?? p.phase).toLowerCase()}${p.ready ? ", ready" : ""}${p.restarts > 0 ? `, ${String(p.restarts)} restarts` : ""}`}{" "}
                            <button
                              type="button"
                              aria-label={`Read the logs of ${p.name}`}
                              onClick={() => {
                                setReading({
                                  namespace: w.namespace,
                                  pod: p.name,
                                  containers: p.containers,
                                  container: p.default,
                                  previous: false,
                                  restarted: p.restarts > 0,
                                });
                              }}
                            >
                              Logs
                            </button>
                          </li>
                        ))}
                      </ul>
                    </td>
                    <td>
                      {w.restartable ? (
                        <button
                          type="button"
                          aria-label={`Preview restarting ${w.name}`}
                          title={`Kubernetes replaces its pods ${w.pace}`}
                          disabled={restart.isPending}
                          onClick={() => {
                            const kind = w.kind;
                            if (kind === "Job") {
                              return;
                            }
                            restart.mutate({
                              params: {
                                path: {
                                  kubernetesCluster: id,
                                  namespace: w.namespace,
                                  kind,
                                  name: w.name,
                                },
                              },
                            });
                          }}
                        >
                          Restart
                        </button>
                      ) : (
                        w.refusal
                      )}
                    </td>
                  </tr>
                ))}
            </tbody>
          </table>
        </section>
      ))}
      {restart.isError && <p role="alert">{message(restart.error)}</p>}
      {reading && (
        <PodReadingSection
          cluster={id}
          reading={reading}
          onChange={setReading}
          onClose={() => {
            setReading(undefined);
          }}
        />
      )}
    </>
  );
}

/** A pod's container whose logs are read, of its current run or the one before. */
interface PodReading {
  namespace: string;
  pod: string;
  containers: string[];
  container: string;
  previous: boolean;
  restarted: boolean;
}

/** A pod's logs, once one may read them, or why one may not. */
function PodLogs({ cluster, r }: { cluster: number; r: PodReading }) {
  const check = $api.useQuery(
    "get",
    "/kubernetes-clusters/{kubernetesCluster}/pods/{namespace}/{pod}/logs/check",
    {
      params: {
        path: {
          kubernetesCluster: cluster,
          namespace: r.namespace,
          pod: r.pod,
        },
        query: { container: r.container, previous: r.previous },
      },
    },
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
  const query = new URLSearchParams({ container: r.container });
  if (r.previous) {
    query.set("previous", "true");
  }
  return (
    <LogStream
      path={`/api/v1/kubernetes-clusters/${String(cluster)}/pods/${r.namespace}/${r.pod}/logs?${query.toString()}`}
      name={`${r.pod}, container ${r.container}${r.previous ? ", its previous run" : ""}`}
    />
  );
}

/** The reading of a pod's logs, with its container and run to choose. */
function PodReadingSection({
  cluster,
  reading,
  onChange,
  onClose,
}: {
  cluster: number;
  reading: PodReading;
  onChange: (r: PodReading) => void;
  onClose: () => void;
}) {
  return (
    <section data-testid="pod-logs">
      <h3>
        The logs of {reading.namespace}/{reading.pod}
      </h3>
      {reading.containers.length > 1 && (
        <label>
          Container
          <select
            value={reading.container}
            onChange={(e) => {
              onChange({ ...reading, container: e.target.value });
            }}
          >
            {reading.containers.map((c) => (
              <option key={c} value={c}>
                {c}
              </option>
            ))}
          </select>
        </label>
      )}
      {reading.restarted && (
        <label>
          <input
            type="checkbox"
            checked={reading.previous}
            onChange={(e) => {
              onChange({ ...reading, previous: e.target.checked });
            }}
          />
          Its run before the current one
        </label>
      )}
      <button type="button" onClick={onClose}>
        Close the logs
      </button>
      <PodLogs
        key={`${reading.pod}/${reading.container}/${String(reading.previous)}`}
        cluster={cluster}
        r={reading}
      />
    </section>
  );
}
