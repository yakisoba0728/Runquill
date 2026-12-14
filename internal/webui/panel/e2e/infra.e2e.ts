// The infrastructure and usage screens (panel-v3.md §5.3, §5.7): host cards and the table, a host's detail, the worker
// pools with their warm schedules, and the cost tab with its budgets.
import { expect, test, type Page } from "@playwright/test";
import { startLive, watchPage } from "./live";

let check = () => {};
test.beforeEach(async ({ page }) => {
  check = () => {};
  check = await watchPage(page);
});
test.afterEach(() => check());

const cards = (page: Page) => page.getByRole("list", { name: "Hosts" });

test.describe("sample panel", () => {
  test("hosts show as cards, switch to the table, and the choice is remembered", async ({ page }) => {
    await page.goto("./#/infra/hosts");
    const local = cards(page).getByRole("listitem").filter({ has: page.getByRole("heading", { name: "local" }) });
    await expect(local).toContainText("Default pool");
    await expect(local).toContainText("Image ready");
    await expect(local.getByRole("meter", { name: "local capacity" })).toBeVisible();
    await expect(local.getByRole("meter", { name: "Reserved CPU on local" })).toBeVisible();
    await expect(local.getByRole("img", { name: /Slots used on local over the last 24 hours/ })).toBeVisible();
    await expect(cards(page).getByRole("listitem").filter({ hasText: "builder-east" })).toContainText("Pulling image");

    await page.getByRole("button", { name: "Table" }).click();
    await expect(page).toHaveURL(/#\/infra\/hosts\?view=table$/);
    await expect(page.getByRole("grid", { name: "Hosts" })).toBeVisible();
    await page.goto("./#/infra/hosts");
    await expect(page.getByRole("grid", { name: "Hosts" })).toBeVisible();
    await page.getByRole("button", { name: "Cards" }).click();
    await expect(page).toHaveURL(/#\/infra\/hosts$/);
    await expect(cards(page)).toBeVisible();
  });

  test("a host's detail has its charts, runners and recent incidents", async ({ page }) => {
    await page.goto("./#/infra/hosts");
    await cards(page).getByRole("link", { name: "builder-east" }).click();
    await expect(page).toHaveURL(/#\/infra\/hosts\/builder-east$/);
    await expect(page.getByRole("heading", { level: 2, name: "builder-east" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "Charts" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "Recent incidents" })).toBeVisible();
    await expect(page.getByRole("link", { name: "Host offline · builder-east" })).toBeVisible();
    await expect(page.getByText("No runners on this host.")).toBeVisible();
  });

  test("worker pools show capacity, warm runners, the week of the warm schedule and elastic limits", async ({ page }) => {
    // v2's pools and elastic limits tabs open the new screen.
    await page.goto("./#/infra/hosts?tab=elastic");
    await expect(page).toHaveURL(/#\/infra\/pools$/);
    await expect(page.getByRole("heading", { level: 1, name: "Worker pools" })).toBeVisible();
    const pools = page.getByRole("list", { name: "Worker pools" }).getByRole("listitem");
    const build = pools.filter({ has: page.getByRole("heading", { name: "build", exact: true }) });
    await expect(build).toContainText("2 of 3 hosts ready");
    await expect(build).toContainText("2 per host");
    await expect(build).toContainText("Days and windows in Asia/Seoul. Outside the windows, 2 warm runners per host.");
    await expect(build.getByLabel("Warm schedule of build")).toBeVisible();
    await expect(build.getByText("0 warm").first()).toBeVisible();
    await expect(pools.filter({ hasText: "Default pool" })).toContainText("No warm schedule: 1 warm runners per host all week.");
    await expect(pools.filter({ hasText: "Default pool" }).getByRole("table", { name: "Elastic decisions in Default pool" })).toContainText("runquill-demo-4826");
    await expect(page.getByRole("heading", { level: 2, name: "Elastic limits" })).toBeVisible();
    await expect(page.getByRole("table", { name: "Recent elastic decisions" })).toBeVisible();
  });

  test("the cost tab sets today and this month against their budgets", async ({ page }) => {
    await page.goto("./#/usage?tab=cost");
    await expect(page.getByRole("tab", { name: "Cost", selected: true })).toBeVisible();
    await expect(page.getByRole("meter", { name: "Runner cost today against the daily budget" })).toBeVisible();
    await expect(page.getByRole("meter", { name: "Runner cost this month against the monthly budget" })).toBeVisible();
    await expect(page.getByText("of $10.00")).toBeVisible();
    await expect(page.getByText("$0.008", { exact: true })).toBeVisible();
  });
});

test("an admin sets budgets in the cost rates dialog", async ({ page }) => {
  await startLive(page, "admin");
  const rates = { currency: "USD", runner_hour: 0.05 };
  let saved: unknown = rates;
  const day = new Date().toISOString().slice(0, 10);
  const totals = { jobs: 3, failed: 0, github_succeeded: 3, github_failed: 0, runner_seconds: 7200, wait_count: 3, wait_avg_seconds: 5,
    wait_p50_seconds: 4, wait_p95_seconds: 9, cost: 0.1 };
  await page.route((url) => url.pathname === "/api/usage", (route) => route.fulfill({ json: {
    from: day.slice(0, 8) + "01", to: day, group: "day", totals, series: [{ key: day, ...totals }], cost_rates: saved,
  } }));
  await page.route("**/api/usage/cost", async (route) => {
    saved = route.request().postDataJSON();
    await route.fulfill({ json: { cost: saved } });
  });
  await page.goto("./#/usage?tab=cost");
  await expect(page.getByText("No budget").first()).toBeVisible();
  await page.getByRole("button", { name: "Edit cost rates" }).click();
  const dialog = page.getByRole("dialog", { name: "Cost rates" });
  await dialog.getByRole("spinbutton", { name: "Daily budget" }).fill("0");
  await dialog.getByRole("button", { name: "Save rates" }).click();
  await expect(dialog.locator(".alert")).toHaveText("Enter budgets above 0, with a runner-hour rate to price runner time against them.");
  await dialog.getByRole("spinbutton", { name: "Daily budget" }).fill("2");
  await dialog.getByRole("spinbutton", { name: "Monthly budget" }).fill("40");
  await dialog.getByRole("button", { name: "Save rates" }).click();
  await expect(dialog).toHaveCount(0);
  expect(saved).toEqual({ ...rates, daily_budget: 2, monthly_budget: 40 });
  await expect(page.getByText("$0.10 of $2.00")).toBeVisible();
});
