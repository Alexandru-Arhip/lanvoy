import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";

import "@fontsource-variable/inter";
import "@fontsource-variable/jetbrains-mono";

import { router } from "./router";
import { applyTheme } from "./theme";
import "./styles.css";

applyTheme();

// Events say when data goes stale, so it is not fetched again on a timer.
const client = new QueryClient({
  defaultOptions: { queries: { staleTime: Infinity, retry: false } },
});

const root = document.getElementById("root");
if (root === null) {
  throw new Error("The page has no element with the id root.");
}

createRoot(root).render(
  <StrictMode>
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  </StrictMode>,
);
