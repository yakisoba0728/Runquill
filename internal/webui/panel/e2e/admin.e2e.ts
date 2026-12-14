// Phase 4: sign-in reasons and the administration screens (settings, team, API tokens, audit, backups, migration) in
// live mode against the Go demo server's page and CSP, with /api/* answered here (e2e/live.ts).
import { expect, test, type Page } from "@playwright/test";
import { startLive, text, watchPage } from "./live";

// A no-op until watchPage runs, so a beforeEach that fails first reports its own error, not "check is not a function";
// reset each time so a failed setup never checks the previous test's page.
let check = () => {};
test.beforeEach(async ({ page }) => {
  check = () => {};
  check = await watchPage(page);
});
test.afterEach(() => check());

// The toast itself: Stratum 0.5 also keeps a copy of the text in a live region inside the same landmark.
const toast = (page: Page, message: string | RegExp) => page.getByRole("region", { name: "Notifications" }).locator(".toast-message").filter({ hasText: message });
const confirmDialog = (page: Page) => page.getByRole("alertdialog");
const saveBar = (page: Page) => page.getByRole("region", { name: "Unsaved changes" });
const adminTabs = (page: Page) => page.getByRole("navigation", { name: "Administration" });

const settings = (revision = 3) => ({
  backend: "docker",
  webhook_enabled: true,
  runner_images: [{ label: "ubuntu22.04" }, { label: "debian13" }],
  policy: {
    revision,
    slot_limit: 4,
    poll_interval: "30s",
    runner_image: "ghcr.io/yakisoba0728/runquill-runner:v0.3.3",
    docker_hosts: ["local", "agent://edge-1"],
    host_limits: { local: 2 },
    worker_pools: {
      build: { hosts: ["local"], repositories: null, cpus: 2, memory_mib: 4096, image: "", cache: true, cache_writes: "default_branch", max_per_repository: 3 },
    },
  },
});

test.describe("sign-in", () => {
  for (const [code, message] of [
    ["expired", "Your sign-in expired. Continue with GitHub to try again."],
    ["cancelled", "Sign-in was cancelled or already used. Continue with GitHub to try again."],
    ["github", "Could not verify the GitHub login. Try again."],
    ["not_enrolled", "Your GitHub account is not enrolled in this Runquill panel."],
    ["unavailable", "Could not start a panel session."],
  ]) {
    test(`the ${code} reason shows once`, async ({ page }) => {
      await startLive(page);
      await page.route("**/api/me", (route) => text(route, 401, "Sign in to continue."));
      await page.goto("./?signin=" + code);
      await expect(page.getByRole("alert")).toHaveText(message);
      expect(new URL(page.url()).search).toBe("");
      await page.reload();
      await expect(page.getByRole("heading", { name: "Sign in to Runquill" })).toBeVisible();
      await expect(page.getByRole("alert")).toHaveCount(0);
    });
  }

  test("an unknown reason is ignored", async ({ page }) => {
    await startLive(page);
    await page.route("**/api/me", (route) => text(route, 401, "Sign in to continue."));
    await page.goto("./?signin=nope");
    await expect(page.getByRole("heading", { name: "Sign in to Runquill" })).toBeVisible();
    await expect(page.getByRole("alert")).toHaveCount(0);
  });
});

