import { Link, useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message } from "../api/client";
import { when } from "../format";
import { changeRoute } from "../router";

export function Change() {
  const { change: id } = changeRoute.useParams();
  const navigate = useNavigate();
  const path = { params: { path: { change: id } } };
  const report = $api.useQuery("get", "/changes/{change}", path);
  const approve = $api.useMutation("post", "/changes/{change}/approval");
  const start = $api.useMutation("post", "/changes/{change}/start");
  const retry = $api.useMutation("post", "/changes/{change}/retry");
  const undo = $api.useMutation("post", "/changes/{change}/undo", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  const [code, setCode] = useState("");
  const [reason, setReason] = useState("");

  if (report.isError) {
    return <p role="alert">{message(report.error)}</p>;
  }
  const r = report.data;
  if (!r) {
    return <p>Loading…</p>;
  }
  const needsApproval = r.approvalReasons.length > 0;
  const waiting = r.state === "previewed" && needsApproval && !r.approval;
  const startable = r.state === "previewed" && (!needsApproval || r.approval);
  const stopped = r.state === "failed" || r.state === "interrupted";
  const done = r.steps.some((s) => s.result === "succeeded");
  const failure = [approve, start, retry, undo].find((m) => m.isError);

  const submitApproval = (event: SubmitEvent) => {
    event.preventDefault();
    approve.mutate({ ...path, body: { code, ...(reason ? { reason } : {}) } });
    setCode("");
  };

  return (
    <>
      <h1>Change {r.change}</h1>
      <p>
        Asked for by {r.requestedBy.name}. State:{" "}
        <strong data-testid="state">{r.state}</strong>
        {r.undoes > 0 && (
          <>
            {" "}
            (undoes{" "}
            <Link to="/changes/$change" params={{ change: r.undoes }}>
              change {r.undoes}
            </Link>
            )
          </>
        )}
      </p>

      {needsApproval ? (
        <section>
          <h2>Approval</h2>
          <p>An admin approves this change because:</p>
          <ul>
            {r.approvalReasons.map((why) => (
              <li key={why}>{why}</li>
            ))}
          </ul>
          {r.approval && (
            <p>
              Approved by {r.approval.approvedBy.name} on{" "}
              {when(r.approval.approvedAt)}
              {r.approval.selfApproval && (
                <strong>, a self-approval: {r.approval.reason}</strong>
              )}
            </p>
          )}
          {waiting && (
            <form onSubmit={submitApproval}>
              <label>
                Code from the authenticator app
                <input
                  name="code"
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  value={code}
                  onChange={(e) => {
                    setCode(e.target.value);
                  }}
                  required
                />
              </label>
              <label>
                Reason, needed when the change is your own
                <input
                  name="reason"
                  value={reason}
                  onChange={(e) => {
                    setReason(e.target.value);
                  }}
                />
              </label>
              <button type="submit" disabled={approve.isPending}>
                Approve
              </button>
            </form>
          )}
        </section>
      ) : (
        <p>This change needs no approval.</p>
      )}

      <h2>Steps</h2>
      <table>
        <thead>
          <tr>
            <th>#</th>
            <th>Step</th>
            <th>Effects</th>
            <th>Result</th>
          </tr>
        </thead>
        <tbody>
          {r.steps.map((s) => (
            <tr key={s.position}>
              <td>{s.position}</td>
              <td>{s.name}</td>
              <td>
                {[
                  ...s.stops.map((x) => `stops ${x}`),
                  ...s.destroys.map((x) => `destroys ${x}`),
                  s.undoable ? "can be undone" : "cannot be undone",
                  ...(s.reverts
                    ? [
                        "reverts on its own if Lanvoy cannot reach the machine on its new settings in time",
                      ]
                    : []),
                ].join("; ")}
              </td>
              <td>
                {s.result}
                {s.reason && `: ${s.reason}`}
                {s.progress && (
                  <span data-testid={`progress-${String(s.position)}`}>
                    : {s.progress}
                  </span>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>

      <p>
        {startable && (
          <button
            type="button"
            disabled={start.isPending}
            onClick={() => {
              start.mutate(path);
            }}
          >
            Start
          </button>
        )}
        {stopped && (
          <button
            type="button"
            disabled={retry.isPending}
            onClick={() => {
              retry.mutate(path);
            }}
          >
            Retry from the step that stopped
          </button>
        )}
        {(r.state === "succeeded" || stopped) && done && (
          <button
            type="button"
            disabled={undo.isPending}
            onClick={() => {
              undo.mutate(path);
            }}
          >
            Preview undoing it
          </button>
        )}
      </p>
      {failure && <p role="alert">{message(failure.error)}</p>}

      {r.runs.length > 0 && (
        <>
          <h2>Runs</h2>
          <ul>
            {r.runs.map((run) => (
              <li key={run.attempt}>
                {run.attempt === 1
                  ? "Started"
                  : `Retried (attempt ${String(run.attempt)})`}{" "}
                by {run.startedBy.name} on {when(run.startedAt)}
              </li>
            ))}
          </ul>
        </>
      )}
    </>
  );
}
