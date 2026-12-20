/*
 * Demo mode: the interface runs from source against sample data, with no
 * core, database or lab behind it. main.tsx loads this module only when Vite
 * runs in the demo mode, so a build for release leaves it out.
 */
import { createApi } from "./api";
import { sampleSockets } from "./sockets";

/** Answers the API's requests and sockets in the browser, from the sample. */
export function install() {
  const sockets = sampleSockets();
  const api = createApi(sockets.broadcast);
  const realFetch = globalThis.fetch.bind(globalThis);
  const warned = new Set<string>();

  globalThis.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = new Request(input, init);
    const url = new URL(request.url);
    if (!url.pathname.startsWith("/api/v1/")) {
      return realFetch(request);
    }
    const raw = await request.text();
    let body: Record<string, unknown> = {};
    try {
      body = raw ? (JSON.parse(raw) as Record<string, unknown>) : {};
    } catch {
      // A body that is not JSON carries nothing the sample reads.
    }
    const path = url.pathname.slice("/api/v1".length);
    const answer = api.answer(request.method, path, url.searchParams, body);
    if (answer.unknown && !warned.has(`${request.method} ${path}`)) {
      warned.add(`${request.method} ${path}`);
      console.warn(`Sample data: nothing answers ${request.method} ${path}.`);
    }
    // A moment's wait, so loading states show as they do over a network.
    await new Promise((resolve) => setTimeout(resolve, 60));
    return new Response(
      answer.body === undefined ? null : JSON.stringify(answer.body),
      {
        status: answer.status,
        headers: { "Content-Type": "application/json", ...answer.headers },
      },
    );
  };

  const RealSocket = window.WebSocket;
  window.WebSocket = new Proxy(RealSocket, {
    construct(target, args: ConstructorParameters<typeof WebSocket>) {
      const url = new URL(String(args[0]), window.location.href);
      if (url.pathname.startsWith("/api/v1/")) {
        return sockets.open(url.href);
      }
      return Reflect.construct(target, args);
    },
  });

  console.info(
    "Lanvoy runs on sample data: the browser answers the API, and nothing reaches a core.",
  );
}