test.describe("settings", () => {
  test("unsaved changes: leaving shakes the bar, staying keeps the edit, discard and leave goes on", async ({ page }) => {
    await startLive(page, "admin");
    await page.route("**/api/settings", (route) => route.fulfill({ json: settings() }));
    await page.goto("./#/admin/settings");
    const limit = page.getByRole("spinbutton", { name: "Fleet slot limit" });
    await limit.fill("6");
    await expect(saveBar(page)).toContainText("Unsaved changes: 1");

    // A nav link or another administration tab: the move is undone and the bar says why.
    await adminTabs(page).getByRole("link", { name: "Audit log" }).click();
    await expect(saveBar(page)).toContainText("Unsaved changes (1) kept you here.");
    await expect(page).toHaveURL(/#\/admin\/settings$/);
    await page.getByRole("link", { name: "Jobs" }).click();
    await expect(saveBar(page)).toContainText("Unsaved changes (1) kept you here.");
    await expect(page).toHaveURL(/#\/admin\/settings$/);
    await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();

    // The palette and Back are held the same way; the edit stays.
    await page.keyboard.press("ControlOrMeta+k");
    await page.getByRole("combobox", { name: "Commands" }).fill("go to usage");
    await page.getByRole("option", { name: "Go to Usage" }).click();
    await expect(page).toHaveURL(/#\/admin\/settings$/);
    await page.goBack();
    await expect(page).toHaveURL(/#\/admin\/settings$/);
    await expect(limit).toHaveValue("6");

    // Staying and editing again clears the warning; leaving again offers discard.
    await limit.fill("7");
    await expect(saveBar(page)).toContainText("Unsaved changes: 1");
    await expect(saveBar(page)).not.toContainText("kept you here");
    await page.getByRole("link", { name: /^Hosts( |$)/ }).click();
    await saveBar(page).getByRole("button", { name: "Discard and leave" }).click();
    await expect(page).toHaveURL(/#\/infra\/hosts$/);
    await expect(page.getByRole("heading", { level: 1, name: "Hosts" })).toBeVisible();
  });

  test("save round trip keeps fields the editor does not show; a server refusal keeps the edits", async ({ page }) => {
    const live = await startLive(page, "admin");
    const bodies: Record<string, unknown>[] = [];
    let refuse = true;
    await page.route("**/api/settings", (route) => {
      if (route.request().method() === "GET") return route.fulfill({ json: settings() });
      bodies.push(route.request().postDataJSON());
      if (refuse) return text(route, 400, "worker pool build: warm runners cannot be combined with a shared build cache");
      const saved = settings(4);
      saved.policy.slot_limit = 6;
      return route.fulfill({ json: saved });
    });
    await page.goto("./#/admin/settings");
    await page.getByRole("spinbutton", { name: "Fleet slot limit" }).fill("6");
    await page.getByRole("spinbutton", { name: "Warm runners per host" }).fill("2");
    await expect(saveBar(page)).toContainText("Unsaved changes: 2");
    await saveBar(page).getByRole("button", { name: "Save" }).click();
    await expect(saveBar(page)).toContainText("Not saved: worker pool build: warm runners cannot be combined with a shared build cache");
    await expect(page.getByRole("spinbutton", { name: "Warm runners per host" })).toHaveValue("2");
    expect(bodies[0]).toMatchObject({
      revision: 3, slot_limit: 6, docker_hosts: ["local", "agent://edge-1"], host_limits: { local: 2 },
      worker_pools: { build: { warm: 2, cache: true, cache_writes: "default_branch", max_per_repository: 3, repositories: null } },
    });
    expect((bodies[0].worker_pools as { build: object }).build).not.toHaveProperty("privileged");

    refuse = false;
    await page.getByRole("spinbutton", { name: "Warm runners per host" }).fill("");
    await page.keyboard.press("ControlOrMeta+s");
    await expect(saveBar(page)).toContainText("Settings saved.");
    await expect(saveBar(page)).toBeHidden();
    await expect(page.getByRole("spinbutton", { name: "Fleet slot limit" })).toHaveValue("6");
    expect(bodies[1]).toMatchObject({ revision: 3, slot_limit: 6 });
    // Saved: nothing holds the next move.
    await page.getByRole("link", { name: "Jobs" }).click();
    await expect(page).toHaveURL(/#\/jobs$/);
    expect(live.requests.filter((request) => request.method() === "PUT")).toHaveLength(2);
  });

  test("the experimental runtime field picks Sysbox and saves it", async ({ page }) => {
    await startLive(page, "admin");
    const bodies: Record<string, unknown>[] = [];
    await page.route("**/api/settings", (route) => {
      if (route.request().method() === "GET") return route.fulfill({ json: settings() });
      bodies.push(route.request().postDataJSON());
      return text(route, 400, 'worker pool "build": the sysbox-runc runtime needs a rootful Docker engine, but host "local" is rootless');
    });
    await page.goto("./#/admin/settings");
    const runtime = page.getByRole("combobox", { name: /^Container runtime/ });
    await expect(runtime).toContainText("Engine default");
    await expect(page.locator("label", { has: page.getByText("Experimental", { exact: true }) }).first()).toContainText("Container runtime");
    await runtime.click();
    await page.getByRole("option", { name: /^sysbox-runc/ }).click();
    await expect(saveBar(page)).toContainText("Unsaved changes: 1");
    await page.keyboard.press("ControlOrMeta+s");
    await expect(saveBar(page)).toContainText('Not saved: worker pool "build": the sysbox-runc runtime needs a rootful Docker engine');
    expect((bodies[0].worker_pools as Record<string, unknown>).build).toMatchObject({ runtime: "sysbox-runc" });
  });

  test("the experimental egress allowlist turns on, takes hosts and saves them", async ({ page }) => {
    await startLive(page, "admin");
    const bodies: Record<string, unknown>[] = [];
    await page.route("**/api/settings", (route) => {
      if (route.request().method() === "GET") return route.fulfill({ json: settings() });
      bodies.push(route.request().postDataJSON());
      return text(route, 400, 'worker pool "build": invalid egress host "bad_host": use a host name such as registry.npmjs.org, a wildcard such as *.docker.io, or an IP address');
    });
    await page.goto("./#/admin/settings");
    const allow = page.getByRole("textbox", { name: /^Egress allowlist/ });
    await expect(allow).toBeDisabled();
    await expect(page.locator("label", { has: page.getByText("Experimental", { exact: true }) }).last()).toContainText("Egress allowlist");
    await page.getByRole("checkbox", { name: "Limit runner egress" }).click();
    await allow.fill("registry.npmjs.org\n*.docker.io\nbad_host");
    await expect(saveBar(page)).toContainText("Unsaved changes: 1");
    await page.keyboard.press("ControlOrMeta+s");
    await expect(saveBar(page)).toContainText('Not saved: worker pool "build": invalid egress host "bad_host"');
    expect((bodies[0].worker_pools as Record<string, unknown>).build).toMatchObject({ egress: { allow: ["registry.npmjs.org", "*.docker.io", "bad_host"] } });
  });

  test("kept Docker images turn on with their numbers and save", async ({ page }) => {
    await startLive(page, "admin");
    const bodies: Record<string, unknown>[] = [];
    await page.route("**/api/settings", (route) => {
      if (route.request().method() === "GET") return route.fulfill({ json: settings() });
      bodies.push(route.request().postDataJSON());
      return text(route, 400, 'worker pool "build": docker_store needs Docker, but host "local" uses podman');
    });
    await page.goto("./#/admin/settings");
    const stores = page.getByRole("spinbutton", { name: "Docker stores per repository and host" });
    await expect(stores).toBeDisabled();
    await page.getByRole("checkbox", { name: "Keep Docker images between jobs" }).click();
    await expect(stores).toBeEnabled();
    await stores.fill("3");
    await page.getByRole("spinbutton", { name: "Docker store size limit (GB)" }).fill("50");
    await expect(saveBar(page)).toContainText("Unsaved changes: 1");
    await page.keyboard.press("ControlOrMeta+s");
    await expect(saveBar(page)).toContainText('Not saved: worker pool "build": docker_store needs Docker, but host "local" uses podman');
    expect((bodies[0].worker_pools as Record<string, unknown>).build).toMatchObject({
      docker_store: true, docker_store_volumes: 3, docker_store_max_gb: 50, cache: true, cache_writes: "default_branch",
    });
  });

  test("a native check stops the save before any request", async ({ page }) => {
    const live = await startLive(page, "admin");
    await page.route("**/api/settings", (route) => route.fulfill({ json: settings() }));
    await page.goto("./#/admin/settings");
    await page.getByRole("button", { name: "Add pool" }).click();
    await expect(page.getByRole("textbox", { name: "Pool name" }).last()).toBeFocused();
    await page.getByRole("textbox", { name: "Pool name" }).last().fill("Bad Name");
    await saveBar(page).getByRole("button", { name: "Save" }).click();
    await expect(page.getByRole("textbox", { name: "Pool name" }).last()).toBeFocused();
    expect(live.requests.filter((request) => request.method() === "PUT")).toHaveLength(0);
  });
});

test.describe("warm schedule", () => {
  test("a window is added, saved with its time zone, refused with the server's reason and removed by keyboard", async ({ page }) => {
    await startLive(page, "admin");
    const bodies: Record<string, unknown>[] = [];
    await page.route("**/api/settings", (route) => {
      if (route.request().method() === "GET") return route.fulfill({ json: settings() });
      bodies.push(route.request().postDataJSON());
      return text(route, 400, 'worker pool "build": warm_schedule rules 1 and 2 overlap on mon at 09:00');
    });
    await page.goto("./#/admin/settings");
    const schedule = page.getByRole("group", { name: "Warm schedule" });
    await schedule.getByRole("button", { name: "Add window" }).click();
    const days = schedule.getByRole("textbox", { name: "Days" });
    await expect(days).toBeFocused();
    await expect(days).toHaveValue("mon-fri");
    await days.fill("sat,sun");
    await schedule.getByLabel("From").fill("08:30");
    await schedule.getByLabel("To").fill("02:00"); // ends the next day
    await schedule.getByRole("spinbutton", { name: "Warm runners" }).fill("4");
    await schedule.getByRole("textbox", { name: "Time zone" }).fill("Asia/Seoul");
    await expect(saveBar(page)).toContainText("Unsaved changes: 1");
    await page.keyboard.press("ControlOrMeta+s");
    await expect(saveBar(page)).toContainText('Not saved: worker pool "build": warm_schedule rules 1 and 2 overlap on mon at 09:00');
    expect((bodies[0].worker_pools as Record<string, unknown>).build).toMatchObject({
      warm_schedule: [{ days: "sat,sun", from: "08:30", to: "02:00", warm: 4 }], warm_timezone: "Asia/Seoul",
    });

    const remove = schedule.getByRole("button", { name: "Remove warm schedule window 1 of build" });
    await remove.focus();
    await page.keyboard.press("Enter");
    await expect(days).toHaveCount(0);
    await expect(schedule.getByRole("button", { name: "Add window" })).toBeFocused();
  });
});

test.describe("runner sizes", () => {
  test("a size is added, saved with the pool's other fields and refused with the server's reason", async ({ page }) => {
    await startLive(page, "admin");
    const bodies: Record<string, unknown>[] = [];
    await page.route("**/api/settings", (route) => {
      if (route.request().method() === "GET") return route.fulfill({ json: settings() });
      bodies.push(route.request().postDataJSON());
      return text(route, 400, "worker pool build may define at most 16 runner sizes");
    });
    await page.goto("./#/admin/settings");
    const sizes = page.getByRole("group", { name: "Runner sizes" });
    await sizes.getByRole("button", { name: "Add size" }).click();
    const name = sizes.getByRole("textbox", { name: "Size name" });
    await expect(name).toBeFocused();
    await name.fill("large");
    await expect(sizes.getByRole("spinbutton", { name: "CPU limit" })).toHaveAttribute("placeholder", "2");
    await sizes.getByRole("spinbutton", { name: "CPU limit" }).fill("8");
    await expect(saveBar(page)).toContainText("Unsaved changes: 1");
    await page.keyboard.press("ControlOrMeta+s");
    await expect(saveBar(page)).toContainText("Not saved: worker pool build may define at most 16 runner sizes");
    expect((bodies[0].worker_pools as Record<string, unknown>).build).toMatchObject({
      cpus: 2, memory_mib: 4096, cache_writes: "default_branch", sizes: { large: { cpus: 8 } },
    });

    // A size with neither limit is refused before any request.
    await sizes.getByRole("spinbutton", { name: "CPU limit" }).fill("");
    await page.keyboard.press("ControlOrMeta+s");
    await expect(saveBar(page)).toContainText("Pool build: runner size large needs a CPU or memory limit.");
    expect(bodies).toHaveLength(1);
    await sizes.getByRole("button", { name: "Remove runner size large of build" }).click();
    await expect(name).toHaveCount(0);
    await expect(saveBar(page)).toBeHidden();
  });
});

test.describe("settings keyboard", () => {
  test("an invalid field in a closed pool opens it and takes focus", async ({ page }) => {
    const live = await startLive(page, "admin");
    await page.route("**/api/settings", (route) => route.fulfill({ json: settings() }));
    await page.goto("./#/admin/settings");
    const name = page.getByRole("textbox", { name: "Pool name" });
    await name.fill("");
    await page.getByRole("button", { name: "New pool" }).click(); // the pool's header follows its (now empty) name
    await expect(name).toBeHidden();
    await saveBar(page).getByRole("button", { name: "Save" }).click();
    await expect(name).toBeVisible();
    await expect(name).toBeFocused();
    expect(live.requests.filter((request) => request.method() === "PUT")).toHaveLength(0);
  });

  test("removing a worker: cancel returns focus, confirm moves it to the next worker", async ({ page }) => {
    await startLive(page, "admin");
    await page.route("**/api/settings", (route) => route.fulfill({ json: settings() }));
    await page.goto("./#/admin/settings");
    const remove = page.getByRole("button", { name: "Remove worker local" });
    await remove.focus();
    await page.keyboard.press("Enter");
    await expect(confirmDialog(page)).toContainText("Remove the worker local from these settings?");
    await page.keyboard.press("Escape");
    await expect(remove).toBeFocused();
    await page.keyboard.press("Enter");
    await confirmDialog(page).getByRole("button", { name: "Remove" }).click();
    await expect(page.getByRole("textbox", { name: "Worker address" }).first()).toHaveValue("agent://edge-1");
    // The next worker is an outbound agent: its address is read-only, so its slot limit takes focus.
    await expect(page.getByRole("spinbutton", { name: "Worker slot limit" }).first()).toBeFocused();
    await expect(saveBar(page)).toContainText("Unsaved changes: 1");
  });
});

test.describe("tokens and team", () => {
  test("a new token shows once, then is gone", async ({ page }) => {
    const live = await startLive(page, "viewer");
    let tokens: object[] = [];
    await page.route("**/api/tokens", (route) => {
      if (route.request().method() === "GET") return route.fulfill({ json: tokens });
      tokens = [{ id: 9, user_id: 1, name: "Metrics", scope: "fleet:read", expires_at: Math.floor(Date.now() / 1000) + 30 * 86400 }];
      return route.fulfill({ json: { ...tokens[0], secret: "rq_secret_value" } });
    });
    await page.goto("./#/tokens");
    await expect(page.getByText("No active API tokens. Create one when a script needs access.")).toBeVisible();
    // A viewer can pick fleet:read only.
    await page.getByRole("combobox", { name: "Scope" }).click();
    await expect(page.getByRole("option", { name: "Cancel and retry jobs" })).toHaveAttribute("aria-disabled", "true");
    await page.keyboard.press("Escape");
    await page.getByRole("textbox", { name: "Token name" }).fill("Metrics");
    await page.getByRole("button", { name: "Create token" }).click();
    const secret = page.getByRole("textbox", { name: "New API token" });
    await expect(secret).toHaveValue("rq_secret_value");
    await expect(secret).toBeFocused();
    expect(live.requests.find((request) => request.method() === "POST")!.postDataJSON()).toEqual({ name: "Metrics", scope: "fleet:read", days: 30 });
    await expect(page.getByRole("table", { name: "API tokens" })).toContainText("Metrics");

    await page.getByRole("button", { name: "Hide token" }).click();
    await expect(secret).toHaveCount(0);
    await expect(page.getByRole("textbox", { name: "Token name" })).toBeFocused();
    expect(await page.content()).not.toContain("rq_secret_value");
  });

  test("leaving the screen drops the secret", async ({ page }) => {
    await startLive(page, "operator");
    await page.route("**/api/tokens", (route) => route.request().method() === "GET"
      ? route.fulfill({ json: [] }) : route.fulfill({ json: { id: 1, name: "x", scope: "jobs:write", expires_at: 0, secret: "rq_once" } }));
    await page.goto("./#/tokens");
    await page.getByRole("textbox", { name: "Token name" }).fill("x");
    await page.getByRole("button", { name: "Create token" }).click();
    await expect(page.getByRole("textbox", { name: "New API token" })).toHaveValue("rq_once");
    await page.getByRole("link", { name: /^Home( |$)/ }).click();
    await expect(page.getByRole("heading", { level: 1, name: "Home" })).toBeVisible();
    await page.goBack();
    await expect(page.getByRole("heading", { level: 1, name: "API tokens" })).toBeVisible();
    expect(await page.content()).not.toContain("rq_once");
  });

  test("team: a role change asks first and saves", async ({ page }) => {
    const live = await startLive(page, "admin");
    let members = [{ github_id: 1, login: "octocat", role: "admin", disabled: false }, { github_id: 583231, login: "hubot", role: "viewer", disabled: false }];
    await page.route("**/api/team?*", (route) => route.fulfill({ json: members }));
    await page.route("**/api/team/583231", (route) => {
      members = members.map((m) => (m.github_id === 583231 ? { ...m, ...route.request().postDataJSON() } : m));
      return route.fulfill({ status: 204 });
    });
    await page.goto("./#/admin/team");
    const role = page.getByRole("combobox", { name: "Role for @hubot" });
    await role.click();
    await page.getByRole("option", { name: "Operator" }).click();
    await page.getByRole("button", { name: "Change role for @hubot" }).click();
    await expect(confirmDialog(page)).toContainText("Change @hubot to Operator?");
    await confirmDialog(page).getByRole("button", { name: "Change role" }).click();
    await expect(toast(page, "Role changed.")).toBeVisible();
    expect(live.requests.find((request) => request.method() === "PUT")!.postDataJSON()).toEqual({ role: "operator", disabled: false });
    await expect(role).toHaveText("Operator");
    await expect(page.getByRole("button", { name: "Change role for @hubot" })).toHaveCount(0);
  });
});

test.describe("audit, backups and migration", () => {
  test("audit filters live in the address and load older pages", async ({ page }) => {
    const live = await startLive(page, "admin");
    const entry = (id: number) => ({ id, actor: 1, actor_login: "octocat", action: "job.cancel", target: String(4800 + id), occurred_at: 1_790_000_000 });
    await page.route("**/api/audit?*", (route) => {
      const before = new URL(route.request().url()).searchParams.get("before");
      return route.fulfill({ json: before ? [entry(1)] : Array.from({ length: 50 }, (_, i) => entry(100 - i)) });
    });
    await page.goto("./#/admin/audit?action=job.");
    await expect(page.getByRole("combobox", { name: "Action" })).toHaveText("Job actions");
    await expect(page.getByRole("table", { name: "Audit history" })).toContainText("job.cancel");
    await page.getByRole("searchbox", { name: "Actor" }).fill("octocat");
    await expect(page).toHaveURL(/#\/admin\/audit\?action=job\.&actor=octocat$/);
    await page.getByRole("button", { name: "Load older entries" }).click();
    await expect(page.getByRole("button", { name: "Load older entries" })).toHaveCount(0);
    expect(live.requests.some((request) => /action=job\.&actor=octocat&before=51$/.test(request.url()))).toBe(true);
  });

  test("backups: the queue backup downloads with progress", async ({ page }) => {
    await startLive(page, "admin");
    await page.route("**/api/backups/status", (route) => route.fulfill({ json: { scheduled: false, sealing: false, remote: { configured: false }, last: {} } }));
    await page.route("**/api/backup", (route) => route.fulfill({ body: Buffer.from("SQLite format 3\u0000"), headers: { "Content-Length": "16" } }));
    await page.goto("./#/admin/backups");
    await expect(page.getByText("RUNQUILL_BACKUP_INTERVAL")).toBeVisible();
    const download = page.waitForEvent("download");
    await page.getByRole("button", { name: "Download queue backup" }).click();
    expect((await download).suggestedFilename()).toBe("runquill-queue-backup.sqlite3");
    await expect(page.getByRole("status").filter({ hasText: "Queue backup downloaded." })).toBeVisible();
  });

  test("backups: a verification keeps running after leaving and shows its result on return", async ({ page }) => {
    await startLive(page, "admin");
    const status = { scheduled: true, interval_seconds: 86400, keep: 7, directory: "/b", sealing: false, remote: { configured: false }, last: {} } as Record<string, unknown>;
    let release = () => {};
    const done = new Promise<void>((resolve) => (release = resolve));
    await page.route("**/api/backups/status", (route) => route.fulfill({ json: status }));
    await page.route("**/api/backups/verify", async (route) => {
      await done;
      status.verification = { name: "runquill-queue-1.sqlite3", checked_at: new Date().toISOString(), ok: true };
      return route.fulfill({ json: status.verification });
    });
    await page.goto("./#/admin/backups");
    await page.getByRole("button", { name: "Verify latest backup" }).click();
    await page.getByRole("link", { name: /^Home( |$)/ }).click();
    await expect(page.getByRole("heading", { level: 1, name: "Home" })).toBeVisible();
    // The rail has one Administration entry (Settings first); the area's tabs reach the rest.
    await page.getByRole("link", { name: /^Administration( |$)/ }).click();
    await expect(page).toHaveURL(/#\/admin\/settings$/);
    await adminTabs(page).getByRole("link", { name: "Backups" }).click();
    await expect(adminTabs(page).getByRole("link", { name: "Backups" })).toHaveAttribute("aria-current", "page");
    await expect(page.getByRole("status").filter({ hasText: "Verifying the latest local backup…" })).toBeVisible();
    release();
    await expect(page.getByRole("status").filter({ hasText: "The latest backup was verified." })).toBeVisible();
    await expect(page.getByText("runquill-queue-1.sqlite3")).toBeVisible();
  });

  test("migration: the diff scrolls sideways from the keyboard on a phone", async ({ page, browserName }) => {
    // WebKit (as macOS Safari) does not scroll a focused overflow box with the arrow keys; it still takes focus.
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto("./#/admin/migrate");
    const diff = page.getByRole("region", { name: "Changes in .github/workflows/ci.yml" });
    await diff.focus();
    await expect(diff).toBeFocused();
    test.skip(browserName === "webkit", "WebKit does not scroll a focused overflow box with the arrow keys");
    for (let i = 0; i < 6; i++) await page.keyboard.press("ArrowRight");
    await expect.poll(() => diff.evaluate((element) => element.scrollLeft)).toBeGreaterThan(0);
  });

  test("migration: a preview shows each file's diff", async ({ page }) => {
    const live = await startLive(page, "admin");
    const { answer } = await import("../src/demo");
    await page.route("**/api/migrate/status", (route) => route.fulfill({ json: { missing: ["workflows"] } }));
    await page.route("**/api/settings", (route) => route.fulfill({ json: settings() }));
    await page.route("**/api/migrate/preview", (route) => route.fulfill({ json: answer("/api/migrate/preview", new URLSearchParams()) }));
    await page.goto("./#/admin/migrate");
    await expect(page.getByRole("table", { name: "GitHub App permissions" })).toContainText("Missing");
    await page.getByRole("button", { name: "Preview changes" }).click();
    await expect(page.getByRole("status").filter({ hasText: "Enter the repository as OWNER/REPO." })).toBeVisible();
    await expect(page.getByRole("textbox", { name: "Repository" })).toBeFocused();
    await page.getByRole("textbox", { name: "Repository" }).fill("garden-lab/papertrail");
    await page.getByRole("button", { name: "Add mapping" }).click();
    await page.getByRole("textbox", { name: "Runs-on labels, mapping 2" }).fill("ubuntu-24.04");
    await page.getByRole("combobox", { name: "Pool, mapping 2" }).click();
    await page.getByRole("option", { name: "build" }).click();
    await page.getByRole("button", { name: "Preview changes" }).click();
    const diff = page.getByRole("table", { name: "Changes in .github/workflows/ci.yml" });
    await expect(diff).toContainText("runs-on: ubuntu-latest");
    await expect(diff.getByRole("row").filter({ hasText: "Removed" }).first()).toContainText("7");
    expect(live.requests.find((request) => request.method() === "POST")!.postDataJSON()).toEqual({
      repository: "garden-lab/papertrail",
      mapping: [{ from: ["ubuntu-latest"], pool: "default" }, { from: ["ubuntu-24.04"], pool: "build" }],
    });
    // Missing write permission: the open step says so and its button is disabled.
    await expect(page.getByText("Grant the three write permissions in step 1 first.")).toBeVisible();
    await expect(page.getByRole("button", { name: "Open pull request" })).toBeDisabled();
    // An edit drops the preview.
    await page.getByRole("textbox", { name: "Repository" }).fill("garden-lab/forecast");
    await expect(diff).toHaveCount(0);
  });
});

test.describe("sample panel administration", () => {
  test("backups and migration show fixtures without writes", async ({ page }) => {
    const sent: string[] = [];
    page.on("request", (request) => new URL(request.url()).pathname.startsWith("/api/") && sent.push(request.url()));
    await page.goto("./#/admin");
    await expect(page).toHaveURL(/#\/admin\/backups$/);
    await expect(adminTabs(page).getByRole("link")).toHaveText(["Backups", "Workflow migration"]);
    await expect(page.getByText("runquill-queue-20261119T030000Z.sqlite3.sealed").first()).toBeVisible();
    await expect(page.getByText("Downloads are not available in the sample panel.")).toBeVisible();
    await expect(page.getByRole("button", { name: /Verify latest backup|Download queue backup/ })).toHaveCount(0);
    await page.goto("./#/admin/migrate");
    await expect(page.getByRole("table", { name: "Changes in .github/workflows/release.yml" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Open pull request" })).toHaveCount(0);
    for (const screen of ["settings", "team", "audit", "tokens"]) {
      await page.goto("./#/" + screen);
      await expect(page).toHaveURL(/#\/$/);
    }
    expect(sent).toEqual([]);
  });
});

test.describe("usage cost", () => {
  const totals = { jobs: 2, failed: 0, github_succeeded: 2, github_failed: 0, runner_seconds: 5400, wait_count: 2,
    wait_avg_seconds: 12, wait_p50_seconds: 10, wait_p95_seconds: 15 };
  const rates = { currency: "KRW", runner_hour: 1200, github_minute: 11, pools: { gpu: { runner_hour: 5000 } } };
  const priced = { ...totals, cost: 4300, github_cost: 990, savings: -3310 };
  const report = (withCost: boolean) => ({
    from: "2026-11-14", to: "2026-12-13", group: "pool", totals: withCost ? priced : totals,
    series: [{ key: "default", ...(withCost ? { ...totals, runner_seconds: 1800, cost: 600, github_cost: 330, savings: -270 } : totals) }],
    ...(withCost ? { cost_rates: rates } : {}),
  });

  test("an admin sets the rates and the totals show cost", async ({ page }) => {
    await startLive(page, "admin");
    let saved: unknown = undefined;
    await page.route((url) => url.pathname === "/api/usage", (route) => route.fulfill({ json: report(saved !== undefined) }));
    await page.route("**/api/usage/cost", async (route) => {
      saved = route.request().postDataJSON();
      await route.fulfill({ json: { cost: saved } });
    });
    await page.goto("./#/usage?group=pool");
    await expect(page.getByRole("region", { name: "Cost" })).toHaveCount(0);
    await expect(page.getByRole("columnheader", { name: "Runner cost" })).toHaveCount(0);
    await page.getByRole("button", { name: "Set cost rates" }).click();
    const dialog = page.getByRole("dialog", { name: "Cost rates" });
    await expect(dialog.getByRole("textbox", { name: "Currency" })).toBeFocused();
    await dialog.getByRole("spinbutton", { name: "Runner cost per hour" }).fill("1200");
    // The rule the server also checks shows in the dialog.
    await dialog.getByRole("button", { name: "Save rates" }).click();
    await expect(dialog.locator(".alert")).toHaveText("Enter a three-letter currency code, such as USD or KRW.");
    await dialog.getByRole("textbox", { name: "Currency" }).fill("krw");
    await dialog.getByRole("spinbutton", { name: "GitHub-hosted price per minute" }).fill("11");
    await dialog.getByRole("button", { name: "Add pool rate" }).click();
    await expect(dialog.getByRole("textbox", { name: "Pool name" })).toBeFocused();
    await page.keyboard.type("gpu");
    await dialog.getByRole("spinbutton", { name: "Runner cost per hour" }).nth(1).fill("5000");
    await dialog.getByRole("button", { name: "Save rates" }).click();
    await expect(dialog).toHaveCount(0);
    expect(saved).toEqual(rates);

    const tiles = page.getByRole("region", { name: "Cost" });
    await expect(tiles).toContainText("Runner cost");
    await expect(tiles).toContainText("₩4,300");
    await expect(tiles).toContainText("₩990");
    await expect(tiles).toContainText("GitHub-hosted runners would have cost less.");
    await expect(page.getByRole("cell", { name: "₩600" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Edit cost rates" })).toBeVisible();

    // Narrow screens wrap the tiles and the dialog instead of scrolling sideways.
    for (const width of [390, 320]) {
      await page.setViewportSize({ width, height: 800 });
      expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
      await page.getByRole("button", { name: "Edit cost rates" }).click();
      await expect(dialog.getByRole("textbox", { name: "Currency" })).toHaveValue("KRW");
      expect(await dialog.evaluate((element) => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(0);
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
    }

    // Turning costs off sends null after a confirmation.
    await page.getByRole("button", { name: "Edit cost rates" }).click();
    await dialog.getByRole("button", { name: "Turn off costs" }).click();
    await confirmDialog(page).getByRole("button", { name: "Turn off costs" }).click();
    await expect(dialog).toHaveCount(0);
    expect(saved).toBeNull();
  });

  test("an operator reads the cost without editing it", async ({ page }) => {
    await startLive(page, "operator");
    await page.route((url) => url.pathname === "/api/usage", (route) => route.fulfill({ json: report(true) }));
    await page.goto("./#/usage?group=pool");
    await expect(page.getByRole("region", { name: "Cost" })).toContainText("₩4,300");
    await expect(page.getByText("One pool has its own rates.")).toBeVisible();
    await expect(page.getByRole("button", { name: /cost rates/ })).toHaveCount(0);
  });
});

test.describe("right-sizing", () => {
  const report = {
    group: "pool", days: 7, groups: [
      { key: "build", pool: "build", jobs: 20, sampled_jobs: 20, oom_kills: 1,
        cpu: { limit: 2, peak_max: 1.9, peak_ratio: 0.95, verdict: "tight", suggested: 3.25 },
        memory: { limit: 4096, peak_max: 500, peak_ratio: 0.12, verdict: "oversized", suggested: 1024 } },
      { key: "build large", pool: "build", size: "large", jobs: 6, sampled_jobs: 6, oom_kills: 0,
        cpu: { limit: 8, peak_max: 1, peak_ratio: 0.13, verdict: "oversized", suggested: 1.75 },
        memory: { limit: 4096, peak_max: 2000, peak_ratio: 0.49, verdict: "ok" } },
      // Not in the saved settings: nothing to apply it to.
      { key: "gpu", pool: "gpu", jobs: 4, sampled_jobs: 4, oom_kills: 0,
        cpu: { limit: 4, peak_max: 3.9, peak_ratio: 0.98, verdict: "tight", suggested: 6.5 } },
    ],
  };
  const sized = (revision: number, build: Record<string, unknown> = {}) => {
    const value = settings(revision);
    return { ...value, policy: { ...value.policy, worker_pools: { build: { ...value.policy.worker_pools.build, sizes: { large: { cpus: 8 } }, ...build } } } };
  };

  test("an admin applies a pool's and a runner size's suggestion through the settings save", async ({ page }) => {
    await startLive(page, "admin");
    await page.route("**/api/usage/rightsizing?*", (route) => route.fulfill({ json: report }));
    let current = sized(3);
    const bodies: Record<string, unknown>[] = [];
    await page.route("**/api/settings", (route) => {
      if (route.request().method() === "GET") return route.fulfill({ json: current });
      const body = route.request().postDataJSON();
      bodies.push(body);
      current = { ...current, policy: { ...body, revision: body.revision + 1 } };
      return route.fulfill({ json: current });
    });
    await page.goto("./#/usage?tab=rightsizing");
    const table = page.getByRole("table", { name: "CPU and memory right-sizing" });
    await expect(table).toContainText("Suggested limit 3.25 CPUs");
    await expect(table).toContainText("Runner size large");
    await expect(page.getByRole("button", { name: "Apply the suggestion to gpu" })).toHaveCount(0);

    const pool = page.getByRole("button", { name: "Apply the suggestion to build", exact: true });
    await pool.click();
    await expect(confirmDialog(page)).toContainText("Apply the suggestion to build?");
    await expect(confirmDialog(page)).toContainText("CPU limit: 2 CPUs to 3.25 CPUs");
    await expect(confirmDialog(page)).toContainText("Memory limit: 4 GiB to 1 GiB");
    // Cancelling saves nothing.
    await confirmDialog(page).getByRole("button", { name: "Cancel" }).click();
    await expect(pool).toBeFocused();
    expect(bodies).toHaveLength(0);

    await pool.click();
    await confirmDialog(page).getByRole("button", { name: "Apply" }).click();
    await expect(toast(page, "Saved the new limits for Default pool")).toHaveCount(0);
    await expect(toast(page, "Saved the new limits for build.")).toBeVisible();
    expect(bodies[0]).toMatchObject({ revision: 3, slot_limit: 4, host_limits: { local: 2 },
      worker_pools: { build: { cpus: 3.25, memory_mib: 4096 / 4, cache: true, cache_writes: "default_branch", max_per_repository: 3, sizes: { large: { cpus: 8 } } } } });
    // The saved limits now match: the button goes.
    await expect(pool).toHaveCount(0);

    await page.getByRole("button", { name: "Apply the suggestion to build, runner size large" }).click();
    await expect(confirmDialog(page)).toContainText("Apply the suggestion to runner size large of build?");
    await expect(confirmDialog(page)).toContainText("CPU limit: 8 CPUs to 1.75 CPUs");
    await expect(confirmDialog(page)).not.toContainText("Memory limit");
    await confirmDialog(page).getByRole("button", { name: "Apply" }).click();
    await expect(toast(page, "Saved the new limits for build, runner size large.")).toBeVisible();
    expect(bodies[1]).toMatchObject({ revision: 4, worker_pools: { build: { cpus: 3.25, memory_mib: 1024, sizes: { large: { cpus: 1.75 } } } } });
    await expect(page.getByRole("button", { name: /^Apply the suggestion/ })).toHaveCount(0);
  });

  test("a suggestion someone already changed is not applied", async ({ page }) => {
    await startLive(page, "admin");
    await page.route("**/api/usage/rightsizing?*", (route) => route.fulfill({ json: report }));
    let current = sized(3);
    await page.route("**/api/settings", (route) => route.fulfill({ json: current }));
    await page.goto("./#/usage?tab=rightsizing");
    const pool = page.getByRole("button", { name: "Apply the suggestion to build", exact: true });
    await expect(pool).toBeVisible();
    current = sized(4, { cpus: 3.25, memory_mib: 1024 });
    await pool.click();
    await expect(toast(page, "The saved limits changed since this report. Nothing to apply.")).toBeVisible();
    await expect(confirmDialog(page)).toHaveCount(0);
    await expect(pool).toHaveCount(0);
  });

  for (const role of ["operator", "viewer"] as const) {
    test(`${role === "operator" ? "an" : "a"} ${role} sees the suggestions without an apply button`, async ({ page }) => {
      const live = await startLive(page, role);
      await page.route("**/api/usage/rightsizing?*", (route) => route.fulfill({ json: report }));
      await page.goto("./#/usage?tab=rightsizing");
      await expect(page.getByRole("table", { name: "CPU and memory right-sizing" })).toContainText("Suggested limit 1 GiB");
      await expect(page.getByRole("button", { name: /^Apply/ })).toHaveCount(0);
      expect(live.requests.filter((request) => new URL(request.url()).pathname === "/api/settings")).toHaveLength(0);
    });
  }
});
