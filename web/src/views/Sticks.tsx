import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";
import { when } from "../format";

/** stickImage is where a stick's image downloads from. */
const stickImage = (id: number) => `/api/v1/sticks/${String(id)}/image`;

/**
 * USB sticks, for machines without virtual media: each a copy of Lanvoy's
 * boot image for one installation, at an address the plan holds for it.
 */
export function Sticks() {
  const client = useQueryClient();
  const plan = $api.useQuery("get", "/plan");
  const sticks = $api.useQuery("get", "/sticks");
  const session = $api.useQuery("get", "/session");
  const make = $api.useMutation("post", "/sticks", {
    onSuccess: () => client.invalidateQueries({ queryKey: ["get", "/sticks"] }),
  });
  const [subnet, setSubnet] = useState(0);
  // The boot image takes untagged addresses alone.
  const subnets = (plan.data?.subnets ?? []).filter((s) => !s.vlan);
  const chosen = subnet !== 0 ? subnet : (subnets[0]?.id ?? 0);
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    make.mutate({ body: { subnet: chosen } });
  };

  return (
    <section data-testid="sticks">
      <h2>USB sticks</h2>
      <p>
        A machine without virtual media installs from a USB stick of 8 GB or
        more. Make one here, write its image onto the stick with any image
        writer, and start the machine from it once: Lanvoy then reads the
        machine, whose page offers the installation. A stick serves one
        installation, begun within 24 hours.
      </p>
      <form onSubmit={submit}>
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
        </label>{" "}
        <button type="submit" disabled={make.isPending || subnets.length === 0}>
          Make a USB stick
        </button>
      </form>
      {subnets.length === 0 && (
        <p>Add an untagged subnet to the address plan first.</p>
      )}
      {make.isError && <p role="alert">{message(make.error)}</p>}
      {sticks.data && sticks.data.length > 0 && (
        <table data-testid="sticks-waiting">
          <thead>
            <tr>
              <th>Stick</th>
              <th>Address</th>
              <th>Made by</th>
              <th>Started on</th>
              <th>Valid until</th>
              <th>Image</th>
            </tr>
          </thead>
          <tbody>
            {sticks.data.map((k) => (
              <tr key={k.id} data-testid={`stick-${String(k.id)}`}>
                <td>{k.id}</td>
                <td>{k.address}</td>
                <td>{k.madeByName}</td>
                <td>
                  {k.machine ? (
                    <Link
                      to="/machines/$machine"
                      params={{ machine: k.machine }}
                    >
                      {k.machineName}
                    </Link>
                  ) : (
                    "not started yet"
                  )}
                </td>
                <td>{when(k.expiresAt)}</td>
                <td>
                  {k.madeBy === session.data?.person ? (
                    <a href={stickImage(k.id)} download>
                      Download
                    </a>
                  ) : (
                    `${k.madeByName}'s to download`
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}
