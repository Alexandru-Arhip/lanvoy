import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";
import { when } from "../format";

export function Certificate() {
  const navigate = useNavigate();
  const served = $api.useQuery("get", "/certificate");
  const preview = $api.useMutation("post", "/certificate", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [certificate, setCertificate] = useState("");
  const [key, setKey] = useState("");

  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    preview.mutate({ body: { certificate, key } });
  };

  return (
    <>
      <h1>Certificate</h1>
      <p>
        The certificate browsers see when they open Lanvoy. Setup made one; an
        admin can replace it with the company&apos;s own, as an access change.
      </p>
      {served.isError && <p>{message(served.error)}</p>}
      {served.data && (
        <table>
          <tbody>
            <tr>
              <th>Names</th>
              <td>{served.data.names.join(", ")}</td>
            </tr>
            <tr>
              <th>Issuer</th>
              <td>{served.data.issuer}</td>
            </tr>
            <tr>
              <th>Valid</th>
              <td>
                {when(served.data.notBefore)} to {when(served.data.notAfter)}
              </td>
            </tr>
            <tr>
              <th>SHA-256 fingerprint</th>
              <td data-testid="fingerprint">
                <code>{served.data.fingerprint}</code>
              </td>
            </tr>
          </tbody>
        </table>
      )}
      <form onSubmit={submit}>
        <label>
          New certificate, then its intermediates, in PEM
          <textarea
            name="certificate"
            rows={8}
            value={certificate}
            onChange={(e) => {
              setCertificate(e.target.value);
            }}
            required
          />
        </label>
        <label>
          Its private key, in PEM
          <textarea
            name="key"
            rows={6}
            value={key}
            onChange={(e) => {
              setKey(e.target.value);
            }}
            required
          />
        </label>
        <button type="submit" disabled={preview.isPending}>
          Preview replacing
        </button>
      </form>
      {preview.isError && <p role="alert">{message(preview.error)}</p>}
    </>
  );
}
