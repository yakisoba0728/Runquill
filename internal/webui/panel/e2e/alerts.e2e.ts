// P4b: the alert screens (channels, rules, silences, delivery log) in live mode against the Go demo server's page and
// CSP, with /api/* answered here (e2e/live.ts). Nothing is sent to Slack, Discord or Telegram.
import { expect, test, type Page, type Route } from "@playwright/test";
import { startLive, text, watchPage } from "./live";

let check = () => {};
test.beforeEach(async ({ page }) => {
  check = () => {};
  check = await watchPage(page);
});
test.afterEach(() => check());

const confirmDialog = (page: Page) => page.getByRole("alertdialog");
const saveBar = (page: Page) => page.getByRole("region", { name: "Unsaved changes" });
const api = (path: string) => (url: URL) => url.pathname === path;

const telegram = {
  id: 4, name: "Ops Telegram", kind: "telegram", enabled: true, read_only: false, locale: "en", detail: "full", min_severity: "warning",
  kinds: [], chat_id: "-100123", secrets: { bot_token: { set: true, last4: "a1f3" } }, needs_secret: false,
};
const env = {
  id: 0, name: "RUNQUILL_NOTIFY_URL", kind: "env", enabled: true, read_only: true, locale: "en", detail: "full", min_severity: "info",
  kinds: [], format: "slack", secrets: { url: { set: true, last4: "9e2c" } }, needs_secret: false,
};

const rules = (revision = 2) => ({
  revision,
  max_rules: 50,
  defaults: [
    { kind: "queue_stalled", enabled: true, severity: "warning", channels: [], cooldown: "30m", thresholds: { after: "10m" } },
    { kind: "host_offline", enabled: true, severity: "critical", channels: [], cooldown: "30m", thresholds: {} },
  ],
  rules: [],
  maintenance: [],
});

test("channels: the stored secret's end, a test result, adding a channel and turning one off", async ({ page }) => {
  await startLive(page, "admin");
  let channels = [env, telegram];
  const bodies: Record<string, unknown>[] = [];
  await page.route(api("/api/notify/channels"), async (route: Route) => {
    if (route.request().method() === "POST") {
      const body = route.request().postDataJSON();
      bodies.push(body);
      const added = { ...telegram, ...body, id: 5, secrets: { webhook_url: { set: true, last4: "wxyz" } } };
      delete added.webhook_url;
      channels = [...channels, added];
      return route.fulfill({ status: 201, json: added });
    }
    return route.fulfill({ json: channels });
  });
  await page.route(api("/api/notify/channels/4/test"), (route) =>
    route.fulfill({ json: { delivered: true, delivery: "6f1c2a52-0b9e-4c55-9d1e-8a3f5f0c7b11", response_code: 200, duration_ms: 312 } }));
  await page.route(api("/api/notify/channels/4"), (route) => {
    bodies.push(route.request().postDataJSON());
    channels = channels.map((channel) => (channel.id === 4 ? { ...channel, enabled: false } : channel));
    return route.fulfill({ json: channels[1] });
  });
  await page.goto("./#/alerts/channels");

  const card = page.locator('[data-channel="4"]');
  await expect(card).toContainText("…a1f3");
  await expect(page.locator('[data-channel="0"]')).toContainText("Set by RUNQUILL_NOTIFY_URL");
  await expect(page.locator('[data-channel="0"]').getByRole("button", { name: "Edit" })).toHaveCount(0);

  await card.getByRole("button", { name: "Send test" }).click();
  await expect(card.getByRole("status")).toHaveText("Test delivered: HTTP 200 in 312ms.");

  await page.getByRole("button", { name: "Add channel" }).click();
  const dialog = page.getByRole("dialog", { name: "Add an alert channel" });
  await dialog.getByRole("combobox", { name: "Kind" }).click();
  await page.getByRole("option", { name: "Discord" }).click();
  await expect(dialog.getByRole("link", { name: "How to create a Discord webhook" })).toHaveAttribute("href", /discord\.com/);
  await dialog.getByRole("textbox", { name: "Name" }).fill("Builds");
  await dialog.getByLabel("Webhook URL").fill("http://discord.example/hook");
  await dialog.getByRole("button", { name: "Add channel" }).click();
  await expect(dialog.getByText("Use an https:// webhook URL.")).toBeVisible();
  await dialog.getByLabel("Webhook URL").fill("https://discord.com/api/webhooks/1/abcdwxyz");
  await dialog.getByRole("button", { name: "Add channel" }).click();
  await expect(dialog).toBeHidden();
  expect(bodies[0]).toMatchObject({ name: "Builds", kind: "discord", webhook_url: "https://discord.com/api/webhooks/1/abcdwxyz", min_severity: "info" });
  await expect(page.locator('[data-channel="5"]')).toContainText("…wxyz");

  await card.getByRole("button", { name: "Turn off" }).click();
  await expect(confirmDialog(page)).toContainText("Turn off Ops Telegram?");
  await confirmDialog(page).getByRole("button", { name: "Turn off" }).click();
  await expect(card.getByRole("button", { name: "Turn on" })).toBeVisible();
  expect(bodies[1]).toMatchObject({ enabled: false, kind: "telegram", chat_id: "-100123" });
  expect(bodies[1]).not.toHaveProperty("bot_token");
});

