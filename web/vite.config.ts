import react from "@vitejs/plugin-react";
import { existsSync, readFileSync } from "node:fs";
import { defineConfig } from "vitest/config";

// make serve's certificate, so the development server is on HTTPS too: the
// core takes requests that change something only from its own origin.
const cert = "../.dev/tls/cert.pem";
const key = "../.dev/tls/key.pem";

export default defineConfig(({ command }) => ({
  plugins: [react()],
  // Every asset is a file of its own: the core's security policy refuses
  // images inlined as data: addresses.
  build: { assetsInlineLimit: 0 },
  server: {
    https:
      command === "serve" && existsSync(cert) && existsSync(key)
        ? { cert: readFileSync(cert), key: readFileSync(key) }
        : undefined,
    // The API and live state come from make serve.
    proxy: {
      "/api": { target: "https://127.0.0.1:8443", secure: false, ws: true },
    },
  },
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.{ts,tsx}"],
    setupFiles: ["./src/test-setup.ts"],
  },
}));
