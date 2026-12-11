import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { historyRoute } from "../router";
import { HistoryTable } from "./HistoryTable";

type Kind = Schemas["EntryKind"];

/** The kinds of entries, grouped as the dashboard's history filters them. */
const kindGroups: [string, Kind[]][] = [
  ["Changes", ["change", "access change", "approval", "self-approval", "run"]],
  ["Outside changes", ["outside change"]],
  [
    "Machines",
    [
      "machine lost",
      "machine regained",
      "machine observed",
      "machine gone",
      "identity change",
      "machine interface lost",
      "machine interface regained",
    ],
  ],
  ["Clusters", ["cluster lost", "cluster regained"]],
  [
    "Accounts and access",
    [
      "account created",
      "account set up",
      "account caught up",
      "sign-in lock",
      "recovery",
      "setup code",
      "encryption key shown",
    ],
  ],
  [
    "Sessions and log readings",
    ["terminal session", "console session", "log reading"],
  ],
  ["Plan and inventory edits", ["plan edit", "inventory edit", "USB stick"]],
  ["Backups and updates", ["backup", "update"]],
  ["Flags", ["flag acknowledged", "acknowledgment withdrawn"]],
  ["Notes", ["note edit"]],
];

const allKinds = kindGroups.flatMap(([, kinds]) => kinds);

/** The kinds of things the history filters by. */
const filterable = ["machine:", "cluster:", "kubernetes:", "asset:"];

/** A datetime-local value as an ISO time, or nothing. */
function iso(local: string): string | undefined {
  return local ? new Date(local).toISOString() : undefined;
}

/**
 * The history, filtered by thing, person, time and kind, as the dashboard
 * describes it; the filters stay in the page's address.
 */
export function History() {
  const search = historyRoute.useSearch();
  const navigate = useNavigate({ from: "/history" });
  const kinds = (search.kind ?? []).filter((k): k is Kind =>
    allKinds.includes(k as Kind),
  );
  const history = $api.useQuery("get", "/history", {
    params: {
      query: {
        thing: search.thing,
        kind: kinds.length > 0 ? kinds : undefined,
        person: search.person,
        from: search.from,
        to: search.to,
        limit: 200,
      },
    },
  });
  const people = $api.useQuery("get", "/people");
  const traced = $api.useQuery(
    "get",
    "/trace",
    { params: { query: { thing: search.thing ?? "" } } },
    { enabled: search.thing !== undefined },
  );
  const [thing, setThing] = useState(search.thing);
  const [thingName, setThingName] = useState("");
  const [words, setWords] = useState("");
  const [chosen, setChosen] = useState<Kind[]>(kinds);
  const [person, setPerson] = useState(search.person?.toString() ?? "");
  const [from, setFrom] = useState("");
  const [to, setTo] = useState("");
  const found = $api.useQuery(
    "get",
    "/search",
    { params: { query: { q: words.trim() } } },
    { enabled: words.trim().length >= 2 },
  );
  const suggestions = (found.data?.groups ?? [])
    .flatMap((g) => g.results)
    .filter((r) => filterable.some((p) => r.thing.startsWith(p)));

  const filter = (event: SubmitEvent) => {
    event.preventDefault();
    void navigate({
      search: {
        thing,
        kind: chosen.length > 0 ? chosen : undefined,
        person: person ? Number(person) : undefined,
        from: iso(from),
        to: iso(to),
      },
    });
  };

  const named =
    thingName !== ""
      ? thingName
      : ((thing === search.thing ? traced.data?.thing.name : undefined) ??
        thing);
  return (
    <>
      <h1>History</h1>
      <form onSubmit={filter} className="filters">
        <fieldset className="thing-picker">
          <legend>Thing</legend>
          {thing ? (
            <p data-testid="history-thing">
              {named}{" "}
              <button
                type="button"
                onClick={() => {
                  setThing(undefined);
                  setThingName("");
                }}
              >
                Any thing
              </button>
            </p>
          ) : (
            <>
              <input
                type="search"
                aria-label="Find a machine, cluster or asset"
                placeholder="A machine, cluster or asset"
                value={words}
                onChange={(e) => {
                  setWords(e.target.value);
                }}
              />
              {suggestions.length > 0 && (
                <ul className="suggestions" aria-label="Things found">
                  {suggestions.map((r) => (
                    <li key={r.thing}>
                      <button
                        type="button"
                        onClick={() => {
                          setThing(r.thing);
                          setThingName(r.name);
                          setWords("");
                        }}
                      >
                        {r.name}, {r.kind}
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </>
          )}
        </fieldset>
        <label>
          Kinds
          <select
            multiple
            size={8}
            value={chosen}
            onChange={(e) => {
              setChosen(
                [...e.target.selectedOptions].map((o) => o.value as Kind),
              );
            }}
          >
            {kindGroups.map(([group, list]) => (
              <optgroup key={group} label={group}>
                {list.map((k) => (
                  <option key={k} value={k}>
                    {k}
                  </option>
                ))}
              </optgroup>
            ))}
          </select>
        </label>
        <label>
          Person
          <select
            value={person}
            onChange={(e) => {
              setPerson(e.target.value);
            }}
          >
            <option value="">Anyone</option>
            {people.data?.map((p) => (
              <option key={p.person} value={p.person}>
                {p.name}
              </option>
            ))}
          </select>
        </label>
        <label>
          From
          <input
            name="from"
            type="datetime-local"
            value={from}
            onChange={(e) => {
              setFrom(e.target.value);
            }}
          />
        </label>
        <label>
          To
          <input
            name="to"
            type="datetime-local"
            value={to}
            onChange={(e) => {
              setTo(e.target.value);
            }}
          />
        </label>
        <button type="submit">Filter</button>
      </form>
      {history.isError && <p role="alert">{message(history.error)}</p>}
      {history.data && <HistoryTable entries={history.data} />}
    </>
  );
}
