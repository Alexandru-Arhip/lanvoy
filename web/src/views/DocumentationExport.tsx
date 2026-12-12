import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";
import { when } from "../format";

type Kind = "sftp" | "s3";

/**
 * Where the documentation goes every day, set by an admin as an access
 * change: a file server over SFTP, its host key confirmed and pinned, or
 * S3-compatible storage; how the last export went; and Export now.
 */
export function DocumentationExport() {
  const navigate = useNavigate();
  const session = $api.useQuery("get", "/session");
  const setup = $api.useQuery("get", "/documentation-export");
  const run = $api.useMutation("post", "/documentation-export/run");
  const hostKey = $api.useMutation("post", "/documentation-export/host-key");
  const preview = $api.useMutation("post", "/documentation-export", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [form, setForm] = useState({
    enabled: true,
    at: "02:30",
    kind: "sftp" as Kind,
    host: "",
    port: "22",
    username: "",
    folder: "",
    endpoint: "",
    bucket: "",
    prefix: "lanvoy/",
    accessKey: "",
    secretKey: "",
    authority: "",
  });
  const [confirmed, setConfirmed] = useState(false);
  const field =
    (name: keyof typeof form) => (e: { target: { value: string } }) => {
      setForm({ ...form, [name]: e.target.value });
      if (name === "host" || name === "port") {
        hostKey.reset();
        setConfirmed(false);
      }
    };
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    const sftp = form.kind === "sftp";
    preview.mutate({
      body: {
        enabled: form.enabled,
        at: form.at,
        kind: form.kind,
        // Turned off, the export keeps its place.
        ...(!form.enabled
          ? {}
          : sftp
            ? {
                host: form.host,
                port: Number(form.port),
                username: form.username,
                folder: form.folder,
                hostKey: hostKey.data?.hostKey,
              }
            : {
                endpoint: form.endpoint,
                bucket: form.bucket,
                prefix: form.prefix,
                accessKey: form.accessKey,
                secretKey: form.secretKey,
                authority: form.authority || undefined,
              }),
      },
    });
  };

  const admin = session.data?.role === "admin";
  const settings = setup.data?.settings;
  const state = setup.data?.state;
  const needsKey = form.enabled && form.kind === "sftp";
  return (
    <>
      <h1>Documentation export</h1>
      <p>
        Every day, Lanvoy can write the whole documentation, as an HTML bundle
        and as Markdown, to a place the company chooses, so it is there during
        an outage. It keeps the last {setup.data?.keepDays ?? 14} days&apos;
        exports there, and removes nothing else. An export that cannot be
        written is flagged for attention and tried again every hour.
      </p>
      <p className="notice attn">
        The exports describe the network and the machines, never a secret Lanvoy
        keeps: where they are kept is the company&apos;s choice.
      </p>
      {setup.data && (
        <section aria-label="The daily export">
          <p data-testid="export-settings">
            {settings
              ? settings.enabled
                ? `Every day at ${settings.at} to ${settings.place}${settings.hostKeyFingerprint ? `, trusting the host key ${settings.hostKeyFingerprint} alone` : ""}.`
                : "Exported on request only."
              : "The daily export is not set up."}
          </p>
          <p data-testid="export-state">
            {state?.writtenAt
              ? `The last export written is ${state.written ?? ""}, ${when(state.writtenAt)}.`
              : "No export has been written yet."}
            {state?.error &&
              ` The last attempt, ${when(state.attemptedAt)}, failed: ${state.error}.`}
          </p>
          {settings && admin && (
            <p>
              <button
                type="button"
                disabled={run.isPending}
                onClick={() => {
                  run.mutate({});
                }}
              >
                Export now
              </button>
              {run.isSuccess && " Written."}
            </p>
          )}
          {run.isError && <p role="alert">{message(run.error)}</p>}
        </section>
      )}
      {setup.data && (
        <section aria-label="Lanvoy's key">
          <h2>Lanvoy&apos;s key for a file server</h2>
          <p>
            Lanvoy signs in to a file server with this key alone; install it in
            the user&apos;s <code>~/.ssh/authorized_keys</code> there.
          </p>
          <pre data-testid="export-key">{setup.data.publicKey}</pre>
        </section>
      )}
      {session.data && !admin && <p>Only admins set up the daily export.</p>}
      {admin && (
        <>
          <h2>
            {settings ? "Change the daily export" : "Set up the daily export"}
          </h2>
          <form onSubmit={submit}>
            <label>
              <input
                type="checkbox"
                checked={form.enabled}
                onChange={(e) => {
                  setForm({ ...form, enabled: e.target.checked });
                }}
              />
              Export every day
            </label>
            <label>
              At, in the Lanvoy machine&apos;s time zone
              <input
                type="time"
                value={form.at}
                onChange={field("at")}
                required
              />
            </label>
            {form.enabled && (
              <fieldset>
                <legend>Where</legend>
                <label>
                  <input
                    type="radio"
                    name="kind"
                    checked={form.kind === "sftp"}
                    onChange={() => {
                      setForm({ ...form, kind: "sftp" });
                    }}
                  />
                  A file server, over SFTP
                </label>
                <label>
                  <input
                    type="radio"
                    name="kind"
                    checked={form.kind === "s3"}
                    onChange={() => {
                      setForm({ ...form, kind: "s3" });
                    }}
                  />
                  S3-compatible storage
                </label>
              </fieldset>
            )}
            {!form.enabled ? (
              <p>Turned off, the export keeps its place.</p>
            ) : form.kind === "sftp" ? (
              <>
                <label>
                  File server, such as files.example.com
                  <input value={form.host} onChange={field("host")} required />
                </label>
                <label>
                  Port
                  <input
                    type="number"
                    min={1}
                    max={65535}
                    value={form.port}
                    onChange={field("port")}
                    required
                  />
                </label>
                <label>
                  User
                  <input
                    value={form.username}
                    onChange={field("username")}
                    required
                    autoComplete="off"
                  />
                </label>
                <label>
                  Folder, from the user&apos;s home; empty for the home itself
                  <input value={form.folder} onChange={field("folder")} />
                </label>
                <p>
                  <button
                    type="button"
                    disabled={!form.host || hostKey.isPending}
                    onClick={() => {
                      setConfirmed(false);
                      hostKey.mutate({
                        body: { host: form.host, port: Number(form.port) },
                      });
                    }}
                  >
                    Read the host key
                  </button>
                </p>
                {hostKey.isError && (
                  <p role="alert">{message(hostKey.error)}</p>
                )}
                {hostKey.data && (
                  <label>
                    <input
                      type="checkbox"
                      checked={confirmed}
                      onChange={(e) => {
                        setConfirmed(e.target.checked);
                      }}
                    />
                    {form.host}&apos;s host key is{" "}
                    <code data-testid="export-host-key">
                      {hostKey.data.fingerprint}
                    </code>
                    , as its administrator confirms
                  </label>
                )}
              </>
            ) : (
              <>
                <label>
                  Endpoint, such as https://s3.example.com
                  <input
                    value={form.endpoint}
                    onChange={field("endpoint")}
                    required
                  />
                </label>
                <label>
                  Bucket
                  <input
                    value={form.bucket}
                    onChange={field("bucket")}
                    required
                  />
                </label>
                <label>
                  Prefix
                  <input value={form.prefix} onChange={field("prefix")} />
                </label>
                <label>
                  Access key
                  <input
                    value={form.accessKey}
                    onChange={field("accessKey")}
                    required
                    autoComplete="off"
                  />
                </label>
                <label>
                  Secret key
                  <input
                    type="password"
                    value={form.secretKey}
                    onChange={field("secretKey")}
                    required
                    autoComplete="new-password"
                  />
                </label>
                <label>
                  The company&apos;s authority certificate, in PEM, for storage
                  whose certificate it signed; optional
                  <textarea
                    value={form.authority}
                    onChange={field("authority")}
                  />
                </label>
              </>
            )}
            {preview.isError && <p role="alert">{message(preview.error)}</p>}
            <button
              type="submit"
              disabled={preview.isPending || (needsKey && !confirmed)}
            >
              Preview
            </button>
          </form>
        </>
      )}
    </>
  );
}
