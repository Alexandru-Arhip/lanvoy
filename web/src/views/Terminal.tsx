import "@xterm/xterm/css/xterm.css";

import { useNavigate } from "@tanstack/react-router";
import { FitAddon } from "@xterm/addon-fit";
import { Terminal as Xterm } from "@xterm/xterm";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { $api, message, type Schemas } from "../api/client";
import { consoleRoute, terminalRoute } from "../router";

type Kind = "terminal" | "console";

/**
 * A terminal on a machine, signed in as one's own account through Lanvoy's
 * certificate authority. What is typed is not recorded.
 */
export function Terminal() {
  const { machine } = terminalRoute.useParams();
  const navigate = useNavigate();
  const path = { params: { path: { machine } } };
  const m = $api.useQuery("get", "/machines/{machine}", path);
  const check = $api.useQuery(
    "get",
    "/machines/{machine}/terminal/check",
    path,
  );
  const grant = $api.useMutation("post", "/machines/{machine}/terminal/grant", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  return (
    <Session
      kind="terminal"
      machine={machine}
      title={`Terminal on ${m.data?.hostName ?? "…"}`}
      check={check.data}
      ask="Ask for a terminal"
      asking={grant.isPending}
      askError={grant.isError ? message(grant.error) : ""}
      onAsk={() => {
        grant.mutate(path);
      }}
    >
      You are signed in as your own account, so the machine&apos;s logs show
      your name. Lanvoy records that the terminal was open, not what you type;
      changes it notices meanwhile are recorded as made during your session.
    </Session>
  );
}

/**
 * A machine's text console, through serial-over-LAN on its management
 * interface, where Lanvoy signs in with its own account. What is typed is
 * not recorded, and one console opens at a time.
 */
export function Console() {
  const { machine } = consoleRoute.useParams();
  const navigate = useNavigate();
  const path = { params: { path: { machine } } };
  const m = $api.useQuery("get", "/machines/{machine}", path);
  const check = $api.useQuery("get", "/machines/{machine}/console/check", path);
  const grant = $api.useMutation("post", "/machines/{machine}/console/grant", {
    onSuccess: (p) =>
      navigate({ to: "/changes/$change", params: { change: p.change } }),
  });
  return (
    <Session
      kind="console"
      machine={machine}
      title={`Console of ${m.data?.hostName ?? "…"}`}
      check={check.data}
      ask="Ask for the console"
      asking={grant.isPending}
      askError={grant.isError ? message(grant.error) : ""}
      onAsk={() => {
        grant.mutate(path);
      }}
    >
      The machine&apos;s serial console, through serial-over-LAN on its
      management interface, where Lanvoy signs in with its own account, so the
      interface&apos;s log shows Lanvoy and Lanvoy&apos;s history shows you.
      Lanvoy records that the console was open, not what you type; changes it
      notices meanwhile are recorded as made during your session. One console
      opens at a time.
    </Session>
  );
}

function Session({
  kind,
  machine,
  title,
  check,
  ask,
  asking,
  askError,
  onAsk,
  children,
}: {
  kind: Kind;
  machine: number;
  title: string;
  check: Schemas["TerminalCheck"] | undefined;
  ask: string;
  asking: boolean;
  askError: string;
  onAsk: () => void;
  children: ReactNode;
}) {
  return (
    <>
      <h1>{title}</h1>
      <p>{children}</p>
      {check?.state === "needs grant" && (
        <section>
          <p data-testid="terminal-state">{check.reason}.</p>
          <button type="button" disabled={asking} onClick={onAsk}>
            {ask}
          </button>
          {askError && <p role="alert">{askError}</p>}
        </section>
      )}
      {check?.state === "not allowed" && (
        <p data-testid="terminal-state" role="alert">
          {check.reason}.
        </p>
      )}
      {check?.state === "allowed" && <Screen kind={kind} machine={machine} />}
    </>
  );
}

function Screen({ kind, machine }: { kind: Kind; machine: number }) {
  const ref = useRef<HTMLDivElement>(null);
  const [state, setState] = useState("connecting");

  useEffect(() => {
    const element = ref.current;
    if (!element) {
      return;
    }
    const term = new Xterm({ cursorBlink: true, convertEol: false });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(element);
    fit.fit();
    const scheme = window.location.protocol === "https:" ? "wss" : "ws";
    // A console has no size; a terminal starts at the screen's.
    const size =
      kind === "terminal"
        ? `?cols=${String(term.cols)}&rows=${String(term.rows)}`
        : "";
    const socket = new WebSocket(
      `${scheme}://${window.location.host}/api/v1/machines/${String(machine)}/${kind}${size}`,
    );
    socket.binaryType = "arraybuffer";
    socket.onopen = () => {
      setState("open");
      term.focus();
    };
    socket.onmessage = (event: MessageEvent<ArrayBuffer>) => {
      term.write(new Uint8Array(event.data));
    };
    socket.onclose = (event) => {
      setState(event.reason ? `closed: ${event.reason}` : "closed");
    };
    const encoder = new TextEncoder();
    const typed = term.onData((data) => {
      if (socket.readyState === WebSocket.OPEN) {
        socket.send(encoder.encode(data));
      }
    });
    const resized = term.onResize(({ cols, rows }) => {
      if (socket.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify({ cols, rows }));
      }
    });
    const refit = () => {
      fit.fit();
    };
    window.addEventListener("resize", refit);
    return () => {
      window.removeEventListener("resize", refit);
      typed.dispose();
      resized.dispose();
      socket.close();
      term.dispose();
    };
  }, [kind, machine]);

  return (
    <>
      <p data-testid="terminal-state">
        The {kind} is {state}.
      </p>
      <div ref={ref} className="terminal" data-testid="terminal" />
    </>
  );
}
