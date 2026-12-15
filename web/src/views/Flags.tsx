import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { ago, when } from "../format";
import { flagsRoute, type FlagsSearch } from "../router";
import { SidePanel } from "./SidePanel";

type Flag = Schemas["Flag"];

const levelWords = { "act now": "Act now", attention: "Attention" } as const;

/** The link to what a flag is on, or its name alone. */
function ThingLink({ thing }: { thing: Schemas["FlagThing"] }) {
  const id = thing.id ?? 0;
  switch (thing.kind) {
    case "machine":
      return (
        <Link to="/machines/$machine" params={{ machine: id }}>
          {thing.name}
        </Link>
      );
    case "cluster":
      return (
        <Link to="/clusters/$cluster" params={{ cluster: id }}>
          {thing.name}
        </Link>
      );
    case "kubernetes cluster":
      return (
        <Link to="/kubernetes/$cluster" params={{ cluster: id }}>
          {thing.name}
        </Link>
      );
    case "asset":
      return (
        <Link to="/inventory/$asset" params={{ asset: id }}>
          {thing.name}
        </Link>
      );
    case "subnet":
      return <Link to="/plan">{thing.name}</Link>;
    case "backups":
      return <Link to="/backups">{thing.name}</Link>;
    case "updates":
      return <Link to="/updates">{thing.name}</Link>;
    case "email":
      return <Link to="/email">{thing.name}</Link>;
    case "documentation export":
      return <Link to="/documentation-export">{thing.name}</Link>;
    case "Lanvoy machine":
      return thing.name;
  }
}

/** Whether a flag matches the page's filters. */
function matches(f: Flag, search: FlagsSearch): boolean {
  if (search.level === "now" && f.level !== "act now") {
    return false;
  }
  if (search.level === "attention" && f.level !== "attention") {
    return false;
  }
  if (search.kind && f.kind !== search.kind) {
    return false;
  }
  if (search.thing && f.thing?.name !== search.thing) {
    return false;
  }
  if (search.q) {
    const text = [f.message, f.kind, f.thing?.name, f.acknowledgment?.note]
      .join(" ")
      .toLowerCase();
    return text.includes(search.q.toLowerCase());
  }
  return true;
}

function count(n: number, one: string, many: string): string {
  return `${String(n)} ${n === 1 ? one : many}`;
}

/**
 * The flags, as the interface concept lays them out: new ones first, act now
 * above attention, newest first; then the acknowledged ones apart, each with
 * its note, until their condition ends.
 */
