import { Link, useNavigate } from "@tanstack/react-router";
import { type ReactNode, useState } from "react";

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

/** The line a redacted version shows in place of its text. */
function Redacted({ change }: { change: number }): ReactNode {
  return (
    <p className="muted" data-testid="redacted">
      Redacted, as{" "}
      <Link to="/changes/$change" params={{ change }}>
        change {change}
      </Link>{" "}
      records.
    </p>
  );
}

/**
 * One version of a note, as the history keeps it, with the one before. An
 * admin can redact an earlier version that holds a secret.
 */
export function NoteVersion() {
  const { version } = noteVersionRoute.useParams();
  const navigate = useNavigate();
  const v = $api.useQuery("get", "/note-versions/{version}", {
    params: { path: { version } },
  });
  const session = $api.useQuery("get", "/session");
  const redact = $api.useMutation("post", "/note-versions/{version}/redact", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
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
      {d.redactedBy !== undefined ? (
        <Redacted change={d.redactedBy} />
      ) : d.text === "" ? (
        <p className="muted">This version removed the note.</p>
      ) : (
        <NoteText text={d.text} />
      )}
      {(d.previous !== "" || d.previousRedactedBy !== undefined) && (
        <details>
          <summary>The version before</summary>
          {d.previousRedactedBy !== undefined ? (
            <Redacted change={d.previousRedactedBy} />
          ) : (
            <NoteText text={d.previous} />
          )}
        </details>
      )}
      {session.data?.role === "admin" &&
        !d.current &&
        d.redactedBy === undefined && (
          <section data-testid="redact">
            <h2>Redact this version</h2>
            <p>
              If it holds a secret, its text can give way to a line naming the
              change, for good, while its author and time stay. The secret must
              still be changed wherever it is used, since everyone could read
              it.
            </p>
            {redact.isError && <p role="alert">{message(redact.error)}</p>}
            <button
              type="button"
              disabled={redact.isPending}
              onClick={() => {
                redact.mutate({ params: { path: { version } } });
              }}
            >
              Preview the redaction
            </button>
          </section>
        )}
    </>
  );
}
