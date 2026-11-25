import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, fetchClient, message } from "../api/client";

export function Connect() {
  const navigate = useNavigate();
  const [address, setAddress] = useState("");
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [privateKey, setPrivateKey] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const preview = $api.useMutation("post", "/machines/connect", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });

  const submit = async (event: SubmitEvent) => {
    event.preventDefault();
    setBusy(true);
    setError("");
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
      <h1>Connect a machine</h1>
      <p>
        Lanvoy signs in once with the account you give, creates its own account,
        then forgets the credentials. Connecting is an access change, which an
        admin approves.
      </p>
      <form onSubmit={(e) => void submit(e)}>
        <label>
          Address
          <input
            name="address"
            placeholder="192.168.150.11"
            value={address}
            onChange={(e) => {
              setAddress(e.target.value);
            }}
            required
          />
        </label>
        <label>
          User name, root or one that may use sudo without a password
          <input
            name="username"
            value={username}
            onChange={(e) => {
              setUsername(e.target.value);
            }}
            required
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
          Preview connecting
        </button>
      </form>
      {error && <p role="alert">{error}</p>}
      {preview.isError && <p role="alert">{message(preview.error)}</p>}
    </>
  );
}
