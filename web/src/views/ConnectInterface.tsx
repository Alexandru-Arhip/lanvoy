import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, fetchClient, message } from "../api/client";

export function ConnectInterface() {
  const navigate = useNavigate();
  const [protocol, setProtocol] = useState<"redfish" | "ipmi">("redfish");
  const [address, setAddress] = useState("");
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const preview = $api.useMutation("post", "/machines/connect-interface", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });

  const submit = async (event: SubmitEvent) => {
    event.preventDefault();
    setBusy(true);
    setError("");
    // The credentials are kept apart, encrypted; the change names only their handle.
    const kept = await fetchClient.POST("/credentials", {
      body: { username, password },
    });
    setBusy(false);
    if (!kept.data) {
      setError(message(kept.error));
      return;
    }
    preview.mutate({
      body: { protocol, address, credentials: kept.data.handle },
    });
  };

  return (
    <>
      <h1>Connect a management interface</h1>
      <p>
        Lanvoy signs in once with the account you give, creates its own account
        as administrator, then forgets the credentials. Over Redfish, it trusts
        the certificate the interface shows now, and only that one; over IPMI,
        it signs in only with cipher suite 17 or 3, which sign and encrypt every
        message. A machine Lanvoy knows already by its system UUID or serial
        number gains the interface; any other becomes a new machine. A machine
        has one interface: Redfish takes the place of IPMI, never the reverse.
        Connecting is an access change, which an admin approves.
      </p>
      <form onSubmit={(e) => void submit(e)}>
        <label>
          Protocol
          <select
            name="protocol"
            value={protocol}
            onChange={(e) => {
              setProtocol(e.target.value === "ipmi" ? "ipmi" : "redfish");
            }}
          >
            <option value="redfish">Redfish</option>
            <option value="ipmi">IPMI</option>
          </select>
        </label>
        <label>
          Interface address, with its port when not{" "}
          {protocol === "ipmi" ? "623" : "443"}
          <input
            name="address"
            placeholder="10.0.10.21"
            value={address}
            onChange={(e) => {
              setAddress(e.target.value);
            }}
            required
          />
        </label>
        <label>
          User name on the interface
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
          Password on the interface
          <input
            name="password"
            type="password"
            autoComplete="off"
            value={password}
            onChange={(e) => {
              setPassword(e.target.value);
            }}
            required
          />
        </label>
        <button type="submit" disabled={busy || preview.isPending}>
          Preview connecting the interface
        </button>
      </form>
      {error && <p role="alert">{error}</p>}
      {preview.isError && <p role="alert">{message(preview.error)}</p>}
    </>
  );
}
