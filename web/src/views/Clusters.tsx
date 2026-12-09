import { Link, useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, fetchClient, message, type Schemas } from "../api/client";
import { when } from "../format";
import { FormCluster } from "./ClusterForms";
import { KubernetesClusters } from "./Kubernetes";

/** How many of a cluster's members answer, as "2 of 3 members online". */
function membersText(c: Schemas["Cluster"]): string {
  if (!c.status) {
    return "not read yet";
  }
  const online = c.status.members.filter((m) => m.online).length;
  const total = c.status.members.length;
  return `${String(online)} of ${String(total)} ${total === 1 ? "member" : "members"} online`;
}

export function Clusters() {
  const clusters = $api.useQuery("get", "/clusters");
  return (
    <>
      <h1>Clusters</h1>
      {clusters.isError && <p role="alert">{message(clusters.error)}</p>}
      {clusters.data?.length === 0 && <p>No cluster is connected yet.</p>}
      {clusters.data && clusters.data.length > 0 && (
        <table>
          <thead>
            <tr>
              <th>Cluster</th>
              <th>Members</th>
              <th>Majority</th>
              <th>Proxmox VE</th>
              <th>Read</th>
            </tr>
          </thead>
          <tbody>
            {clusters.data.map((c) => (
              <tr key={c.id} data-testid={`cluster-${String(c.id)}`}>
                <td>
                  <Link to="/clusters/$cluster" params={{ cluster: c.id }}>
                    {c.name}
                  </Link>
                </td>
                <td>{membersText(c)}</td>
                <td>{c.status ? (c.status.majority ? "held" : "lost") : ""}</td>
                <td>{c.status?.version}</td>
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
      <ConnectCluster />
      <FormCluster />
      <KubernetesClusters />
    </>
  );
}

function ConnectCluster() {
  const navigate = useNavigate();
  const [address, setAddress] = useState("");
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [privateKey, setPrivateKey] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const preview = $api.useMutation("post", "/clusters/connect", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });

  const submit = async (event: SubmitEvent) => {
    event.preventDefault();
    setError("");
    if (!username) {
      preview.mutate({ body: { address } });
      return;
    }
    setBusy(true);
    // The credentials are kept apart, encrypted; the change names only their handle.
    const kept = await fetchClient.POST("/credentials", {
      body: {
        username,
        ...(password ? { password } : {}),
        ...(privateKey ? { privateKey } : {}),
      },
    });
    setBusy(false);
    if (!kept.data) {
      setError(message(kept.error));
      return;
    }
    preview.mutate({ body: { address, credentials: kept.data.handle } });
  };

  return (
    <>
      <h2>Connect a cluster</h2>
      <p>
        Lanvoy reads a Proxmox VE cluster through one of its members, creates
        its own account on the cluster&apos;s API, and reads its members and
        guests from then on. It connects each member it does not reach yet with
        the account you give, as connecting a machine does; leave the account
        empty when it reaches them all. A lone Proxmox VE host is a cluster of
        one. Connecting is an access change, which an admin approves.
      </p>
      <form onSubmit={(e) => void submit(e)}>
        <label>
          Address of a member
          <input
            name="address"
            placeholder="192.168.150.14"
            value={address}
            onChange={(e) => {
              setAddress(e.target.value);
            }}
            required
          />
        </label>
        <label>
          User name for the members Lanvoy does not reach yet, root or one that
          may use sudo without a password
          <input
            name="username"
            value={username}
            onChange={(e) => {
              setUsername(e.target.value);
            }}
          />
        </label>
        <label>
          Password
          <input
            name="password"
            type="password"
            autoComplete="off"
            value={password}
            onChange={(e) => {
              setPassword(e.target.value);
            }}
          />
        </label>
        <label>
          Or private key
          <textarea
            name="privateKey"
            rows={6}
            value={privateKey}
            onChange={(e) => {
              setPrivateKey(e.target.value);
            }}
          />
        </label>
        <button type="submit" disabled={busy || preview.isPending}>
          Preview connecting the cluster
        </button>
      </form>
      {error && <p role="alert">{error}</p>}
      {preview.isError && <p role="alert">{message(preview.error)}</p>}
    </>
  );
}
