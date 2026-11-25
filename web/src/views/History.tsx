import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";
import { historyRoute } from "../router";
import { HistoryTable } from "./HistoryTable";

/** A datetime-local value as an ISO time, or nothing. */
function iso(local: string): string | undefined {
  return local ? new Date(local).toISOString() : undefined;
}

export function History() {
  const search = historyRoute.useSearch();
  const navigate = useNavigate({ from: "/history" });
  const history = $api.useQuery("get", "/history", {
    params: { query: { ...search, limit: 200 } },
  });
  const [machine, setMachine] = useState(search.machine?.toString() ?? "");
  const [person, setPerson] = useState(search.person?.toString() ?? "");
  const [from, setFrom] = useState("");
  const [to, setTo] = useState("");

  const filter = (event: SubmitEvent) => {
    event.preventDefault();
    void navigate({
      search: {
        machine: machine ? Number(machine) : undefined,
        person: person ? Number(person) : undefined,
        from: iso(from),
        to: iso(to),
      },
    });
  };

  return (
    <>
      <h1>History</h1>
      <form onSubmit={filter} className="filters">
        <label>
          Machine
          <input
            name="machine"
            inputMode="numeric"
            value={machine}
            onChange={(e) => {
              setMachine(e.target.value);
            }}
          />
        </label>
        <label>
          Person
          <input
            name="person"
            inputMode="numeric"
            value={person}
            onChange={(e) => {
              setPerson(e.target.value);
            }}
          />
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
