import { $api, message } from "../api/client";
import { traceRoute } from "../router";
import { dotLevel } from "../things";
import { NoteBox } from "./NoteBox";
import { NotedMark, ThingLink } from "./things";
import { Dot } from "./Tree";

/**
 * A thing's trace, as the interface concept lays it out: a chain from what
 * runs on it at the top, through the thing, down to its hardware, its
 * storage and its network. Each box opens its thing; amber or red lower down
 * shows what could explain trouble above.
 */
export function Trace() {
  const { thing } = traceRoute.useSearch();
  const trace = $api.useQuery(
    "get",
    "/trace",
    { params: { query: { thing: thing ?? "" } } },
    { enabled: thing !== undefined },
  );
  if (thing === undefined) {
    return <p>Choose something to trace, from its page or the layers.</p>;
  }
  if (trace.isError) {
    return <p role="alert">{message(trace.error)}</p>;
  }
  if (!trace.data) {
    return <p>Loading…</p>;
  }
  const t = trace.data;
  return (
    <>
      <h1>The trace of {t.thing.name}</h1>
      <p>
        What runs on it, above; what it runs on, below, down to its hardware,
        storage and network. What shows amber or red lower down could explain
        trouble above it.
      </p>
      <ol className="trace" aria-label={`The trace of ${t.thing.name}`}>
        {t.tiers.map((tier) => (
          <li
            key={tier.name}
            className={tier.this ? "tier this" : "tier"}
            aria-label={tier.name}
          >
            <span className="tier-name">{tier.name}</span>
            <ul>
              {tier.boxes.map((b) => (
                <li
                  key={`${b.thing ?? ""} ${b.name} ${b.kind}`}
                  className={`box ${dotLevel(b.level)}`}
                >
                  <span className="box-name">
                    <Dot level={dotLevel(b.level)} state={b.level} />{" "}
                    {b.thing && !tier.this ? (
                      <ThingLink thing={b.thing}>{b.name}</ThingLink>
                    ) : (
                      b.name
                    )}
                    {b.noted && <NotedMark name={b.name} />}
                  </span>
                  <span className="box-kind">{b.kind}</span>
                  {b.state && <span className="box-state">{b.state}</span>}
                  {b.details.length > 0 && (
                    <span className="box-details">{b.details.join(" · ")}</span>
                  )}
                </li>
              ))}
            </ul>
          </li>
        ))}
      </ol>
      <NoteBox thing={thing} />
    </>
  );
}
