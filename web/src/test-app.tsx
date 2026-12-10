import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { render } from "@testing-library/react";
import { vi } from "vitest";

import { routeTree } from "./router";

/** A route the stand-in API answers: method, path, status and body. */
export interface Answer {
  method: string;
  path: string;
  status: number;
  body?: unknown;
}

/**
 * Renders the interface at path, with an API that gives the answers listed.
 * It returns every request, with its query when it has one, and the router,
 * whose location tests read.
 */
export function renderApp(path: string, answers: Answer[]) {
  const requests: {
    method: string;
    path: string;
    query?: string;
    body: unknown;
  }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (request: Request) => {
      const url = new URL(request.url);
      const body: unknown = request.body ? await request.json() : undefined;
      requests.push({
        method: request.method,
        path: url.pathname,
        query: url.search || undefined,
        body,
      });
      const answer = answers.find(
        (a) =>
          a.method === request.method && url.pathname === `/api/v1${a.path}`,
      );
      if (!answer) {
        return new Response(JSON.stringify({ message: "not in the test" }), {
          status: 404,
        });
      }
      return new Response(
        answer.body === undefined ? null : JSON.stringify(answer.body),
        {
          status: answer.status,
          headers: { "Content-Type": "application/json" },
        },
      );
    }),
  );
  const router = createRouter({
    routeTree,
    history: createMemoryHistory({ initialEntries: [path] }),
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return Object.assign(requests, { router });
}

export const session = {
  method: "GET",
  path: "/session",
  status: 200,
  body: {
    person: 1,
    name: "Grace Example",
    role: "admin",
    startedAt: "2026-11-25T09:00:00Z",
    notices: [],
  },
};
