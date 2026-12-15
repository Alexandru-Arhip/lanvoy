import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { expect, type Page, test } from "@playwright/test";

import { code, step } from "./totp";

// The lab's machine and the credentials make lab-up gave it, and the blank
// machine's management interface with the password lab-up gave it.
const lab1 = "192.168.150.11";
const labPVE = "192.168.150.14";
const labKey = "../.dev/lab_ed25519";
const labMetalInterface = "192.168.150.1:8016";
const labMetalIPMI = "192.168.150.1:6216";
const labInterfacePassword = "../.dev/lab_bmc_password";
const secret = process.env.LANVOY_E2E_SECRET ?? "";
// The lab's mail server, which make mail-up starts, and the certificate make
// gave it.
const mailpit = "http://127.0.0.1:8025/api/v1";
const mailAuthority = process.env.LANVOY_E2E_MAIL_AUTHORITY ?? "";
let lastStep = Number(process.env.LANVOY_E2E_LAST_STEP ?? "0");

/** A code no one used yet: each works once, so this waits for a new step. */
/**
 * Opens a page as a person would: its section in the rail, then the page in
 * the section's tabs; a section of one page has no tabs.
 */
async function goTo(page: Page, section: string, label?: string) {
  await page
    .getByRole("navigation", { name: "Sections" })
    .getByRole("link", { name: section, exact: true })
    .click();
  if (label !== undefined) {
    await page
      .getByRole("navigation", { name: section })
      .getByRole("link", { name: label, exact: true })
      .click();
  }
}

async function freshCode(): Promise<string> {
  while (step() <= lastStep) {
    await new Promise((resolve) => setTimeout(resolve, 1000));
  }
  lastStep = step();
  return code(secret, lastStep);
}

/** An email as the lab's mail server lists it. */
interface Email {
  ID: string;
  Subject: string;
  To: { Address: string }[];
}

/** The emails the lab's mail server holds, newest first. */
async function inbox(): Promise<Email[]> {
  const response = await fetch(`${mailpit}/messages`);
  return ((await response.json()) as { messages: Email[] }).messages;
}

/** An email's text. */
async function emailText(id: string): Promise<string> {
  const response = await fetch(`${mailpit}/message/${id}`);
  return ((await response.json()) as { Text: string }).Text;
}

/** Runs a command on the lab machine over SSH, as someone outside Lanvoy. */
function onLab1(command: string) {
  execFileSync("ssh", [
    "-i",
    labKey,
    "-o",
    "BatchMode=yes",
    "-o",
    "StrictHostKeyChecking=no",
    "-o",
    "UserKnownHostsFile=/dev/null",
    "-o",
    "LogLevel=ERROR",
    `debian@${lab1}`,
    command,
  ]);
}

/** Runs a command on lab-1 as someone outside Lanvoy, with input, and returns what it prints. */
function onLab1With(command: string, input: Buffer | string = ""): string {
  return execFileSync(
    "ssh",
    [
      "-i",
      labKey,
      "-o",
      "BatchMode=yes",
      "-o",
      "StrictHostKeyChecking=no",
      "-o",
      "UserKnownHostsFile=/dev/null",
      "-o",
      "LogLevel=ERROR",
      `debian@${lab1}`,
      command,
    ],
    { input, encoding: "utf8", maxBuffer: 64 * 1024 * 1024 },
  );
}

// The k3s release the lab test pins, in .dev/k3s, with the SHA-256 of
// what it downloads.
const k3sVersion = "v1.37.3+k3s1";
const k3sFiles = {
  k3s: "08ff1663d3e1aa392785c3d8928a33b296ccb6753037e00b490ce35a9810ec3c",
  "k3s-airgap-images-amd64.tar.zst":
    "0dc2fb9892e27f19c72ef640310afa20ee418b653a0049b44dce21bafbd8a308",
};

/** Returns a file of the k3s release, downloaded once and checked. */
async function k3sFile(name: keyof typeof k3sFiles): Promise<Buffer> {
  const dir = join("..", ".dev", "k3s", k3sVersion);
  const path = join(dir, name);
  const sum = (data: Buffer) => createHash("sha256").update(data).digest("hex");
  if (existsSync(path)) {
    const data = readFileSync(path);
    if (sum(data) === k3sFiles[name]) {
      return data;
    }
  }
  const response = await fetch(
    `https://github.com/k3s-io/k3s/releases/download/${encodeURIComponent(k3sVersion)}/${name}`,
  );
  const data = Buffer.from(await response.arrayBuffer());
  if (sum(data) !== k3sFiles[name]) {
    throw new Error(`${name} does not match its SHA-256`);
  }
  mkdirSync(dir, { recursive: true });
  writeFileSync(path, data);
  return data;
}

/** Changes the lab machine's time zone by hand. */
function byHand(zone: string) {
  onLab1(`sudo timedatectl set-timezone ${zone}`);
}

/** Approves the change on screen as its own requester, with a reason. */
async function approveOwn(page: Page) {
  await page
    .getByLabel("Code from the authenticator app")
    .fill(await freshCode());
  await page.getByLabel(/Reason/).fill("the lab");
  await page.getByRole("button", { name: "Approve" }).click();
  await expect(page.getByText(/a self-approval: the lab/)).toBeVisible();
}

/**
 * Approves the change on screen as its own requester when its preview asks
 * for approval, as a package's install may when it upgrades a package whose
 * service restarts, which depends on what Debian publishes.
 */
async function approveIfAsked(page: Page) {
  const none = page.getByText("This change needs no approval.");
  const asked = page.getByLabel("Code from the authenticator app");
  await expect(none.or(asked)).toBeVisible({ timeout: 30_000 });
  if (await asked.isVisible()) {
    await approveOwn(page);
  }
}

/** Starts the change on screen and waits for it to succeed. */
async function startAndSucceed(page: Page, timeout = 60_000) {
  await page.getByRole("button", { name: "Start", exact: true }).click();
  await expect(page.getByTestId("state")).toHaveText("succeeded", {
    timeout,
  });
}

const labMetal = "lanvoy-lab-metal";

/** Runs virsh on the lab's libvirt and returns what it prints. */
function virsh(...args: string[]): string {
  return execFileSync("virsh", ["--connect", "qemu:///system", ...args], {
    encoding: "utf8",
  });
}

// lab-metal's definition: sushy-tools rewrites its boot order when the
// inspection starts it from its CD, so the walk gives it back afterwards,
// with firmware variables of its own, as make lab-up leaves it.
let metalDefinition = "";

test.beforeAll(() => {
  metalDefinition = virsh("dumpxml", "--inactive", labMetal);
});

test.afterAll(() => {
  byHand("Etc/UTC");
  if (virsh("domstate", labMetal).trim() !== "shut off") {
    virsh("destroy", labMetal);
  }
  const folder = mkdtempSync(join(tmpdir(), "lanvoy-e2e-"));
  writeFileSync(join(folder, "lab-metal.xml"), metalDefinition);
  virsh("define", join(folder, "lab-metal.xml"));
  rmSync(folder, { recursive: true });
  virsh("start", "--paused", "--reset-nvram", labMetal);
  virsh("destroy", labMetal);
});

/** Waits for the step after `after`, since each code works once. */
async function stepAfter(after: number): Promise<number> {
  while (step() <= after) {
    await new Promise((resolve) => setTimeout(resolve, 1000));
  }
  return step();
}

