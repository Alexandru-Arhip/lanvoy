import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { useState } from "react";

import { $api, message } from "../api/client";
import { when } from "../format";
import { assetRoute } from "../router";
import { warrantyText, whereText } from "../inventory";
import { AssetForm } from "./AssetForm";
import { HardwareParts } from "./HardwareParts";
import { NoteBox } from "./NoteBox";
import { ThingLinks } from "./things";

/**
 * An asset's page: what it holds, edited in place, the machine it records
 * with its hardware, and its edits. An asset no longer owned is retired; one
 * entered by mistake is deleted, unless it records a machine.
 */
export function Asset() {
  const { asset: id } = assetRoute.useParams();
  const page = $api.useQuery("get", "/inventory/assets/{asset}", {
    params: { path: { asset: id } },
  });
  const client = useQueryClient();
  const navigate = useNavigate();
  const refresh = () =>
    void client.invalidateQueries({
      predicate: (q) => String(q.queryKey[1]).startsWith("/inventory/assets"),
    });
  const edit = $api.useMutation("put", "/inventory/assets/{asset}", {
    onSuccess: refresh,
  });
  const remove = $api.useMutation("delete", "/inventory/assets/{asset}", {
    onSuccess: () => {
      refresh();
      void navigate({ to: "/inventory" });
    },
  });
  const [deleting, setDeleting] = useState(false);

  if (page.isError) {
    return <p role="alert">{message(page.error)}</p>;
  }
  if (!page.data) {
    return null;
  }
  const a = page.data.asset;
  return (
    <>
      <p>
        <Link to="/inventory">Inventory</Link>
      </p>
      <h1>{a.name}</h1>
      <ThingLinks thing={`asset:${String(a.id)}`} name={a.name} />
      <NoteBox thing={`asset:${String(a.id)}`} />
      <p data-testid="asset-summary">
        {[
          a.kind,
          a.state,
          whereText(a),
          a.warrantyEnds && `warranty ${warrantyText(a)}`,
        ]
          .filter(Boolean)
          .join("; ")}
      </p>
      {a.machine !== undefined && (
        <>
          <h2>Machine</h2>
          <p>
            It records the physical machine{" "}
            <Link to="/machines/$machine" params={{ machine: a.machine }}>
              {a.machineName}
            </Link>
            , whose hardware Lanvoy reads.
          </p>
          {page.data.hardware ? (
            <table data-testid="asset-hardware">
              <tbody>
                <HardwareParts hw={page.data.hardware} />
              </tbody>
            </table>
          ) : (
            <p>Its hardware is not read yet.</p>
          )}
        </>
      )}
      <AssetForm
        key={JSON.stringify(a)}
        asset={a}
        submitLabel="Save the asset"
        pending={edit.isPending}
        onSubmit={(body) => {
          edit.mutate({ params: { path: { asset: id } }, body });
        }}
      />
      {edit.isError && <p role="alert">{message(edit.error)}</p>}
      {edit.isSuccess && <p role="status">Saved.</p>}

      <h2>Edits</h2>
      <ul>
        {page.data.edits.map((e, i) => (
          <li key={i}>
            {when(e.at)}, {e.who}: {e.part}: {e.before} → {e.after}
          </li>
        ))}
      </ul>

      <h2>Delete</h2>
      {a.machine !== undefined ? (
        <p>
          Every physical machine keeps its asset, so this one is never deleted.
          Retired once the machine is wiped, it lets the machine go.
        </p>
      ) : (
        <p>
          Delete only an asset entered by mistake; one no longer owned is
          retired instead. The history keeps that it existed.
        </p>
      )}
      {a.machine !== undefined ? null : deleting ? (
        <button
          type="button"
          disabled={remove.isPending}
          onClick={() => {
            remove.mutate({ params: { path: { asset: id } } });
          }}
        >
          Delete {a.name} for good
        </button>
      ) : (
        <button
          type="button"
          onClick={() => {
            setDeleting(true);
          }}
        >
          Delete this asset
        </button>
      )}
      {remove.isError && <p role="alert">{message(remove.error)}</p>}
    </>
  );
}
