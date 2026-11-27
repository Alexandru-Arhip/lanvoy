import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";

import { $api, message } from "../api/client";
import { MachinePicker } from "./MachinePicker";

/**
 * The time servers and the console, on the machines one chooses.
 */
export function Settings() {
  const navigate = useNavigate();
  const machines = $api.useQuery("get", "/machines");
  const toChange = {
    onSuccess: (p: { change: number }) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  };
  const servers = $api.useMutation("post", "/time-servers", toChange);
  const consoleChange = $api.useMutation("post", "/console", toChange);
  const [chosen, setChosen] = useState<number[]>([]);
  const [text, setText] = useState("");
  const adopted = (machines.data ?? []).filter((m) => m.state !== "observed");
  const choices = adopted.map((m) => ({ id: m.id, hostName: m.hostName }));
  const list = text
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);

  return (
    <>
      <h1>Time servers and console</h1>
      <table>
        <thead>
          <tr>
            <th>Machine</th>
            <th>Time servers</th>
            <th>Console</th>
          </tr>
        </thead>
        <tbody>
          {adopted.map((m) => (
            <tr key={m.id} data-testid={`settings-${m.hostName}`}>
              <td>{m.hostName}</td>
              <td>
                {m.settings
                  ? `${m.settings.timeServers.join(", ") || "none"}${
                      m.settings.lanvoyTimeServers.length > 0
                        ? ", set by Lanvoy"
                        : ""
                    }`
                  : "not read yet"}
              </td>
              <td>{m.settings ? m.settings.console : "not read yet"}</td>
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
      <section>
        <h2>Time servers</h2>
        <p>
          The servers given replace the distribution&apos;s. With none, the
          machines use the distribution&apos;s again.
        </p>
        <label>
          Time servers, one per line: host names or IP addresses
          <textarea
            name="servers"
            rows={3}
            value={text}
            onChange={(e) => {
              setText(e.target.value);
            }}
          />
        </label>
        <button
          type="button"
          disabled={servers.isPending || chosen.length === 0}
          onClick={() => {
            servers.mutate({ body: { servers: list, machines: chosen } });
          }}
        >
          {list.length > 0
            ? "Preview setting the time servers"
            : "Preview giving back the distribution's time servers"}
        </button>
        {servers.isError && <p role="alert">{message(servers.error)}</p>}
      </section>
      <section>
        <h2>Console</h2>
        <p>
          Sending the console to serial makes the text console of a hypervisor
          work: a login prompt waits there at once, and kernel messages follow
          from the next restart. Taking Lanvoy&apos;s part off leaves the
          machine&apos;s own settings as they are.
        </p>
        <button
          type="button"
          disabled={consoleChange.isPending || chosen.length === 0}
          onClick={() => {
            consoleChange.mutate({ body: { on: true, machines: chosen } });
          }}
        >
          Preview sending the console to serial
        </button>
        <button
          type="button"
          disabled={consoleChange.isPending || chosen.length === 0}
          onClick={() => {
            consoleChange.mutate({ body: { on: false, machines: chosen } });
          }}
        >
          Preview taking Lanvoy&apos;s console setting off
        </button>
        {consoleChange.isError && (
          <p role="alert">{message(consoleChange.error)}</p>
        )}
      </section>
    </>
  );
}