test("the walking skeleton works from a browser", async ({ page, browser }) => {
  // Signing in.
  await page.goto("/");
  await expect(page).toHaveURL(/\/sign-in$/);
  await page.getByLabel("User name").fill("grace");
  await page.getByLabel("Password").fill("correct horse battery");
  await page.getByLabel(/Code/).fill(await freshCode());
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(
    page.getByRole("heading", { name: "Machines", level: 1 }),
  ).toBeVisible();

  // Registering the emergency keys: an access change, approved.
  await goTo(page, "Lanvoy", "Emergency keys");
  await page
    .getByLabel(/Keys to register/)
    .fill(process.env.LANVOY_E2E_EMERGENCY_KEY ?? "");
  await page.getByRole("button", { name: "Preview registering" }).click();
  await expect(page.getByText("it changes access")).toBeVisible();
  await approveOwn(page);
  await startAndSucceed(page);

  // Email: Grace sets up the lab's mail server, over STARTTLS with its own
  // certificate, signed in: an access change, approved. A test email
  // reaches it at once.
  await fetch(`${mailpit}/messages`, { method: "DELETE" });
  await goTo(page, "Lanvoy", "Email");
  await expect(page.getByTestId("mail-settings")).toHaveText(
    "Email is not set up.",
  );
  await page.getByLabel(/Mail server/).fill("127.0.0.1");
  await page.getByLabel("Port", { exact: true }).fill("1025");
  await page
    .getByLabel(/authority certificate/)
    .fill(readFileSync(mailAuthority, "utf8"));
  await page.getByLabel(/User name/).fill("lanvoy");
  await page.getByLabel("Its password").fill("correct-horse-battery");
  await page.getByLabel(/^From/).fill("lanvoy@lab.invalid");
  await page.getByLabel(/^To,/).fill("ops@lab.invalid");
  await page.getByRole("button", { name: "Preview", exact: true }).click();
  await expect(
    page.getByText(
      "Send Lanvoy's emails through 127.0.0.1:1025 with STARTTLS, signed in as lanvoy, from lanvoy@lab.invalid to ops@lab.invalid",
    ),
  ).toBeVisible();
  await approveOwn(page);
  await startAndSucceed(page);
  await goTo(page, "Lanvoy", "Email");
  await expect(page.getByTestId("mail-settings")).toContainText(
    "Emails go through 127.0.0.1:1025 with STARTTLS",
  );
  await page.getByRole("button", { name: "Send a test email" }).click();
  await expect(
    page.getByText(/The mail server took the test email/),
  ).toBeVisible();
  await expect
    .poll(async () => (await inbox()).map((e) => e.Subject))
    .toContain("Lanvoy: a test email");

  // Connecting lab-1: an access change, approved.
  await goTo(page, "Infrastructure", "Connect a machine");
  await page.getByLabel("Address").fill(lab1);
  await page.getByLabel(/User name/).fill("debian");
  await page.getByLabel(/private key/).fill(readFileSync(labKey, "utf8"));
  await page
    .getByRole("button", { name: "Preview connecting", exact: true })
    .click();
  await expect(page.getByText(/Record the machine lab-1/)).toBeVisible({
    timeout: 30_000,
  });
  await approveOwn(page);
  await startAndSucceed(page);

  // Its live state.
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await expect(page.getByRole("heading", { name: "lab-1" })).toBeVisible();
  await expect(page.getByTestId("time-zone")).toHaveText("Etc/UTC");

  // Adopting it, approved.
  await page.getByRole("button", { name: "Preview adopting" }).click();
  await expect(
    page.getByText(/emergency key to the account emergency/),
  ).toBeVisible({ timeout: 30_000 });
  await approveOwn(page);
  await startAndSucceed(page);

  // Changing its time zone: no approval needed. Then undoing it.
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await expect(page.getByTestId("machine-state")).toHaveText("adopted");
  await page.getByLabel("New time zone").fill("Europe/Bucharest");
  await page.getByRole("button", { name: "Preview the change" }).click();
  await expect(page.getByText("This change needs no approval.")).toBeVisible({
    timeout: 30_000,
  });
  await startAndSucceed(page);
  await page.getByRole("button", { name: "Preview undoing it" }).click();
  await expect(
    page.getByText(/from Europe\/Bucharest to Etc\/UTC/),
  ).toBeVisible({ timeout: 30_000 });
  await startAndSucceed(page);

  // A change by hand appears live, then in the history as an outside change.
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await expect(page.getByTestId("time-zone")).toHaveText("Etc/UTC");
  byHand("America/New_York");
  await expect(page.getByTestId("time-zone")).toHaveText("America/New_York", {
    timeout: 60_000,
  });
  const outside = page.getByRole("row").filter({ hasText: "outside change" });
  await expect(outside).toContainText("outside Lanvoy");
  await expect(outside).toContainText("time zone: Etc/UTC → America/New_York");

  // The update window, set from the Updates page as a plain change.
  await goTo(page, "Lanvoy", "Updates");
  await expect(page.getByTestId("window")).toHaveText(
    "Fixes install themselves every day, from 03:00 to 05:00 UTC.",
  );
  for (const day of [
    "Tuesday",
    "Wednesday",
    "Thursday",
    "Friday",
    "Saturday",
    "Sunday",
  ]) {
    await page.getByRole("checkbox", { name: day }).uncheck();
  }
  await page.getByLabel(/From, in UTC/).selectOption("22");
  await page.getByRole("button", { name: "Preview the change" }).click();
  await expect(
    page.getByText(/Install fixes Monday, from 22:00 to 00:00 UTC/),
  ).toBeVisible();
  await startAndSucceed(page);
  await goTo(page, "Lanvoy", "Updates");
  await expect(page.getByTestId("window")).toHaveText(
    "Fixes install themselves Monday, from 22:00 to 00:00 UTC.",
  );

  // A terminal on lab-1, signed in as Grace's own account, which adopting
  // put there.
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await page.getByRole("link", { name: "Open a terminal" }).click();
  await expect(page.getByTestId("terminal-state")).toHaveText(
    "The terminal is open.",
    { timeout: 30_000 },
  );
  await page.getByTestId("terminal").click();
  await page.keyboard.type("echo hello-from-$(id -un)\n");
  await expect(page.getByTestId("terminal")).toContainText("hello-from-grace", {
    timeout: 15_000,
  });

  // lab-1's services: ssh runs, and its logs show Grace's sign-in for the
  // terminal; restarting systemd-timesyncd, which no other unit needs,
  // needs no approval, and it runs again.
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await expect(page.getByTestId("service-ssh.service")).toContainText(
    "running",
    { timeout: 60_000 },
  );
  await page
    .getByRole("button", { name: "Read the logs of ssh.service" })
    .click();
  await expect(page.getByTestId("logs-state")).toHaveText(
    "The logs of ssh.service are open.",
    { timeout: 30_000 },
  );
  await expect(page.getByTestId("logs")).toContainText(
    "Accepted publickey for grace",
    { timeout: 30_000 },
  );
  await page.getByRole("button", { name: "Close the logs" }).click();
  await page
    .getByRole("button", {
      name: "Preview restarting systemd-timesyncd.service",
    })
    .click();
  await expect(
    page.getByText(
      "Restart systemd-timesyncd.service on lab-1 and check it is still running 5 seconds later",
    ),
  ).toBeVisible({ timeout: 30_000 });
  await startAndSucceed(page);
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await expect(
    page.getByTestId("service-systemd-timesyncd.service"),
  ).toContainText("running");

  // A local user on lab-1: created, then removed with its files, which
  // needs approval.
  await goTo(page, "Infrastructure", "Local users");
  await page.getByLabel("User name").fill("svc-walk");
  await page.getByLabel("What it is for").fill("The walk's service");
  await page
    .getByLabel(/SSH public keys/)
    .fill(
      "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMS9eB2kEbsvoKmEJ7N6Ck6I6WQOv8yAbz8ER8LBbXKM walk@lab",
    );
  await page.getByRole("checkbox", { name: "lab-1" }).check();
  await page.getByRole("button", { name: "Preview creating" }).click();
  await startAndSucceed(page);
  await goTo(page, "Infrastructure", "Local users");
  await expect(page.getByTestId("local-user-svc-walk")).toContainText(
    "signs in",
  );
  await page
    .getByRole("button", { name: "Preview removing it and its files" })
    .click();
  await approveOwn(page);
  await startAndSucceed(page);
  await goTo(page, "Infrastructure", "Local users");
  await expect(
    page.getByText("Lanvoy has created no local user yet."),
  ).toBeVisible();

  // lab-1's time servers set by Lanvoy, then the distribution's again.
  await goTo(page, "Lanvoy", "Time servers, console and DNS servers");
  await page.getByRole("checkbox", { name: "lab-1" }).check();
  await page.getByLabel(/Time servers, one per line/).fill("192.168.150.1");
  await page
    .getByRole("button", { name: "Preview setting the time servers" })
    .click();
  await startAndSucceed(page);
  await goTo(page, "Lanvoy", "Time servers, console and DNS servers");
  await expect(page.getByTestId("settings-lab-1")).toContainText(
    "192.168.150.1, set by Lanvoy",
  );
  await page.getByRole("checkbox", { name: "lab-1" }).check();
  await page
    .getByRole("button", {
      name: "Preview giving back the distribution's time servers",
    })
    .click();
  await startAndSucceed(page);
  await goTo(page, "Lanvoy", "Time servers, console and DNS servers");
  await expect(page.getByTestId("settings-lab-1")).toContainText(
    "pool.ntp.org",
  );
  await expect(page.getByTestId("settings-lab-1")).not.toContainText(
    "set by Lanvoy",
  );

  // A package on lab-1, installed from Debian's repositories, then removed.
  await goTo(page, "Infrastructure", "Packages");
  await page.getByRole("checkbox", { name: "lab-1" }).check();
  await page.getByLabel(/Package names/).fill("htop");
  await page.getByRole("button", { name: "Preview installing" }).click();
  await startAndSucceed(page);
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await expect(page.getByTestId("packages")).toContainText("htop");
  await goTo(page, "Infrastructure", "Packages");
  await page.getByRole("checkbox", { name: "lab-1" }).check();
  await page.getByLabel(/Package names/).fill("htop");
  await page.getByRole("button", { name: "Preview removing" }).click();
  await startAndSucceed(page);

  // Docker, installed from Debian's repositories, shows on lab-1's page,
  // running no containers; the lab test runs containers. Removed again, its
  // bridge goes with lab-1's restart below.
  await goTo(page, "Infrastructure", "Packages");
  await page.getByRole("checkbox", { name: "lab-1" }).check();
  await page.getByLabel(/Package names/).fill("docker.io");
  await page.getByRole("button", { name: "Preview installing" }).click();
  await approveIfAsked(page);
  await startAndSucceed(page, 300_000);
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await expect(page.getByTestId("docker")).toContainText(
    "Docker runs no containers.",
    { timeout: 90_000 },
  );
  await goTo(page, "Infrastructure", "Packages");
  await page.getByRole("checkbox", { name: "lab-1" }).check();
  await page.getByLabel(/Package names/).fill("docker.io");
  await page.getByRole("button", { name: "Preview removing" }).click();
  // Removing it stops its daemons, which needs approval.
  await approveIfAsked(page);
  await startAndSucceed(page, 300_000);

  // Kubernetes: k3s on lab-1 alone, from the release the lab test checks,
  // running a deployment of two pods. Connected from the Clusters page,
  // its deployment restarts without approval, and a pod's logs show. k3s
  // goes again before lab-1's restart below.
  onLab1With(
    "sudo install -D -m 0755 /dev/stdin /usr/local/bin/k3s",
    await k3sFile("k3s"),
  );
  onLab1With(
    "sudo install -D -m 0644 /dev/stdin /var/lib/rancher/k3s/agent/images/k3s-airgap-images-amd64.tar.zst",
    await k3sFile("k3s-airgap-images-amd64.tar.zst"),
  );
  onLab1With(
    "sudo tee /etc/systemd/system/k3s.service >/dev/null && sudo systemctl daemon-reload && sudo systemctl start k3s.service",
    "[Unit]\nDescription=k3s, for Lanvoy's walk\n[Service]\nType=notify\n" +
      `ExecStart=/usr/local/bin/k3s server --disable=traefik,servicelb,metrics-server --tls-san=${lab1}\n` +
      "KillMode=process\nDelegate=yes\nTimeoutStartSec=0\n",
  );
  const kubectl = "sudo /usr/local/bin/k3s kubectl";
  onLab1With(
    `for _ in $(seq 180); do ${kubectl} get nodes --no-headers 2>/dev/null | grep -q . && break; sleep 1; done; ${kubectl} wait --for=condition=Ready node --all --timeout=300s && ${kubectl} apply -f -`,
    "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: hello, namespace: default}\nspec:\n  replicas: 2\n" +
      "  selector: {matchLabels: {app: hello}}\n  template:\n    metadata: {labels: {app: hello}}\n    spec:\n      containers:\n" +
      '      - {name: hello, image: docker.io/rancher/mirrored-library-busybox:1.38.0, imagePullPolicy: Never, command: ["sh", "-c", "while true; do echo hello from the walk; sleep 2; done"]}\n',
  );
  onLab1With(`${kubectl} rollout status deployment/hello --timeout=300s`);
  const kubeconfig = onLab1With("sudo cat /etc/rancher/k3s/k3s.yaml").replace(
    "https://127.0.0.1:6443",
    `https://${lab1}:6443`,
  );
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByLabel("Kubeconfig", { exact: true }).fill(kubeconfig);
  await page.getByLabel(/Name, if not/).fill("walk");
  await page
    .getByRole("button", { name: "Preview connecting", exact: true })
    .click();
  await approveOwn(page);
  await startAndSucceed(page, 120_000);
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByRole("link", { name: "walk" }).click();
  await expect(page.getByTestId("workload-hello")).toContainText("2 of 2", {
    timeout: 60_000,
  });
  await page.getByRole("button", { name: "Preview restarting hello" }).click();
  await expect(
    page.getByText(
      /^Restart the deployment default\/hello on the Kubernetes cluster walk/,
    ),
  ).toBeVisible({ timeout: 30_000 });
  await startAndSucceed(page, 300_000);
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByRole("link", { name: "walk" }).click();
  await page
    .getByTestId("workload-hello")
    .getByRole("button", { name: /^Read the logs of hello-/ })
    .first()
    .click();
  await expect(page.getByTestId("logs")).toContainText("hello from the walk", {
    timeout: 30_000,
  });
  await page.getByRole("button", { name: "Close the logs" }).click();

  // The layers: Services lists hello under the Kubernetes cluster walk, and
  // lab-1's system services among the machines in no cluster; Containers,
  // hello's pods on lab-1. lab-1's trace shows hello and its pods above it.
  // The command bar finds hello by name, and lab-1 by its address.
  await goTo(page, "Layers", "Services");
  await expect(
    page
      .getByRole("region", { name: "Kubernetes cluster walk" })
      .getByRole("row")
      .filter({ hasText: "default/hello" }),
  ).toContainText("2 of 2 ready", { timeout: 60_000 });
  await expect(
    page
      .getByRole("region", { name: "Machines in no cluster" })
      .getByRole("row")
      .filter({ hasText: "ssh.service" })
      .filter({ hasText: "lab-1" }),
  ).toContainText("running");
  await goTo(page, "Layers", "Containers");
  await expect(
    page
      .getByRole("region", { name: "Kubernetes cluster walk" })
      .getByRole("row")
      .filter({ hasText: "default/hello-" })
      .first(),
  ).toContainText("lab-1");
  await goTo(page, "Layers", "Operating systems");
  await page.getByRole("link", { name: "Trace lab-1" }).click();
  const lab1Trace = page.getByRole("list", { name: "The trace of lab-1" });
  await expect(
    lab1Trace.getByRole("listitem", { name: "Services" }),
  ).toContainText("default/hello");
  await expect(lab1Trace.getByRole("listitem", { name: "Pods" })).toContainText(
    "hello-",
  );
  // A note on the deployment, from its trace, which then marks it.
  await lab1Trace
    .getByRole("listitem", { name: "Services" })
    .getByRole("link", { name: "default/hello" })
    .click();
  const helloNote = page.getByRole("region", { name: "Note", exact: true });
  await helloNote.getByRole("button", { name: "Write a note" }).click();
  await helloNote
    .getByLabel("Note on default/hello")
    .fill("Restarts without approval; its pods say hello every *2 seconds*.");
  await helloNote.getByRole("button", { name: "Save the note" }).click();
  await expect(helloNote.locator("em")).toHaveText("2 seconds");
  await expect(
    page.getByRole("img", { name: "default/hello has a note" }),
  ).toBeVisible();
  await page.keyboard.press("Control+k");
  const bar = page.getByRole("dialog", { name: "Search" });
  const barField = bar.getByRole("combobox", {
    name: "Search the model and the history",
  });
  await barField.fill("hello");
  await expect(
    bar.getByRole("option").filter({ hasText: "default/hello" }).first(),
  ).toBeVisible();
  await barField.fill(lab1);
  await bar
    .getByRole("option")
    .filter({ hasText: /^lab-1/ })
    .first()
    .click();
  await expect(
    page.getByRole("heading", { name: "lab-1", level: 1 }),
  ).toBeVisible();
  onLab1With(
    "sudo systemctl kill --kill-whom=all -s KILL k3s.service; sudo systemctl stop k3s.service kubepods.slice; " +
      "grep -E ' /(var/lib/kubelet|run/k3s|var/lib/rancher|run/netns/cni)' /proc/mounts | awk '{print $2}' | sort -r | xargs -r sudo umount -l; " +
      "sudo rm -rf /var/lib/rancher /etc/rancher /var/lib/kubelet /run/k3s /run/flannel /var/lib/cni /etc/cni /etc/systemd/system/k3s.service /usr/local/bin/k3s; " +
      "sudo systemctl daemon-reload; true",
  );

  // lab-1's updates show on its page; restarting it needs approval, and the
  // step waits until it answers again.
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await expect(page.getByTestId("updates")).toContainText(/waiting|No update/, {
    timeout: 60_000,
  });
  await page
    .getByRole("button", { name: "Preview restarting", exact: true })
    .click();
  await approveOwn(page);
  await page.getByRole("button", { name: "Start", exact: true }).click();
  await expect(page.getByTestId("state")).toHaveText("succeeded", {
    timeout: 300_000,
  });

  // The address plan: the lab's subnet, its DHCP pool reserved, lab-1's
  // address assigned; the next free address skips them, and the subnet stays
  // while it holds the assignment.
  await goTo(page, "Infrastructure", "Address plan");
  await page.getByLabel("Range").fill("192.168.150.0/24");
  await page.getByLabel("Gateway").fill("192.168.150.1");
  await page.getByLabel(/DNS servers/).fill("192.168.150.1");
  await page.getByLabel(/DNS domain/).fill("lab");
  await page.getByLabel("Purpose").fill("The lab");
  await page.getByRole("button", { name: "Add the subnet" }).click();
  const labSubnet = page.getByTestId("subnet-192.168.150.0/24");
  await labSubnet.getByLabel("First address").fill("192.168.150.100");
  await labSubnet.getByLabel("Last address").fill("192.168.150.199");
  await labSubnet.getByLabel("What the range is for").fill("DHCP");
  await labSubnet.getByRole("button", { name: "Reserve the range" }).click();
  await expect(labSubnet).toContainText(
    "192.168.150.100 to 192.168.150.199, DHCP",
  );
  await labSubnet.getByLabel("Address", { exact: true }).fill("192.168.150.11");
  await labSubnet.getByLabel("Machine").selectOption({ label: "lab-1" });
  await labSubnet.getByLabel("Interface").fill("eth0");
  await labSubnet.getByRole("button", { name: "Assign the address" }).click();
  await expect(labSubnet).toContainText("192.168.150.11: lab-1 eth0");
  await expect(labSubnet.getByTestId("next-free")).toHaveText(
    "Next free address: 192.168.150.2",
  );
  await labSubnet.getByText("Edit or remove the subnet").click();
  await labSubnet
    .getByRole("button", { name: "Remove 192.168.150.0/24" })
    .click();
  await expect(labSubnet.getByRole("alert")).toContainText("move them first");
  await goTo(page, "History");
  await expect(
    page.getByText("address 192.168.150.11: none → lab-1 eth0"),
  ).toBeVisible();

  // An address lab-1 talks to outside the plan shows among the subnet's
  // unknown addresses until it is assigned to the device it is.
  onLab1("ping -c 1 -W 2 192.168.150.12");
  await goTo(page, "Infrastructure", "Address plan");
  await expect(labSubnet.getByTestId("unknown")).toContainText(
    "192.168.150.12",
    { timeout: 60_000 },
  );
  await labSubnet
    .getByRole("button", { name: "Assign 192.168.150.12" })
    .click();
  await labSubnet.getByRole("textbox", { name: "Device" }).fill("lab-2");
  await labSubnet.getByRole("button", { name: "Assign the address" }).click();
  await expect(labSubnet).toContainText("192.168.150.12: device lab-2");
  await expect(labSubnet.getByTestId("unknown")).toHaveCount(0);

  // lab-1's page shows its network as read, its card named enp1s0; the plan's
  // eth0 is a disagreement until the plan is fixed.
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await expect(page.getByTestId("interface-enp1s0")).toContainText(
    "192.168.150.11/24",
    { timeout: 60_000 },
  );
  await expect(page.getByTestId("routes")).toContainText(
    "default via 192.168.150.1 on enp1s0",
  );

  // A bridge over lab-1's first data card, applied under the timer and
  // confirmed, then removed.
  await page.getByRole("button", { name: "Add a bridge" }).click();
  await page.getByLabel("Port of interface 1").selectOption("enp6s0");
  await page.getByRole("button", { name: "Preview setting them up" }).click();
  await expect(page.getByText(/reverts on its own/)).toBeVisible();
  await startAndSucceed(page);
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await expect(page.getByTestId("lanvoy-interfaces")).toContainText(
    "br0: bridge over enp6s0",
  );
  await page.getByRole("button", { name: "Remove br0" }).click();
  await startAndSucceed(page);
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await expect(page.getByTestId("network-changes")).toContainText(
    "Lanvoy set up no bond, bridge or VLAN interface here.",
  );

  // lab-1 takes its subnet's DNS servers from the plan, under the timer,
  // then its own back.
  await goTo(page, "Lanvoy", "Time servers, console and DNS servers");
  await page.getByRole("checkbox", { name: "lab-1" }).check();
  await page
    .getByRole("button", {
      name: "Preview giving them their subnet's DNS servers",
    })
    .click();
  await startAndSucceed(page);
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await expect(page.getByTestId("resolvers")).toHaveText(
    "192.168.150.1, set by Lanvoy; as the plan gives 192.168.150.0/24",
  );
  await goTo(page, "Lanvoy", "Time servers, console and DNS servers");
  await page.getByRole("checkbox", { name: "lab-1" }).check();
  await page
    .getByRole("button", { name: "Preview giving them back their own" })
    .click();
  await startAndSucceed(page);

  // The catalog lists each version until its support ends; an admin sets
  // the company's proxy for its downloads, then takes it away.
  await goTo(page, "Infrastructure", "Catalog");
  await expect(page.getByTestId("release-debian-13")).toContainText(
    "Debian 132028-08-09",
  );
  await page.getByLabel(/HTTPS proxy/).fill("http://proxy.example.com:3128");
  await page.getByRole("button", { name: "Preview setting the proxy" }).click();
  await startAndSucceed(page);
  await goTo(page, "Infrastructure", "Catalog");
  await expect(page.getByTestId("proxy")).toHaveText(
    "Lanvoy downloads through http://proxy.example.com:3128.",
  );
  await page.getByLabel(/HTTPS proxy/).fill("");
  await page.getByRole("button", { name: "Preview setting the proxy" }).click();
  await startAndSucceed(page);

  // lab-metal's management interfaces, each connected by an access change,
  // approved, after which the given credentials are forgotten. Over IPMI
  // first: its page shows the power, the cipher suite and the sensors. Then
  // over Redfish, which takes the place of IPMI: its page shows the power,
  // the hardware, the firmware and the identity, and Lanvoy powers it on,
  // then forces it off.
  const connectInterface = async (protocol: string, address: string) => {
    await goTo(page, "Infrastructure", "Connect a management interface");
    await page.getByLabel("Protocol").selectOption(protocol);
    await page.getByLabel(/Interface address/).fill(address);
    await page.getByLabel("User name on the interface").fill("admin");
    await page
      .getByLabel("Password on the interface")
      .fill(readFileSync(labInterfacePassword, "utf8").trim());
    await page
      .getByRole("button", { name: "Preview connecting the interface" })
      .click();
  };
  const metalSerial = execFileSync("virsh", [
    "--connect",
    "qemu:///system",
    "domuuid",
    "lanvoy-lab-metal",
  ])
    .toString()
    .trim()
    .replaceAll("-", "")
    .toUpperCase();
  const toMetal = async () => {
    await goTo(page, "Infrastructure", "Machines");
    await page.getByRole("link", { name: metalSerial }).click();
  };
  const power = page.getByTestId("power");

  await connectInterface("ipmi", labMetalIPMI);
  await expect(
    page.getByText(
      /known through the IPMI interface at 192\.168\.150\.1:6216, which signs and encrypts with cipher suite 3/,
    ),
  ).toBeVisible({ timeout: 30_000 });
  await approveOwn(page);
  await startAndSucceed(page);
  await toMetal();
  await expect(page.getByTestId("interface")).toHaveText(
    "IPMI at 192.168.150.1:6216",
  );
  await expect(power).toHaveText("off", { timeout: 60_000 });
  await expect(page.getByTestId("sensors")).toContainText(
    "temperature CPU Temp45 °COK",
    { timeout: 60_000 },
  );
  await expect(page.getByTestId("parts")).toHaveText(
    "IPMI does not report them.",
  );

  // lab-metal's console, through serial-over-LAN: Grace opens it from its
  // page in a second tab, powers lab-metal on from the first, sees its
  // firmware start the UEFI shell, since its disk is empty, and types at the
  // shell's prompt. The session enters lab-metal's history.
  await expect(
    page.getByRole("link", { name: "Open the console" }),
  ).toBeVisible({ timeout: 60_000 });
  const consoleTab = await page.context().newPage();
  await consoleTab.goto(
    new URL(
      (await page
        .getByRole("link", { name: "Open the console" })
        .getAttribute("href")) ?? "",
      page.url(),
    ).toString(),
  );
  const screen = consoleTab.getByTestId("terminal");
  await expect(consoleTab.getByTestId("terminal-state")).toHaveText(
    "The console is open.",
    { timeout: 30_000 },
  );
  await page.getByRole("button", { name: "Preview powering on" }).click();
  await expect(page.getByText("This change needs no approval.")).toBeVisible({
    timeout: 30_000,
  });
  await startAndSucceed(page);
  await expect(screen).toContainText("Shell>", { timeout: 120_000 });
  // ipmi_sim drops the first packet typed; an empty line goes first.
  await screen.click();
  await consoleTab.keyboard.press("Enter");
  // The empty line may not show, so nothing tells it has passed.
  await consoleTab.waitForTimeout(2_000);
  await consoleTab.keyboard.type("ver\n");
  await expect(screen).toContainText("EDK II", { timeout: 30_000 });
  await consoleTab.close();
  await toMetal();
  await page.getByRole("button", { name: "Preview forcing off" }).click();
  await expect(page.getByText(/unsaved data may be lost/)).toBeVisible({
    timeout: 30_000,
  });
  await approveOwn(page);
  await startAndSucceed(page);
  await toMetal();
  await expect(page.getByText("console session").first()).toBeVisible({
    timeout: 30_000,
  });

  await connectInterface("redfish", labMetalInterface);
  await expect(
    page.getByText(
      /Record the Redfish interface at 192\.168\.150\.1:8016, .*, in place of its IPMI interface at 192\.168\.150\.1:6216/,
    ),
  ).toBeVisible({ timeout: 30_000 });
  await approveOwn(page);
  await startAndSucceed(page);
  await toMetal();
  await expect(page.getByTestId("interface")).toHaveText(
    "Redfish at 192.168.150.1:8016",
  );
  await expect(power).toHaveText("off", { timeout: 60_000 });
  await expect(page.getByTestId("model")).toHaveText("Sushy Emulator", {
    timeout: 60_000,
  });
  await expect(page.getByTestId("serial-number")).toHaveText(metalSerial);
  await page.keyboard.press("Control+k");
  await page
    .getByRole("combobox", { name: "Search the model and the history" })
    .fill(metalSerial.toLowerCase());
  await expect(
    page.getByRole("dialog", { name: "Search" }).getByRole("option").first(),
  ).toContainText(metalSerial);
  await page.keyboard.press("Escape");
  await expect(page.getByTestId("disks")).toHaveText(
    "lanvoy-lab-metal.qcow2, 21 GB",
  );
  await expect(page.getByTestId("firmware")).toContainText("BIOS 1.0.0");
  await page.getByRole("button", { name: "Preview powering on" }).click();
  await expect(page.getByText("This change needs no approval.")).toBeVisible({
    timeout: 30_000,
  });
  await startAndSucceed(page);
  await toMetal();
  await expect(power).toHaveText("on");
  await page.getByRole("button", { name: "Preview forcing off" }).click();
  await expect(page.getByText(/unsaved data may be lost/)).toBeVisible({
    timeout: 30_000,
  });
  await approveOwn(page);
  await startAndSucceed(page);
  await toMetal();
  await expect(power).toHaveText("off");

  // lab-metal's inspection: Lanvoy starts it from its boot image as virtual
  // media, at the plan's next free address, reads its card and its empty
  // disk, and switches it off. The install form then offers that disk, and
  // its preview the plan's next address; make lab-install runs the
  // installations themselves.
  await page.getByRole("button", { name: "Preview inspecting" }).click();
  await expect(
    page.getByText(
      /from Lanvoy's boot image as virtual media, at 192\.168\.150\.\d+\/24, read its hardware/,
    ),
  ).toBeVisible({ timeout: 30_000 });
  await page.getByRole("button", { name: "Start", exact: true }).click();
  await expect(page.getByTestId("state")).toHaveText("succeeded", {
    timeout: 10 * 60_000,
  });
  await toMetal();
  await expect(page.getByTestId("inspected-disks")).toHaveText(
    "vda (21 GB HDD), empty",
  );
  await expect(page.getByTestId("inspected-cards")).toContainText(
    "enp1s0 52:54:00:4c:41:06, reaches the gateway",
  );
  await expect(power).toHaveText("off");
  const installForm = page.getByTestId("install");
  await installForm.getByLabel("Name", { exact: true }).fill("metal-debian");
  await installForm.getByRole("button", { name: "Preview installing" }).click();
  await expect(
    page.getByText(
      /Install Debian 13 on .*'s disk vda \(21 GB HDD\), as metal-debian\.lab at 192\.168\.150\.\d+\/24 on enp1s0/,
    ),
  ).toBeVisible({ timeout: 30_000 });
  await expect(page.getByText("This change needs no approval.")).toBeVisible();

  // A cluster of lab-metal alone, previewed: Proxmox VE installed on it, and
  // the cluster created; make lab-cluster forms one of three members.
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByLabel("Cluster name").fill("metal");
  await page.getByRole("checkbox", { name: metalSerial }).check();
  await page.getByLabel(`Host name of ${metalSerial}`).fill("metal-pve");
  await page
    .getByLabel("Subnet of the cluster's traffic")
    .selectOption({ label: "None: share the main network" });
  await page
    .getByRole("button", { name: "Preview forming the cluster" })
    .click();
  await expect(
    page.getByText(
      /Install Proxmox VE 9 on .*'s disk vda, on ZFS, as metal-pve at 192\.168\.150\.\d+/,
    ),
  ).toBeVisible({ timeout: 30_000 });
  await expect(
    page.getByText(
      /Create the Proxmox VE cluster metal on metal-pve, with its corosync link at 192\.168\.150\.\d+$/,
    ),
  ).toBeVisible();

  // A USB stick, for a machine without virtual media: made on the machines
  // list for the lab's subnet, it waits there, its image ready to download;
  // make lab-install starts lab-metal from one.
  await goTo(page, "Infrastructure", "Machines");
  const sticks = page.getByTestId("sticks");
  await sticks.getByRole("button", { name: "Make a USB stick" }).click();
  const made = sticks.getByTestId("sticks-waiting").getByRole("row").nth(1);
  await expect(made).toContainText(/192\.168\.150\.\d+/);
  await expect(made).toContainText("not started yet");
  const download = page.waitForEvent("download");
  await made.getByRole("link", { name: "Download" }).click();
  expect((await download).suggestedFilename()).toMatch(
    /^lanvoy-stick-\d+\.img$/,
  );

  // People: Grace creates Ada, who sets her account up from a setup link in
  // a browser of her own and signs in; once disabled, she is signed out.
  await goTo(page, "Lanvoy", "People");
  await page.getByLabel("Name", { exact: true }).fill("Ada Example");
  await page.getByLabel(/User name/).fill("ada");
  await page.getByRole("button", { name: "Preview the change" }).click();
  await expect(
    page.getByText(/Create the account ada for Ada Example/),
  ).toBeVisible();
  await approveOwn(page);
  await startAndSucceed(page);
  await goTo(page, "Lanvoy", "People");
  await page
    .getByTestId("person-ada")
    .getByRole("button", { name: "Make a setup code" })
    .click();
  const link =
    (await page.getByTestId("setup-code").locator("code").textContent()) ?? "";
  const ada = await (
    await browser.newContext({ ignoreHTTPSErrors: true })
  ).newPage();
  await ada.goto(link);
  await ada
    .getByLabel("Password", { exact: true })
    .fill("ada's own long password");
  await ada.getByLabel("The password again").fill("ada's own long password");
  await ada.getByRole("button", { name: "Continue" }).click();
  const adaSecret = (
    (await ada.getByTestId("authenticator-secret").textContent()) ?? ""
  ).replaceAll(" ", "");
  let adaStep = step();
  await ada.getByLabel("Code from the app").fill(code(adaSecret, adaStep));
  await ada.getByRole("button", { name: "Finish" }).click();
  await expect(
    ada.getByRole("heading", { name: "Your account is set up" }),
  ).toBeVisible();
  adaStep = await stepAfter(adaStep);
  await ada.getByRole("link", { name: "Sign in" }).click();
  await ada.getByLabel("User name").fill("ada");
  await ada.getByLabel("Password").fill("ada's own long password");
  await ada
    .getByLabel("Code from the authenticator app")
    .fill(code(adaSecret, adaStep));
  await ada.getByRole("button", { name: "Sign in" }).click();
  await expect(ada.getByRole("navigation", { name: "Sections" })).toBeVisible();

  // The inventory: Grace, an admin, defines a site, a room and a rack in
  // it. Ada, an engineer, enters a switch at a rack position, with its
  // purchase and a warranty ending within 60 days, which is flagged; she
  // retires a laptop, deletes an asset entered by mistake, finds
  // lab-metal's asset, and imports a spreadsheet. The history shows each
  // edit.
  await goTo(page, "Records", "Places");
  const addPlace = async (within: string, name: string, rack: boolean) => {
    await page.getByRole("combobox", { name: /^In/ }).selectOption(within);
    await page.getByRole("textbox", { name: "Name" }).fill(name);
    await page.getByRole("checkbox", { name: "A rack" }).setChecked(rack);
    await page.getByRole("button", { name: "Add the place" }).click();
  };
  await addPlace("The top", "Bucharest", false);
  await expect(page.getByTestId("place-Bucharest")).toBeVisible();
  await addPlace("Bucharest", "Room 2", false);
  await expect(page.getByTestId("place-Bucharest / Room 2")).toBeVisible();
  await addPlace("Bucharest / Room 2", "Rack A3", true);
  await expect(
    page.getByTestId("place-Bucharest / Room 2 / Rack A3"),
  ).toContainText("Rack A3, a rack of 42 units");
  await goTo(ada, "Records", "Places");
  await expect(ada.getByText(/Only admins define places/)).toBeVisible();
  await expect(ada.getByRole("button", { name: "Add the place" })).toHaveCount(
    0,
  );

  const ends = new Date(Date.now() + 30 * 86_400_000)
    .toISOString()
    .slice(0, 10);
  const addAsset = async (fields: Record<string, string>) => {
    await goTo(ada, "Records", "Inventory");
    for (const [label, value] of Object.entries(fields)) {
      const select = ada.getByRole("combobox", {
        name: new RegExp(`^${label}`),
      });
      if ((await select.count()) > 0) {
        await select.selectOption(value);
      } else {
        await ada.getByLabel(label, { exact: true }).fill(value);
      }
    }
    await ada.getByRole("button", { name: "Add the asset" }).click();
    await expect(
      ada.getByRole("heading", { name: fields.Name, exact: true }),
    ).toBeVisible();
  };
  await addAsset({
    Name: "Core switch",
    Kind: "switch",
    "Asset tag": "IT-0042",
    Place: "Bucharest / Room 2 / Rack A3",
  });
  await ada.getByLabel("Lowest rack unit").fill("40");
  await ada.getByLabel("Rack units taken").fill("1");
  await ada.getByLabel("Supplier").fill("Example Supply");
  await ada.getByLabel("Purchase date").fill("2026-01-15");
  await ada.getByLabel("Price").fill("1299.50");
  await ada.getByLabel("Currency").fill("EUR");
  await ada.getByLabel("Warranty end").fill(ends);
  await ada.getByRole("button", { name: "Save the asset" }).click();
  await expect(ada.getByTestId("asset-summary")).toHaveText(
    `switch; in use; Bucharest / Room 2 / Rack A3, unit 40; warranty ends ${ends}, soon`,
  );

  // The warranty's flag waits on the Flags page, on the switch. Ada
  // acknowledges it with a note: it waits apart, and counts no more. Grace,
  // an admin, withdraws the acknowledgment, and it is new again.
  const warrantyText = `The warranty of Core switch (IT-0042) ends on ${ends}.`;
  await goTo(ada, "Flags");
  const adaNew = ada
    .getByRole("region", { name: "New" })
    .getByRole("listitem")
    .filter({ hasText: warrantyText });
  await expect(adaNew).toContainText("on Core switch");
  await adaNew.getByRole("button", { name: "Acknowledge" }).click();
  const panel = ada.getByRole("dialog", { name: warrantyText });
  await panel.getByLabel(/^Note/).fill("The renewal is ordered.");
  await panel.getByRole("button", { name: "Acknowledge" }).click();
  await expect(panel).toHaveCount(0);
  await expect(
    ada
      .getByRole("region", { name: "Acknowledged, until their condition ends" })
      .getByRole("listitem")
      .filter({ hasText: warrantyText }),
  ).toContainText(/Acknowledged by Ada Example .*: “The renewal is ordered\.”/);
  await goTo(page, "Flags");
  await page
    .getByRole("region", { name: "Acknowledged, until their condition ends" })
    .getByRole("listitem")
    .filter({ hasText: warrantyText })
    .getByRole("button", { name: "Withdraw" })
    .click();
  await expect(
    page
      .getByRole("region", { name: "New" })
      .getByRole("listitem")
      .filter({ hasText: warrantyText }),
  ).toBeVisible();

  await addAsset({ Name: "Old laptop", Kind: "laptop" });
  await ada.getByRole("combobox", { name: /^State/ }).selectOption("retired");
  await ada.getByRole("button", { name: "Save the asset" }).click();
  await expect(ada.getByTestId("asset-summary")).toHaveText("laptop; retired");

  await addAsset({ Name: "Typo", Kind: "other" });
  await ada.getByRole("button", { name: "Delete this asset" }).click();
  await ada.getByRole("button", { name: "Delete Typo for good" }).click();
  await expect(ada.getByRole("heading", { name: "Inventory" })).toBeVisible();
  await expect(ada.getByTestId("asset-summary")).toHaveCount(0);
  await expect(ada.getByRole("link", { name: "Typo" })).toHaveCount(0);
  await expect(ada.getByRole("link", { name: "Old laptop" })).toBeVisible();

  // lab-metal is physical, so it has its asset, which Lanvoy created when
  // its interface was connected; the asset shows the hardware the
  // interface reads, and is never deleted.
  const metalRow = ada.getByRole("row").filter({ hasText: metalSerial });
  await expect(metalRow).toContainText("server");
  await metalRow.getByRole("link", { name: metalSerial }).first().click();
  await expect(ada.getByTestId("asset-summary")).toHaveText("server; in use");
  await expect(ada.getByTestId("disks")).toHaveText(
    "lanvoy-lab-metal.qcow2, 21 GB",
  );
  await expect(
    ada.getByRole("button", { name: "Delete this asset" }),
  ).toHaveCount(0);

  // Spreadsheets: Ada fills the empty spreadsheet with three new assets, an
  // update of the laptop's owner and a copy of lab-metal's serial number.
  // The import shows each row, and writes nothing until she confirms; then
  // the conflict stays unwritten. The retired assets, exported, import
  // back unchanged.
  const downloaded = async (link: string) => {
    const download = ada.waitForEvent("download");
    await ada.getByRole("link", { name: link }).click();
    return readFileSync(await (await download).path(), "utf8");
  };
  const importSheet = async (text: string, counts: string) => {
    await goTo(ada, "Records", "Inventory");
    await ada.getByRole("link", { name: "import a spreadsheet" }).click();
    await ada.getByLabel("Spreadsheet").setInputFiles({
      name: "assets.csv",
      mimeType: "text/csv",
      buffer: Buffer.from(text),
    });
    await expect(ada.getByTestId("import-counts")).toHaveText(counts);
  };
  await goTo(ada, "Records", "Inventory");
  const laptopID = (
    (await ada
      .getByRole("link", { name: "Old laptop" })
      .getAttribute("href")) ?? ""
  ).replace("/inventory/", "");
  await ada.getByRole("link", { name: "import a spreadsheet" }).click();
  const template = await downloaded("empty spreadsheet");
  expect(template.split("\r\n")[0]).toBe(
    "\ufeffid,tag,name,kind,maker,model,serial number,state,place,rack unit,rack units," +
      "owner,supplier,purchase date,price,currency,order reference,warranty end,warranty provider,notes",
  );
  const filled =
    template +
    [
      ",,Spare disk,disk,,,WD-E2E-1,spare,,,,,,,,,,,,",
      ",,Desk switch,switch,,,,,Bucharest/Room 2,,,,,,,,,,,",
      ",,Printer,other,,,,retired,,,,,,,,,,,,",
      `${laptopID},,Old laptop,laptop,,,,retired,,,,Lin Example,,,,,,,,`,
      `,,Copy,server,,,${metalSerial.toLowerCase()},,,,,,,,,,,,,`,
    ].join("\r\n");
  await importSheet(filled, "3 new, 1 updated, 0 unchanged, 1 in conflict.");
  await expect(ada.getByTestId("import-line-3")).toContainText(
    "place: Bucharest / Room 2",
  );
  await expect(ada.getByTestId("import-line-5")).toContainText(
    "owner: none → Lin Example",
  );
  await expect(ada.getByTestId("import-line-6")).toContainText(
    `the serial number ${metalSerial.toLowerCase()} is ${metalSerial}'s already`,
  );
  await goTo(page, "Records", "Inventory");
  await expect(page.getByRole("link", { name: "Old laptop" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Printer" })).toHaveCount(0);
  await ada.getByRole("button", { name: "Write 4 rows" }).click();
  await expect(ada.getByTestId("import-counts")).toHaveText(
    "Written: 3 new, 1 updated, 0 unchanged, 1 in conflict.",
  );
  await page.reload();
  await expect(page.getByRole("link", { name: "Printer" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Copy" })).toHaveCount(0);

  await goTo(ada, "Records", "Inventory");
  await ada
    .getByRole("combobox", { name: "Show state" })
    .selectOption("retired");
  await expect(ada.getByRole("link", { name: "Desk switch" })).toHaveCount(0);
  const retired = await downloaded("Export these");
  expect(retired).toContain(
    `${laptopID},,Old laptop,laptop,,,,retired,,,,Lin Example,`,
  );
  expect(retired).toContain(",Printer,other,");
  expect(retired.trimEnd().split("\r\n")).toHaveLength(3);
  await importSheet(retired, "0 new, 0 updated, 2 unchanged, 0 in conflict.");
  await expect(
    ada.getByRole("button", { name: "Write 0 rows" }),
  ).toBeDisabled();

  await goTo(page, "History");
  for (const edit of [
    "place Bucharest / Room 2 / Rack A3: none → a rack of 42 units in Bucharest / Room 2",
    "asset Core switch (IT-0042): none → switch, in use",
    "asset Core switch (IT-0042): rack position: none → units 40 to 40",
    `asset Core switch (IT-0042): warranty end: none → ${ends}`,
    "asset Old laptop: state: in use → retired",
    "asset Typo: other, in use → none",
    `asset ${metalSerial}: machine: none → ${metalSerial}`,
    "asset Printer: none → other, retired",
    "asset Old laptop: owner: none → Lin Example",
  ]) {
    await expect(
      page
        .getByRole("row")
        .filter({ hasText: "inventory edit" })
        .filter({ hasText: edit }),
    ).toHaveCount(1);
  }
  await expect(
    page
      .getByRole("row")
      .filter({ hasText: "flag acknowledged" })
      .filter({ hasText: `${warrantyText} Note: The renewal is ordered.` }),
  ).toHaveCount(1);
  await expect(
    page.getByRole("row").filter({ hasText: "acknowledgment withdrawn" }),
  ).toHaveCount(1);

  // Notes: Grace writes a note on lab-1, with a list and a block of code,
  // and Ada edits it; a line such as password= is warned about before it is
  // saved, and taken out. Grace's page shows Ada's version as it is saved.
  // The company's note goes on the Notes page; the command bar finds
  // lab-1's note by its words; the history keeps each version, by its
  // author, and opens it.
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1", exact: true }).click();
  const lab1Note = page.getByRole("region", { name: "Note", exact: true });
  await lab1Note.getByRole("button", { name: "Write a note" }).click();
  await lab1Note
    .getByLabel("Note on lab-1")
    .fill(
      "Runs the walk's services.\n\n- ask Grace before restarting it\n- its logs go to the journal\n\n```\nsudo systemctl status ssh\n```",
    );
  await lab1Note.getByRole("button", { name: "Save the note" }).click();
  await expect(lab1Note.getByRole("listitem")).toHaveCount(2);
  await expect(lab1Note.locator("pre")).toHaveText("sudo systemctl status ssh");
  await expect(lab1Note).toContainText("Version 1, saved by Grace Example");
  await goTo(ada, "Infrastructure", "Machines");
  await ada.getByRole("link", { name: "lab-1", exact: true }).click();
  const adaNote = ada.getByRole("region", { name: "Note", exact: true });
  await adaNote.getByRole("button", { name: "Edit the note" }).click();
  const adaField = adaNote.getByLabel("Note on lab-1");
  const before = await adaField.inputValue();
  await adaField.fill(`${before}\nThe console password=walk-2026`);
  await adaNote.getByRole("button", { name: "Save the note" }).click();
  const secretWarning = adaNote.getByRole("alert");
  await expect(secretWarning).toContainText(
    "only an admin can redact one later",
  );
  await expect(secretWarning).toContainText(
    "Line 9: a value given to “password”",
  );
  // Ada saves it anyway, then takes the password out; an admin redacts the
  // version that held it below.
  await secretWarning.getByRole("button", { name: "Save anyway" }).click();
  await expect(adaNote).toContainText("Version 2, saved by Ada Example");
  await adaNote.getByRole("button", { name: "Edit the note" }).click();
  await adaField.fill(`${before}\nThe console's password is in the vault.`);
  await adaNote.getByRole("button", { name: "Save the note" }).click();
  await expect(adaNote).toContainText("Version 3, saved by Ada Example");
  await expect(lab1Note).toContainText(
    "The console's password is in the vault.",
  );
  await expect(lab1Note).toContainText("Version 3, saved by Ada Example");
  await goTo(page, "Records", "Notes");
  const companyNote = page.getByRole("region", { name: "The company's note" });
  await companyNote.getByRole("button", { name: "Write a note" }).click();
  await companyNote
    .getByLabel("Note on the company")
    .fill("Escalate to Grace, then Lin.");
  await companyNote.getByRole("button", { name: "Save the note" }).click();
  await expect(companyNote).toContainText("Escalate to Grace, then Lin.");
  await expect(
    page.getByRole("article", { name: "The note on lab-1" }),
  ).toContainText("in the vault");
  await page.keyboard.press("Control+k");
  await page
    .getByRole("combobox", { name: "Search the model and the history" })
    .fill("IN THE VAULT");
  const foundNote = page
    .getByRole("dialog", { name: "Search" })
    .getByRole("group", { name: "Notes" })
    .getByRole("option")
    .first();
  await expect(foundNote).toContainText("lab-1");
  await expect(foundNote).toContainText(
    "The console's password is in the vault.",
  );
  await page.keyboard.press("Escape");
  await goTo(page, "History");
  await expect(
    page
      .getByRole("row")
      .filter({ hasText: "note edit" })
      .filter({ hasText: /Wrote a note on lab-1: 8 lines/ }),
  ).toContainText("Grace Example");
  const adaEdit = page
    .getByRole("row")
    .filter({ hasText: "note edit" })
    .filter({
      hasText:
        /Edited the note on lab-1: 9 lines, was 8, saved past a warning of a secret/,
    });
  await expect(adaEdit).toContainText("Ada Example");
  await adaEdit.getByRole("link", { name: "note edit" }).click();
  await expect(
    page.getByRole("heading", { name: "Version 2 of the note on lab-1" }),
  ).toBeVisible();
  await expect(page.getByText("The version before")).toBeVisible();

  // Scopes: Ada, an engineer without a scope on lab-1, needs approval to
  // change it; with the whole scope Grace gives her, she needs none; once
  // Grace marks lab-1, every change there needs approval again.
  const adaPreviewsAZone = async (zone: string) => {
    await goTo(ada, "Infrastructure", "Machines");
    await ada.getByRole("link", { name: "lab-1" }).click();
    await ada.getByLabel("New time zone").fill(zone);
    await ada.getByRole("button", { name: "Preview the change" }).click();
    await expect(ada.getByText(new RegExp(`to ${zone}`))).toBeVisible({
      timeout: 30_000,
    });
  };
  await adaPreviewsAZone("Europe/Paris");
  await expect(
    ada.getByText("it reaches outside its requester's scopes: lab-1"),
  ).toBeVisible();

  await goTo(page, "Lanvoy", "People");
  await page
    .getByRole("combobox", { name: /^Person/ })
    .selectOption({ label: "Ada Example (ada)" });
  await page
    .getByRole("combobox", { name: /^On/ })
    .selectOption({ label: "lab-1" });
  await page.getByRole("button", { name: "Preview giving the scope" }).click();
  await expect(
    page.getByText(/Give Ada Example \(ada\) the whole scope on lab-1/),
  ).toBeVisible();
  await approveOwn(page);
  await startAndSucceed(page);

  await adaPreviewsAZone("Europe/Paris");
  await expect(
    ada.getByText("An admin approves this change because:"),
  ).toHaveCount(0);
  await startAndSucceed(ada);

  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-1" }).click();
  await page
    .getByRole("button", { name: "Make every change need approval" })
    .click();
  await approveOwn(page);
  await startAndSucceed(page);
  await adaPreviewsAZone("Etc/UTC");
  await expect(
    ada.getByText("lab-1 needs approval for every change"),
  ).toBeVisible();
  await goTo(page, "Lanvoy", "People");

  await page
    .getByTestId("person-ada")
    .getByRole("button", { name: "Disable" })
    .click();
  await expect(
    page.getByText(/Disable the account ada of Ada Example/),
  ).toBeVisible();
  await approveOwn(page);
  await startAndSucceed(page);
  await ada.reload();
  await expect(ada.getByLabel("User name")).toBeVisible();

  // lab-pve, a lone Proxmox VE host Lanvoy does not reach yet, connected as
  // a cluster of one through its address, with the lab's key for it.
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByLabel("Address of a member").fill(labPVE);
  await page.getByLabel(/^User name for the members/).fill("debian");
  await page.getByLabel(/private key/).fill(readFileSync(labKey, "utf8"));
  await page
    .getByRole("button", { name: "Preview connecting the cluster" })
    .click();
  await expect(page.getByText(/Record the machine lab-pve/)).toBeVisible({
    timeout: 30_000,
  });
  await expect(
    page.getByText(/as a Proxmox VE cluster of one, ID [a-z2-7]{20}/),
  ).toBeVisible();
  await approveOwn(page);
  await startAndSucceed(page);
  await goTo(page, "Infrastructure", "Clusters");
  await expect(
    page.getByRole("row").filter({ hasText: "lab-pve" }),
  ).toContainText("1 of 1 member online");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  await expect(page.getByTestId("majority")).toHaveText(
    "held: a cluster of one",
  );
  await page
    .getByTestId("member-lab-pve")
    .getByRole("link", { name: "lab-pve" })
    .click();
  await expect(page.getByTestId("machine-cluster")).toHaveText(
    "A member of the cluster lab-pve, which knows it as lab-pve.",
  );

  // Debian 13's template, downloaded on the Catalog page, then a container
  // on lab-pve: Lanvoy suggests lab-pve, its only member, creates it from
  // that template, and signs in to it. lab-pve's storage, a folder, takes no
  // container snapshots, so a snapshot is refused with why; lab-pve's
  // maintenance is previewed; a copy of the container, shut down, is
  // previewed; the container stays, stopped, for the backups below. make
  // lab-cluster runs every action on storage that takes snapshots, and
  // maintenance on three members.
  await goTo(page, "Infrastructure", "Catalog");
  const debianTemplate = page.getByTestId("image-debian-13-template");
  if (!(await debianTemplate.textContent())?.includes("checked")) {
    await debianTemplate
      .getByRole("button", { name: "Download the Debian 13 template now" })
      .click();
  }
  await expect(debianTemplate).toContainText("checked", { timeout: 300_000 });
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  await page.getByLabel("Kind").selectOption({ label: "Container" });
  await page.getByLabel("Guest name").fill("web-ct");
  await page.getByLabel("Memory, in MiB").fill("256");
  await page.getByLabel("Disk, in GiB").fill("2");
  await expect(page.getByTestId("guest-room")).toContainText(
    "Lanvoy suggests lab-pve, with the only member that can hold it",
    { timeout: 30_000 },
  );
  await page
    .getByRole("button", { name: "Preview creating the guest" })
    .click();
  await expect(
    page.getByText(
      /Create the container web-ct on lab-pve, which Lanvoy suggests, with the only member that can hold it/,
    ),
  ).toBeVisible({ timeout: 30_000 });
  await expect(
    page.getByText(
      /Have lab-pve fetch Debian 13's template from Lanvoy into its storage local/,
    ),
  ).toBeVisible();
  await startAndSucceed(page, 600_000);
  const webCT = async () => {
    await goTo(page, "Infrastructure", "Machines");
    await page.getByRole("link", { name: "web-ct", exact: true }).click();
    await expect(page.getByTestId("guest-actions")).toBeVisible();
  };
  await webCT();
  await page.getByLabel("Snapshot name").fill("first");
  await page.getByRole("button", { name: "Preview taking a snapshot" }).click();
  await expect(
    page.getByText(
      "web-ct's disk is on local, which takes no snapshots, as Proxmox VE reports",
    ),
  ).toBeVisible({ timeout: 30_000 });
  // lab-pve's page shows its storage: local, the installer's folder,
  // available, holding web-ct. lab-pve, a cluster of one, has nowhere to move
  // web-ct: its maintenance waits for the choice to shut it down, then shows
  // it stopping.
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  const local = page.getByTestId("storage-local");
  await expect(local).toContainText("/var/lib/vz");
  await expect(local).toContainText("lab-pve: available");
  await expect(local.getByRole("link", { name: "web-ct" })).toBeVisible({
    timeout: 60_000,
  });
  const maintenance = page.getByTestId("maintenance-lab-pve");
  await maintenance
    .getByRole("button", { name: "Preview maintenance of lab-pve" })
    .click();
  await expect(maintenance.getByRole("alert")).toHaveText(
    "lab-pve holds guests that cannot move: web-ct (the cluster has no other member); choose to shut them down, or cancel",
    { timeout: 30_000 },
  );
  await maintenance.getByLabel("Shut down the guests that cannot move").check();
  await maintenance
    .getByRole("button", { name: "Preview maintenance of lab-pve" })
    .click();
  await expect(
    page.getByText(
      /Shut down the container web-ct through its cluster, since it cannot move off lab-pve \(the cluster has no other member\)/,
    ),
  ).toBeVisible({ timeout: 30_000 });
  await expect(
    page.getByText(
      "Mark lab-pve as in maintenance, so it takes no new guests; web-ct stays on it, shut down",
    ),
  ).toBeVisible();
  await webCT();
  await page.getByRole("button", { name: "Preview shutting down" }).click();
  await approveOwn(page);
  await startAndSucceed(page, 180_000);
  await webCT();
  await page.getByLabel("Copy's name").fill("web-ct2");
  await page.getByRole("button", { name: "Preview copying web-ct" }).click();
  await expect(
    page.getByText(
      /Copy the container web-ct whole as web-ct2 on lab-pve, while it is stopped: its disk onto local/,
    ),
  ).toBeVisible({ timeout: 30_000 });

  // A ZFS pool on lab-pve's two empty disks: Lanvoy suggests a mirror, with
  // its reason, creates it and adds it to the cluster; the page shows it
  // healthy, then it is destroyed. make lab-cluster replaces a disk.
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  const create = page.getByTestId("create-pool");
  await create
    .getByRole("checkbox", { name: /^\/dev\/vdb \(.*\), empty$/ })
    .check();
  await create
    .getByRole("checkbox", { name: /^\/dev\/vdc \(.*\), empty$/ })
    .check();
  await expect(
    create.getByRole("checkbox", { name: /^\/dev\/vda .*: its partition/ }),
  ).toBeDisabled();
  await expect(create.getByTestId("layout-reason")).toHaveText(
    "Mirrors serve random access quickly and rebuild fast after a failure, which suits guests' disks.",
  );
  await create.getByLabel("Pool name").fill("walk");
  await create
    .getByRole("button", { name: "Preview creating the pool" })
    .click();
  await expect(
    page.getByText(
      /Create the ZFS pool walk on lab-pve: a mirror of \/dev\/vdb .* and \/dev\/vdc .*, which Lanvoy suggests/,
    ),
  ).toBeVisible({ timeout: 30_000 });
  await approveOwn(page);
  await startAndSucceed(page, 180_000);
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  await expect(page.getByTestId("pool-lab-pve-walk")).toContainText("ONLINE");
  await expect(page.getByTestId("storage-walk")).toContainText(
    "lab-pve: available",
  );
  await page
    .getByRole("button", { name: "Preview destroying walk on lab-pve" })
    .click();
  await expect(
    page.getByText(/Destroy lab-pve's ZFS pool walk, wiping its disks/),
  ).toBeVisible({ timeout: 30_000 });
  await approveOwn(page);
  await startAndSucceed(page, 180_000);
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  await expect(page.getByTestId("storage-local")).toBeVisible();
  await expect(page.getByTestId("pool-lab-pve-walk")).toHaveCount(0);

  // lab-pve's own Proxmox Backup Server, connected as a backup server and
  // attached to its cluster, on a mirror of lab-pve's two other empty
  // disks, which stays out of the cluster's storage. lab-pve is a member of
  // the cluster it backs up, which the preview says and a flag keeps. The
  // key's printable copy opens once. make lab-cluster attaches a backup
  // server of its own, on lab-metal.
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  await create
    .getByRole("checkbox", { name: /^\/dev\/vdd \(.*\), empty$/ })
    .check();
  await create
    .getByRole("checkbox", { name: /^\/dev\/vde \(.*\), empty$/ })
    .check();
  await create.getByLabel("Pool name").fill("backup");
  await create
    .getByRole("checkbox", { name: "Add it to the cluster as storage" })
    .uncheck();
  await create
    .getByRole("button", { name: "Preview creating the pool" })
    .click();
  await approveOwn(page);
  await startAndSucceed(page, 180_000);
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  await page
    .getByRole("button", { name: "Preview connecting it as a backup server" })
    .click();
  await expect(
    page.getByText(
      /Create Lanvoy's own account on the Proxmox Backup Server 4\.\S+ of lab-pve, lanvoy@pam, with the Admin role and an API token, and trust its certificate alone, SHA-256 ([0-9a-f]{2}:){31}[0-9a-f]{2}/,
    ),
  ).toBeVisible({ timeout: 30_000 });
  await approveOwn(page);
  await startAndSucceed(page);
  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  const attach = page.getByTestId("attach-backup-server");
  await expect(attach.getByLabel("ZFS pool for the datastore")).toHaveValue("");
  await attach.getByRole("button", { name: "Preview attaching" }).click();
  await expect(
    page.getByText(
      "Create the ZFS dataset backup/datastore/lab-pve on lab-pve, mounted at /mnt/datastore/lab-pve",
    ),
  ).toBeVisible({ timeout: 30_000 });
  await expect(
    page.getByText(
      "Flag that lab-pve is a member of lab-pve, the cluster it backs up, so its backups would go down with it",
    ),
  ).toBeVisible();
  await approveOwn(page);
  await startAndSucceed(page, 180_000);
  await goTo(page, "Flags");
  await expect(
    page
      .getByRole("region", { name: "New" })
      .getByRole("listitem")
      .filter({
        hasText:
          /lab-pve, a backup server of the cluster lab-pve, is a member of that cluster/,
      }),
  ).toContainText("on lab-pve");

  // The other layers: web-ct among lab-pve's guests, lab-pve a physical
  // machine, the lab's subnet with its reserved range; lab-1's trace down to
  // that subnet.
  await goTo(page, "Layers", "Guests");
  await expect(
    page
      .getByRole("region", { name: "Proxmox VE cluster lab-pve" })
      .getByRole("row")
      .filter({ hasText: "web-ct" }),
  ).toContainText("lab-pve");
  await goTo(page, "Layers", "Bare metal");
  await expect(
    page.getByRole("row").filter({ hasText: "physical machine" }).first(),
  ).toBeVisible();
  await goTo(page, "Layers", "Network");
  await expect(
    page.getByRole("row").filter({ hasText: "192.168.150.0/24" }).first(),
  ).toContainText("100 reserved");
  await goTo(page, "Layers", "Operating systems");
  await page.getByRole("link", { name: "Trace lab-1" }).click();
  await expect(
    page
      .getByRole("list", { name: "The trace of lab-1" })
      .getByRole("listitem", { name: "Network" }),
  ).toContainText("192.168.150.0/24");
  // A note on the lab's subnet, from the address plan.
  await goTo(page, "Infrastructure", "Address plan");
  await page
    .getByRole("link", { name: "The trace and note of 192.168.150.0/24" })
    .click();
  const subnetNote = page.getByRole("region", { name: "Note", exact: true });
  await subnetNote.getByRole("button", { name: "Write a note" }).click();
  await subnetNote
    .getByLabel("Note on 192.168.150.0/24")
    .fill("The lab's network, from libvirt; its DHCP pool is reserved.");
  await subnetNote.getByRole("button", { name: "Save the note" }).click();
  await expect(subnetNote).toContainText("Version 1, saved by Grace Example");

  // Capacity: lab-pve's member with its processors and memory, a cluster of
  // one, which is not reckoned; its backup pool, and its datastore once the
  // backup server's next read finds it; and the lab's subnet, counted by what
  // Lanvoy can no longer hand out.
  await goTo(page, "Layers", "Capacity");
  await expect(
    page.getByTestId("capacity-lab-pve").getByRole("row").nth(2),
  ).toContainText(/^lab-pve\d+ given on \d+ cores.*given to running guests/);
  await expect(page.getByTestId("reckoning-lab-pve")).toHaveText(
    "A cluster of one: its guests have no other member to go to.",
  );
  await expect(
    page
      .getByTestId("pools")
      .getByRole("row")
      .filter({ hasText: "ZFS pool backup" }),
  ).toContainText("lab-pve, of lab-pve");
  await expect(
    page
      .getByTestId("pools")
      .getByRole("row")
      .filter({ hasText: "Datastore lab-pve" }),
  ).toBeVisible({ timeout: 60_000 });
  await expect(page.getByTestId("subnet-192.168.150.0/24")).toContainText(
    /\d+ of 254 used: \d+ assigned, 100 reserved, the gateway; \d+ left to hand out/,
  );

  // The documentation: its index by group, and each page, generated as it
  // opens and stamped so: lab-1's, with its addresses, what it runs on, its
  // note and its history; lab-pve's cluster, drawing web-ct on its member;
  // the address plan, drawing the lab's subnet with lab-1; the locations,
  // drawing the rack with Core switch; lab-pve as a backup server, with its
  // datastore; the subnet's; and Core switch's, at unit 40. A link in a page
  // leaves the frame for Lanvoy's own address.
  await goTo(page, "Records", "Documentation");
  const docIndex = page.getByRole("navigation", {
    name: "The documentation's pages",
  });
  await expect(docIndex.getByRole("region")).toHaveText([
    /^Company/,
    /^Clusters/,
    /^Machines in the cluster lab-pve/,
    /^Machines in no cluster/,
    /^Backup servers/,
    /^Subnets/,
    /^Assets/,
  ]);
  const doc = page.frameLocator('iframe[title^="The documentation\'s page"]');
  const openDoc = async (group: string, name: string) => {
    await docIndex
      .getByRole("region", { name: group, exact: true })
      .getByRole("link", { name, exact: true })
      .click();
    await expect(doc.getByRole("heading", { level: 1 })).toHaveText(name);
    await expect(doc.getByTestId("stamp")).toContainText(
      /^Generated on \d+ \w+ 20\d\d at \d\d:\d\d .* from Lanvoy's live model; not live\.$/,
    );
  };
  await expect(doc.getByRole("heading", { level: 1 })).toHaveText("Overview");
  await openDoc("Machines in no cluster", "lab-1");
  await expect(
    doc.getByRole("region", { name: "What Lanvoy read" }),
  ).toContainText(lab1);
  await expect(
    doc.getByRole("region", { name: "What it runs on" }),
  ).toContainText("192.168.150.0/24");
  await expect(doc.getByRole("region", { name: "Note" })).toContainText(
    "in the vault",
  );
  await expect(
    doc.getByRole("region", { name: "Recent history" }),
  ).toContainText("note edit");
  await openDoc("Clusters", "lab-pve");
  await expect(
    doc.locator("svg").filter({ hasText: "web-ct" }).first(),
  ).toContainText("Generated on");
  await openDoc("Company", "Address plan");
  await expect(
    doc.getByRole("region", { name: "The network diagram" }).locator("svg"),
  ).toContainText(/192\.168\.150\.0\/24.*lab-1/);
  await openDoc("Company", "Locations");
  await expect(
    doc.locator("svg").filter({ hasText: "Bucharest / Room 2 / Rack A3" }),
  ).toContainText("Core switch");
  await openDoc("Backup servers", "lab-pve");
  await expect(
    doc.getByRole("region", { name: "A backup server" }),
  ).toContainText("lab-pve");
  await openDoc("Subnets", "192.168.150.0/24");
  await expect(doc.getByRole("region", { name: "The plan" })).toContainText(
    "lab-1",
  );
  await openDoc("Assets", "Core switch");
  await expect(
    doc.getByRole("region", { name: "Entered facts" }),
  ).toContainText("units 40 to 40");
  await openDoc("Machines in no cluster", "lab-1");
  await doc
    .getByRole("region", { name: "What it runs on" })
    .getByRole("link", { name: "192.168.150.0/24" })
    .click();
  await expect(page).toHaveURL(/\/documentation\/subnet-\d+$/);
  await expect(doc.getByRole("heading", { level: 1 })).toHaveText(
    "192.168.150.0/24",
  );

  // The export: both archives download. The HTML bundle, unzipped, opens in
  // a browser cut off from the network, its links and diagrams working, and
  // prints to a PDF; the Markdown holds README.md and the diagrams; neither
  // holds the mail server's password Lanvoy keeps. Grace sets the daily
  // export up to lab-1 over SFTP, as the user docs, with Lanvoy's key and
  // lab-1's host key confirmed; Export now writes both archives there. The
  // folder made read-only, the export fails and is flagged; restored, the
  // flag clears.
  const exports = mkdtempSync(join(tmpdir(), "lanvoy-export-"));
  const saveDownload = async (button: string) => {
    const [file] = await Promise.all([
      page.waitForEvent("download"),
      page.getByRole("button", { name: button, exact: true }).click(),
    ]);
    const path = join(exports, file.suggestedFilename());
    await file.saveAs(path);
    execFileSync("python3", ["-m", "zipfile", "-e", path, exports]);
    return file.suggestedFilename().replace(/\.zip$/, "");
  };
  const bundleDir = join(exports, await saveDownload("Download as HTML"));
  const markdownDir = join(exports, await saveDownload("Download as Markdown"));
  expect(existsSync(join(markdownDir, "README.md"))).toBe(true);
  expect(existsSync(join(markdownDir, "plan-network.svg"))).toBe(true);
  for (const dir of [bundleDir, markdownDir]) {
    expect(
      execFileSync(
        "sh",
        ["-c", `grep -rl correct-horse-battery "${dir}" || true`],
        {
          encoding: "utf8",
        },
      ).trim(),
    ).toBe("");
  }
  const offline = await browser.newContext({ offline: true });
  const reader = await offline.newPage();
  await reader.goto(`file://${join(bundleDir, "index.html")}`);
  await expect(reader.getByRole("heading", { level: 1 })).toHaveText(
    "Overview",
  );
  await reader.getByRole("link", { name: "Address plan" }).first().click();
  await expect(reader.locator("svg").first()).toContainText("192.168.150.0/24");
  await reader.goto(`file://${join(bundleDir, "print.html")}`);
  const pdf = await reader.pdf();
  expect(pdf.subarray(0, 4).toString()).toBe("%PDF");
  expect(pdf.length).toBeGreaterThan(20_000);
  await offline.close();
  rmSync(exports, { recursive: true });

  await goTo(page, "Lanvoy", "Documentation export");
  const exportKey = (await page.getByTestId("export-key").textContent()) ?? "";
  onLab1With(
    "sudo useradd -m docs && sudo install -d -m 700 -o docs -g docs /home/docs/.ssh /home/docs/lanvoy && " +
      "sudo tee /home/docs/.ssh/authorized_keys >/dev/null && sudo chown docs:docs /home/docs/.ssh/authorized_keys",
    exportKey + "\n",
  );
  await page.getByLabel("File server, such as files.example.com").fill(lab1);
  await page.getByLabel("User", { exact: true }).fill("docs");
  await page.getByLabel(/^Folder/).fill("lanvoy");
  await page.getByRole("button", { name: "Read the host key" }).click();
  const shownKey =
    (await page.getByTestId("export-host-key").textContent()) ?? "";
  expect(
    onLab1With(
      "for k in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf $k; done",
    ),
  ).toContain(shownKey);
  await page
    .getByLabel(new RegExp(`^${lab1.replace(/\./g, "\\.")}'s host key is`))
    .check();
  await page.getByRole("button", { name: "Preview", exact: true }).click();
  await expect(
    page.getByText(
      new RegExp(
        `^Export the documentation every day at 02:30 to sftp://docs@${lab1.replace(/\./g, "\\.")}:22, in lanvoy`,
      ),
    ),
  ).toBeVisible({ timeout: 30_000 });
  await approveOwn(page);
  await startAndSucceed(page);
  await goTo(page, "Lanvoy", "Documentation export");
  await page.getByRole("button", { name: "Export now" }).click();
  await expect(page.getByText("Written.")).toBeVisible({ timeout: 120_000 });
  expect(onLab1With("sudo ls /home/docs/lanvoy")).toMatch(
    /lanvoy-documentation-\d{4}-\d\d-\d\d-markdown\.zip\s+lanvoy-documentation-\d{4}-\d\d-\d\d\.zip/,
  );
  onLab1With("sudo chmod 500 /home/docs/lanvoy");
  await page.getByRole("button", { name: "Export now" }).click();
  await expect(page.getByRole("alert")).toContainText(/permission denied/i, {
    timeout: 120_000,
  });
  await goTo(page, "Flags");
  const exportFlag = page
    .getByRole("region", { name: "New" })
    .getByRole("listitem")
    .filter({ hasText: /^.*The documentation export to sftp:\/\/docs@/ });
  await expect(exportFlag).toContainText("on Lanvoy's documentation export");
  onLab1With("sudo chmod 700 /home/docs/lanvoy");
  await goTo(page, "Lanvoy", "Documentation export");
  await page.getByRole("button", { name: "Export now" }).click();
  await expect(page.getByText("Written.")).toBeVisible({ timeout: 120_000 });
  await goTo(page, "Flags");
  await expect(exportFlag).toHaveCount(0);

  // Replacing a name: Ada, disabled, gives way to the label offered. The
  // preview names her as she was; once it ran, every page names the label,
  // lab-1's account has the user name of her number, the fresh export
  // replaced the earlier ones, the documentation holds the label, and no file
  // of the walk's database holds her name. What people typed stays theirs,
  // so the walk types no one's name where Lanvoy does not name people.
  onLab1With(
    "sudo -u docs touch /home/docs/lanvoy/lanvoy-documentation-2026-01-01.zip /home/docs/lanvoy/lanvoy-documentation-2026-01-01-markdown.zip",
  );
  await goTo(page, "Lanvoy", "People");
  await page
    .getByTestId("person-ada")
    .getByRole("button", { name: "Replace the name" })
    .click();
  const labelBox = page.getByRole("textbox", { name: "Label" });
  await expect(labelBox).toHaveValue(/^former engineer \d+$/);
  const label = await labelBox.inputValue();
  const former = `former${label.split(" ").pop() ?? ""}`;
  await page.getByRole("button", { name: "Preview the replacement" }).click();
  await expect(
    page.getByText(
      `Replace the name of Ada Example with the label "${label}", and the user name ada with ${former}, removing their SSH keys`,
    ),
  ).toBeVisible();
  await expect(
    page.getByText(
      new RegExp(`^Rename the account of Ada Example on lab-1 to ${former},`),
    ),
  ).toBeVisible();
  await expect(
    page.getByText(/^Rewrite the tables that held the name/),
  ).toBeVisible();
  await expect(
    page.getByText(
      /^Write a fresh export of the documentation to sftp:\/\/docs@/,
    ),
  ).toBeVisible();
  await approveOwn(page);
  await startAndSucceed(page, 120_000);
  await expect(
    page.getByText(
      `Replace the name of ${label} with the label "${label}", and the user name ${former} with ${former}, removing their SSH keys`,
    ),
  ).toBeVisible();
  await goTo(page, "Lanvoy", "People");
  await expect(page.getByTestId(`person-${former}`)).toContainText(
    "disabled for good, its name replaced",
  );
  await expect(page.getByTestId("person-ada")).toHaveCount(0);
  await goTo(page, "History");
  await expect(
    page
      .getByRole("row")
      .filter({ hasText: `Replace the name of ${label} with the label` }),
  ).toHaveCount(1);
  await expect(page.getByRole("main")).not.toContainText(/Ada Example|\bada\b/);
  expect(
    onLab1With(
      `getent passwd ${former} | cut -d: -f5,6; getent passwd ada || echo no ada; test -e /home/ada || echo no home of ada`,
    ),
  ).toBe(`${former} (Lanvoy):/home/${former}\nno ada\nno home of ada\n`);
  expect(onLab1With("sudo ls /home/docs/lanvoy")).not.toContain("2026-01-01");
  await goTo(page, "Records", "Documentation");
  const afterDir = mkdtempSync(join(tmpdir(), "lanvoy-replaced-"));
  const [afterFile] = await Promise.all([
    page.waitForEvent("download"),
    page.getByRole("button", { name: "Download as HTML", exact: true }).click(),
  ]);
  const afterZip = join(afterDir, afterFile.suggestedFilename());
  await afterFile.saveAs(afterZip);
  execFileSync("python3", ["-m", "zipfile", "-e", afterZip, afterDir]);
  expect(
    execFileSync(
      "sh",
      ["-c", `grep -rlE "Ada Example|\\bada\\b" "${afterDir}" || true`],
      {
        encoding: "utf8",
      },
    ).trim(),
  ).toBe("");
  expect(
    execFileSync("sh", ["-c", `grep -rlF "${label}" "${afterDir}" || true`], {
      encoding: "utf8",
    }).trim(),
  ).not.toBe("");
  rmSync(afterDir, { recursive: true });
  expect(
    execFileSync(
      "docker",
      [
        "compose",
        "-f",
        "../compose.yaml",
        "exec",
        "-T",
        "postgres",
        "sh",
        "-c",
        "base=$PGDATA/base/$(psql -U postgres -tAc \"SELECT oid FROM pg_database WHERE datname = 'lanvoy_e2e'\"); " +
          "grep -rlaF 'Ada Example' \"$base\" || true",
      ],
      { encoding: "utf8" },
    ).trim(),
  ).toBe("");

  // Redacting a note's version: Ada's version 2 of lab-1's note, which she
  // saved past the warning with the console's password, gives way to a line
  // naming the change, its author and time kept. The password is then in no
  // file of the walk's database, and a fresh export replaced the earlier
  // ones again.
  onLab1With(
    "sudo -u docs touch /home/docs/lanvoy/lanvoy-documentation-2026-01-02.zip",
  );
  const heldVersion = async () => {
    await goTo(page, "History");
    await page
      .getByRole("listbox", { name: "Kinds" })
      .selectOption(["note edit"]);
    await page.getByRole("button", { name: "Filter" }).click();
    await page
      .getByRole("row")
      .filter({ hasText: /lab-1: 9 lines, was 8, saved past a warning/ })
      .getByRole("link", { name: "note edit" })
      .click();
    await expect(
      page.getByRole("heading", { name: "Version 2 of the note on lab-1" }),
    ).toBeVisible();
  };
  await heldVersion();
  await expect(page.getByRole("main")).toContainText("password=walk-2026");
  await page.getByRole("button", { name: "Preview the redaction" }).click();
  await expect(
    page.getByText(
      /^Redact version 2 of the note on lab-1, saved by former engineer \d+ on .*must still be changed wherever it is used/,
    ),
  ).toBeVisible();
  await expect(
    page.getByText(/^Rewrite the tables that held the text/),
  ).toBeVisible();
  await approveOwn(page);
  await startAndSucceed(page, 120_000);
  await heldVersion();
  await expect(page.getByTestId("redacted")).toContainText(
    "Redacted, as change",
  );
  await expect(page.getByRole("main")).not.toContainText("walk-2026");
  await expect(
    page.getByRole("button", { name: "Preview the redaction" }),
  ).toHaveCount(0);
  expect(onLab1With("sudo ls /home/docs/lanvoy")).not.toContain("2026-01-02");
  expect(
    execFileSync(
      "docker",
      [
        "compose",
        "-f",
        "../compose.yaml",
        "exec",
        "-T",
        "postgres",
        "sh",
        "-c",
        "base=$PGDATA/base/$(psql -U postgres -tAc \"SELECT oid FROM pg_database WHERE datname = 'lanvoy_e2e'\"); " +
          "grep -rlaF 'walk-2026' \"$base\" || true",
      ],
      { encoding: "utf8" },
    ).trim(),
  ).toBe("");
  // Lanvoy holds no session open on lab-1 once an export is written; then
  // docs's login ends, and docs goes.
  onLab1With(
    "for _ in $(seq 20); do pgrep -u docs -f 'sshd|sftp-server' >/dev/null || exit 0; sleep 0.5; done; " +
      "echo 'a session of docs stays open:'; ps -o pid,args -u docs; exit 1",
  );
  onLab1With(
    "sudo loginctl terminate-user docs 2>/dev/null; " +
      "for _ in $(seq 30); do sudo pkill -KILL -u docs; sudo userdel -r docs 2>/dev/null && exit 0; sleep 1; done; sudo userdel -r docs",
  );

  await goTo(page, "Infrastructure", "Machines");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  await expect(page.getByTestId("backup-attachment")).toContainText(
    "Attached to the cluster lab-pve as the storage lab-pve, in the datastore lab-pve",
  );
  await expect(page.getByTestId("backup-server")).toContainText(
    "the cluster lab-pve",
  );
  await page
    .getByRole("button", { name: "Open the printable copy of the key" })
    .click();
  const copy = page.getByTestId("key-copy");
  await expect(copy.getByTestId("key-text")).toContainText('"kdf": null');
  await expect(copy.getByTestId("key-fingerprint")).toHaveText(
    /^([0-9a-f]{2}:){31}[0-9a-f]{2}$/,
  );
  await expect(
    copy.getByRole("img", { name: "The key as a QR code" }),
  ).toBeVisible();
  await copy.getByRole("button", { name: "I have kept it" }).click();
  await expect(page.getByTestId("backup-attachment")).toContainText(
    "its printable copy was opened by Grace Example",
  );
  await expect(
    page.getByRole("button", { name: "Open the printable copy of the key" }),
  ).toHaveCount(0);

  // web-ct, in no job, gets a job of its own, which backs it up at once,
  // encrypted; its page lists the backup, and restoring it over itself
  // needs approval. Deleting web-ct takes it out of the job, which goes, and
  // its backup stays. make lab-cluster runs a job on its schedule, verifies
  // its backups and restores a guest as new.
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  await expect(page.getByTestId("unprotected-guests")).toContainText("web-ct");
  const job = page.getByTestId("set-up-job");
  await job.getByLabel("Name").fill("walk");
  await job
    .getByRole("combobox", { name: "Guests", exact: true })
    .selectOption("guests");
  await job.getByLabel("web-ct").check();
  await job.getByRole("button", { name: "Preview setting up" }).click();
  await expect(
    page.getByText(
      /Set up the backup job walk on lab-pve: back up web-ct to the storage lab-pve, on lab-pve, every day at 01:00 \(/,
    ),
  ).toBeVisible({ timeout: 30_000 });
  await approveOwn(page);
  await startAndSucceed(page);
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  await expect(page.getByTestId("backup-job-walk")).toContainText(
    "every day at 01:00",
  );
  await page
    .getByRole("button", { name: "Preview backing up walk now" })
    .click();
  await expect(
    page.getByText(/Back up web-ct on lab-pve now, as the job walk does/),
  ).toBeVisible({ timeout: 30_000 });
  await startAndSucceed(page, 300_000);
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  await expect(page.getByTestId("backup-runs")).toContainText(
    "walklab-pveLanvoy, at onceweb-ct backed up",
    { timeout: 60_000 },
  );
  await webCT();
  const backups = page.locator('[data-testid^="guest-backups-"]');
  await expect(backups.getByRole("row").nth(1)).toContainText(
    "lab-pve, on lab-pvewalk",
    { timeout: 60_000 },
  );
  await expect(backups.getByRole("row").nth(1)).toContainText("yes");
  await backups
    .getByRole("button", {
      name: /^Preview restoring web-ct over itself from /,
    })
    .click();
  await expect(
    page.getByText(
      /Restore the container web-ct over itself from its backup of .* on lab-pve, its disks onto local/,
    ),
  ).toBeVisible({ timeout: 30_000 });
  await approveOwn(page);
  await startAndSucceed(page, 300_000);
  await webCT();
  await page
    .getByRole("button", { name: "Preview deleting web-ct with its disks" })
    .click();
  await approveOwn(page);
  await startAndSucceed(page, 180_000);
  await goTo(page, "Infrastructure", "Clusters");
  await page.getByRole("link", { name: "lab-pve", exact: true }).click();
  await expect(page.getByTestId("backup-job-walk")).toHaveCount(0);
  await expect(page.getByTestId("backed-up-web-ct")).toContainText(
    "web-ct, deleted",
    { timeout: 60_000 },
  );

  // Lanvoy emailed its act-now flags, which no one acknowledged, to the
  // lab's mail server, with a link to its Flags page.
  const flagEmails = (await inbox()).filter((e) =>
    e.Subject.endsWith(" to act on now"),
  );
  expect(flagEmails.length).toBeGreaterThan(0);
  const emailed = await Promise.all(flagEmails.map((e) => emailText(e.ID)));
  expect(emailed.join("\n")).toContain(
    "Lanvoy is not backed up: no backup destination is set.",
  );
  expect(emailed.join("\n")).toContain("https://192.168.150.1:8444/flags");

  // The history, filtered by person: Grace's changes, approvals and runs.
  await goTo(page, "History");
  await page.getByLabel("Person").selectOption({ label: "Grace Example" });
  await page.getByRole("button", { name: "Filter" }).click();
  await expect(page).toHaveURL(/person=1/);
  for (const kind of ["access change", "self-approval", "run", "change"]) {
    await expect(
      page.getByRole("row").filter({ hasText: kind }).first(),
    ).toBeVisible();
  }

  // By thing and kind: lab-1, picked by searching for it, and its runs.
  await page
    .getByRole("searchbox", { name: "Find a machine, cluster or asset" })
    .fill("lab-1");
  await page
    .getByRole("list", { name: "Things found" })
    .getByRole("button", { name: /^lab-1,/ })
    .click();
  await page.getByRole("listbox", { name: "Kinds" }).selectOption(["run"]);
  await page.getByRole("button", { name: "Filter" }).click();
  await expect(page).toHaveURL(/thing=machine%3A\d+/);
  await expect(page).toHaveURL(/kind=[^&]*run/);
  await expect(
    page.getByRole("row").filter({ hasText: "run" }).first(),
  ).toBeVisible();
  await expect(page.getByRole("row").filter({ hasText: "change" })).toHaveCount(
    0,
  );
  // The renamed account goes, so a walk on the same lab finds no user of
  // that name.
  onLab1With(
    `sudo userdel --remove ${former}; sudo rm -f /etc/sudoers.d/lanvoy-user-${former} /etc/ssh/lanvoy-principals/${former}`,
  );
});
