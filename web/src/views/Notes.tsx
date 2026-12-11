import { useState } from "react";

import { $api, message } from "../api/client";
import { when } from "../format";
import { noteVersionRoute } from "../router";
import { dotLevel } from "../things";
import { NoteBox } from "./NoteBox";
import { NoteText } from "./NoteText";
import { ThingLink } from "./things";
import { Dot } from "./Tree";

/**
 * Every note: the company's first, then the notes on things, the latest
 * saved first, with a filter by the thing's name or the note's words.
 */
export function Notes() {
  const notes = $api.useQuery("get", "/notes");
  const [filter, setFilter] = useState("");
  const words = filter.trim().toLowerCase();
  const shown = (notes.data ?? []).filter(
    (n) =>
      n.thing !== "company" &&
      (words === "" ||
        `${n.name} ${n.kind} ${n.text}`.toLowerCase().includes(words)),
  );
  return (
    <>
      <h1>Notes</h1>
      <p>
        What engineers know that Lanvoy cannot read: one note per thing, which
        any engineer edits. The history keeps every version.
      </p>
      <NoteBox thing="company" title="The company's note" />
      <h2>Notes on things</h2>
      <label>
        Filter
        <input
          type="search"
          placeholder="By the thing's name or the note's words"
          value={filter}
          onChange={(e) => {
            setFilter(e.target.value);
          }}
        />
      </label>
      {notes.isError && <p role="alert">{message(notes.error)}</p>}
      {notes.data && shown.length === 0 && (
        <p className="muted">
          {words === "" ? "No thing has a note yet." : "No note matches."}
        </p>
      )}
      {shown.map((n) => (
        <article
          key={n.thing}
          className="note"
          aria-label={`The note on ${n.name}`}
        >
          <h3>
            <Dot level={dotLevel(n.level)} state={n.level} />{" "}
            <ThingLink thing={n.thing}>{n.name}</ThingLink>{" "}
            <span className="muted">{n.kind}</span>
          </h3>
          <NoteText text={n.text} />
          <p className="note-footer">
            <span>
              Version {n.version}, saved by {n.editedBy ?? "Lanvoy"},{" "}
              {when(n.editedAt)}.
            </span>
          </p>
        </article>
      ))}
    </>
  );
}

/** One version of a note, as the history keeps it, with the one before. */
export function NoteVersion() {
  const { version } = noteVersionRoute.useParams();
  const v = $api.useQuery("get", "/note-versions/{version}", {
    params: { path: { version } },
  });
  if (v.isError) {
    return <p role="alert">{message(v.error)}</p>;
  }
  if (!v.data) {
    return <p>Loading…</p>;
  }
  const d = v.data;
  return (
    <>
      <h1>
        Version {d.version} of the note on {d.thingName}
      </h1>
      <p>
        Saved by {d.who}, {when(d.at)}.{" "}
        <ThingLink thing={d.thing}>Open {d.thingName}</ThingLink>
      </p>
      {d.warned && (
        <p className="notice attn">
          Saved past a warning that it looks like it holds a secret.
        </p>
      )}
      {d.text === "" ? (
        <p className="muted">This version removed the note.</p>
      ) : (
        <NoteText text={d.text} />
      )}
      {d.previous !== "" && (
        <details>
          <summary>The version before</summary>
          <NoteText text={d.previous} />
        </details>
      )}
    </>
  );
}
