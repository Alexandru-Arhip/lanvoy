import { Link, useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { when } from "../format";

/**
 * Wiping every disk of a machine through Lanvoy's boot image, as virtual
 * media or from a USB stick waiting on it, previewed as a change.
 */
export function MachineWipe({
  machine,
  mi,
  stick,
  wipedAt,
  wipedBy,
}: {
  machine: number;
  mi?: Schemas["ManagementInterface"];
  stick?: Schemas["Stick"];
  wipedAt?: string;
  wipedBy?: number;
}) {
  const navigate = useNavigate();
  const plan = $api.useQuery("get", "/plan");
  const wipe = $api.useMutation("post", "/machines/{machine}/wipe", {
    onSuccess: (p: { change: number }) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [subnet, setSubnet] = useState(0);
  const viaRedfish = mi?.protocol === "redfish" && mi.virtualMedia === true;
  // The boot image takes untagged addresses alone.
  const subnets = (plan.data?.subnets ?? []).filter((s) => !s.vlan);
  const chosen = stick
    ? stick.subnet
    : subnet !== 0
      ? subnet
      : (subnets[0]?.id ?? 0);
  const preview = (event: SubmitEvent) => {
    event.preventDefault();
    wipe.mutate({ params: { path: { machine } }, body: { subnet: chosen } });
  };

  return (
    <section data-testid="wipe">
      <h2>Wiping</h2>
      {wipedAt && (
        <p data-testid="wiped">
          Wiped on {when(wipedAt)}
          {wipedBy !== undefined && (
            <>
              {" "}
              by{" "}
              <Link to="/changes/$change" params={{ change: wipedBy }}>
                change {wipedBy}
              </Link>
            </>
          )}
          .
        </p>
      )}
      <p>
        Wiping erases every disk with the strongest method it supports, checks
        each, switches the machine off, and forgets its operating system. It
        cannot be undone, so it always needs approval.
      </p>
      {stick || viaRedfish ? (
        <form onSubmit={preview}>
          {stick ? (
            <span>
              through USB stick {stick.id}, at {stick.address}
            </span>
          ) : (
            <label>
              Subnet{" "}
              <select
                value={chosen}
                onChange={(e) => {
                  setSubnet(Number(e.target.value));
                }}
              >
                {subnets.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.network}
                    {s.purpose ? `, ${s.purpose}` : ""}
                  </option>
                ))}
              </select>
            </label>
          )}{" "}
          <button type="submit" disabled={wipe.isPending || chosen === 0}>
            Preview wiping
          </button>
        </form>
      ) : (
        <p>
          It goes through Lanvoy&apos;s boot image, as virtual media or from a{" "}
          <Link to="/">USB stick</Link> started on the machine.
        </p>
      )}
      {wipe.isError && <p role="alert">{message(wipe.error)}</p>}
    </section>
  );
}
