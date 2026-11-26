import { Link } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";

/**
 * A new person sets their account up here, from the setup link an admin
 * gave them: the code travels after the #, so it reaches no server log.
 */
export function Setup() {
  const code = window.location.hash.replace(/^#/, "");
  const start = $api.useMutation("post", "/setup/start");
  const finish = $api.useMutation("post", "/setup/finish");
  const [password, setPassword] = useState("");
  const [again, setAgain] = useState("");
  const [totp, setTotp] = useState("");
  const differ = again !== "" && again !== password;

  if (!code) {
    return (
      <main className="narrow">
        <h1>Set up your account</h1>
        <p role="alert">
          This link lacks its setup code; ask an admin for a new one.
        </p>
      </main>
    );
  }
  if (finish.isSuccess) {
    return (
      <main className="narrow">
        <h1>Your account is set up</h1>
        <p>
          Sign in as <strong>{start.data?.username}</strong> with your password
          and a code from the app.
        </p>
        <p>
          <Link to="/sign-in">Sign in</Link>
        </p>
      </main>
    );
  }

  const choose = (event: SubmitEvent) => {
    event.preventDefault();
    if (!differ) {
      start.mutate({ body: { code, password } });
    }
  };
  const confirm = (event: SubmitEvent) => {
    event.preventDefault();
    finish.mutate({ body: { code, totp } });
  };

  return (
    <main className="narrow">
      <h1>Set up your account</h1>
      {!start.data ? (
        <form onSubmit={choose}>
          <p>Choose your password: at least 15 characters.</p>
          <label>
            Password
            <input
              name="password"
              type="password"
              autoComplete="new-password"
              value={password}
              onChange={(e) => {
                setPassword(e.target.value);
              }}
              required
            />
          </label>
          <label>
            The password again
            <input
              name="again"
              type="password"
              autoComplete="new-password"
              value={again}
              onChange={(e) => {
                setAgain(e.target.value);
              }}
              required
            />
          </label>
          {differ && <p role="alert">The two passwords differ.</p>}
          <button type="submit" disabled={start.isPending || differ}>
            Continue
          </button>
          {start.isError && <p role="alert">{message(start.error)}</p>}
        </form>
      ) : (
        <form onSubmit={confirm}>
          <p>
            Add your account, <strong>{start.data.username}</strong>, to an
            authenticator app: open <a href={start.data.uri}>this link</a> on
            the phone that has the app, or type this secret into it:
          </p>
          <p>
            <code data-testid="authenticator-secret">{start.data.text}</code>
          </p>
          <label>
            Code from the app
            <input
              name="totp"
              inputMode="numeric"
              autoComplete="one-time-code"
              value={totp}
              onChange={(e) => {
                setTotp(e.target.value);
              }}
              required
            />
          </label>
          <button type="submit" disabled={finish.isPending}>
            Finish
          </button>
          {finish.isError && <p role="alert">{message(finish.error)}</p>}
        </form>
      )}
    </main>
  );
}
