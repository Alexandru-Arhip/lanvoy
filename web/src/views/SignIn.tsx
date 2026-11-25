import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";

export function SignIn() {
  const navigate = useNavigate();
  const client = useQueryClient();
  const signIn = $api.useMutation("post", "/session", {
    onSuccess: async () => {
      await client.invalidateQueries();
      await navigate({ to: "/" });
    },
  });
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");

  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    signIn.mutate({ body: { username, password, code } });
  };

  return (
    <main className="narrow">
      <h1>Lanvoy</h1>
      <form onSubmit={submit}>
        <label>
          User name
          <input
            name="username"
            autoComplete="username"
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
            autoComplete="current-password"
            value={password}
            onChange={(e) => {
              setPassword(e.target.value);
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
        <button type="submit" disabled={signIn.isPending}>
          Sign in
        </button>
        {signIn.isError && <p role="alert">{message(signIn.error)}</p>}
      </form>
    </main>
  );
}
