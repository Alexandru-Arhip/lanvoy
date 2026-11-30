import { type SubmitEvent, useState } from "react";

import { $api } from "../api/client";
import { type Asset, type AssetFields, kinds, states } from "../inventory";

/** What the form holds: every field as typed, numbers too. */
interface Draft {
  tag: string;
  name: string;
  kind: AssetFields["kind"];
  maker: string;
  model: string;
  serialNumber: string;
  state: NonNullable<AssetFields["state"]>;
  place: string;
  rackUnit: string;
  rackUnits: string;
  owner: string;
  supplier: string;
  purchasedOn: string;
  price: string;
  currency: string;
  orderReference: string;
  warrantyEnds: string;
  warrantyProvider: string;
  notes: string;
}

const empty: Draft = {
  tag: "",
  name: "",
  kind: "server",
  maker: "",
  model: "",
  serialNumber: "",
  state: "in use",
  place: "0",
  rackUnit: "",
  rackUnits: "",
  owner: "",
  supplier: "",
  purchasedOn: "",
  price: "",
  currency: "",
  orderReference: "",
  warrantyEnds: "",
  warrantyProvider: "",
  notes: "",
};

function draftOf(a: Asset): Draft {
  return {
    ...a,
    place: String(a.place),
    rackUnit: a.rackUnit ? String(a.rackUnit) : "",
    rackUnits: a.rackUnits ? String(a.rackUnits) : "",
  };
}

function fieldsOf(d: Draft, rack: boolean): AssetFields {
  return {
    tag: d.tag,
    name: d.name,
    kind: d.kind,
    maker: d.maker,
    model: d.model,
    serialNumber: d.serialNumber,
    state: d.state,
    place: Number(d.place),
    rackUnit: rack ? Number(d.rackUnit) : 0,
    rackUnits: rack ? Number(d.rackUnits) : 0,
    owner: d.owner,
    supplier: d.supplier,
    purchasedOn: d.purchasedOn,
    price: d.price,
    currency: d.currency,
    orderReference: d.orderReference,
    warrantyEnds: d.warrantyEnds,
    warrantyProvider: d.warrantyProvider,
    notes: d.notes,
  };
}

type TextField = Exclude<keyof Draft, "kind" | "state" | "place">;

/**
 * An asset's fields, for adding one or editing it: a name and a kind are
 * all it needs.
 */
export function AssetForm({
  asset,
  submitLabel,
  pending,
  onSubmit,
}: {
  asset?: Asset;
  submitLabel: string;
  pending: boolean;
  onSubmit: (fields: AssetFields) => void;
}) {
  const places = $api.useQuery("get", "/inventory/places");
  const [draft, setDraft] = useState<Draft>(asset ? draftOf(asset) : empty);
  const place = places.data?.find((p) => String(p.id) === draft.place);
  const rack = place?.rack ?? false;
  const set = (field: keyof Draft, value: string) => {
    setDraft((d) => ({ ...d, [field]: value }));
  };
  const text = (field: TextField, label: string, extra?: object) => (
    <label>
      {label}
      <input
        name={field}
        value={draft[field]}
        onChange={(e) => {
          set(field, e.target.value);
        }}
        {...extra}
      />
    </label>
  );
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    onSubmit(fieldsOf(draft, rack));
  };
  return (
    <form onSubmit={submit}>
      <fieldset>
        <legend>Identity</legend>
        {text("name", "Name", { required: true })}
        <label>
          Kind
          <select
            name="kind"
            value={draft.kind}
            onChange={(e) => {
              set("kind", e.target.value);
            }}
          >
            {kinds.map((k) => (
              <option key={k} value={k}>
                {k}
              </option>
            ))}
          </select>
        </label>
        {text("tag", "Asset tag")}
        {text("maker", "Maker")}
        {text("model", "Model")}
        {text("serialNumber", "Serial number")}
      </fieldset>
      <fieldset>
        <legend>State and location</legend>
        <label>
          State
          <select
            name="state"
            value={draft.state}
            onChange={(e) => {
              set("state", e.target.value);
            }}
          >
            {states.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </select>
        </label>
        <label>
          Place
          <select
            name="place"
            value={draft.place}
            onChange={(e) => {
              set("place", e.target.value);
            }}
          >
            <option value="0">None entered</option>
            {places.data?.map((p) => (
              <option key={p.id} value={String(p.id)}>
                {p.path}
              </option>
            ))}
          </select>
        </label>
        {rack && (
          <>
            {text("rackUnit", "Lowest rack unit", { inputMode: "numeric" })}
            {text("rackUnits", "Rack units taken", { inputMode: "numeric" })}
          </>
        )}
        {text("owner", "Owner")}
      </fieldset>
      <fieldset>
        <legend>Purchase</legend>
        {text("supplier", "Supplier")}
        {text("purchasedOn", "Purchase date", { type: "date" })}
        {text("price", "Price", { inputMode: "decimal" })}
        {text("currency", "Currency", { placeholder: "EUR", maxLength: 3 })}
        {text("orderReference", "Order reference")}
      </fieldset>
      <fieldset>
        <legend>Warranty</legend>
        {text("warrantyEnds", "Warranty end", { type: "date" })}
        {text("warrantyProvider", "Warranty provider")}
      </fieldset>
      <label>
        Notes
        <textarea
          name="notes"
          value={draft.notes}
          onChange={(e) => {
            set("notes", e.target.value);
          }}
        />
      </label>
      <button type="submit" disabled={pending}>
        {submitLabel}
      </button>
    </form>
  );
}
