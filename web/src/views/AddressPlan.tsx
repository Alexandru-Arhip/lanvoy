import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";
import type { components } from "../api/schema";

type PlanSubnet = components["schemas"]["PlanSubnet"];
type RangeSuggestion = components["schemas"]["RangeSuggestion"];
type Vlan = components["schemas"]["Vlan"];

/** Fetches the plan again after an edit, so the page shows it at once. */
function useRefresh() {
  const client = useQueryClient();
  return {
    onSuccess: () =>
      void client.invalidateQueries({ queryKey: ["get", "/plan"] }),
  };
}

/** The addresses in a comma-separated list. */
function list(text: string): string[] {
  return text
    .split(",")
    .map((a) => a.trim())
    .filter(Boolean);
}

/**
 * The address plan: VLANs, subnets, reserved ranges and assignments, edited
 * directly as entered facts; every edit enters the history.
 */
export function AddressPlan() {
  const plan = $api.useQuery("get", "/plan");
  const session = $api.useQuery("get", "/session");
  const [prefill, setPrefill] = useState<RangeSuggestion | null>(null);
  const admin = session.data?.role === "admin";

  return (
    <>
      <h1>Address plan</h1>
      <p>
        What the company intends of its addresses. Lanvoy hands out the next
        free address of a subnet, outside its reserved ranges, and every edit
        enters the history.
      </p>
      {plan.isError && <p role="alert">{message(plan.error)}</p>}
      {plan.data && (
        <>
          <Suggestions
            suggestions={plan.data.suggestions}
            onAccept={setPrefill}
          />
          <Vlans vlans={plan.data.vlans} />
          <h2>Subnets</h2>
          {plan.data.subnets.length === 0 && <p>The plan has no subnet yet.</p>}
          {plan.data.subnets.map((s) => (
            <Subnet
              key={s.id}
              subnet={s}
              vlans={plan.data.vlans}
              admin={admin}
            />
          ))}
          <AddSubnet
            key={prefill?.network ?? ""}
            vlans={plan.data.vlans}
            prefill={prefill}
          />
        </>
      )}
    </>
  );
}

function Vlans({ vlans }: { vlans: Vlan[] }) {
  const refresh = useRefresh();
  const add = $api.useMutation("post", "/plan/vlans", refresh);
  const remove = $api.useMutation("delete", "/plan/vlans/{vlan}", refresh);
  const [id, setId] = useState("");
  const [name, setName] = useState("");
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    add.mutate({ body: { vlanId: Number(id), name } });
  };
  return (
    <section>
      <h2>VLANs</h2>
      <ul>
        {vlans.map((v) => (
          <li key={v.id} data-testid={`vlan-${String(v.vlanId)}`}>
            VLAN {v.vlanId}, {v.name}{" "}
            <Link
              to="/trace"
              search={{ thing: `vlan:${String(v.id)}` }}
              aria-label={`The trace and note of VLAN ${String(v.vlanId)}`}
            >
              Trace and note
            </Link>{" "}
            <button
              type="button"
              onClick={() => {
                remove.mutate({ params: { path: { vlan: v.id } } });
              }}
            >
              Remove VLAN {v.vlanId}
            </button>
          </li>
        ))}
      </ul>
      <form onSubmit={submit}>
        <label>
          VLAN ID
          <input
            name="vlanId"
            inputMode="numeric"
            value={id}
            onChange={(e) => {
              setId(e.target.value);
            }}
            required
          />
        </label>
        <label>
          VLAN name
          <input
            name="vlanName"
            value={name}
            onChange={(e) => {
              setName(e.target.value);
            }}
            required
          />
        </label>
        <button type="submit" disabled={add.isPending}>
          Add the VLAN
        </button>
      </form>
      {add.isError && <p role="alert">{message(add.error)}</p>}
      {remove.isError && <p role="alert">{message(remove.error)}</p>}
    </section>
  );
}

