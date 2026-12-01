import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";

import { $api, message, type Schemas } from "../api/client";

type AssetImport = Schemas["AssetImport"];
type Row = Schemas["AssetImportRow"];

/** templateURL is where the empty spreadsheet downloads from. */
const templateURL = "/api/v1/inventory/template.csv";

/** isImport tells an import, which a refused confirmation answers, from an error. */
function isImport(body: unknown): body is AssetImport {
  return typeof body === "object" && body !== null && "rows" in body;
}

/** What a row does, in words. */
const statusText: Record<Row["status"], string> = {
  new: "new",
  update: "update",
  unchanged: "unchanged",
  conflict: "conflict, not written",
};

/** The fields a row sets: each one given for a new asset, or what changes. */
function changesText(r: Row): string {
  if (r.status === "conflict") {
    return r.reason ?? "";
  }
  return r.changes
    .map((c) =>
      r.status === "new"
        ? `${c.field}: ${c.after}`
        : `${c.field}: ${c.before} → ${c.after}`,
    )
    .join("; ");
}

/**
 * Importing assets from a spreadsheet: shown in full, row by row, before
 * anything is written, then written once confirmed, every row but the
 * conflicts.
 */
export function ImportAssets() {
  const [spreadsheet, setSpreadsheet] = useState("");
  const [shown, setShown] = useState<AssetImport>();
  const [problem, setProblem] = useState("");
  const [changed, setChanged] = useState(false);
  const client = useQueryClient();
  const send = $api.useMutation("post", "/inventory/imports", {
    onSuccess: (imp) => {
      setShown(imp);
      setChanged(false);
      if (imp.written) {
        void client.invalidateQueries({
          queryKey: ["get", "/inventory/assets"],
        });
      }
    },
    onError: (error: unknown) => {
      // Refused since the inventory changed: what it does now, to review.
      if (isImport(error)) {
        setShown(error);
        setChanged(true);
        return;
      }
      setShown(undefined);
      setProblem(message(error));
    },
  });

  const read = async (file: File) => {
    setShown(undefined);
    setProblem("");
    setChanged(false);
    let text: string;
    try {
      text = new TextDecoder("utf-8", { fatal: true }).decode(
        await file.arrayBuffer(),
      );
    } catch {
      setProblem(
        "The spreadsheet is not in UTF-8; save it as CSV UTF-8 and choose it again.",
      );
      return;
    }
    setSpreadsheet(text);
    send.mutate({ body: { spreadsheet: text } });
  };

  const count = (status: Row["status"]) =>
    shown?.rows.filter((r) => r.status === status).length ?? 0;
  const writes = count("new") + count("update");

  return (
    <>
      <h1>Import assets</h1>
      <p>
        A spreadsheet in CSV, with a header row naming its columns in any order,
        as the <a href={templateURL}>empty spreadsheet</a> does. A row with an
        id updates that asset, as an <Link to="/inventory">export</Link> gives
        it; a row without one adds an asset. A column left out keeps each
        asset&apos;s field, and an empty cell clears it. Dates are written as
        2026-03-31, prices as 1299.50, and places as their path, such as
        Bucharest / Room 2 / Rack A3.
      </p>
      <p>
        Nothing is written until you confirm, and a conflicting row is never
        written: correct it in the spreadsheet, then import it again.
      </p>
      <label>
        Spreadsheet
        <input
          type="file"
          accept=".csv,text/csv"
          onChange={(e) => {
            const file = e.target.files?.[0];
            if (file) {
              void read(file);
            }
          }}
        />
      </label>
      {send.isPending && <p>Reading the spreadsheet…</p>}
      {problem && <p role="alert">{problem}</p>}
      {changed && (
        <p role="alert">
          The inventory changed since the preview, so nothing was written. This
          is what the import does now; review it and write it again.
        </p>
      )}
      {shown && (
        <section aria-label="The import">
          <p data-testid="import-counts">
            {shown.written ? "Written: " : ""}
            {count("new")} new, {count("update")} updated, {count("unchanged")}{" "}
            unchanged, {count("conflict")} in conflict.
          </p>
          {shown.rows.length === 0 && <p>The spreadsheet holds no rows.</p>}
          {shown.rows.length > 0 && (
            <table>
              <thead>
                <tr>
                  <th>Line</th>
                  <th>Asset</th>
                  <th>What it does</th>
                  <th>Fields, or why not</th>
                </tr>
              </thead>
              <tbody>
                {shown.rows.map((r) => (
                  <tr
                    key={r.line}
                    data-testid={`import-line-${String(r.line)}`}
                  >
                    <td>{r.line}</td>
                    <td>
                      {r.asset === undefined ? (
                        r.name
                      ) : (
                        <Link
                          to="/inventory/$asset"
                          params={{ asset: r.asset }}
                        >
                          {r.name || `asset ${String(r.asset)}`}
                        </Link>
                      )}
                    </td>
                    <td>{statusText[r.status]}</td>
                    <td>{changesText(r)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          {!shown.written && (
            <button
              type="button"
              disabled={writes === 0 || send.isPending}
              onClick={() => {
                send.mutate({
                  body: { spreadsheet, fingerprint: shown.fingerprint },
                });
              }}
            >
              {writes === 1 ? "Write 1 row" : `Write ${String(writes)} rows`}
            </button>
          )}
        </section>
      )}
    </>
  );
}
