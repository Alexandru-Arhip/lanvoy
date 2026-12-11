import { defineConfig } from "@playwright/test";

// make lab-e2e runs this, with a fresh database, after make lab-up. Lanvoy
// serves on the lab network's address, where lab-metal's interface fetches
// the copies of images Lanvoy makes for it.
const address = "192.168.150.1:8444";

export default defineConfig({
  testDir: "e2e",
  // The walk downloads a template and creates a container on lab-pve.
  timeout: 25 * 60_000,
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