function SubnetFields({
  vlans,
  vlan,
  setVlan,
  gateway,
  setGateway,
  dns,
  setDns,
  domain,
  setDomain,
  purpose,
  setPurpose,
}: {
  vlans: Vlan[];
  vlan: number;
  setVlan: (v: number) => void;
  gateway: string;
  setGateway: (v: string) => void;
  dns: string;
  setDns: (v: string) => void;
  domain: string;
  setDomain: (v: string) => void;
  purpose: string;
  setPurpose: (v: string) => void;
}) {
  return (
    <>
      <label>
        VLAN
        <select
          value={vlan}
          onChange={(e) => {
            setVlan(Number(e.target.value));
          }}
        >
          <option value={0}>none</option>
          {vlans.map((v) => (
            <option key={v.id} value={v.id}>
              VLAN {v.vlanId}, {v.name}
            </option>
          ))}
        </select>
      </label>
      <label>
        Gateway
        <input
          value={gateway}
          onChange={(e) => {
            setGateway(e.target.value);
          }}
        />
      </label>
      <label>
        DNS servers, separated by commas
        <input
          value={dns}
          onChange={(e) => {
            setDns(e.target.value);
          }}
        />
      </label>
      <label>
        DNS domain
        <input
          placeholder="lab.example.com"
          value={domain}
          onChange={(e) => {
            setDomain(e.target.value);
          }}
        />
      </label>
      <label>
        Purpose
        <input
          value={purpose}
          onChange={(e) => {
            setPurpose(e.target.value);
          }}
        />
      </label>
    </>
  );
}

function Suggestions({
  suggestions,
  onAccept,
}: {
  suggestions: RangeSuggestion[];
  onAccept: (s: RangeSuggestion) => void;
}) {
  const refresh = useRefresh();
  const dismiss = $api.useMutation(
    "post",
    "/plan/suggestions/dismiss",
    refresh,
  );
  if (suggestions.length === 0) {
    return null;
  }
  return (
    <section>
      <h2>Suggested subnets</h2>
      <p>
        Ranges on the machines Lanvoy manages that the plan does not cover yet.
      </p>
      <ul>
        {suggestions.map((s) => (
          <li key={s.network} data-testid={`suggestion-${s.network}`}>
            {s.network}, on {s.on.join(", ")}
            {s.gateway && `, gateway ${s.gateway}`}{" "}
            <button
              type="button"
              onClick={() => {
                onAccept(s);
              }}
            >
              Add {s.network} to the plan
            </button>{" "}
            <button
              type="button"
              onClick={() => {
                dismiss.mutate({ body: { network: s.network } });
              }}
            >
              Dismiss {s.network}
            </button>
          </li>
        ))}
      </ul>
      {dismiss.isError && <p role="alert">{message(dismiss.error)}</p>}
    </section>
  );
}

function AddSubnet({
  vlans,
  prefill,
}: {
  vlans: Vlan[];
  prefill: RangeSuggestion | null;
}) {
  const refresh = useRefresh();
  const add = $api.useMutation("post", "/plan/subnets", refresh);
  const [network, setNetwork] = useState(prefill?.network ?? "");
  const [vlan, setVlan] = useState(0);
  const [gateway, setGateway] = useState(prefill?.gateway ?? "");
  const [dns, setDns] = useState("");
  const [domain, setDomain] = useState("");
  const [purpose, setPurpose] = useState("");
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    add.mutate({
      body: { network, vlan, gateway, dnsServers: list(dns), domain, purpose },
    });
  };
  return (
    <section>
      <h2>Add a subnet</h2>
      <form onSubmit={submit}>
        <label>
          Range
          <input
            name="network"
            placeholder="10.20.0.0/24"
            value={network}
            onChange={(e) => {
              setNetwork(e.target.value);
            }}
            required
          />
        </label>
        <SubnetFields
          {...{ vlans, vlan, setVlan, gateway, setGateway, dns, setDns }}
          {...{ domain, setDomain, purpose, setPurpose }}
        />
        <button type="submit" disabled={add.isPending}>
          Add the subnet
        </button>
      </form>
      {add.isError && <p role="alert">{message(add.error)}</p>}
    </section>
  );
}

