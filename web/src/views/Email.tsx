import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";

type Security = Schemas["MailSecurity"];

const ports: Record<Security, number> = { starttls: 587, tls: 465, none: 25 };

/** How settings send, as the preview says it. */
function describe(s: Schemas["MailSettings"]): string {
  const how = {
    starttls: "with STARTTLS",
    tls: "over TLS",
    none: "unencrypted, so emails cross the network readable",
  }[s.security];
  return [
    `Emails go through ${s.host}:${String(s.port)} ${how}`,
    s.username ? `, signed in as ${s.username}` : "",
    `, from ${s.sender} to ${s.recipients.join(", ")}.`,
  ].join("");
}

/**
 * How Lanvoy emails act-now flags: the company's own mail server, set by an
 * admin as an access change, and a test email.
 */
export function Email() {
  const navigate = useNavigate();
  const session = $api.useQuery("get", "/session");
  const mail = $api.useQuery("get", "/mail");
  const test = $api.useMutation("post", "/mail/test");
  const preview = $api.useMutation("post", "/mail", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [form, setForm] = useState({
    host: "",
    port: String(ports.starttls),
    security: "starttls" as Security,
    authority: "",
    username: "",
    password: "",
    sender: "",
    recipients: "",
  });
  const field =
    (name: keyof typeof form) => (e: { target: { value: string } }) => {
      setForm({ ...form, [name]: e.target.value });
    };
  const choose = (security: Security) => {
    // A port left at the previous choice's usual one follows the new choice.
    const port =
      form.port === String(ports[form.security])
        ? String(ports[security])
        : form.port;
    setForm({ ...form, security, port });
  };

  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    preview.mutate({
      body: {
        host: form.host,
        port: Number(form.port),
        security: form.security,
        authority: form.authority || undefined,
        // No password crosses an unencrypted connection.
        username: (form.security !== "none" && form.username) || undefined,
        password: (form.security !== "none" && form.password) || undefined,
        sender: form.sender,
        recipients: form.recipients.split(/[\s,]+/).filter(Boolean),
      },
    });
  };

  const settings = mail.data?.settings;
  const admin = session.data?.role === "admin";
  return (
    <>
      <h1>Email</h1>
      <p>
        Lanvoy emails the act-now flags no one has acknowledged through the
        company&apos;s own mail server: one email for the flags raised within a
        minute, at most one every 5 minutes. An email that cannot be sent raises
        a flag for attention, which clears once one goes through.
      </p>
      {mail.data && (
        <p data-testid="mail-settings">
          {settings ? describe(settings) : "Email is not set up."}
        </p>
      )}
      {settings && admin && (
        <p>
          <button
            type="button"
            disabled={test.isPending}
            onClick={() => {
              test.mutate({});
            }}
          >
            Send a test email
          </button>
          {test.isSuccess && " The mail server took the test email."}
        </p>
      )}
      {test.isError && <p role="alert">{message(test.error)}</p>}
      {session.data && !admin && <p>Only admins set up email.</p>}
      {admin && (
        <>
          <h2>{settings ? "Change how Lanvoy sends email" : "Set up email"}</h2>
          <form onSubmit={submit}>
            <label>
              Mail server, such as mail.example.com
              <input
                name="host"
                value={form.host}
                onChange={field("host")}
                required
              />
            </label>
            <fieldset>
              <legend>Connection</legend>
              <label>
                <input
                  type="radio"
                  name="security"
                  checked={form.security === "starttls"}
                  onChange={() => {
                    choose("starttls");
                  }}
                />
                STARTTLS, usually on port 587
              </label>
              <label>
                <input
                  type="radio"
                  name="security"
                  checked={form.security === "tls"}
                  onChange={() => {
                    choose("tls");
                  }}
                />
                TLS from the start, usually on port 465
              </label>
              <label>
                <input
                  type="radio"
                  name="security"
                  checked={form.security === "none"}
                  onChange={() => {
                    choose("none");
                  }}
                />
                No encryption, for a relay on a trusted network: emails cross
                the network readable, and no password is sent
              </label>
            </fieldset>
            <label>
              Port
              <input
                name="port"
                type="number"
                min={1}
                max={65535}
                value={form.port}
                onChange={field("port")}
                required
              />
            </label>
            <label>
              The company&apos;s authority certificate, in PEM, for a server
              whose certificate it signed; optional
              <textarea
                name="authority"
                value={form.authority}
                onChange={field("authority")}
              />
            </label>
            {form.security !== "none" && (
              <>
                <label>
                  User name, to sign in; optional
                  <input
                    name="username"
                    value={form.username}
                    onChange={field("username")}
                    autoComplete="off"
                  />
                </label>
                <label>
                  Its password
                  <input
                    name="password"
                    type="password"
                    value={form.password}
                    onChange={field("password")}
                    autoComplete="new-password"
                  />
                </label>
              </>
            )}
            <label>
              From, such as lanvoy@example.com
              <input
                name="sender"
                type="email"
                value={form.sender}
                onChange={field("sender")}
                required
              />
            </label>
            <label>
              To, one address per line, such as the on-call team&apos;s shared
              mailbox
              <textarea
                name="recipients"
                value={form.recipients}
                onChange={field("recipients")}
                required
              />
            </label>
            <button type="submit" disabled={preview.isPending}>
              Preview
            </button>
            {preview.isError && <p role="alert">{message(preview.error)}</p>}
          </form>
        </>
      )}
    </>
  );
}