export function Flags() {
  const search = flagsRoute.useSearch();
  const navigate = useNavigate({ from: "/flags" });
  const client = useQueryClient();
  const flags = $api.useQuery("get", "/flags");
  const session = $api.useQuery("get", "/session");
  const [acknowledging, setAcknowledging] = useState<Flag | null>(null);
  const withdraw = $api.useMutation("delete", "/flags/acknowledgments", {
    onSuccess: () => client.invalidateQueries({ queryKey: ["get", "/flags"] }),
  });

  const all = flags.data ?? [];
  const shown = all.filter((f) => matches(f, search));
  const fresh = shown.filter((f) => !f.acknowledgment);
  const acknowledged = shown.filter((f) => f.acknowledgment);
  const kinds = [...new Set(all.map((f) => f.kind))].sort();
  const things = [
    ...new Set(all.flatMap((f) => (f.thing ? [f.thing.name] : []))),
  ].sort();
  const admin = session.data?.role === "admin";
  const filter = (name: keyof FlagsSearch) => (value: string) => {
    void navigate({
      search: (prev) => ({ ...prev, [name]: value || undefined }),
      replace: true,
    });
  };

  const newNow = all.filter(
    (f) => !f.acknowledgment && f.level === "act now",
  ).length;
  const newAttention = all.filter(
    (f) => !f.acknowledgment && f.level === "attention",
  ).length;
  const acknowledgedCount = all.filter((f) => f.acknowledgment).length;

  const row = (f: Flag) => {
    const a = f.acknowledgment;
    const mayWithdraw =
      a !== undefined && (admin || a.person === session.data?.person);
    return (
      <li
        key={f.subject}
        className={`flag-row ${f.level === "act now" ? "now" : "attn"}`}
      >
        <span className={`tag ${f.level === "act now" ? "now" : "attn"}`}>
          {levelWords[f.level]}
        </span>
        <span className="what">
          {f.message}
          {a && (
            <span className="ack">
              Acknowledged by {a.name} {ago(a.at)}: &ldquo;{a.note}&rdquo;
            </span>
          )}
        </span>
        <span className="on">
          {f.thing && (
            <>
              on <ThingLink thing={f.thing} />
              {" · "}
            </>
          )}
          <time dateTime={f.raisedAt} title={when(f.raisedAt)}>
            {ago(f.raisedAt)}
          </time>
        </span>
        {a ? (
          mayWithdraw ? (
            <button
              type="button"
              className="mini"
              disabled={withdraw.isPending}
              onClick={() => {
                withdraw.mutate({
                  params: { query: { subject: f.subject } },
                });
              }}
            >
              Withdraw
            </button>
          ) : (
            <span />
          )
        ) : (
          <button
            type="button"
            className="mini"
            onClick={() => {
              setAcknowledging(f);
            }}
          >
            Acknowledge
          </button>
        )}
      </li>
    );
  };

  return (
    <>
      <div className="page-head">
        <div>
          <h1>Flags</h1>
          {flags.data && (
            <p className="facts">
              {count(newNow, "new act-now flag", "new act-now flags")} ·{" "}
              {count(newAttention, "new attention flag", "new attention flags")}{" "}
              · {String(acknowledgedCount)} acknowledged
            </p>
          )}
        </div>
        {admin && (
          <Link to="/email" className="button">
            Email settings
          </Link>
        )}
      </div>
      <div className="filters" role="search" aria-label="Filter the flags">
        <label>
          Level
          <select
            value={search.level ?? ""}
            onChange={(e) => {
              filter("level")(e.target.value);
            }}
          >
            <option value="">Any</option>
            <option value="now">Act now</option>
            <option value="attention">Attention</option>
          </select>
        </label>
        <label>
          Kind
          <select
            value={search.kind ?? ""}
            onChange={(e) => {
              filter("kind")(e.target.value);
            }}
          >
            <option value="">Any</option>
            {kinds.map((k) => (
              <option key={k} value={k}>
                {k}
              </option>
            ))}
          </select>
        </label>
        <label>
          Thing
          <select
            value={search.thing ?? ""}
            onChange={(e) => {
              filter("thing")(e.target.value);
            }}
          >
            <option value="">Any</option>
            {things.map((t) => (
              <option key={t} value={t}>
                {t}
              </option>
            ))}
          </select>
        </label>
        <label className="grow">
          Search
          <input
            type="search"
            value={search.q ?? ""}
            placeholder="In the messages, things and notes"
            onChange={(e) => {
              filter("q")(e.target.value);
            }}
          />
        </label>
      </div>
      {withdraw.isError && <p role="alert">{message(withdraw.error)}</p>}
      {flags.data && all.length === 0 && (
        <p>No flags: nothing needs someone now.</p>
      )}
      {flags.data && all.length > 0 && shown.length === 0 && (
        <p>No flag matches these filters.</p>
      )}
      {fresh.length > 0 && (
        <section aria-labelledby="new-flags">
          <h2 id="new-flags">New</h2>
          <ul className="flag-list">{fresh.map(row)}</ul>
        </section>
      )}
      {acknowledged.length > 0 && (
        <section aria-labelledby="acknowledged-flags">
          <h2 id="acknowledged-flags">
            Acknowledged, until their condition ends
          </h2>
          <ul className="flag-list acknowledged">{acknowledged.map(row)}</ul>
        </section>
      )}
      {acknowledging && (
        <Acknowledge
          flag={acknowledging}
          onClose={() => {
            setAcknowledging(null);
          }}
        />
      )}
    </>
  );
}

/** The side panel that acknowledges a flag, with its required note. */
function Acknowledge({ flag, onClose }: { flag: Flag; onClose: () => void }) {
  const client = useQueryClient();
  const [note, setNote] = useState("");
  const acknowledge = $api.useMutation("post", "/flags/acknowledgments", {
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ["get", "/flags"] });
      onClose();
    },
  });
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    acknowledge.mutate({ body: { subject: flag.subject, note } });
  };
  return (
    <SidePanel
      kicker="Acknowledge a flag"
      title={flag.message}
      onClose={onClose}
    >
      <form onSubmit={submit}>
        <div className="content">
          <p className={`notice ${flag.level === "act now" ? "now" : "attn"}`}>
            <strong>{levelWords[flag.level]}</strong>
            {flag.thing && <> on {flag.thing.name}</>}, raised{" "}
            {ago(flag.raisedAt)}.
          </p>
          <p>
            Acknowledging says someone is on it. The flag stays listed until its
            condition ends, but no longer counts as new, and is not emailed. If
            it rises to act now, it counts as new again.
          </p>
          <label>
            Note: why it can wait, such as &ldquo;the disk is ordered, arrives
            Friday&rdquo;. The history keeps it.
            <textarea
              value={note}
              maxLength={2000}
              required
              onChange={(e) => {
                setNote(e.target.value);
              }}
            />
          </label>
          {acknowledge.isError && (
            <p role="alert">{message(acknowledge.error)}</p>
          )}
        </div>
        <footer>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" disabled={acknowledge.isPending}>
            Acknowledge
          </button>
        </footer>
      </form>
    </SidePanel>
  );
}
