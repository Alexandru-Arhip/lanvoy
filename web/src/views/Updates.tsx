import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { when } from "../format";

type Window = Schemas["UpdateWindow"];
type Day = Window["days"][number];

/** The days of the week, Monday first, as the window counts them. */
const days: { day: Day; name: string }[] = [
  { day: "monday", name: "Monday" },
  { day: "tuesday", name: "Tuesday" },
  { day: "wednesday", name: "Wednesday" },
  { day: "thursday", name: "Thursday" },
  { day: "friday", name: "Friday" },
  { day: "saturday", name: "Saturday" },
  { day: "sunday", name: "Sunday" },
];

const hour = (h: number) => `${String(h).padStart(2, "0")}:00`;

/** The window in words, as "every day, from 03:00 to 05:00 UTC". */
function windowInWords(w: Window): string {
  const named =
    w.days.length === days.length
      ? "every day"
      : days
          .filter((d) => w.days.includes(d.day))
          .map((d) => d.name)
          .join(", ");
  return `${named}, from ${hour(w.startHour)} to ${hour((w.startHour + 2) % 24)} UTC`;
}

function appliedBy(u: Schemas["Update"]): string {
  if (u.startedBy) {
    return u.startedBy;
  }
  return u.outcome === "refused"
    ? "Lanvoy, checking"
    : "Lanvoy, within the window";
}

function outcome(u: Schemas["Update"]): string {
  const reason = u.reason ? `: ${u.reason}` : "";
  switch (u.outcome) {
    case "succeeded":
      return "succeeded";
    case "failed":
      return `failed and undone${reason}`;
    case "refused":
      return `refused${reason}`;
  }
}

export function Updates() {
  const navigate = useNavigate();
  const updates = $api.useQuery("get", "/updates");
  const check = $api.useMutation("post", "/updates/check", {
    onSuccess: () => void updates.refetch(),
  });
  const apply = $api.useMutation("post", "/updates/apply", {
    onSuccess: () => void updates.refetch(),
  });
  const preview = $api.useMutation("post", "/updates/window", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [confirming, setConfirming] = useState(false);
  const [edited, setEdited] = useState<Window | undefined>();

  const u = updates.data;
  const form = edited ?? u?.window;
  const toggle = (day: Day) => {
    if (form) {
      setEdited({
        ...form,
        days: form.days.includes(day)
          ? form.days.filter((d) => d !== day)
          : days
              .map((d) => d.day)
              .filter((d) => d === day || form.days.includes(d)),
      });
    }
  };
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    if (form) {
      preview.mutate({ body: form });
    }
  };

  return (
    <>
      <h1>Updates</h1>
      <p>
        Lanvoy updates itself and the system from its own signed repository.
        Fixes install themselves within the update window; feature updates wait
        for an admin. Before each update, Lanvoy backs up and takes a snapshot
        of the machine; a failed update is undone by booting back into it.
      </p>
      {u && (
        <p data-testid="versions">
          {u.installed
            ? `Lanvoy ${u.installed} is installed`
            : "Lanvoy has yet to check its repository"}
          {u.kind === "fix" &&
            u.newest &&
            `; ${u.newest} is a fix, which installs itself within the window`}
          {u.kind === "feature" &&
            u.newest &&
            `; ${u.newest} is a feature update, which waits for an admin`}
          {!u.kind && u.newest && ", the newest"}.
          {u.checkedAt && ` Last checked ${when(u.checkedAt)}.`}
        </p>
      )}
      {u?.refused && (
        <p data-testid="repository">
          The repository was refused, so nothing installs from it: {u.refused}
        </p>
      )}
      {u?.unreachable && (
        <p data-testid="repository">
          The repository cannot be reached: {u.unreachable}
        </p>
      )}
      {u?.updating && (
        <p data-testid="updating">
          An update runs. Lanvoy restarts as it installs, and this page follows
          it.
        </p>
      )}
      <p>
        <button
          type="button"
          disabled={check.isPending || u?.updating}
          onClick={() => {
            check.mutate({});
          }}
        >
          Check now
        </button>
      </p>
      {check.isError && <p role="alert">{message(check.error)}</p>}
      {u?.kind && u.newest && !u.updating && (
        <div>
          {confirming ? (
            <>
              <p>
                Apply {u.newest} now? Lanvoy backs up, takes a snapshot of the
                machine and restarts; should the update fail, the machine boots
                back into the snapshot.
              </p>
              <button
                type="button"
                onClick={() => {
                  setConfirming(false);
                  apply.mutate({ body: { version: u.newest ?? "" } });
                }}
              >
                Apply {u.newest}
              </button>{" "}
              <button
                type="button"
                onClick={() => {
                  setConfirming(false);
                }}
              >
                Cancel
              </button>
            </>
          ) : (
            <button
              type="button"
              onClick={() => {
                setConfirming(true);
              }}
            >
              Apply {u.newest} now
            </button>
          )}
        </div>
      )}
      {apply.isError && <p role="alert">{message(apply.error)}</p>}

      <h2>The update window</h2>
      {u && (
        <p data-testid="window">
          Fixes install themselves {windowInWords(u.window)}.
        </p>
      )}
      {form && (
        <form onSubmit={submit}>
          <fieldset>
            <legend>Days</legend>
            {days.map((d) => (
              <label key={d.day}>
                <input
                  type="checkbox"
                  name={d.day}
                  checked={form.days.includes(d.day)}
                  onChange={() => {
                    toggle(d.day);
                  }}
                />
                {d.name}
              </label>
            ))}
          </fieldset>
          <label>
            From, in UTC, for two hours
            <select
              name="startHour"
              value={form.startHour}
              onChange={(e) => {
                setEdited({ ...form, startHour: Number(e.target.value) });
              }}
            >
              {Array.from({ length: 24 }, (_, h) => (
                <option key={h} value={h}>
                  {hour(h)}
                </option>
              ))}
            </select>
          </label>
          <button type="submit" disabled={preview.isPending}>
            Preview the change
          </button>
        </form>
      )}
      {preview.isError && <p role="alert">{message(preview.error)}</p>}

      {u && u.updates.length > 0 && (
        <>
          <h2>Latest updates</h2>
          <table>
            <thead>
              <tr>
                <th>When</th>
                <th>From</th>
                <th>To</th>
                <th>Kind</th>
                <th>Applied by</th>
                <th>Outcome</th>
              </tr>
            </thead>
            <tbody>
              {u.updates.map((e) => (
                <tr key={e.at + e.to + e.outcome}>
                  <td>{when(e.at)}</td>
                  <td>{e.from}</td>
                  <td>{e.to}</td>
                  <td>{e.kind === "fix" ? "Fix" : "Feature update"}</td>
                  <td>{appliedBy(e)}</td>
                  <td>{outcome(e)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
    </>
  );
}
