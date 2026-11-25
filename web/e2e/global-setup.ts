import { execFileSync, spawn } from "node:child_process";
import { mkdtempSync, readFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";

import { code, step } from "./totp";

/**
 * Creates the first admin as the Lanvoy machine's command line does, and an
 * emergency key, and hands both to the test through the environment.
 */
export default async function globalSetup() {
  const admin = spawn("../bin/lanvoy", ["create-admin"], {
    stdio: ["pipe", "pipe", "inherit"],
  });
  admin.stdin.write(
    "Grace Example\ngrace\ncorrect horse battery\ncorrect horse battery\n",
  );
  let secret = "";
  for await (const line of createInterface({ input: admin.stdout })) {
    const link = line.trim();
    if (link.startsWith("otpauth://")) {
      secret = new URL(link).searchParams.get("secret") ?? "";
      process.env.LANVOY_E2E_LAST_STEP = String(step());
      admin.stdin.write(`${code(secret, step())}\n`);
      admin.stdin.end();
    }
  }
  const status = await new Promise<number | null>((resolve) =>
    admin.on("close", resolve),
  );
  if (status !== 0 || secret === "") {
    throw new Error(`lanvoy create-admin ended with ${String(status)}`);
  }
  process.env.LANVOY_E2E_SECRET = secret;

  const dir = mkdtempSync(join(tmpdir(), "lanvoy-e2e-"));
  execFileSync("ssh-keygen", [
    "-q",
    "-t",
    "ed25519",
    "-N",
    "",
    "-C",
    "e2e-emergency",
    "-f",
    join(dir, "key"),
  ]);
  process.env.LANVOY_E2E_EMERGENCY_KEY = readFileSync(
    join(dir, "key.pub"),
    "utf8",
  ).trim();
}
