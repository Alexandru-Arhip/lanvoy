import "@xterm/xterm/css/xterm.css";

import { useNavigate } from "@tanstack/react-router";
import { FitAddon } from "@xterm/addon-fit";
import { Terminal as Xterm } from "@xterm/xterm";
import { useEffect, useRef, useState } from "react";

import { $api, message } from "../api/client";
import { terminalRoute } from "../router";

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
  const allowed = check.data?.state === "allowed";

  return (
    <>
      <h1>Terminal on {m.data?.hostName ?? "…"}</h1>
      <p>
        You are signed in as your own account, so the machine&apos;s logs show
        your name. Lanvoy records that the terminal was open, not what you type;
        changes it notices meanwhile are recorded as made during your session.
      </p>
      {check.data?.state === "needs grant" && (
        <section>
          <p data-testid="terminal-state">{check.data.reason}.</p>
          <button
            type="button"
            disabled={grant.isPending}
            onClick={() => {
              grant.mutate(path);
            }}
          >
            Ask for a terminal
          </button>
          {grant.isError && <p role="alert">{message(grant.error)}</p>}
        </section>
      )}
      {check.data?.state === "not allowed" && (
        <p data-testid="terminal-state" role="alert">
          {check.data.reason}.
        </p>
      )}
      {allowed && <Screen machine={machine} />}
    </>
  );
}

function Screen({ machine }: { machine: number }) {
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
    const socket = new WebSocket(
      `${scheme}://${window.location.host}/api/v1/machines/${String(machine)}/terminal?cols=${String(term.cols)}&rows=${String(term.rows)}`,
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
  }, [machine]);

  return (
    <>
      <p data-testid="terminal-state">The terminal is {state}.</p>
      <div ref={ref} className="terminal" data-testid="terminal" />
    </>
  );
}
