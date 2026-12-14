// Monitoring and incidents (panel-v3.md §5.4, §5.5): the dashboards and explorer on the sample data, and an operator
// acknowledging and silencing an incident on a 390px phone in live mode, with /api/* answered here (e2e/live.ts).
import { expect, test, type Page } from "@playwright/test";
import { metricsAnswer } from "../src/demo/metrics";
import type { IncidentDetail } from "../src/types";
import { startLive, watchPage } from "./live";

let check = () => {};
test.beforeEach(async ({ page }) => {
  check = () => {};
  check = await watchPage(page);
});
test.afterEach(() => check());

const toast = (page: Page, message: string | RegExp) => page.getByRole("region", { name: "Notifications" }).locator(".toast-message").filter({ hasText: message });

test.describe("sample panel", () => {
  test("dashboards chart the catalog's series and the explorer downloads them", async ({ page }) => {
    await page.goto("./");
    await page.getByRole("region", { name: "Fleet figures" }).getByRole("link", { name: "Wait p95" }).click();
    await expect(page).toHaveURL(/#\/monitor\/explore\?series=latency\.scheduler_wait&agg=p95$/);
    await expect(page.getByRole("tab", { name: "Explorer", selected: true })).toBeVisible();
    await expect(page.getByRole("heading", { level: 2, name: "Scheduler wait · p95" })).toBeVisible();

    await page.getByRole("checkbox", { name: "pool:build" }).check();
    await expect(page).toHaveURL(/scope=%2Cpool%3Abuild|scope=,pool:build/);
    await page.getByRole("combobox", { name: "Compare with" }).click();
    await page.getByRole("option", { name: "Yesterday" }).click();
    await expect(page.getByText("pool:build, Yesterday").first()).toBeVisible();
    const download = page.waitForEvent("download");
    await page.getByRole("button", { name: "Download CSV" }).click();
    const file = await download;
    expect(file.suggestedFilename()).toMatch(/^runquill-latency\.scheduler_wait-\d{12}\.csv$/);
    const body = await (await file.createReadStream()).toArray();
    expect(Buffer.concat(body).toString().split("\r\n")[0]).toBe("time,Whole fleet,\"Whole fleet, Yesterday\",pool:build,\"pool:build, Yesterday\"");

    await page.getByRole("tab", { name: "Hosts" }).click();
    await expect(page).toHaveURL(/#\/monitor\/hosts$/);
    await expect(page.getByRole("grid", { name: "Slot use per host" })).toBeVisible();
    await page.getByRole("tab", { name: "Notifications" }).click();
    await expect(page.getByRole("heading", { level: 2, name: "Notifications failed per channel" })).toBeVisible();
    await expect(page.locator(".monitor-grid svg").first()).toBeVisible();
  });

  test("incidents list by status and show their notes and deliveries", async ({ page }) => {
    await page.goto("./#/incidents?status=resolved&range=7d");
    await expect(page.getByRole("tab", { name: "Resolved", selected: true })).toBeVisible();
    await expect(page.getByRole("heading", { level: 2, name: "When they were open" })).toBeVisible();
    await page.getByRole("link", { name: "Scheduled backup failed" }).click();
    await expect(page).toHaveURL(/#\/incidents\/39/);
    const sent = page.getByRole("table", { name: "Notifications sent" });
    await expect(sent.getByRole("row").filter({ hasText: "On-call webhook" })).toContainText("webhook answered 502 Bad Gateway");
    await expect(page.getByText("Object storage maintenance window.")).toBeVisible();
  });
});

test.describe("live panel", () => {
  test("an operator acknowledges and silences an incident on a phone", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await startLive(page, "operator");
    const incident = metricsAnswer("/api/incidents/42", new URLSearchParams()) as IncidentDetail;
    let acked = false;
    let silence: Record<string, unknown> | null = null;
    await page.route("**/api/metrics/catalog", (route) => route.fulfill({ json: metricsAnswer("/api/metrics/catalog", new URLSearchParams()) }));
    await page.route("**/api/incidents/42", (route) => route.fulfill({ json: {
      ...incident, ...(acked ? { acked_by: 1, acked_login: "octocat", acked_at: new Date().toISOString() } : {}),
      ...(silence ? { silenced_until: new Date(Date.now() + 3_600_000).toISOString() } : {}),
    } }));
    await page.route("**/api/incidents/42/ack", (route) => {
      acked = true;
      return route.fulfill({ status: 204 });
    });
    await page.route("**/api/silences", (route) => {
      if (route.request().method() === "GET") return route.fulfill({ json: [] });
      silence = route.request().postDataJSON();
      return route.fulfill({ status: 201, json: { id: 7, kind: "job_failed", host: "", pool: "", repository: "garden-lab/forecast", comment: "",
        ends_at: new Date(Date.now() + 3_600_000).toISOString(), created_by: 1, created_at: new Date().toISOString() } });
    });

    await page.goto("./#/incidents/42");
    await expect(page.getByRole("heading", { level: 2, name: "Job failed · garden-lab/forecast" })).toBeVisible();
    const actions = page.getByRole("group", { name: "Incident actions" });
    await actions.getByRole("button", { name: "Acknowledge" }).click();
    await expect(toast(page, "Incident acknowledged.")).toBeVisible();
    await expect(actions.getByRole("button", { name: "Acknowledge" })).toBeHidden();
    await expect(page.getByText(/^By @octocat/)).toBeVisible();

    await actions.getByRole("button", { name: "Silence" }).click();
    await page.getByRole("menuitem", { name: "1 hour" }).click();
    await expect(toast(page, "Notifications silenced until")).toBeVisible();
    expect(silence).toEqual({ kind: "job_failed", repository: "garden-lab/forecast", duration: "1h" });
    await expect(page.getByText(/^Silenced until /).first()).toBeVisible();
    await expect(actions.getByRole("link", { name: "Go to the jobs to retry" })).toHaveAttribute("href", "#/jobs/4825");
    // The screen fits the phone: nothing scrolls sideways.
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  });
});
