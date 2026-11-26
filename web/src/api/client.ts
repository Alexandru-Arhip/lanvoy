import createFetchClient from "openapi-fetch";
import createClient from "openapi-react-query";

import type { components, paths } from "./schema";

export type Schemas = components["schemas"];

let onUnauthorized: () => void = () => undefined;

/** Sets what happens when a request needs a session the browser lacks. */
export function whenUnauthorized(handler: () => void) {
  onUnauthorized = handler;
}

/** The typed client of the API that api/openapi.yaml describes. */
export const fetchClient = createFetchClient<paths>({
  // Whole, since requests outside a browser need it so.
  baseUrl: new URL("/api/v1", window.location.origin).toString(),
  // Looked up at each call, so tests can stand in for it.
  fetch: (request) => globalThis.fetch(request),
});

/** The operations that need no session: their refusals are their own. */
const publicPaths = ["/session", "/setup/start", "/setup/finish"];

fetchClient.use({
  onResponse({ request, response }) {
    const path = new URL(request.url).pathname;
    const isPublic =
      request.method === "POST" &&
      publicPaths.some((p) => path.endsWith(`/api/v1${p}`));
    if (response.status === 401 && !isPublic) {
      onUnauthorized();
    }
    return response;
  },
});

/** Queries and mutations on the typed client. */
export const $api = createClient(fetchClient);

/** The message of an error the API returned, or of any other error. */
export function message(error: unknown): string {
  if (error instanceof Error) {
    return error.message;
  }
  if (typeof error === "object" && error !== null && "message" in error) {
    return String(error.message);
  }
  return "Something went wrong.";
}
