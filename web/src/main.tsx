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

const render = () => {
  createRoot(root).render(
    <StrictMode>
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </StrictMode>,
  );
};

// make web-demo answers the API in the browser from sample data; a build for
// release has no demo mode, so it leaves the sample out.
if (import.meta.env.MODE === "demo") {
  void import("./demo").then(({ install }) => {
    install();
    render();
  });
} else {
  render();
}
