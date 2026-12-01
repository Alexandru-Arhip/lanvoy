import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { useState } from "react";

import { $api, message } from "../api/client";
import {
  type Asset,
  kinds,
  states,
  warrantyText,
  whereText,
} from "../inventory";
import { AssetForm } from "./AssetForm";

/**
 * The inventory: everything the company owns, narrowed by kind, state or
 * place, with a form to add an asset.
 */
export function Inventory() {
  const [kind, setKind] = useState<Asset["kind"] | "">("");
  const [state, setState] = useState<Asset["state"] | "">("");
  const [place, setPlace] = useState(0);
  const places = $api.useQuery("get", "/inventory/places");
  const assets = $api.useQuery("get", "/inventory/assets", {
    params: {
      query: {
        ...(kind && { kind }),
        ...(state && { state }),
        ...(place && { place }),
      },
    },
  });
  const filters = new URLSearchParams({
    ...(kind && { kind }),
    ...(state && { state }),
    ...(place && { place: String(place) }),
  }).toString();
  const exportURL = `/api/v1/inventory/assets.csv${filters && `?${filters}`}`;
  const client = useQueryClient();
  const navigate = useNavigate();
  const add = $api.useMutation("post", "/inventory/assets", {
    onSuccess: (entered) => {
      void client.invalidateQueries({
        queryKey: ["get", "/inventory/assets"],
      });
      void navigate({
        to: "/inventory/$asset",
        params: { asset: entered.id },
      });
    },
  });

  return (
    <>
      <h1>Inventory</h1>
      <p>
        Everything the company owns, entered by engineers; every edit enters the
        history. Admins define the <Link to="/places">places</Link>.
      </p>
      <form
        aria-label="Filters"
        onSubmit={(e) => {
          e.preventDefault();
        }}
      >
        <label>
          Show kind
          <select
            name="filterKind"
            value={kind}
            onChange={(e) => {
              setKind(e.target.value as Asset["kind"] | "");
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
          Show state
          <select
            name="filterState"
            value={state}
            onChange={(e) => {
              setState(e.target.value as Asset["state"] | "");
            }}
          >
            <option value="">Any</option>
            {states.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </select>
        </label>
        <label>
          Show place
          <select
            name="filterPlace"
            value={String(place)}
            onChange={(e) => {
              setPlace(Number(e.target.value));
            }}
          >
            <option value="0">Any</option>
            {places.data?.map((p) => (
              <option key={p.id} value={String(p.id)}>
                {p.path}
              </option>
            ))}
          </select>
        </label>
      </form>
      <p>
        <a href={exportURL} download>
          Export these
        </a>{" "}
        as a spreadsheet, or{" "}
        <Link to="/inventory/import">import a spreadsheet</Link> of assets.
      </p>
      {assets.isError && <p role="alert">{message(assets.error)}</p>}
      {assets.data?.length === 0 && <p>No asset matches.</p>}
      {assets.data && assets.data.length > 0 && (
        <table>
          <thead>
            <tr>
              <th>Asset</th>
              <th>Tag</th>
              <th>Kind</th>
              <th>State</th>
              <th>Place</th>
              <th>Serial number</th>
              <th>Warranty</th>
              <th>Machine</th>
            </tr>
          </thead>
          <tbody>
            {assets.data.map((a) => (
              <tr key={a.id} data-testid={`asset-${String(a.id)}`}>
                <td>
                  <Link to="/inventory/$asset" params={{ asset: a.id }}>
                    {a.name}
                  </Link>
                </td>
                <td>{a.tag}</td>
                <td>{a.kind}</td>
                <td>{a.state}</td>
                <td>{whereText(a)}</td>
                <td>{a.serialNumber}</td>
                <td>{warrantyText(a)}</td>
                <td>
                  {a.machine !== undefined && (
                    <Link
                      to="/machines/$machine"
                      params={{ machine: a.machine }}
                    >
                      {a.machineName}
                    </Link>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <h2>Add an asset</h2>
      <AssetForm
        submitLabel="Add the asset"
        pending={add.isPending}
        onSubmit={(body) => {
          add.mutate({ body });
        }}
      />
      {add.isError && <p role="alert">{message(add.error)}</p>}
    </>
  );
}
