import { useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useId, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { when } from "../format";
import { NoteText } from "./NoteText";

type Note = Schemas["Note"];
type Finding = Schemas["NoteFinding"];

/** The most characters a note holds, as the core keeps it. */
const maxLength = 20000;

/** What a refused save answered: a newer version, or what looks secret. */
function refusal(error: unknown): {
  current?: Note;
  findings?: Finding[];
} {
  if (typeof error !== "object" || error === null) {
    return {};
  }
  if ("current" in error) {
    return { current: error.current as Note };
  }
  if ("findings" in error) {
    return { findings: error.findings as Finding[] };
  }
  return {};
}

function savedBy(n: Note): string {
  return n.version === 0
    ? ""
    : `Version ${String(n.version)}, saved by ${n.editedBy ?? "Lanvoy"}, ${when(n.editedAt)}.`;
}

/**
 * A thing's note: its text, then an editor with a preview. A save that
 * looks like it holds a secret shows what was found and waits for "Save
 * anyway"; one refused because someone saved since shows their version,
 * keeping the person's own text to combine by hand.
 */
export function NoteBox({
  thing,
  title = "Note",
}: {
  thing: string;
  title?: string;
}) {
  const client = useQueryClient();
  const heading = useId();
  const note = $api.useQuery("get", "/note", {
    params: { query: { thing } },
  });
  const [draft, setDraft] = useState<{ text: string; from: number } | null>(
    null,
  );
  const [preview, setPreview] = useState(false);
  const save = $api.useMutation("put", "/note", {
    onSuccess: async () => {
      setDraft(null);
      setPreview(false);
      await client.invalidateQueries({
        predicate: (q) =>
          ["/note", "/notes", "/history", "/trace", "/layers/{layer}"].includes(
            String(q.queryKey[1]),
          ),
      });
    },
  });
  if (!note.data) {
    return note.isError ? <p role="alert">{message(note.error)}</p> : null;
  }
  const n = note.data;
  const { current, findings } = save.isError ? refusal(save.error) : {};
  const send = (confirmed: boolean) => {
    if (draft) {
      save.mutate({
        params: { query: { thing } },
        body: { text: draft.text, from: draft.from, confirmed },
      });
    }
  };
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    send(false);
  };

  return (
    <section className="note" aria-labelledby={heading}>
      <h2 id={heading}>{title}</h2>
      {draft === null ? (
        <>
          {n.text === "" ? (
            <p className="muted">No note on {n.name} yet.</p>
          ) : (
            <NoteText text={n.text} />
          )}
          <p className="note-footer">
            <span>{savedBy(n)}</span>
            <button
              type="button"
              onClick={() => {
                save.reset();
                setDraft({ text: n.text, from: n.version });
              }}
            >
              {n.text === "" ? "Write a note" : "Edit the note"}
            </button>
          </p>
        </>
      ) : (
        <form onSubmit={submit}>
          <div className="tabs-inline" role="group" aria-label="Show">
            <button
              type="button"
              aria-pressed={!preview}
              onClick={() => {
                setPreview(false);
              }}
            >
              Write
            </button>
            <button
              type="button"
              aria-pressed={preview}
              onClick={() => {
                setPreview(true);
              }}
            >
              Preview
            </button>
          </div>
          {preview ? (
            <div className="note-preview" aria-label="Preview">
              <NoteText text={draft.text} />
            </div>
          ) : (
            <label>
              Note on {n.name}
              <textarea
                value={draft.text}
                rows={10}
                maxLength={maxLength}
                onChange={(e) => {
                  setDraft({ ...draft, text: e.target.value });
                }}
              />
            </label>
          )}
          <p className="muted">
            Plain text, with # and ## for headings, **bold**, *italic*, `code`,
            ``` around a block of code, - or 1. for lists, and [text](https://…)
            for links. Never a password or a key: the history keeps every
            version. {draft.text.length} of {maxLength} characters.
          </p>
          {findings && (
            <div className="notice attn" role="alert">
              <p>
                <strong>This note looks like it holds a secret.</strong> Once
                saved, everyone can read it, and the history keeps every
                version: only an admin can redact one later, and the secret
                would still need changing.
              </p>
              <ul>
                {findings.map((f) => (
                  <li key={`${String(f.line)} ${f.what}`}>
                    Line {f.line}: {f.what}
                  </li>
                ))}
              </ul>
              <button
                type="button"

                disabled={save.isPending}
                onClick={() => {
                  send(true);
                }}
              >
                Save anyway
              </button>
            </div>
          )}
          {current && (
            <div className="notice attn" role="alert">
              <p>
                <strong>{message(save.error)}.</strong> Their version is below;
                your text stays in the editor. Combine them by hand, then save
                again over version {current.version}.
              </p>
              <div aria-label={`Version ${String(current.version)}`}>
                <NoteText text={current.text} />
              </div>
              <button
                type="button"
                onClick={() => {
                  save.reset();
                  setDraft({ text: draft.text, from: current.version });
                }}
              >
                Keep my text, over version {current.version}
              </button>
              <button
                type="button"
                onClick={() => {
                  save.reset();
                  setDraft({ text: current.text, from: current.version });
                }}
              >
                Start from their version
              </button>
            </div>
          )}
          {save.isError && !findings && !current && (
            <p role="alert">{message(save.error)}</p>
          )}
          <p className="note-footer">
            <button
              type="button"
              onClick={() => {
                save.reset();
                setDraft(null);
                setPreview(false);
              }}
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={save.isPending || current !== undefined}
            >
              Save the note
            </button>
          </p>
        </form>
      )}
    </section>
  );
}
