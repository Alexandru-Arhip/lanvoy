import { Link, useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { when } from "../format";

type Cluster = Schemas["Cluster"];
type Job = Schemas["BackupJob"];
type Weekday = Schemas["Weekday"];
type Covers = Job["covers"];

const weekdays: { day: Weekday; label: string }[] = [
  { day: "mon", label: "Monday" },
  { day: "tue", label: "Tuesday" },
  { day: "wed", label: "Wednesday" },
  { day: "thu", label: "Thursday" },
  { day: "fri", label: "Friday" },
  { day: "sat", label: "Saturday" },
  { day: "sun", label: "Sunday" },
];

/** A size in decimal units, as backups are given: "3.2 GB". */
function size(bytes: number): string {
  if (bytes >= 1e9) {
    return `${(bytes / 1e9).toFixed(1)} GB`;
  }
  return `${String(Math.round(bytes / 1e6))} MB`;
}

/** What a datastore keeps of each guest. */
function keepText(r: Schemas["BackupRetention"]): string {
  const parts = [
    r.keepDaily > 0 ? `${String(r.keepDaily)} daily` : "",
    r.keepWeekly > 0 ? `${String(r.keepWeekly)} weekly` : "",
    r.keepMonthly > 0 ? `${String(r.keepMonthly)} monthly` : "",
  ].filter((p) => p !== "");
  return `${parts.join(", ")} backups of each guest`;
}

/** Where to go once a change is previewed. */
function useToChange() {
  const navigate = useNavigate();
  return (p: { change: number }) =>
    navigate({ to: "/changes/$change", params: { change: p.change } });
}

/** A job set up, or changed when job is given: its name, backup server, days, time and the guests it covers. */
function JobForm({
  cluster,
  backups,
  job,
  onDone,
}: {
  cluster: Cluster;
  backups: Schemas["ClusterBackups"];
  job?: Job;
  onDone?: () => void;
}) {
  const toChange = useToChange();
  const machines = $api.useQuery("get", "/machines");
  const setUp = $api.useMutation("post", "/clusters/{cluster}/backups/jobs", {
    onSuccess: toChange,
  });
  const change = $api.useMutation(
    "post",
    "/clusters/{cluster}/backups/jobs/{job}",
    { onSuccess: toChange },
  );
  const guests = (machines.data ?? []).filter(
    (m) => m.cluster?.id === cluster.id && m.cluster.guest,
  );
  const [name, setName] = useState(job?.name ?? "");
  const [server, setServer] = useState(
    job?.server ?? backups.retention[0]?.server ?? 0,
  );
  const [days, setDays] = useState<Weekday[]>(
    job?.days ?? weekdays.map((w) => w.day),
  );
  const [at, setAt] = useState(job?.at ?? "01:00");
  const [covers, setCovers] = useState<Covers>(job?.covers ?? "all");
  const members = cluster.status?.members ?? [];
  const [member, setMember] = useState(job?.member ?? members[0]?.name ?? "");
  const [chosen, setChosen] = useState<number[]>(
    guests
      .filter((m) => job?.guests.includes(m.cluster?.guest?.id ?? -1))
      .map((m) => m.id),
  );
  const pending = setUp.isPending || change.isPending;
  const submit = (event: SubmitEvent) => {
    event.preventDefault();
    const body = {
      name,
      server,
      days,
      at,
      covers,
      ...(covers === "member" ? { member } : {}),
      ...(covers === "guests" ? { guests: chosen } : {}),
    };
    if (job) {
      change.mutate({
        params: { path: { cluster: cluster.id, job: job.id } },
        body,
      });
    } else {
      setUp.mutate({ params: { path: { cluster: cluster.id } }, body });
    }
  };
  const label = job ? `Preview changing ${job.name}` : "Preview setting up";
  return (
    <form
      onSubmit={submit}
      data-testid={job ? `change-job-${job.name}` : "set-up-job"}
    >
      <label>
        Name{" "}
        <input
          value={name}
          onChange={(e) => {
            setName(e.target.value);
          }}
          required
        />
      </label>{" "}
      {backups.retention.length > 1 && (
        <label>
          Backup server{" "}
          <select
            value={server}
            onChange={(e) => {
              setServer(Number(e.target.value));
            }}
          >
            {backups.retention.map((r) => (
              <option key={r.server} value={r.server}>
                {r.serverName}
              </option>
            ))}
          </select>
        </label>
      )}
      <fieldset>
        <legend>Days</legend>
        {weekdays.map((w) => (
          <label key={w.day}>
            <input
              type="checkbox"
              checked={days.includes(w.day)}
              onChange={(e) => {
                setDays(
                  e.target.checked
                    ? [...days, w.day]
                    : days.filter((d) => d !== w.day),
                );
              }}
            />{" "}
            {w.label}
          </label>
        ))}
      </fieldset>
      <label>
        Time, in the members&apos; time zone{" "}
        <input
          type="time"
          value={at}
          onChange={(e) => {
            setAt(e.target.value);
          }}
          required
        />
      </label>{" "}
      <label>
        Guests{" "}
        <select
          value={covers}
          onChange={(e) => {
            setCovers(e.target.value as Covers);
          }}
        >
          <option value="all">every guest of {cluster.name}</option>
          <option value="member">every guest on a member</option>
          <option value="guests">the guests chosen</option>
        </select>
      </label>{" "}
      {covers === "member" && (
        <label>
          Member{" "}
          <select
            value={member}
            onChange={(e) => {
              setMember(e.target.value);
            }}
          >
            {members.map((m) => (
              <option key={m.name} value={m.name}>
                {m.name}
              </option>
            ))}
          </select>
        </label>
      )}
      {covers === "guests" && (
        <fieldset>
          <legend>Guests chosen</legend>
          {guests.map((m) => (
            <label key={m.id}>
              <input
                type="checkbox"
                checked={chosen.includes(m.id)}
                onChange={(e) => {
                  setChosen(
                    e.target.checked
                      ? [...chosen, m.id]
                      : chosen.filter((c) => c !== m.id),
                  );
                }}
              />{" "}
              {m.cluster?.guest?.name ?? m.hostName}
            </label>
          ))}
        </fieldset>
      )}
      <button type="submit" disabled={pending || days.length === 0}>
        {label}
      </button>
      {onDone && (
        <button type="button" onClick={onDone}>
          Cancel
        </button>
      )}
      {setUp.isError && <p role="alert">{message(setUp.error)}</p>}
      {change.isError && <p role="alert">{message(change.error)}</p>}
    </form>
  );
}

/** What an attached backup server keeps of each guest, and the form that changes it. */
function Retention({
  cluster,
  r,
}: {
  cluster: Cluster;
  r: Schemas["BackupRetention"];
}) {
  const toChange = useToChange();
  const set = $api.useMutation(
    "post",
    "/clusters/{cluster}/backups/retention",
    {
      onSuccess: toChange,
    },
  );
  const [daily, setDaily] = useState(r.keepDaily);
  const [weekly, setWeekly] = useState(r.keepWeekly);
  const [monthly, setMonthly] = useState(r.keepMonthly);
  const field = (
    label: string,
    value: number,
    onChange: (n: number) => void,
  ) => (
    <label>
      {label}{" "}
      <input
        type="number"
        min={0}
        value={value}
        onChange={(e) => {
          onChange(Number(e.target.value));
        }}
      />
    </label>
  );
  return (
    <form
      data-testid={`retention-${r.serverName}`}
      onSubmit={(event: SubmitEvent) => {
        event.preventDefault();
        set.mutate({
          params: { path: { cluster: cluster.id } },
          body: {
            server: r.server,
            keepDaily: daily,
            keepWeekly: weekly,
            keepMonthly: monthly,
          },
        });
      }}
    >
      <p>
        <Link to="/machines/$machine" params={{ machine: r.server }}>
          {r.serverName}
        </Link>{" "}
        keeps the cluster&apos;s backups in the datastore {r.datastore}, as the
        storage {r.storage}: {keepText(r)}.
      </p>
      {field("Daily", daily, setDaily)} {field("Weekly", weekly, setWeekly)}{" "}
      {field("Monthly", monthly, setMonthly)}{" "}
      <button type="submit" disabled={set.isPending}>
        Preview changing the retention
      </button>
      {set.isError && <p role="alert">{message(set.error)}</p>}
    </form>
  );
}

/** A cluster's backup jobs, each backed up at once, changed or deleted. */
function Jobs({
  cluster,
  backups,
}: {
  cluster: Cluster;
  backups: Schemas["ClusterBackups"];
}) {
  const toChange = useToChange();
  const run = $api.useMutation(
    "post",
    "/clusters/{cluster}/backups/jobs/{job}/run",
    { onSuccess: toChange },
  );
  const remove = $api.useMutation(
    "post",
    "/clusters/{cluster}/backups/jobs/{job}/delete",
    { onSuccess: toChange },
  );
  const [editing, setEditing] = useState<number | undefined>();
  const operable = cluster.reachable && cluster.status?.majority;
  return (
    <>
      <h3>Jobs</h3>
      {backups.jobs.length === 0 ? (
        <p>None.</p>
      ) : (
        <table data-testid="backup-jobs">
          <thead>
            <tr>
              <th>Job</th>
              <th>When</th>
              <th>Guests</th>
              <th>To</th>
              <th>Next run</th>
              <th>Actions</th>
            </tr>
          </thead>
          <tbody>
            {backups.jobs.map((j) => (
              <tr key={j.id} data-testid={`backup-job-${j.name}`}>
                <td>
                  {j.name}
                  {j.missedAt && (
                    <span role="status">
                      {" "}
                      did not run at {when(j.missedAt)}: {j.missedWhy}
                    </span>
                  )}
                </td>
                <td>{j.schedule}</td>
                <td>
                  {j.coverText}
                  {j.covers !== "guests" &&
                    `: ${j.covered.length === 0 ? "none now" : j.covered.join(", ")}`}
                </td>
                <td>
                  {j.storage}, on {j.serverName}
                </td>
                <td>{when(j.nextRun)}</td>
                <td>
                  {operable && (
                    <>
                      <button
                        type="button"
                        aria-label={`Preview backing up ${j.name} now`}
                        disabled={run.isPending}
                        onClick={() => {
                          run.mutate({
                            params: {
                              path: { cluster: cluster.id, job: j.id },
                            },
                          });
                        }}
                      >
                        Back up now
                      </button>{" "}
                      <button
                        type="button"
                        aria-label={`Change ${j.name}`}
                        onClick={() => {
                          setEditing(j.id);
                        }}
                      >
                        Change
                      </button>{" "}
                      <button
                        type="button"
                        aria-label={`Preview deleting ${j.name}`}
                        disabled={remove.isPending}
                        onClick={() => {
                          remove.mutate({
                            params: {
                              path: { cluster: cluster.id, job: j.id },
                            },
                          });
                        }}
                      >
                        Delete
                      </button>
                    </>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {run.isError && <p role="alert">{message(run.error)}</p>}
      {remove.isError && <p role="alert">{message(remove.error)}</p>}
      {operable &&
        backups.jobs
          .filter((j) => j.id === editing)
          .map((j) => (
            <JobForm
              key={j.id}
              cluster={cluster}
              backups={backups}
              job={j}
              onDone={() => {
                setEditing(undefined);
              }}
            />
          ))}
      {operable && editing === undefined && (
        <>
          <h3>Set up a backup job</h3>
          <JobForm cluster={cluster} backups={backups} />
        </>
      )}
    </>
  );
}

/** A run's result for each guest. */
function runText(r: Schemas["BackupRun"]): string {
  if (!r.endedAt) {
    return "running";
  }
  const guests = r.guests.map((g) =>
    g.ok ? `${g.name} backed up` : `${g.name} failed: ${g.reason ?? ""}`,
  );
  if (r.error) {
    guests.push(r.error);
  }
  return guests.join("; ") || r.status;
}

/** A guest's backups, each restored over the guest while it exists, or as a new guest when Lanvoy built it. */
export function GuestBackups({
  cluster,
  machine,
  exists,
}: {
  cluster: number;
  machine: number;
  exists: boolean;
}) {
  const toChange = useToChange();
  const list = $api.useQuery(
    "get",
    "/clusters/{cluster}/backups/guests/{machine}",
    { params: { path: { cluster, machine } } },
  );
  const restore = $api.useMutation(
    "post",
    "/clusters/{cluster}/backups/guests/{machine}/restore",
    { onSuccess: toChange },
  );
  const plan = $api.useQuery("get", "/plan");
  const [asNew, setAsNew] = useState<string | undefined>();
  const [name, setName] = useState("");
  const [subnet, setSubnet] = useState(0);
  if (list.isError) {
    return <p role="alert">{message(list.error)}</p>;
  }
  const backups = list.data ?? [];
  if (backups.length === 0) {
    return <p>No backups.</p>;
  }
  const subnets = plan.data?.subnets ?? [];
  const chosenSubnet = subnet !== 0 ? subnet : (subnets[0]?.id ?? 0);
  const key = (b: Schemas["GuestBackup"]) => `${String(b.server)}/${b.takenAt}`;
  return (
    <>
      <table data-testid={`guest-backups-${String(machine)}`}>
        <thead>
          <tr>
            <th>Taken</th>
            <th>On</th>
            <th>Job</th>
            <th>Size</th>
            <th>Encrypted</th>
            <th>Verified</th>
            <th>Restore</th>
          </tr>
        </thead>
        <tbody>
          {backups.map((b) => (
            <tr key={key(b)}>
              <td>{when(b.takenAt)}</td>
              <td>
                {b.storage}, on {b.serverName}
              </td>
              <td>{b.jobName ?? "none of Lanvoy's"}</td>
              <td>{size(b.size)}</td>
              <td>{b.encrypted ? "yes" : "no"}</td>
              <td>
                {b.verified === ""
                  ? "not yet"
                  : `${b.verified === "ok" ? "ok" : "failed"}, ${when(b.verifiedAt)}`}
              </td>
              <td>
                {exists && (
                  <button
                    type="button"
                    aria-label={`Preview restoring ${b.guestName} over itself from ${when(b.takenAt)}`}
                    disabled={restore.isPending}
                    onClick={() => {
                      restore.mutate({
                        params: { path: { cluster, machine } },
                        body: { server: b.server, takenAt: b.takenAt },
                      });
                    }}
                  >
                    Over itself
                  </button>
                )}{" "}
                {b.built && (
                  <button
                    type="button"
                    aria-label={`Restore ${b.guestName} as a new guest from ${when(b.takenAt)}`}
                    onClick={() => {
                      setAsNew(key(b));
                    }}
                  >
                    As a new guest
                  </button>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {backups
        .filter((b) => key(b) === asNew)
        .map((b) => (
          <form
            key={key(b)}
            data-testid="restore-as-new"
            onSubmit={(event: SubmitEvent) => {
              event.preventDefault();
              restore.mutate({
                params: { path: { cluster, machine } },
                body: {
                  server: b.server,
                  takenAt: b.takenAt,
                  asNew: true,
                  name,
                  subnet: chosenSubnet,
                },
              });
            }}
          >
            <label>
              New guest&apos;s name{" "}
              <input
                value={name}
                onChange={(e) => {
                  setName(e.target.value);
                }}
                required
              />
            </label>{" "}
            <label>
              Subnet of its address{" "}
              <select
                value={chosenSubnet}
                onChange={(e) => {
                  setSubnet(Number(e.target.value));
                }}
              >
                {subnets.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.network}
                    {s.purpose ? `, ${s.purpose}` : ""}
                  </option>
                ))}
              </select>
            </label>{" "}
            <button type="submit" disabled={restore.isPending}>
              Preview restoring {b.guestName} as a new guest
            </button>
          </form>
        ))}
      {restore.isError && <p role="alert">{message(restore.error)}</p>}
    </>
  );
}

/** A cluster's backups: what each attached backup server keeps, its jobs, their latest runs, the guests in no job, the jobs made outside Lanvoy and the guests with backups. */
export function ClusterBackups({ cluster }: { cluster: Cluster }) {
  const backups = $api.useQuery("get", "/clusters/{cluster}/backups", {
    params: { path: { cluster: cluster.id } },
  });
  const [open, setOpen] = useState<number | undefined>();
  if (backups.isError) {
    return (
      <section data-testid="cluster-backups">
        <h2>Backups</h2>
        <p role="alert">{message(backups.error)}</p>
      </section>
    );
  }
  const b = backups.data;
  if (!b) {
    return null;
  }
  if (b.retention.length === 0 && b.jobs.length === 0) {
    return (
      <section data-testid="cluster-backups">
        <h2>Backups</h2>
        <p>
          No backup server is attached to {cluster.name}. Attach one from its
          machine&apos;s page.
        </p>
      </section>
    );
  }
  return (
    <section data-testid="cluster-backups">
      <h2>Backups</h2>
      {b.retention.map((r) => (
        <Retention key={r.server} cluster={cluster} r={r} />
      ))}
      <Jobs cluster={cluster} backups={b} />
      <h3>Latest runs</h3>
      {b.runs.length === 0 ? (
        <p>None yet.</p>
      ) : (
        <table data-testid="backup-runs">
          <thead>
            <tr>
              <th>Started</th>
              <th>Job</th>
              <th>Member</th>
              <th>By</th>
              <th>Result</th>
            </tr>
          </thead>
          <tbody>
            {b.runs.map((r) => (
              <tr key={r.id}>
                <td>{when(r.startedAt)}</td>
                <td>{r.jobName}</td>
                <td>{r.member}</td>
                <td>{r.byLanvoy ? "Lanvoy, at once" : "its schedule"}</td>
                <td>{runText(r)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <h3>Guests in no job</h3>
      {b.unprotected.length === 0 ? (
        <p>None: a job of Lanvoy&apos;s backs up every guest.</p>
      ) : (
        <ul data-testid="unprotected-guests">
          {b.unprotected.map((u) => (
            <li key={u.machine}>
              <Link to="/machines/$machine" params={{ machine: u.machine }}>
                {u.name}
              </Link>
              {u.outsideJobs.length > 0 &&
                `, backed up only by ${u.outsideJobs.join(", ")}, made outside Lanvoy`}
            </li>
          ))}
        </ul>
      )}
      {b.outsideJobs.length > 0 && (
        <>
          <h3>Jobs made outside Lanvoy</h3>
          <table data-testid="outside-jobs">
            <thead>
              <tr>
                <th>Job</th>
                <th>When</th>
                <th>Guests</th>
                <th>To</th>
                <th>On</th>
              </tr>
            </thead>
            <tbody>
              {b.outsideJobs.map((j) => (
                <tr key={j.id}>
                  <td>{j.id}</td>
                  <td>{j.schedule}</td>
                  <td>{j.covers}</td>
                  <td>{j.storage}</td>
                  <td>{j.enabled ? "yes" : "no"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
      <h3>Guests with backups</h3>
      {b.guests.length === 0 ? (
        <p>None yet.</p>
      ) : (
        <table data-testid="backed-up-guests">
          <thead>
            <tr>
              <th>Guest</th>
              <th>Backups</th>
              <th>Latest</th>
              <th>Failed verification</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {b.guests.map((g) => (
              <tr key={g.machine} data-testid={`backed-up-${g.name}`}>
                <td>
                  {g.exists ? (
                    <Link
                      to="/machines/$machine"
                      params={{ machine: g.machine }}
                    >
                      {g.name}
                    </Link>
                  ) : (
                    `${g.name}, deleted`
                  )}
                </td>
                <td>{g.count}</td>
                <td>{when(g.latest)}</td>
                <td>{g.failedVerification}</td>
                <td>
                  <button
                    type="button"
                    aria-label={`Show the backups of ${g.name}`}
                    onClick={() => {
                      setOpen(open === g.machine ? undefined : g.machine);
                    }}
                  >
                    {open === g.machine ? "Hide" : "Show"}
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {b.guests
        .filter((g) => g.machine === open)
        .map((g) => (
          <GuestBackups
            key={g.machine}
            cluster={cluster.id}
            machine={g.machine}
            exists={g.exists}
          />
        ))}
    </section>
  );
}