function Subnet({
  subnet,
  vlans,
  admin,
}: {
  subnet: PlanSubnet;
  vlans: Vlan[];
  admin: boolean;
}) {
  const refresh = useRefresh();
  const navigate = useNavigate();
  const scanning = $api.useMutation(
    "put",
    "/plan/subnets/{subnet}/scanning",
    refresh,
  );
  const scan = $api.useMutation("post", "/plan/subnets/{subnet}/scan", {
    onSuccess: (p: { change: number }) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const machines = $api.useQuery("get", "/machines");
  const path = { params: { path: { subnet: subnet.id } } };
  const edit = $api.useMutation("patch", "/plan/subnets/{subnet}", refresh);
  const remove = $api.useMutation("delete", "/plan/subnets/{subnet}", refresh);
  const reserve = $api.useMutation(
    "post",
    "/plan/subnets/{subnet}/reserved",
    refresh,
  );
  const unreserve = $api.useMutation(
    "delete",
    "/plan/reserved/{range}",
    refresh,
  );
  const assign = $api.useMutation("post", "/plan/assignments", refresh);
  const unassign = $api.useMutation(
    "delete",
    "/plan/assignments/{assignment}",
    refresh,
  );
  const [vlan, setVlan] = useState(subnet.vlan?.id ?? 0);
  const [gateway, setGateway] = useState(subnet.gateway);
  const [dns, setDns] = useState(subnet.dnsServers.join(", "));
  const [domain, setDomain] = useState(subnet.domain);
  const [purpose, setPurpose] = useState(subnet.purpose);
  const [first, setFirst] = useState("");
  const [last, setLast] = useState("");
  const [rangePurpose, setRangePurpose] = useState("");
  const [address, setAddress] = useState("");
  const [machine, setMachine] = useState(0);
  const [iface, setIface] = useState("");
  const [device, setDevice] = useState("");
  const [note, setNote] = useState("");
  const errors = [
    edit,
    remove,
    reserve,
    unreserve,
    assign,
    unassign,
    scanning,
    scan,
  ];

  return (
    <section data-testid={`subnet-${subnet.network}`}>
      <h3>{subnet.network}</h3>
      <p>
        <Link
          to="/trace"
          search={{ thing: `subnet:${String(subnet.id)}` }}
          aria-label={`The trace and note of ${subnet.network}`}
        >
          Trace and note
        </Link>
      </p>
      <p>
        {[
          subnet.vlan ? `VLAN ${String(subnet.vlan.vlanId)}` : "",
          subnet.gateway ? `gateway ${subnet.gateway}` : "",
          subnet.dnsServers.length > 0
            ? `DNS ${subnet.dnsServers.join(", ")}`
            : "",
          subnet.domain ? `domain ${subnet.domain}` : "",
          subnet.purpose,
        ]
          .filter(Boolean)
          .join("; ")}
      </p>
      <p data-testid="next-free">
        {subnet.nextFree
          ? `Next free address: ${subnet.nextFree}`
          : "No address is free."}
      </p>
      <p data-testid="scanning">
        Scanning is {subnet.scanning ? "on" : "off"}.{" "}
        {admin && (
          <button
            type="button"
            onClick={() => {
              scanning.mutate({ ...path, body: { on: !subnet.scanning } });
            }}
          >
            {subnet.scanning ? "Switch scanning off" : "Switch scanning on"}
          </button>
        )}{" "}
        {subnet.scanning && (
          <button
            type="button"
            disabled={scan.isPending}
            onClick={() => {
              scan.mutate(path);
            }}
          >
            Preview scanning {subnet.network}
          </button>
        )}
      </p>
      {subnet.unknown.length > 0 && (
        <>
          <h4>Addresses in use outside the plan</h4>
          <ul data-testid="unknown">
            {subnet.unknown.map((u) => (
              <li key={`${u.address}-${u.mac}`}>
                {u.address}
                {u.mac && ` from ${u.mac}`}, seen by {u.seenBy}
                {u.conflict && `; the plan gives it to ${u.conflict}`}{" "}
                {!u.conflict && (
                  <>
                    <button
                      type="button"
                      onClick={() => {
                        setAddress(u.address);
                        setMachine(0);
                      }}
                    >
                      Assign {u.address}
                    </button>{" "}
                    <button
                      type="button"
                      onClick={() => {
                        reserve.mutate({
                          ...path,
                          body: {
                            first: u.address,
                            last: u.address,
                            purpose: "",
                          },
                        });
                      }}
                    >
                      Reserve {u.address}
                    </button>
                  </>
                )}
              </li>
            ))}
          </ul>
        </>
      )}
      <h4>Reserved ranges</h4>
      <ul>
        {subnet.reserved.map((r) => (
          <li key={r.id}>
            {r.first} to {r.last}
            {r.purpose && `, ${r.purpose}`}{" "}
            <button
              type="button"
              onClick={() => {
                unreserve.mutate({ params: { path: { range: r.id } } });
              }}
            >
              Remove the range
            </button>
          </li>
        ))}
      </ul>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          reserve.mutate({
            ...path,
            body: { first, last, purpose: rangePurpose },
          });
        }}
      >
        <label>
          First address
          <input
            value={first}
            onChange={(e) => {
              setFirst(e.target.value);
            }}
            required
          />
        </label>
        <label>
          Last address
          <input
            value={last}
            onChange={(e) => {
              setLast(e.target.value);
            }}
            required
          />
        </label>
        <label>
          What the range is for
          <input
            value={rangePurpose}
            onChange={(e) => {
              setRangePurpose(e.target.value);
            }}
          />
        </label>
        <button type="submit" disabled={reserve.isPending}>
          Reserve the range
        </button>
      </form>
      <h4>Assignments</h4>
      <ul>
        {subnet.assignments.map((a) => (
          <li key={a.id}>
            {a.address}:{" "}
            {a.machine ? `${a.hostName} ${a.interface}` : `device ${a.device}`}
            {a.note && ` (${a.note})`}{" "}
            <button
              type="button"
              onClick={() => {
                unassign.mutate({ params: { path: { assignment: a.id } } });
              }}
            >
              Remove the assignment of {a.address}
            </button>
          </li>
        ))}
      </ul>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          assign.mutate({
            body: {
              address: address || subnet.nextFree,
              machine,
              interface: machine ? iface : "",
              device: machine ? "" : device,
              note,
            },
          });
        }}
      >
        <label>
          Address
          <input
            placeholder={subnet.nextFree}
            value={address}
            onChange={(e) => {
              setAddress(e.target.value);
            }}
          />
        </label>
        <label>
          Machine
          <select
            value={machine}
            onChange={(e) => {
              setMachine(Number(e.target.value));
            }}
          >
            <option value={0}>none: a device</option>
            {(machines.data ?? []).map((m) => (
              <option key={m.id} value={m.id}>
                {m.hostName}
              </option>
            ))}
          </select>
        </label>
        {machine ? (
          <label>
            Interface
            <input
              placeholder="eth0"
              value={iface}
              onChange={(e) => {
                setIface(e.target.value);
              }}
              required
            />
          </label>
        ) : (
          <label>
            Device
            <input
              placeholder="Office printer"
              value={device}
              onChange={(e) => {
                setDevice(e.target.value);
              }}
              required
            />
          </label>
        )}
        <label>
          Note
          <input
            value={note}
            onChange={(e) => {
              setNote(e.target.value);
            }}
          />
        </label>
        <button type="submit" disabled={assign.isPending}>
          Assign the address
        </button>
      </form>
      <details>
        <summary>Edit or remove the subnet</summary>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            edit.mutate({
              ...path,
              body: {
                network: subnet.network,
                vlan,
                gateway,
                dnsServers: list(dns),
                domain,
                purpose,
              },
            });
          }}
        >
          <SubnetFields
            {...{ vlans, vlan, setVlan, gateway, setGateway, dns, setDns }}
            {...{ domain, setDomain, purpose, setPurpose }}
          />
          <button type="submit" disabled={edit.isPending}>
            Save the subnet
          </button>
        </form>
        <button
          type="button"
          disabled={remove.isPending}
          onClick={() => {
            remove.mutate(path);
          }}
        >
          Remove {subnet.network}
        </button>
      </details>
      {errors.map(
        (m, i) =>
          m.isError && (
            <p role="alert" key={i}>
              {message(m.error)}
            </p>
          ),
      )}
    </section>
  );
}
