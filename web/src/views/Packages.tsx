import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";

import { $api, message } from "../api/client";
import { MachinePicker } from "./MachinePicker";

/**
 * Installing and removing packages on the machines one chooses, from the
 * distribution's official repositories alone.
 */
export function Packages() {
  const navigate = useNavigate();
  const machines = $api.useQuery("get", "/machines");
  const toChange = {
    onSuccess: (p: { change: number }) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  };
  const install = $api.useMutation("post", "/packages/install", toChange);
  const remove = $api.useMutation("post", "/packages/remove", toChange);
  const [chosen, setChosen] = useState<number[]>([]);
  const [names, setNames] = useState("");
  const choices = (machines.data ?? [])
    .filter((m) => m.state !== "observed")
    .map((m) => ({ id: m.id, hostName: m.hostName }));
  const body = {
    packages: names.split(/\s+/).filter(Boolean),
    machines: chosen,
  };
  const ready = body.packages.length > 0 && chosen.length > 0;

  return (
    <>
      <h1>Packages</h1>
      <p>
        Packages come from the distribution&apos;s official repositories alone:
        Debian&apos;s, Ubuntu&apos;s or Proxmox&apos;s. The preview shows every
        package apt would install, upgrade or remove, and the services that stop
        or restart. Removing keeps configuration files.
      </p>
      <MachinePicker
        legend="Machines"
        choices={choices}
        chosen={chosen}
        onChange={setChosen}
      />
      <label>
        Package names, separated by spaces
        <input
          name="packages"
          placeholder="htop"
          value={names}
          onChange={(e) => {
            setNames(e.target.value);
          }}
        />
      </label>
      <button
        type="button"
        disabled={install.isPending || !ready}
        onClick={() => {
          install.mutate({ body });
        }}
      >
        Preview installing
      </button>
      <button
        type="button"
        disabled={remove.isPending || !ready}
        onClick={() => {
          remove.mutate({ body });
        }}
      >
        Preview removing
      </button>
      {install.isError && <p role="alert">{message(install.error)}</p>}
      {remove.isError && <p role="alert">{message(remove.error)}</p>}
    </>
  );
}
