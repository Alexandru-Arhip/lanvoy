import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";
import { when } from "../format";

/** The signed-in person's SSH keys, which go on every machine their scopes cover. */
export function Profile() {
  const navigate = useNavigate();
  const keys = $api.useQuery("get", "/profile/keys");
  const toChange = (p: { change: number }) =>
    navigate({ to: "/changes/$change", params: { change: p.change } });
  const add = $api.useMutation("post", "/profile/keys", {
    onSuccess: toChange,
  });
  const remove = $api.useMutation("post", "/profile/keys/remove", {
    onSuccess: toChange,
  });
  const [key, setKey] = useState("");
  const [code, setCode] = useState("");
  const [removing, setRemoving] = useState("");
  const [removeCode, setRemoveCode] = useState("");

  const submitAdd = (event: SubmitEvent) => {
    event.preventDefault();
    add.mutate({ body: { key, code } });
  };
  const submitRemove = (event: SubmitEvent) => {
    event.preventDefault();
    remove.mutate({ body: { fingerprint: removing, code: removeCode } });
  };

  return (
    <>
      <h1>Your SSH keys</h1>
      <p>
        Your keys go on your account on every machine your scopes cover, so you
        can also sign in there directly, without Lanvoy. Each change asks for a
        fresh code from your authenticator, so a stolen session cannot plant a
        key.
      </p>
      {keys.data?.length === 0 && <p>Your profile holds no keys.</p>}
      {keys.data && keys.data.length > 0 && (
        <table>
          <thead>
            <tr>
              <th>Fingerprint</th>
              <th>Comment</th>
              <th>Added</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            {keys.data.map((k) => (
              <tr key={k.fingerprint} data-testid={`key-${k.comment}`}>
                <td>
                  <code>{k.fingerprint}</code>
                </td>
                <td>{k.comment}</td>
                <td>{when(k.addedAt)}</td>
                <td>
                  <button
                    type="button"
                    onClick={() => {
                      setRemoving(k.fingerprint);
                    }}
                  >
                    Remove
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {removing && (
        <form onSubmit={submitRemove}>
          <p>
            Remove <code>{removing}</code> from your profile and your machines?
          </p>
          <label>
            Code from the authenticator app
            <input
              name="removeCode"
              inputMode="numeric"
              autoComplete="one-time-code"
              value={removeCode}
              onChange={(e) => {
                setRemoveCode(e.target.value);
              }}
              required
            />
          </label>
          <button type="submit" disabled={remove.isPending}>
            Preview removing it
          </button>{" "}
          <button
            type="button"
            onClick={() => {
              setRemoving("");
            }}
          >
            Cancel
          </button>
        </form>
      )}
      {remove.isError && <p role="alert">{message(remove.error)}</p>}

      <h2>Add a key</h2>
      <form onSubmit={submitAdd}>
        <label>
          Public key, the line in ~/.ssh/id_ed25519.pub
          <textarea
            name="key"
            value={key}
            onChange={(e) => {
              setKey(e.target.value);
            }}
            required
          />
        </label>
        <label>
          Code from the authenticator app
          <input
            name="code"
            inputMode="numeric"
            autoComplete="one-time-code"
            value={code}
            onChange={(e) => {
              setCode(e.target.value);
            }}
            required
          />
        </label>
        <button type="submit" disabled={add.isPending}>
          Preview adding it
        </button>
      </form>
      {add.isError && <p role="alert">{message(add.error)}</p>}
    </>
  );
}
