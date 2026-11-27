import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";

import { $api, message } from "../api/client";
import { MachinePicker } from "./MachinePicker";

/**
 * The updates waiting on each machine, and applying them on the machines
 * one chooses: the security ones or all, each machine restarted after its
 * own when asked.
 */
export function MachineUpdates() {
  const navigate = useNavigate();
  const machines = $api.useQuery("get", "/machines");
  const apply = $api.useMutation("post", "/machine-updates", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [chosen, setChosen] = useState<number[]>([]);
  const [securityOnly, setSecurityOnly] = useState(true);
  const [restart, setRestart] = useState(false);
  const adopted = (machines.data ?? []).filter((m) => m.state !== "observed");

  return (
    <>
      <h1>Machine updates</h1>
      <p>
        Updates come from the distribution&apos;s official repositories alone.
        The preview shows the exact versions each machine gets, and those are
        what it installs. Updates cannot be undone, so applying them needs
        approval.
      </p>
      <table>
        <thead>
          <tr>
            <th>Machine</th>
            <th>Waiting</th>
            <th>Security</th>
            <th>Restart</th>
            <th>Updates itself</th>
          </tr>
        </thead>
        <tbody>
          {adopted.map((m) => (
            <tr key={m.id} data-testid={`updates-${m.hostName}`}>
              <td>{m.hostName}</td>
              <td>
                {m.updates?.workedOut
                  ? m.updates.pending.length
                  : m.updates && m.updates.error !== ""
                    ? m.updates.error
                    : "not worked out yet"}
              </td>
              <td>{m.updates?.securityCount ?? ""}</td>
              <td>{m.updates?.restartNeeded ? "needed" : ""}</td>
              <td>{m.updates?.updatesItself ? "yes" : ""}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <MachinePicker
        legend="Machines to update"
        choices={adopted.map((m) => ({ id: m.id, hostName: m.hostName }))}
        chosen={chosen}
        onChange={setChosen}
      />
      <fieldset>
        <legend>Which updates</legend>
        <label>
          <input
            type="radio"
            name="which"
            checked={securityOnly}
            onChange={() => {
              setSecurityOnly(true);
            }}
          />
          Security updates only
        </label>
        <label>
          <input
            type="radio"
            name="which"
            checked={!securityOnly}
            onChange={() => {
              setSecurityOnly(false);
            }}
          />
          All updates
        </label>
      </fieldset>
      <label>
        <input
          type="checkbox"
          checked={restart}
          onChange={(e) => {
            setRestart(e.target.checked);
          }}
        />
        Restart each machine after its updates, before the next
      </label>
      <button
        type="button"
        disabled={apply.isPending || chosen.length === 0}
        onClick={() => {
          apply.mutate({ body: { machines: chosen, securityOnly, restart } });
        }}
      >
        Preview the updates
      </button>
      {apply.isError && <p role="alert">{message(apply.error)}</p>}
    </>
  );
}
