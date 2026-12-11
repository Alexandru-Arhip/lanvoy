import { useNavigate } from "@tanstack/react-router";
import { Search } from "lucide-react";
import { type KeyboardEvent, useEffect, useId, useRef, useState } from "react";

import { $api, type Schemas } from "../api/client";

type Navigate = ReturnType<typeof useNavigate>;

/** Opens a thing: its page, or its trace for one without a page. */
function openThing(navigate: Navigate, thing: string) {
  const [kind, id] = thing.split(":");
  const n = Number(id);
  switch (kind) {
    case "machine":
      return navigate({ to: "/machines/$machine", params: { machine: n } });
    case "cluster":
      return navigate({ to: "/clusters/$cluster", params: { cluster: n } });
    case "kubernetes":
      return navigate({ to: "/kubernetes/$cluster", params: { cluster: n } });
    case "asset":
      return navigate({ to: "/inventory/$asset", params: { asset: n } });
    case "subnet":
      return navigate({ to: "/plan" });
  }
  return navigate({ to: "/trace", search: { thing } });
}

/** Opens a history entry: its change, or its machine's history. */
function openEntry(navigate: Navigate, e: Schemas["Entry"]) {
  if (e.change !== undefined) {
    return navigate({ to: "/changes/$change", params: { change: e.change } });
  }
  if (e.machine !== undefined) {
    return navigate({
      to: "/history",
      search: { thing: `machine:${String(e.machine)}` },
    });
  }
  return navigate({ to: "/history" });
}

/** One result the bar offers. */
interface Option {
  key: string;
  group: string;
  name: string;
  kind: string;
  detail?: string;
  open: () => void;
}

/**
 * The command bar, as the interface concept describes it: Ctrl K, or a click
 * on its field in the top bar, opens it from any page; it finds things and
 * the history, and the arrow keys, Enter and Escape drive it. Commands come
 * with the side panel's change view.
 */
export function CommandBar() {
  const [open, setOpen] = useState(false);
  const opener = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    const onKey = (e: globalThis.KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setOpen(true);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("keydown", onKey);
    };
  }, []);

  return (
    <>
      <button
        ref={opener}
        type="button"
        className="command-field"
        aria-label="Search, or press Ctrl K"
        onClick={() => {
          setOpen(true);
        }}
      >
        <Search size={14} aria-hidden="true" />
        Search
        <kbd>Ctrl K</kbd>
      </button>
      {open && (
        <Palette
          onClose={() => {
            setOpen(false);
            opener.current?.focus();
          }}
        />
      )}
    </>
  );
}

function Palette({ onClose }: { onClose: () => void }) {
  const navigate = useNavigate();
  const [q, setQ] = useState("");
  const [active, setActive] = useState(0);
  const input = useRef<HTMLInputElement>(null);
  const list = useId();
  const words = q.trim();
  const found = $api.useQuery(
    "get",
    "/search",
    { params: { query: { q: words } } },
    { enabled: words.length >= 2 },
  );

  useEffect(() => {
    input.current?.focus();
  }, []);

  const options: Option[] = [];
  if (words.length >= 2 && found.data) {
    for (const g of found.data.groups) {
      for (const r of g.results) {
        options.push({
          key: `${g.name} ${r.thing} ${r.name}`,
          group: g.name,
          name: r.name,
          kind: r.kind,
          detail: r.detail,
          open: () => {
            onClose();
            void openThing(navigate, r.thing);
          },
        });
      }
    }
    found.data.history.forEach((e, i) => {
      options.push({
        key: `history ${String(i)}`,
        group: "History",
        name: e.summary,
        kind: `${e.kind}, ${new Date(e.at).toLocaleString()}`,
        open: () => {
          onClose();
          void openEntry(navigate, e);
        },
      });
    });
  }
  const current = Math.min(active, Math.max(options.length - 1, 0));

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    switch (e.key) {
      case "Escape":
        e.preventDefault();
        onClose();
        return;
      case "ArrowDown":
        e.preventDefault();
        setActive(Math.min(current + 1, options.length - 1));
        return;
      case "ArrowUp":
        e.preventDefault();
        setActive(Math.max(current - 1, 0));
        return;
      case "Enter":
        e.preventDefault();
        options[current]?.open();
        return;
      case "Tab":
        // The field is the bar's one stop.
        e.preventDefault();
    }
  };

  // Each kind of result is a group named for it, so an option's name is its
  // own text alone.
  const groups: { name: string; options: { o: Option; i: number }[] }[] = [];
  options.forEach((o, i) => {
    const last = groups.at(-1);
    if (last?.name === o.group) {
      last.options.push({ o, i });
    } else {
      groups.push({ name: o.group, options: [{ o, i }] });
    }
  });
  return (
    <>
      <div className="scrim" aria-hidden="true" onClick={onClose} />
      <div
        className="palette"
        role="dialog"
        aria-modal="true"
        aria-label="Search"
        onKeyDown={onKeyDown}
      >
        <input
          ref={input}
          type="search"
          role="combobox"
          aria-label="Search the model and the history"
          aria-expanded={options.length > 0}
          aria-controls={list}
          aria-activedescendant={
            options.length > 0 ? `${list}-${String(current)}` : undefined
          }
          placeholder="A name, an address, a serial number…"
          value={q}
          onChange={(e) => {
            setQ(e.target.value);
            setActive(0);
          }}
        />
        <div id={list} role="listbox" aria-label="Results" className="results">
          {groups.map((g) => (
            <div key={g.name} role="group" aria-label={g.name}>
              <div className="group" aria-hidden="true">
                {g.name}
              </div>
              {g.options.map(({ o, i }) => (
                <div
                  key={o.key}
                  id={`${list}-${String(i)}`}
                  role="option"
                  aria-selected={i === current}
                  className={i === current ? "option here" : "option"}
                  onMouseEnter={() => {
                    setActive(i);
                  }}
                  onClick={o.open}
                >
                  <span className="name">{o.name}</span>
                  <span className="kind">
                    {o.kind}
                    {o.detail && o.detail !== o.name ? `, ${o.detail}` : ""}
                  </span>
                </div>
              ))}
            </div>
          ))}
        </div>
        {words.length >= 2 && found.data && options.length === 0 && (
          <p>Nothing matches.</p>
        )}
        <p className="keys">
          <kbd>↑</kbd> <kbd>↓</kbd> move · <kbd>Enter</kbd> open ·{" "}
          <kbd>Esc</kbd> close
        </p>
      </div>
    </>
  );
}
