import { defineConfig } from "@playwright/test";

// make lab-e2e runs this, with a fresh database, after make lab-up.
const address = "127.0.0.1:8444";

export default defineConfig({
  testDir: "e2e",
  timeout: 10 * 60_000,
  workers: 1,
  reporter: "list",
  globalSetup: "./e2e/global-setup.ts",
  use: {
    baseURL: `https://${address}`,
    // make serve's own self-signed certificate.
    ignoreHTTPSErrors: true,
    trace: "retain-on-failure",
  },
  webServer: {
    command: "../bin/lanvoy serve",
    url: `https://${address}/api/v1/session`,
    ignoreHTTPSErrors: true,
    env: { ...(process.env as Record<string, string>), LANVOY_LISTEN: address },
    stdout: "pipe",
  },
});
