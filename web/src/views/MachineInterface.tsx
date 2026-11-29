import { Link, useNavigate } from "@tanstack/react-router";

import { $api, message, type Schemas } from "../api/client";
import { powerText, when } from "../format";

/** size writes a number of bytes in gigabytes, as disks are sold. */
function size(bytes: number): string {
  return `${String(Math.round(bytes / 1e9))} GB`;
}

/** health writes a part's health, or nothing when it is fine or unknown. */
function health(h: string): string {
  return h === "" || h === "OK" ? "" : `, ${h.toLowerCase()}`;
}

/**
 * The management interface of a machine: what it reads, and the power
 * actions, each previewed as a change.
 */
export function MachineInterface({
  machine,
  mi,
}: {
  machine: number;
  mi: Schemas["ManagementInterface"];
}) {
  const navigate = useNavigate();
  const toChange = (p: { change: number }) =>
    navigate({ to: "/changes/$change", params: { change: p.change } });
  const actions = [
    {
      label: "Preview powering on",
      mutation: $api.useMutation("post", "/power-on", { onSuccess: toChange }),
    },
    {
      label: "Preview shutting down",
      mutation: $api.useMutation("post", "/shut-down", { onSuccess: toChange }),
    },
    {
      label: "Preview forcing off",
      mutation: $api.useMutation("post", "/force-off", { onSuccess: toChange }),
    },
    {
      label: "Preview restarting",
      mutation: $api.useMutation("post", "/restart", { onSuccess: toChange }),
    },
  ];
  const hw = mi.hardware;
  const ipmi = mi.protocol === "ipmi";

  return (
    <section data-testid="management-interface">
      <h2>Management interface</h2>
      {!mi.reachable && (
        <p role="status">
          Unreachable since {when(mi.readAt)}: {mi.readError} Actions through it
          wait until it answers.
        </p>
      )}
      <table>
        <tbody>
          <tr>
            <th>Interface</th>
            <td data-testid="interface">
              {ipmi ? "IPMI" : "Redfish"} at {mi.address}
            </td>
          </tr>
          {ipmi ? (
            <tr>
              <th>Protection</th>
              <td>
                Cipher suite {String(mi.cipherSuite)}, which signs and encrypts
                every message
              </td>
            </tr>
          ) : (
            <tr>
              <th>Certificate trusted</th>
              <td>SHA-256 {mi.certificate}</td>
            </tr>
          )}
          <tr>
            <th>Power</th>
            <td data-testid="power">{powerText(mi)}</td>
          </tr>
          <tr>
            <th>Health</th>
            <td data-testid="health">{mi.health || "not reported"}</td>
          </tr>
          <tr>
            <th>Read</th>
            <td>{when(mi.readAt)}</td>
          </tr>
          <tr>
            <th>Console</th>
            <td data-testid="console">
              {!mi.console ? (
                "Lanvoy has not read yet whether the interface offers serial-over-LAN."
              ) : mi.console.note ? (
                `Not offered: ${mi.console.note}.`
              ) : (
                <Link to="/machines/$machine/console" params={{ machine }}>
                  Open the console
                </Link>
              )}
            </td>
          </tr>
        </tbody>
      </table>
      <p>
        Shutting down goes through the operating system where Lanvoy acts on it,
        and otherwise presses the power button; it never cuts the power on its
        own. Forcing off cuts it, and unsaved data may be lost.
      </p>
      <p>
        {actions.map((a) => (
          <button
            key={a.label}
            type="button"
            disabled={a.mutation.isPending || !mi.reachable}
            onClick={() => {
              a.mutation.mutate({ body: { machines: [machine] } });
            }}
          >
            {a.label}
          </button>
        ))}
      </p>
      {actions.map(
        (a) =>
          a.mutation.isError && (
            <p key={a.label} role="alert">
              {message(a.mutation.error)}
            </p>
          ),
      )}

      <h3>Hardware</h3>
      {mi.hardwareError && (
        <p role="status">The last full read failed: {mi.hardwareError}</p>
      )}
      {hw ? (
        <section data-testid="hardware">
          <p>Read {when(mi.hardwareReadAt)}.</p>
          <table>
            <tbody>
              <tr>
                <th>Maker and model</th>
                <td data-testid="model">
                  {[hw.manufacturer, hw.model].filter(Boolean).join(" ") ||
                    "not reported"}
                </td>
              </tr>
              <tr>
                <th>Serial number</th>
                <td data-testid="serial-number">
                  {mi.serialNumber || "not reported"}
                </td>
              </tr>
              <tr>
                <th>System UUID</th>
                <td>{mi.uuid}</td>
              </tr>
              {ipmi ? (
                <tr>
                  <th>Processors, memory, disks and network cards</th>
                  <td data-testid="parts">IPMI does not report them.</td>
                </tr>
              ) : (
                <>
                  <tr>
                    <th>Processors</th>
                    <td data-testid="processors">
                      {hw.processors
                        .map(
                          (p) =>
                            `${p.name}${p.model ? `: ${p.model}` : ""}, ${String(p.cores)} cores${health(p.health)}`,
                        )
                        .join("; ") || "none reported"}
                    </td>
                  </tr>
                  <tr>
                    <th>Memory</th>
                    <td data-testid="memory">
                      {String(hw.memoryGiB)} GiB
                      {hw.memory.length > 0 &&
                        `: ${hw.memory
                          .map(
                            (m) =>
                              `${m.name} ${String(m.capacityMiB / 1024)} GiB${m.type ? ` ${m.type}` : ""}${health(m.health)}`,
                          )
                          .join("; ")}`}
                    </td>
                  </tr>
                  <tr>
                    <th>Disks</th>
                    <td data-testid="disks">
                      {hw.disks
                        .map(
                          (d) =>
                            `${d.name}${d.model ? ` (${d.model})` : ""}, ${size(d.capacityBytes)}${health(d.health)}`,
                        )
                        .join("; ") || "none reported"}
                    </td>
                  </tr>
                  <tr>
                    <th>Network cards</th>
                    <td data-testid="network-cards">
                      {hw.networkCards
                        .map(
                          (n) =>
                            `${n.name}${n.mac && n.mac !== n.name.toLowerCase() ? ` ${n.mac}` : ""}${n.link ? `, ${n.link}` : ""}${health(n.health)}`,
                        )
                        .join("; ") || "none reported"}
                    </td>
                  </tr>
                </>
              )}
            </tbody>
          </table>
          <h3>Firmware</h3>
          <ul data-testid="firmware">
            {hw.firmware.map((f) => (
              <li key={f.name}>
                {f.name} {f.version}
              </li>
            ))}
          </ul>
          <h3>Sensors</h3>
          {ipmi && (
            <p>Each round of reads, every 30 seconds, reads every sensor.</p>
          )}
          <table data-testid="sensors">
            <thead>
              <tr>
                <th>Sensor</th>
                <th>Reading</th>
                <th>Health</th>
              </tr>
            </thead>
            <tbody>
              {hw.sensors.map((s, i) => (
                // Sensors may share a name, so their place tells them apart.
                <tr key={`${s.kind} ${s.name} ${String(i)}`}>
                  <td>
                    {s.kind} {s.name}
                  </td>
                  <td>{s.reading}</td>
                  <td>{s.health || "not reported"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      ) : (
        !mi.hardwareError && <p>Not read yet.</p>
      )}
    </section>
  );
}
