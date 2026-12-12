import { Link } from "@tanstack/react-router";
import { NotepadText } from "lucide-react";
import type { ReactNode } from "react";

/**
 * A link to a thing, by its name in the model, such as machine:6: its page,
 * or its trace for a thing without a page of its own, such as a pod.
 */
export function ThingLink({
  thing,
  children,
}: {
  thing: string;
  children: ReactNode;
}) {
  const [kind, id] = thing.split(":");
  const n = Number(id);
  switch (kind) {
    case "machine":
      return (
        <Link to="/machines/$machine" params={{ machine: n }}>
          {children}
        </Link>
      );
    case "cluster":
      return (
        <Link to="/clusters/$cluster" params={{ cluster: n }}>
          {children}
        </Link>
      );
    case "kubernetes":
      return (
        <Link to="/kubernetes/$cluster" params={{ cluster: n }}>
          {children}
        </Link>
      );
    case "asset":
      return (
        <Link to="/inventory/$asset" params={{ asset: n }}>
          {children}
        </Link>
      );
    case "subnet":
      return <Link to="/plan">{children}</Link>;
    case "company":
      return <Link to="/notes">{children}</Link>;
  }
  return (
    <Link to="/trace" search={{ thing }}>
      {children}
    </Link>
  );
}

/** Marks a thing that has a note. */
export function NotedMark({ name }: { name: string }) {
  return (
    <span
      className="noted"
      role="img"
      aria-label={`${name} has a note`}
      title="Has a note"
    >
      <NotepadText size={13} aria-hidden="true" />
    </span>
  );
}

/** The trace and the history of a thing with a page, at the top of it. */
export function ThingLinks({ thing, name }: { thing: string; name: string }) {
  return (
    <p className="thing-links">
      <Link to="/trace" search={{ thing }} aria-label={`Trace ${name}`}>
        Trace
      </Link>
      <Link
        to="/history"
        search={{ thing }}
        aria-label={`The history of ${name}`}
      >
        History
      </Link>
      <Link
        to="/documentation/$page"
        params={{ page: thing.replace(":", "-") }}
        aria-label={`The documentation of ${name}`}
      >
        Documentation
      </Link>
    </p>
  );
}
