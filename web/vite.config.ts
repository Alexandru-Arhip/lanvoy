import react from "@vitejs/plugin-react";
import { existsSync, readFileSync } from "node:fs";
import type { Plugin } from "vite";
import { defineConfig } from "vitest/config";

import type { apiFile } from "./src/demo/files";

// make serve's certificate, so the development server is on HTTPS too: the
// core takes requests that change something only from its own origin.
const cert = "../.dev/tls/cert.pem";
const key = "../.dev/tls/key.pem";

/**
 * make web-demo's server answers what the browser asks of the API without a
 * fetch, from the sample: the documentation's pages, which a frame that runs
 * no script shows, and the files links download. The browser answers the
 * rest itself.
 */
function sampleFiles(): Plugin {
  return {
    name: "lanvoy-sample-files",
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        if (!req.url?.startsWith("/api/")) {
          next();
          return;
        }
        const url = new URL(req.url, "http://localhost");
        // Loaded through Vite, as the page's modules are, so a change to the
        // sample shows on the next request.
        void server.ssrLoadModule("/src/demo/files.ts").then((loaded) => {
          const { apiFile: fileOf } = loaded as { apiFile: typeof apiFile };
          const file = fileOf(url);
          res.statusCode = file?.status ?? 404;
          res.setHeader("Content-Type", file?.type ?? "application/json");
          if (file?.name) {
            res.setHeader(
              "Content-Disposition",
              `attachment; filename="${file.name}"`,
            );
          }
          res.end(
            file?.body ??
              JSON.stringify({
                message:
                  "This is sample data: Lanvoy's core is not running, so this cannot be done here.",
              }),
          );
        }, next);
      });
    },
  };
}

export default defineConfig(({ command, mode }) => ({
  plugins: [react(), ...(mode === "demo" ? [sampleFiles()] : [])],
  // Every asset is a file of its own: the core's security policy refuses
  // images inlined as data: addresses.
  build: { assetsInlineLimit: 0 },
  server: {
    https:
      command === "serve" && existsSync(cert) && existsSync(key)
        ? { cert: readFileSync(cert), key: readFileSync(key) }
        : undefined,
    // The API and live state come from make serve; in demo mode, from the
    // sample.
    proxy:
      mode === "demo"
        ? undefined
        : {
            "/api": {
              target: "https://127.0.0.1:8443",
              secure: false,
              ws: true,
            },
          },
  },
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.{ts,tsx}"],
    setupFiles: ["./src/test-setup.ts"],
  },
}));
