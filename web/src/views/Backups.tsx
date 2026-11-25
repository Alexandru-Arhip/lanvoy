import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";
import { when } from "../format";

export function Backups() {
  const navigate = useNavigate();
  const backups = $api.useQuery("get", "/backups");
  const backUp = $api.useMutation("post", "/backups");
  const preview = $api.useMutation("post", "/backups/destination", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [form, setForm] = useState({
    endpoint: "",
    bucket: "",
    prefix: "",
    accessKey: "",
    secretKey: "",
    authority: "",
  });
  const field =
    (name: keyof typeof form) => (e: { target: { value: string } }) => {
      setForm({ ...form, [name]: e.target.value });
    };

  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    preview.mutate({
      body: {
        ...form,
        prefix: form.prefix || undefined,
        authority: form.authority || undefined,
      },
    });
  };

  const destination = backups.data?.destination;
  return (
    <>
      <h1>Backups</h1>
      <p>
        Lanvoy backs up its record and settings every day at 02:00 UTC,
        encrypted to the recovery key, to storage the company chooses. It never
        deletes a backup: the storage&apos;s own rules decide how long they are
        kept.
      </p>
      {backups.data &&
        (destination ? (
          <p data-testid="destination">
            Backups go to the bucket {destination.bucket}
            {destination.prefix && `, under ${destination.prefix},`} at{" "}
            {destination.endpoint}, as access key {destination.accessKey}.
          </p>
        ) : (
          <p data-testid="destination">No backup destination is set.</p>
        ))}
      {destination && (
        <p>
          <button
            type="button"
            disabled={backUp.isPending}
            onClick={() => {
              backUp.mutate({});
            }}
          >
            Back up now
          </button>
          {backUp.isSuccess && " The backup has started."}
        </p>
      )}
      {backUp.isError && <p role="alert">{message(backUp.error)}</p>}
      {backups.data && backups.data.backups.length > 0 && (
        <table>
          <thead>
            <tr>
              <th>When</th>
              <th>Asked by</th>
              <th>Object</th>
              <th>Outcome</th>
            </tr>
          </thead>
          <tbody>
            {backups.data.backups.map((b) => (
              <tr key={b.at + b.object}>
                <td>{when(b.at)}</td>
                <td>{b.startedBy ?? "Lanvoy, daily"}</td>
                <td>
                  <code>{b.object}</code>
                </td>
                <td>
                  {b.succeeded
                    ? `${String(b.size)} bytes, SHA-256 ${b.sha256 ?? ""}`
                    : `failed: ${b.reason ?? ""}`}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <h2>
        {destination ? "Change where backups go" : "Set where backups go"}
      </h2>
      <form onSubmit={submit}>
        <label>
          Endpoint, such as https://s3.example.com
          <input
            name="endpoint"
            value={form.endpoint}
            onChange={field("endpoint")}
            required
          />
        </label>
        <label>
          Bucket
          <input
            name="bucket"
            value={form.bucket}
            onChange={field("bucket")}
            required
          />
        </label>
        <label>
          Prefix, such as lanvoy/; optional
          <input name="prefix" value={form.prefix} onChange={field("prefix")} />
        </label>
        <label>
          Access key
          <input
            name="accessKey"
            value={form.accessKey}
            onChange={field("accessKey")}
            required
          />
        </label>
        <label>
          Its secret
          <input
            name="secretKey"
            type="password"
            value={form.secretKey}
            onChange={field("secretKey")}
            required
          />
        </label>
        <label>
          The company&apos;s authority certificate, in PEM, for storage it
          signed; optional
          <textarea
            name="authority"
            rows={4}
            value={form.authority}
            onChange={field("authority")}
          />
        </label>
        <button type="submit" disabled={preview.isPending}>
          Preview setting the destination
        </button>
      </form>
      {preview.isError && <p role="alert">{message(preview.error)}</p>}
    </>
  );
}