test("rules: a saved revision, a refused save that offers to reload, and leaving with changes", async ({ page }) => {
  await startLive(page, "admin");
  let reads = 0;
  const puts: Record<string, unknown>[] = [];
  await page.route(api("/api/alerts/rules"), (route) => {
    if (route.request().method() === "PUT") {
      puts.push(route.request().postDataJSON());
      return text(route, 409, "The alert rules changed since you read them. Reload and try again.");
    }
    reads++;
    return route.fulfill({ json: rules(reads === 1 ? 2 : 3) });
  });
  await page.route(api("/api/metrics/catalog"), (route) => route.fulfill({ json: { series: [] } }));
  await page.goto("./#/alerts/rules");

  const stalled = page.locator('[data-kind="queue_stalled"]');
  await stalled.getByRole("switch", { name: "Send alerts" }).click();
  await stalled.getByRole("textbox", { name: "Alert after waiting" }).fill("20m");
  await expect(saveBar(page)).toContainText("Unsaved changes: 1");

  await page.getByRole("link", { name: "Jobs" }).click();
  await expect(saveBar(page)).toContainText("Unsaved changes (1) kept you here.");
  await expect(page).toHaveURL(/#\/alerts\/rules$/);

  await saveBar(page).getByRole("button", { name: "Save" }).click();
  await expect(saveBar(page)).toContainText("The alert rules changed since you read them.");
  expect(puts[0]).toEqual({ revision: 2, defaults: { queue_stalled: { enabled: false, thresholds: { after: "20m" } } }, rules: [], maintenance: [] });

  const notice = page.getByRole("alert").filter({ hasText: "Someone saved the alert rules after you opened them." });
  await notice.getByRole("button", { name: "Reload the rules" }).click();
  await confirmDialog(page).getByRole("button", { name: "Discard changes" }).click();
  await expect(notice).toBeHidden();
  await expect(stalled.getByRole("switch", { name: "Send alerts" })).toBeChecked();
  expect(reads).toBe(2);
});

test("rules: the explorer's link opens a new rule with a 7-day preview", async ({ page }) => {
  await startLive(page, "admin");
  const puts: { rules: Record<string, unknown>[] }[] = [];
  await page.route(api("/api/alerts/rules"), (route) => {
    if (route.request().method() === "PUT") {
      const body = route.request().postDataJSON();
      puts.push(body);
      return route.fulfill({ json: { ...rules(3), rules: body.rules.map((rule: object, i: number) => ({ id: 10 + i, channels: [], cooldown: "", ...rule })) } });
    }
    return route.fulfill({ json: rules() });
  });
  await page.route(api("/api/metrics/catalog"), (route) => route.fulfill({
    json: { series: [{ name: "queue.ready", unit: "jobs", kind: "gauge", aggs: ["avg", "max"], scope_kinds: ["fleet", "pool"], resolutions: [60], scopes: ["", "pool:gpu"] }] },
  }));
  const spans: number[] = [];
  await page.route(api("/api/metrics/query"), (route) => {
    const query = new URL(route.request().url()).searchParams;
    const from = Number(query.get("from"));
    const to = Number(query.get("to"));
    spans.push(to - from);
    // In the recent half, two runs over 5 that last 20 minutes each: the default 15m rule opens twice.
    const values = to > Date.now() / 1000 - 3600 ? [1, 6, 6, 6, 6, 1, 8, 9, 9, 9, 9, 1, null, 2] : [1, 2];
    return route.fulfill({ json: { from, to, series: [{
      name: "queue.ready", scope: "pool:gpu", unit: "jobs", agg: "max", resolution: 300, step: 300,
      points: values.map((value, i) => [from + i * 300, value]),
    }] } });
  });
  await page.goto("./#/alerts/rules?series=queue.ready&scope=pool%3Agpu&agg=max&op=%3E&threshold=5");

  const dialog = page.getByRole("dialog", { name: "New threshold rule" });
  await expect(dialog.getByRole("textbox", { name: "Name" })).toHaveValue("queue.ready · pool:gpu");
  await expect(dialog.getByRole("combobox", { name: "Series queue.ready" })).toBeVisible();
  await expect(dialog.getByRole("combobox", { name: "Series scope pool:gpu" })).toBeVisible();
  await expect(dialog.getByRole("spinbutton", { name: "Threshold" })).toHaveValue("5");
  await expect(dialog.getByRole("status").filter({ hasText: "Over the last 7 days" })).toHaveText(
    "Over the last 7 days, this rule would have opened an incident 2 times.");
  // The week comes in two halves, each within the 1500 five-minute points one answer holds.
  expect(spans).toHaveLength(2);
  expect(spans.every((span) => span <= 1500 * 300)).toBe(true);
  await expect(dialog.getByText("Estimated from 5-minute points; the manager checks each 1-minute point.")).toBeVisible();
  await expect(page).toHaveURL(/#\/alerts\/rules$/);

  await dialog.getByRole("button", { name: "Keep rule" }).click();
  await expect(page.locator(".user-rule")).toContainText("queue.ready max > 5 for 15m · pool:gpu");
  await saveBar(page).getByRole("button", { name: "Save" }).click();
  await expect(saveBar(page)).toBeHidden();
  expect(puts[0].rules).toEqual([{ name: "queue.ready · pool:gpu", enabled: true, series: "queue.ready", scope: "pool:gpu", agg: "max", op: ">",
    threshold: 5, for: "15m", severity: "warning", channels: [] }]);
});

test("silences and the delivery log", async ({ page }) => {
  const live = await startLive(page, "admin");
  const now = Date.now();
  let silences = [
    { id: 2, kind: "host_offline", host: "builder-2", pool: "", repository: "", comment: "Disk swap", ends_at: new Date(now + 3600_000).toISOString(), created_by: 1, created_at: new Date(now - 60_000).toISOString() },
    { id: 1, kind: "", host: "", pool: "gpu", repository: "", comment: "", ends_at: new Date(now - 3600_000).toISOString(), created_by: 1, created_at: new Date(now - 86400_000).toISOString() },
  ];
  await page.route(api("/api/silences"), (route) => {
    if (route.request().method() === "POST") {
      const body = route.request().postDataJSON();
      const added = { ...body, id: 3, ends_at: new Date(now + 7200_000).toISOString(), created_by: 1, created_at: new Date(now).toISOString() };
      silences = [added, ...silences];
      return route.fulfill({ status: 201, json: added });
    }
    expect(new URL(route.request().url()).searchParams.get("ended")).toBe("true");
    return route.fulfill({ json: silences });
  });
  await page.route(api("/api/silences/2"), (route) => {
    silences = silences.map((silence) => (silence.id === 2 ? { ...silence, ends_at: new Date().toISOString() } : silence));
    return route.fulfill({ status: 204 });
  });
  await page.goto("./#/alerts/silences");

  const active = page.getByRole("table", { name: "Silences in force" });
  await expect(active).toContainText("Host offline · host builder-2");
  await expect(page.getByRole("table", { name: "Ended in the last week" })).toContainText("pool gpu");

  await active.getByRole("button", { name: "End" }).click();
  await confirmDialog(page).getByRole("button", { name: "End silence" }).click();
  await expect(page.getByText("No silences in force")).toBeVisible();
  expect(live.requests.some((request) => request.method() === "DELETE" && request.url().endsWith("/api/silences/2"))).toBe(true);

  await page.getByRole("button", { name: "Add silence" }).click();
  const dialog = page.getByRole("dialog", { name: "Add a silence" });
  await dialog.getByRole("textbox", { name: "Pool" }).fill("gpu");
  await dialog.getByRole("button", { name: "Add silence" }).click();
  await expect(dialog).toBeHidden();
  expect(live.requests.find((request) => request.method() === "POST")!.postDataJSON())
    .toEqual({ kind: "", host: "", pool: "gpu", repository: "", comment: "", duration: "2h" });
  await expect(active).toContainText("pool gpu");

  // The delivery log, filtered by result.
  await page.route(api("/api/notify/channels"), (route) => route.fulfill({ json: [env, telegram] }));
  await page.route(api("/api/notify/deliveries"), (route) => {
    const status = new URL(route.request().url()).searchParams.get("status");
    const row = { id: 9, delivery: "6f1c2a52-0b9e-4c55-9d1e-8a3f5f0c7b11", channel: 4, event: "host_offline", kind: "host_offline", severity: "critical",
      attempts: 3, response_code: 502, duration_ms: 1200, error: "Bad gateway", created_at: new Date(now - 120_000).toISOString(), updated_at: new Date(now).toISOString() };
    return route.fulfill({ json: { deliveries: status && status !== "failed" ? [] : [{ ...row, status: "failed" }] } });
  });
  await page.getByRole("link", { name: "Delivery log" }).click();
  const log = page.getByRole("table", { name: "Delivery log" });
  await expect(log).toContainText("Ops Telegram");
  await expect(log).toContainText("502");
  await page.getByRole("combobox", { name: "Result" }).click();
  await page.getByRole("option", { name: "Sent" }).click();
  await expect(page).toHaveURL(/#\/alerts\/deliveries\?status=sent$/);
  await expect(page.getByText("No deliveries", { exact: true })).toBeVisible();
});

test("a viewer reads the rules and cannot change them", async ({ page }) => {
  await startLive(page, "viewer");
  await page.route(api("/api/alerts/rules"), (route) => route.fulfill({ json: rules() }));
  await page.goto("./#/alerts/channels");
  await expect(page).toHaveURL(/#\/alerts\/rules$/);
  await expect(page.getByRole("link", { name: "Channels" })).toHaveCount(0);
  await expect(page.getByText("Only administrators can change alert rules.")).toBeVisible();
  await expect(page.locator('[data-kind="queue_stalled"]').getByRole("switch")).toBeDisabled();
  await expect(page.getByRole("button", { name: "New rule" })).toHaveCount(0);
});
