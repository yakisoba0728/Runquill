// The v3 shell (panel-v3.md §3–§5): navigation, v2 addresses, the home screen, the phone layout and the global time
// range in the address.
import { expect, test, type Page } from "@playwright/test";
import { startLive, watchPage } from "./live";

let check = () => {};
test.beforeEach(async ({ page }) => {
  check = () => {};
  check = await watchPage(page);
});
test.afterEach(() => check());

const nav = (page: Page) => page.getByRole("navigation", { name: "Panel" });
const heading = (page: Page, name: string) => page.getByRole("heading", { level: 1, name, exact: true });
// A navigation link's name carries its badge ("Home 3 need attention").
const navLink = (page: Page, name: string) => nav(page).getByRole("link", { name: new RegExp(`^${name}( |$)`) });

test.describe("sample panel", () => {
  test("home shows incidents, figures and charts from the sample data without sending a request", async ({ page }) => {
    const sent: string[] = [];
    page.on("request", (request) => new URL(request.url()).pathname.startsWith("/api/") && sent.push(request.url()));
    await page.goto("./");
    await expect(heading(page, "Home")).toBeVisible();
    await expect(page.getByRole("region", { name: "Open incidents" })).toContainText("Job failed · garden-lab/forecast");
    const figures = page.getByRole("region", { name: "Fleet figures" });
    for (const name of ["Queued jobs", "Longest wait", "Running", "Slots in use", "Success rate", "Wait p95"]) {
      await expect(figures.getByRole("link", { name })).toBeVisible();
    }
    for (const name of ["Queue and runners", "Scheduler wait p50 and p95", "Slot use per host", "Finished jobs by result"]) {
      await expect(page.getByRole("heading", { level: 2, name })).toBeVisible();
    }
    await expect(page.locator(".home-charts svg").first()).toBeVisible();
    await expect(page.getByRole("heading", { name: "Recent failed jobs" })).toBeVisible();
    await expect(page.getByRole("navigation", { name: "Fleet health" })).toContainText("Hosts 3/4 online");
    expect(sent).toEqual([]);
  });

  test("each scenario opens its own incidents", async ({ page }) => {
    await page.goto("./");
    await page.getByRole("combobox", { name: "Scenario" }).click();
    await page.getByRole("option", { name: "Worker offline" }).click();
    await navLink(page, "Home").click();
    await expect(page.getByRole("region", { name: "Open incidents" })).toContainText("Host offline · builder-west");
    await page.getByRole("button", { name: "Incidents: 1 open" }).click();
    await page.locator(".bell-list").getByRole("link", { name: /Host offline · builder-west/ }).click();
    await expect(page).toHaveURL(/#\/incidents\/43$/);
    await expect(page.getByRole("heading", { level: 2, name: "Host offline · builder-west" })).toBeVisible();
    await page.getByRole("combobox", { name: "Scenario" }).click();
    await page.getByRole("option", { name: "Webhook missed" }).click();
    await navLink(page, "Home").click();
    await expect(page.getByRole("status").filter({ hasText: "No open incidents" })).toContainText("last resolved");
  });

  test("the rail lists the screens by section and opens each one", async ({ page }) => {
    await page.goto("./");
    for (const [name, url, title] of [
      ["Jobs", /#\/jobs$/, "Jobs"],
      ["Hosts", /#\/infra\/hosts$/, "Hosts"],
      ["Runners", /#\/infra\/runners$/, "Runners"],
      ["Incidents", /#\/incidents$/, "Incidents"],
      ["Monitoring", /#\/monitor$/, "Monitoring"],
      ["Usage", /#\/usage$/, "Usage"],
      ["Administration", /#\/admin\/backups$/, "Backups"],
      ["Home", /#\/$/, "Home"],
    ] as const) {
      await navLink(page, name).click();
      await expect(page).toHaveURL(url);
      await expect(heading(page, title)).toBeVisible();
    }
    await navLink(page, "Monitoring").click();
    await expect(page.getByRole("tab", { name: "Fleet overview", selected: true })).toBeVisible();
    await page.getByRole("button", { name: "Collapse navigation" }).click();
    await expect(page.getByRole("button", { name: "Expand navigation" })).toBeVisible();
    await page.getByRole("button", { name: "Expand navigation" }).click();
  });

  test("the time range stays in the address across screens and a reload", async ({ page }) => {
    await page.goto("./");
    const range = page.getByRole("group", { name: "Time range" });
    await range.getByRole("button", { name: "Last 1 hour" }).click();
    await page.getByRole("dialog", { name: "Choose a time range" }).getByRole("button", { name: "Last 6 hours" }).click();
    await expect(page).toHaveURL(/#\/\?range=6h$/);
    // Jobs does not follow the range, so its address has none; incidents does.
    await navLink(page, "Jobs").click();
    await expect(page).toHaveURL(/#\/jobs$/);
    await expect(page.getByRole("group", { name: "Time range" })).toHaveCount(0);
    await navLink(page, "Incidents").click();
    await expect(page).toHaveURL(/#\/incidents\?range=6h$/);
    await expect(range.getByRole("button", { name: "Last 6 hours" })).toBeVisible();
    await navLink(page, "Home").click();
    await expect(page).toHaveURL(/#\/\?range=6h$/);
    await page.reload();
    await expect(range.getByRole("button", { name: "Last 6 hours" })).toBeVisible();
    // A shared address wins over the range chosen before.
    await page.goto("./#/incidents?range=7d");
    await expect(range.getByRole("button", { name: "Last 7 days" })).toBeVisible();
    await navLink(page, "Home").click();
    await expect(page).toHaveURL(/#\/\?range=7d$/);
  });

  test("a phone shows a tab bar and the navigation as a drawer, without scrolling sideways", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto("./");
    await expect(heading(page, "Home")).toBeVisible();
    await expect(page.locator(".home-charts svg").first()).toBeVisible();
    const sideways = await page.evaluate(() => [document.documentElement.scrollWidth, document.querySelector(".shell-main")!.scrollWidth]);
    expect(sideways).toEqual([390, 390]);
    const tabs = page.getByRole("navigation", { name: "Main screens" });
    await tabs.getByRole("link", { name: /^Incidents/ }).click();
    await expect(page).toHaveURL(/#\/incidents$/);
    await tabs.getByRole("button", { name: "More" }).click();
    const drawer = page.getByRole("dialog", { name: "Navigation" });
    await expect(drawer).toBeVisible();
    await drawer.getByRole("link", { name: /^Usage/ }).click();
    await expect(drawer).toBeHidden();
    await expect(heading(page, "Usage")).toBeVisible();
    await page.getByRole("button", { name: "Open navigation" }).click();
    await expect(drawer.getByRole("link", { name: /^Runners/ })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(drawer).toBeHidden();
    // The status band folds into one line with its items behind a button.
    const band = page.getByRole("navigation", { name: "Fleet health" });
    await band.getByRole("button", { name: "1 problem" }).click();
    await expect(band.getByRole("link", { name: /Hosts 3\/4 online/ })).toBeVisible();
  });
});

test.describe("v2 addresses", () => {
  for (const [from, to, title] of [
    ["#/overview", /#\/$/, "Home"],
    ["#/hosts", /#\/infra\/hosts$/, "Hosts"],
    ["#/hosts/local", /#\/infra\/hosts\/local$/, "Hosts"],
    ["#/runners", /#\/infra\/runners$/, "Runners"],
    ["#/runners/runquill-demo-4826/logs", /#\/infra\/runners\/runquill-demo-4826\/logs$/, "Runners"],
    ["#/settings", /#\/admin\/settings$/, "Settings"],
    ["#/team", /#\/admin\/team$/, "Team"],
    ["#/audit", /#\/admin\/audit$/, "Audit log"],
    ["#/backups", /#\/admin\/backups$/, "Backups"],
    ["#/migrate", /#\/admin\/migrate$/, "Workflow migration"],
  ] as const) {
    test(`${from} opens its v3 screen`, async ({ page }) => {
      await startLive(page, "admin");
      await page.goto("./" + from);
      await expect(page).toHaveURL(to);
      await expect(heading(page, title)).toBeVisible();
    });
  }

  test("an operator's old team address opens API tokens", async ({ page }) => {
    await startLive(page, "operator");
    await page.goto("./#/team");
    await expect(page).toHaveURL(/#\/tokens$/);
  });
});
