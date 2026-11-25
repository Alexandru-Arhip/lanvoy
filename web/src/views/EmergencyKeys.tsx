import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";

export function EmergencyKeys() {
  const navigate = useNavigate();
  const keys = $api.useQuery("get", "/emergency-keys");
  const preview = $api.useMutation("post", "/emergency-keys", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [text, setText] = useState("");

  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    const lines = text
      .split("\n")
      .map((line) => line.trim())
      .filter(Boolean);
    preview.mutate({ body: { keys: lines } });
  };

  return (
    <>
      <h1>Emergency keys</h1>
      <p>
        The company&apos;s own SSH public keys. Adopting a machine puts them in
        its emergency account, so the company keeps access outside Lanvoy.
      </p>
      {keys.data &&
        (keys.data.keys.length === 0 ? (
          <p>No key is registered yet.</p>
        ) : (
          <ul>
            {keys.data.keys.map((key) => (
              <li key={key}>
                <code>{key}</code>
              </li>
            ))}
          </ul>
        ))}
      <form onSubmit={submit}>
        <label>
          Keys to register, one per line; they replace the ones above
          <textarea
            name="keys"
            rows={4}
            value={text}
            onChange={(e) => {
              setText(e.target.value);
            }}
            required
          />
        </label>
        <button type="submit" disabled={preview.isPending}>
          Preview registering
        </button>
      </form>
      {preview.isError && <p role="alert">{message(preview.error)}</p>}
    </>
  );
}
