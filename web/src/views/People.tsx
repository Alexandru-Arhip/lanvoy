import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { when } from "../format";

type Role = Schemas["NewAccount"]["role"];
type Level = Schemas["NewScope"]["level"];

/** What a scope is on, as the people list writes it. */
function scopeOn(s: Schemas["Scope"]): string {
  if (s.kubernetes !== undefined) {
    return `the Kubernetes cluster ${s.kubernetesName ?? ""}`;
  }
  return s.cluster !== undefined
    ? `the cluster ${s.clusterName ?? ""}`
    : (s.hostName ?? "");
}

const states: Record<Schemas["Account"]["state"], string> = {
  pending: "waits for its setup",
  active: "active",
  disabled: "disabled",
};

export function People() {
  const navigate = useNavigate();
  const people = $api.useQuery("get", "/people");
  const toChange = (p: Schemas["Preview"]) =>
    navigate({ to: "/changes/$change", params: { change: p.change } });
  const create = $api.useMutation("post", "/people", { onSuccess: toChange });
  const setRole = $api.useMutation("post", "/people/{person}/role", {
    onSuccess: toChange,
  });
  const disable = $api.useMutation("post", "/people/{person}/disable", {
    onSuccess: toChange,
  });
  const enable = $api.useMutation("post", "/people/{person}/enable", {
    onSuccess: toChange,
  });
  const replaceName = $api.useMutation(
    "post",
    "/people/{person}/replace-name",
    { onSuccess: toChange },
  );
  const setupCode = $api.useMutation("post", "/people/{person}/setup-code");
  const giveScope = $api.useMutation("post", "/people/{person}/scopes", {
    onSuccess: toChange,
  });
  const removeScope = $api.useMutation(
    "post",
    "/people/{person}/scopes/{machine}/remove",
    { onSuccess: toChange },
  );
  const removeClusterScope = $api.useMutation(
    "post",
    "/people/{person}/cluster-scopes/{cluster}/remove",
    { onSuccess: toChange },
  );
  const machines = $api.useQuery("get", "/machines");
  const clusters = $api.useQuery("get", "/clusters");
  const kubernetes = $api.useQuery("get", "/kubernetes-clusters");
  const removeKubernetesScope = $api.useMutation(
    "post",
    "/people/{person}/kubernetes-scopes/{kubernetesCluster}/remove",
    { onSuccess: toChange },
  );
  const removeKey = $api.useMutation("post", "/people/{person}/keys/remove", {
    onSuccess: toChange,
  });
  const [scopeFor, setScopeFor] = useState<{
    person: number;
    target: string;
    level: Level;
  }>({ person: 0, target: "", level: "whole" });
  const [codeFor, setCodeFor] = useState<Schemas["Account"] | undefined>();
  const [replaceFor, setReplaceFor] = useState<
    { person: number; name: string; label: string } | undefined
  >();
  const [form, setForm] = useState<{
    name: string;
    username: string;
    role: Role;
  }>({ name: "", username: "", role: "engineer" });

  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    create.mutate({ body: form });
  };
  const failed = [
    create,
    setRole,
    disable,
    enable,
    replaceName,
    setupCode,
    giveScope,
    removeScope,
    removeClusterScope,
    removeKubernetesScope,
    removeKey,
  ].find((m) => m.isError);
  const submitScope = (event: SubmitEvent) => {
    event.preventDefault();
    const [kind, target] = scopeFor.target.split(":");
    giveScope.mutate({
      params: { path: { person: scopeFor.person } },
      body: {
        ...(kind === "kubernetes"
          ? { kubernetes: Number(target) }
          : kind === "cluster"
            ? { cluster: Number(target) }
            : { machine: Number(target) }),
        level: scopeFor.level,
      },
    });
  };

  return (
    <>
      <h1>People</h1>
      <p>
        Engineers change the infrastructure; admins also approve changes and
        manage accounts. Every change to an account is an access change. A new
        account signs in once its person sets it up from a setup code, which
        works once and for 72 hours. A scope says which machines a person may
        change without approval; connecting a machine gives the person who asked
        the whole scope on it.
      </p>
      {failed && <p role="alert">{message(failed.error)}</p>}
      {codeFor && setupCode.data && (
        <section data-testid="setup-code">
          <h2>Setup link for {codeFor.name}</h2>
          <p>
            Give {codeFor.name} this link; it is shown only now, works once, and
            expires at {when(setupCode.data.expiresAt)}:
          </p>
          <p>
            <code>{`${window.location.origin}/setup#${setupCode.data.code}`}</code>
          </p>
        </section>
      )}
      {replaceFor && (
        <section data-testid="replace-name">
          <h2>Replace the name of {replaceFor.name}</h2>
          <p>
            The label takes the place of the name wherever Lanvoy shows it, the
            history included, and the user name gives way to one made of the
            person&apos;s number, on the machines too. Lanvoy rewrites what it
            stored, deletes its update snapshots taken before, and writes a
            fresh backup and export. It cannot be undone, and the account stays
            disabled for good. Backups taken before keep the name until the
            company&apos;s retention removes them; the preview names the oldest.
          </p>
          <form
            onSubmit={(event: SubmitEvent) => {
              event.preventDefault();
              replaceName.mutate({
                params: { path: { person: replaceFor.person } },
                body: { label: replaceFor.label },
              });
            }}
          >
            <label>
              Label
              <input
                name="label"
                value={replaceFor.label}
                onChange={(e) => {
                  setReplaceFor({ ...replaceFor, label: e.target.value });
                }}
                required
              />
            </label>
            <div>
              <button type="submit" disabled={replaceName.isPending}>
                Preview the replacement
              </button>{" "}
              <button
                type="button"
                onClick={() => {
                  setReplaceFor(undefined);
                }}
              >
                Cancel
              </button>
            </div>
          </form>
        </section>
      )}
      {people.data && (
        <table>
          <thead>
            <tr>
              <th>Name</th>
              <th>User name</th>
              <th>Role</th>
              <th>State</th>
              <th>Scopes</th>
              <th>SSH keys</th>
              <th>Actions</th>
            </tr>
          </thead>
          <tbody>
            {people.data.map((p) => {
              const path = { params: { path: { person: p.person } } };
              return (
                <tr key={p.person} data-testid={`person-${p.username}`}>
                  <td>{p.name}</td>
                  <td>{p.username}</td>
                  <td>{p.role}</td>
                  <td>
                    {p.replaced
                      ? "disabled for good, its name replaced"
                      : states[p.state]}
                  </td>
                  <td data-testid={`scopes-${p.username}`}>
                    {p.scopes.length === 0
                      ? "none"
                      : p.scopes.map((s) => (
                          <span
                            key={`${String(s.cluster ?? "")}-${String(s.machine ?? "")}`}
                          >
                            {scopeOn(s)}, {s.level}{" "}
                            <button
                              type="button"
                              aria-label={`Remove the scope of ${p.name} on ${scopeOn(s)}`}
                              onClick={() => {
                                if (s.kubernetes !== undefined) {
                                  removeKubernetesScope.mutate({
                                    params: {
                                      path: {
                                        person: p.person,
                                        kubernetesCluster: s.kubernetes,
                                      },
                                    },
                                  });
                                } else if (s.cluster !== undefined) {
                                  removeClusterScope.mutate({
                                    params: {
                                      path: {
                                        person: p.person,
                                        cluster: s.cluster,
                                      },
                                    },
                                  });
                                } else if (s.machine !== undefined) {
                                  removeScope.mutate({
                                    params: {
                                      path: {
                                        person: p.person,
                                        machine: s.machine,
                                      },
                                    },
                                  });
                                }
                              }}
                            >
                              Remove
                            </button>{" "}
                          </span>
                        ))}
                  </td>
                  <td data-testid={`keys-${p.username}`}>
                    {p.keys.length === 0
                      ? "none"
                      : p.keys.map((k) => (
                          <span key={k.fingerprint}>
                            {k.comment || k.fingerprint}{" "}
                            <button
                              type="button"
                              aria-label={`Remove the key ${k.fingerprint} of ${p.name}`}
                              onClick={() => {
                                removeKey.mutate({
                                  params: { path: { person: p.person } },
                                  body: { fingerprint: k.fingerprint },
                                });
                              }}
                            >
                              Remove
                            </button>{" "}
                          </span>
                        ))}
                  </td>
                  <td>
                    {p.replaced ? (
                      "none: the account stays disabled"
                    ) : (
                      <>
                        <button
                          type="button"
                          onClick={() => {
                            setRole.mutate({
                              ...path,
                              body: {
                                role: p.role === "admin" ? "engineer" : "admin",
                              },
                            });
                          }}
                        >
                          {p.role === "admin" ? "Make engineer" : "Make admin"}
                        </button>{" "}
                        {p.state === "disabled" ? (
                          <button
                            type="button"
                            onClick={() => {
                              enable.mutate(path);
                            }}
                          >
                            Enable again
                          </button>
                        ) : (
                          <button
                            type="button"
                            onClick={() => {
                              disable.mutate(path);
                            }}
                          >
                            Disable
                          </button>
                        )}{" "}
                        {p.suggestedLabel !== undefined && (
                          <button
                            type="button"
                            onClick={() => {
                              setReplaceFor({
                                person: p.person,
                                name: p.name,
                                label: p.suggestedLabel ?? "",
                              });
                            }}
                          >
                            Replace the name
                          </button>
                        )}{" "}
                        {p.state === "pending" && (
                          <button
                            type="button"
                            onClick={() => {
                              setCodeFor(p);
                              setupCode.mutate(path);
                            }}
                          >
                            Make a setup code
                          </button>
                        )}
                      </>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
      <h2>Give a scope</h2>
      <p>
        The whole scope on a machine covers it and everything that runs on it. A
        cluster&apos;s whole scope covers its members and guests; its guests
        scope, its guests alone. A member&apos;s own scope covers that member
        alone, whichever guests it hosts.
      </p>
      <form onSubmit={submitScope}>
        <label>
          Person
          <select
            name="person"
            value={scopeFor.person}
            onChange={(e) => {
              setScopeFor({ ...scopeFor, person: Number(e.target.value) });
            }}
            required
          >
            <option value={0} disabled>
              Choose a person
            </option>
            {people.data?.map((p) => (
              <option key={p.person} value={p.person}>
                {p.name} ({p.username})
              </option>
            ))}
          </select>
        </label>
        <label>
          On
          <select
            name="target"
            value={scopeFor.target}
            onChange={(e) => {
              setScopeFor({ ...scopeFor, target: e.target.value });
            }}
            required
          >
            <option value="" disabled>
              Choose a cluster or a machine
            </option>
            <optgroup label="Clusters">
              {clusters.data?.map((c) => (
                <option key={c.id} value={`cluster:${String(c.id)}`}>
                  {c.name}
                </option>
              ))}
            </optgroup>
            <optgroup label="Kubernetes clusters">
              {kubernetes.data?.map((c) => (
                <option key={c.id} value={`kubernetes:${String(c.id)}`}>
                  {c.name}
                </option>
              ))}
            </optgroup>
            <optgroup label="Machines">
              {machines.data?.map((m) => (
                <option key={m.id} value={`machine:${String(m.id)}`}>
                  {m.hostName}
                </option>
              ))}
            </optgroup>
          </select>
        </label>
        <label>
          Level
          <select
            name="level"
            value={scopeFor.level}
            onChange={(e) => {
              setScopeFor({ ...scopeFor, level: e.target.value as Level });
            }}
          >
            <option value="whole">Whole</option>
            <option value="guests">Guests</option>
            <option value="workloads">Workloads</option>
          </select>
        </label>
        <button
          type="submit"
          disabled={giveScope.isPending || !scopeFor.person || !scopeFor.target}
        >
          Preview giving the scope
        </button>
      </form>

      <h2>Create an account</h2>
      <form onSubmit={submit}>
        <label>
          Name
          <input
            name="name"
            value={form.name}
            onChange={(e) => {
              setForm({ ...form, name: e.target.value });
            }}
            required
          />
        </label>
        <label>
          User name, which becomes the account on machines: lower case, such as
          ada
          <input
            name="username"
            value={form.username}
            onChange={(e) => {
              setForm({ ...form, username: e.target.value });
            }}
            required
          />
        </label>
        <label>
          Role
          <select
            name="role"
            value={form.role}
            onChange={(e) => {
              setForm({ ...form, role: e.target.value as Role });
            }}
          >
            <option value="engineer">Engineer</option>
            <option value="admin">Admin</option>
          </select>
        </label>
        <button type="submit" disabled={create.isPending}>
          Preview the change
        </button>
      </form>
    </>
  );
}
