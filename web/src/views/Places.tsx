import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";
import type { Place } from "../inventory";

/** Fetches the places again after an edit, so the page shows it at once. */
function useRefresh() {
  const client = useQueryClient();
  return {
    onSuccess: () =>
      void client.invalidateQueries({
        queryKey: ["get", "/inventory/places"],
      }),
  };
}

/**
 * The places a place is in, nearest first, by their ids: a name may hold
 * the slashes paths are written with.
 */
function ancestors(p: Place, places: Place[]): number[] {
  const byId = new Map(places.map((q) => [q.id, q]));
  const out: number[] = [];
  for (
    let at = byId.get(p.parent);
    at && out.length < places.length;
    at = byId.get(at.parent)
  ) {
    out.push(at.id);
  }
  return out;
}

/**
 * The places assets are in: sites, rooms and any other place, nested at
 * any depth, with racks last. Only admins define them.
 */
export function Places() {
  const places = $api.useQuery("get", "/inventory/places");
  const session = $api.useQuery("get", "/session");
  const admin = session.data?.role === "admin";
  return (
    <>
      <h1>Places</h1>
      <p>
        Where the <Link to="/inventory">inventory</Link>&apos;s assets are.
        Places nest at any depth, such as a site, a building and a room; a rack
        is always last, and holds assets at its units.
        {admin ? "" : " Only admins define places."}
      </p>
      {places.isError && <p role="alert">{message(places.error)}</p>}
      {places.data?.length === 0 && <p>No place is defined yet.</p>}
      <ul>
        {places.data?.map((p) => (
          <PlaceItem key={p.id} place={p} places={places.data} admin={admin} />
        ))}
      </ul>
      {admin && places.data && <AddPlace places={places.data} />}
    </>
  );
}

function PlaceItem({
  place,
  places,
  admin,
}: {
  place: Place;
  places: Place[];
  admin: boolean;
}) {
  const refresh = useRefresh();
  const remove = $api.useMutation(
    "delete",
    "/inventory/places/{place}",
    refresh,
  );
  const [editing, setEditing] = useState(false);
  return (
    <li
      data-testid={`place-${place.path}`}
      style={{
        marginLeft: `${String(ancestors(place, places).length * 1.5)}em`,
      }}
    >
      {place.name}
      {place.rack ? `, a rack of ${String(place.height)} units` : ""}{" "}
      <Link
        to="/trace"
        search={{ thing: `place:${String(place.id)}` }}
        aria-label={`The trace and note of ${place.path}`}
      >
        Trace and note
      </Link>
      {admin && (
        <>
          {" "}
          <button
            type="button"
            onClick={() => {
              setEditing(!editing);
            }}
          >
            {editing ? "Cancel" : `Edit ${place.path}`}
          </button>{" "}
          <button
            type="button"
            onClick={() => {
              remove.mutate({ params: { path: { place: place.id } } });
            }}
          >
            Remove {place.path}
          </button>
        </>
      )}
      {remove.isError && <p role="alert">{message(remove.error)}</p>}
      {editing && (
        <EditPlace
          place={place}
          places={places}
          onDone={() => {
            setEditing(false);
          }}
        />
      )}
    </li>
  );
}

interface Draft {
  parent: string;
  name: string;
  rack: boolean;
  height: string;
}

function PlaceFields({
  draft,
  places,
  self,
  onChange,
}: {
  draft: Draft;
  places: Place[];
  self?: Place;
  onChange: (d: Draft) => void;
}) {
  // A place goes in no rack, and never within itself.
  const parents = places.filter(
    (p) =>
      !p.rack &&
      (!self || (p.id !== self.id && !ancestors(p, places).includes(self.id))),
  );
  return (
    <>
      <label>
        In
        <select
          name="parent"
          value={draft.parent}
          onChange={(e) => {
            onChange({ ...draft, parent: e.target.value });
          }}
        >
          <option value="0">The top</option>
          {parents.map((p) => (
            <option key={p.id} value={String(p.id)}>
              {p.path}
            </option>
          ))}
        </select>
      </label>
      <label>
        Name
        <input
          name="placeName"
          value={draft.name}
          onChange={(e) => {
            onChange({ ...draft, name: e.target.value });
          }}
          required
        />
      </label>
      <label>
        <input
          type="checkbox"
          name="rack"
          checked={draft.rack}
          onChange={(e) => {
            onChange({ ...draft, rack: e.target.checked });
          }}
        />
        A rack
      </label>
      {draft.rack && (
        <label>
          Height in units
          <input
            name="height"
            inputMode="numeric"
            value={draft.height}
            onChange={(e) => {
              onChange({ ...draft, height: e.target.value });
            }}
          />
        </label>
      )}
    </>
  );
}

function body(d: Draft) {
  return {
    parent: Number(d.parent),
    name: d.name,
    rack: d.rack,
    height: d.rack ? Number(d.height) : 0,
  };
}

function AddPlace({ places }: { places: Place[] }) {
  const refresh = useRefresh();
  const add = $api.useMutation("post", "/inventory/places", refresh);
  const [draft, setDraft] = useState<Draft>({
    parent: "0",
    name: "",
    rack: false,
    height: "42",
  });
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    add.mutate(
      { body: body(draft) },
      {
        onSuccess: () => {
          setDraft({ ...draft, name: "" });
        },
      },
    );
  };
  return (
    <section>
      <h2>Add a place</h2>
      <form onSubmit={submit}>
        <PlaceFields draft={draft} places={places} onChange={setDraft} />
        <button type="submit" disabled={add.isPending}>
          Add the place
        </button>
      </form>
      {add.isError && <p role="alert">{message(add.error)}</p>}
    </section>
  );
}

function EditPlace({
  place,
  places,
  onDone,
}: {
  place: Place;
  places: Place[];
  onDone: () => void;
}) {
  const refresh = useRefresh();
  const edit = $api.useMutation("patch", "/inventory/places/{place}", refresh);
  const [draft, setDraft] = useState<Draft>({
    parent: String(place.parent),
    name: place.name,
    rack: place.rack,
    height: place.rack ? String(place.height) : "42",
  });
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    edit.mutate(
      { params: { path: { place: place.id } }, body: body(draft) },
      { onSuccess: onDone },
    );
  };
  return (
    <form onSubmit={submit} aria-label={`Edit ${place.path}`}>
      <PlaceFields
        draft={draft}
        places={places}
        self={place}
        onChange={setDraft}
      />
      <button type="submit" disabled={edit.isPending}>
        Save the place
      </button>
      {edit.isError && <p role="alert">{message(edit.error)}</p>}
    </form>
  );
}
