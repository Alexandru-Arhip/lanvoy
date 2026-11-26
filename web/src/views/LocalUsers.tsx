import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";
import type { components } from "../api/schema";
import { MachinePicker } from "./MachinePicker";

type CreatedLocalUser = components["schemas"]["CreatedLocalUser"];

/** The lines of a text area that hold something. */
function lines(text: string): string[] {
  return text
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);
}

/**
 * Local users, such as service accounts: those Lanvoy created, by name, and
 * a form to create one on the machines one chooses.
 */
export function LocalUsers() {
  const users = $api.useQuery("get", "/local-users");

  return (
    <>
      <h1>Local users</h1>
      <p>
        Users on machines that belong to no person, such as service accounts.
        They sign in with the SSH keys given here, never with a password, and
        get no administrator rights. Users that were on a machine before show on
        its page and stay as they are.
      </p>
      {users.data &&
        (users.data.length === 0 ? (
          <p>Lanvoy has created no local user yet.</p>
        ) : (
          users.data.map((u) => <User key={u.name} user={u} />)
        ))}
      <Create />
    </>
  );
}

function User({ user }: { user: CreatedLocalUser }) {
  const navigate = useNavigate();
  const toChange = {
    onSuccess: (p: { change: number }) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  };
  const keys = $api.useMutation(
    "post",
    "/local-users/{username}/keys",
    toChange,
  );
  const remove = $api.useMutation(
    "post",
    "/local-users/{username}/remove",
    toChange,
  );
  const choices = user.machines.map((m) => ({
    id: m.machine,
    hostName: m.hostName,
  }));
  const [chosen, setChosen] = useState(choices.map((c) => c.id));
  const [text, setText] = useState("");
  const path = { path: { username: user.name } };

  return (
    <section data-testid={`local-user-${user.name}`}>
      <h2>{user.name}</h2>
      {user.comment && <p>{user.comment}</p>}
      <table>
        <thead>
          <tr>
            <th>Machine</th>
            <th>State</th>
            <th>SSH keys</th>
          </tr>
        </thead>
        <tbody>
          {user.machines.map((m) => (
            <tr key={m.machine}>
              <td>{m.hostName}</td>
              <td>{m.present ? "signs in" : "missing at the last read"}</td>
              <td>
                {m.keys
                  .map((k) =>
                    k.comment ? `${k.fingerprint} ${k.comment}` : k.fingerprint,
                  )
                  .join(", ")}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <MachinePicker
        legend="Machines to change"
        choices={choices}
        chosen={chosen}
        onChange={setChosen}
      />
      <label>
        New keys, one per line; they replace the user&apos;s keys on the
        machines chosen
        <textarea
          name="keys"
          rows={3}
          value={text}
          onChange={(e) => {
            setText(e.target.value);
          }}
        />
      </label>
      <button
        type="button"
        disabled={keys.isPending || lines(text).length === 0}
        onClick={() => {
          keys.mutate({
            params: path,
            body: { keys: lines(text), machines: chosen },
          });
        }}
      >
        Preview changing the keys
      </button>
      <button
        type="button"
        disabled={remove.isPending || chosen.length === 0}
        onClick={() => {
          remove.mutate({ params: path, body: { machines: chosen } });
        }}
      >
        Preview removing it and its files
      </button>
      {keys.isError && <p role="alert">{message(keys.error)}</p>}
      {remove.isError && <p role="alert">{message(remove.error)}</p>}
    </section>
  );
}

function Create() {
  const navigate = useNavigate();
  const machines = $api.useQuery("get", "/machines");
  const create = $api.useMutation("post", "/local-users", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [name, setName] = useState("");
  const [comment, setComment] = useState("");
  const [text, setText] = useState("");
  const [chosen, setChosen] = useState<number[]>([]);
  const choices = (machines.data ?? [])
    .filter((m) => m.state !== "observed")
    .map((m) => ({ id: m.id, hostName: m.hostName }));

  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    create.mutate({
      body: { name, comment, keys: lines(text), machines: chosen },
    });
  };

  return (
    <section>
      <h2>Create a local user</h2>
      <form onSubmit={submit}>
        <label>
          User name
          <input
            name="name"
            value={name}
            onChange={(e) => {
              setName(e.target.value);
            }}
            required
          />
        </label>
        <label>
          What it is for
          <input
            name="comment"
            value={comment}
            onChange={(e) => {
              setComment(e.target.value);
            }}
          />
        </label>
        <label>
          SSH public keys, one per line
          <textarea
            name="keys"
            rows={3}
            value={text}
            onChange={(e) => {
              setText(e.target.value);
            }}
            required
          />
        </label>
        <MachinePicker
          legend="Machines"
          choices={choices}
          chosen={chosen}
          onChange={setChosen}
        />
        <button type="submit" disabled={create.isPending}>
          Preview creating
        </button>
      </form>
      {create.isError && <p role="alert">{message(create.error)}</p>}
    </section>
  );
}
